package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"

	"ttgide/internal/assistant/artifacts"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/gateway/telegram"
)

func encodeValidPNGBytes(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeValidJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeValidGIFBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	img.SetColorIndex(0, 0, 1)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("gif.Encode: %v", err)
	}
	return buf.Bytes()
}

func encodeValidWebPContainerBytes() []byte {
	vp8Payload := []byte{0x2f, 0x00, 0x00, 0x00, 0x10, 0x07, 0x10, 0x11}
	var chunk bytes.Buffer
	chunk.WriteString("WEBP")
	chunk.WriteString("VP8L")
	var cLen [4]byte
	binary.LittleEndian.PutUint32(cLen[:], uint32(len(vp8Payload)))
	chunk.Write(cLen[:])
	chunk.Write(vp8Payload)

	var out bytes.Buffer
	out.WriteString("RIFF")
	var rLen [4]byte
	binary.LittleEndian.PutUint32(rLen[:], uint32(chunk.Len()))
	out.Write(rLen[:])
	out.Write(chunk.Bytes())
	return out.Bytes()
}

// =============================================================================
// TASK 2 — ARTIFACT OWNERSHIP & FRESHNESS (6 MANDATORY PRODUCTION INTEGRATIONS)
// =============================================================================

func TestPhase2_1_Task2_ArtifactOwnershipAndFreshness(t *testing.T) {
	t.Run("01_ConcurrentSessionsAAndBWriteSameReportPDFWithDifferentContents", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/p21t2\n\ngo 1.22\n"), 0644)

		var arrived int32
		bothWrote := make(chan struct{})
		var closeOnce sync.Once

		var callsA, callsB int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rawReq, _ := io.ReadAll(r.Body)
			reqStr := string(rawReq)
			if strings.Contains(reqStr, "MARKER_SESSION_ALPHA") {
				if atomic.AddInt32(&callsA, 1) == 1 {
					writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"],"expected_deliverables":["report.pdf"]}`, "wa_1", "write_file", map[string]any{
						"path":    "report.pdf",
						"content": "ALPHA_REVENUE_REPORT_2026_ONLY",
					})
					return
				}
				// Wait until both sessions have written report.pdf before finishing synthesis!
				if atomic.AddInt32(&arrived, 1) == 2 {
					closeOnce.Do(func() { close(bothWrote) })
				}
				select {
				case <-bothWrote:
				case <-time.After(5 * time.Second):
				}
				writeSSEChunks(w, []string{"Đã xuất xong report.pdf cho phiên Alpha."})
				return
			}
			if atomic.AddInt32(&callsB, 1) == 1 {
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"],"expected_deliverables":["report.pdf"]}`, "wb_1", "write_file", map[string]any{
					"path":    "report.pdf",
					"content": "BRAVO_CONFIDENTIAL_BUDGET_9999",
				})
				return
			}
			if atomic.AddInt32(&arrived, 1) == 2 {
				closeOnce.Do(func() { close(bothWrote) })
			}
			select {
			case <-bothWrote:
			case <-time.After(5 * time.Second):
			}
			writeSSEChunks(w, []string{"Đã xuất xong report.pdf cho phiên Bravo."})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("test_scratch_pdf", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))

		var wg sync.WaitGroup
		var planA, planB *struct {
			artifacts []string
			err       error
		}
		planA = &struct {
			artifacts []string
			err       error
		}{}
		planB = &struct {
			artifacts []string
			err       error
		}{}
		wg.Add(2)
		go func() {
			defer wg.Done()
			p, err := app.assistant().execute(ctx, "asst_conc_alpha", "Tạo file report.pdf cho MARKER_SESSION_ALPHA", nil)
			planA.err = err
			if p != nil {
				planA.artifacts = p.Artifacts
			}
		}()
		go func() {
			defer wg.Done()
			p, err := app.assistant().execute(ctx, "asst_conc_bravo", "Tạo file report.pdf cho MARKER_SESSION_BRAVO", nil)
			planB.err = err
			if p != nil {
				planB.artifacts = p.Artifacts
			}
		}()
		wg.Wait()

		if planA.err != nil {
			t.Fatalf("session Alpha failed: %v", planA.err)
		}
		if planB.err != nil {
			t.Fatalf("session Bravo failed: %v", planB.err)
		}
		if len(planA.artifacts) != 1 || len(planB.artifacts) != 1 {
			t.Fatalf("expected 1 report.pdf per session, got Alpha=%v Bravo=%v", planA.artifacts, planB.artifacts)
		}
		if filepath.Base(planA.artifacts[0]) != "report.pdf" || filepath.Base(planB.artifacts[0]) != "report.pdf" {
			t.Fatalf("expected original basename report.pdf preserved, got %q vs %q", planA.artifacts[0], planB.artifacts[0])
		}
		bytesA, errA := os.ReadFile(planA.artifacts[0])
		bytesB, errB := os.ReadFile(planB.artifacts[0])
		if errA != nil || errB != nil {
			t.Fatalf("reading delivered artifacts failed: errA=%v errB=%v", errA, errB)
		}
		if !bytes.Contains(bytesA, []byte("ALPHA_REVENUE_REPORT_2026_ONLY")) || bytes.Contains(bytesA, []byte("BRAVO_CONFIDENTIAL_BUDGET_9999")) {
			t.Fatalf("Session Alpha received wrong report.pdf content!")
		}
		if !bytes.Contains(bytesB, []byte("BRAVO_CONFIDENTIAL_BUDGET_9999")) || bytes.Contains(bytesB, []byte("ALPHA_REVENUE_REPORT_2026_ONLY")) {
			t.Fatalf("Session Bravo received wrong report.pdf content!")
		}
	})

	t.Run("02_ArtifactModifiedAfterReceiptBeforeDeliveryRejectedStale", func(t *testing.T) {
		ws := t.TempDir()
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		// 2A: Modified after receipt recorded and before CollectVerifiedTurnArtifactsForSession
		pdfPath := filepath.Join(scratch, "invoice.pdf")
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": pdfPath, "content": "ORIGINAL_VERIFIED_INVOICE"}); err != nil {
			t.Fatalf("write invoice.pdf: %v", err)
		}
		origHash, _ := capabilities.FileVersion(pdfPath)

		// External tamper replaces invoice.pdf with different valid PDF before delivery collection
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": pdfPath, "content": "TAMPERED_POST_RECEIPT_INVOICE", "Overwrite": true}); err != nil {
			t.Fatalf("tamper write: %v", err)
		}

		claims := []artifacts.VerifiedArtifactClaim{{
			SessionID:       "asst_stale_1",
			RootTaskID:      "asst_stale_1",
			OperationID:     "op_inv_1",
			ToolID:          "send_file",
			CanonicalTarget: pdfPath,
			ExpectedSHA256:  origHash,
			ExplicitSend:    true,
		}}
		got, err := artifacts.CollectVerifiedTurnArtifactsForSession(scratch, "asst_stale_1", "Gửi invoice.pdf", "Đã gửi invoice.pdf", claims, nil)
		if err == nil || !strings.Contains(err.Error(), "STALE_ARTIFACT_POSTIMAGE") {
			t.Fatalf("expected STALE_ARTIFACT_POSTIMAGE error on modified artifact, got artifacts=%v err=%v", got, err)
		}
		if len(got) != 0 {
			t.Fatalf("stale artifact must NEVER be returned for delivery: %v", got)
		}

		// 2B: Sealed deliverable modified on disk right before Telegram send / UI preview -> blocked by VerifyDeliverableIntegrity
		cleanPath := filepath.Join(scratch, "clean.pdf")
		_, _ = cm.Execute(context.Background(), "write_file", map[string]any{"path": cleanPath, "content": "CLEAN_REPORT_V1"})
		cleanHash, _ := capabilities.FileVersion(cleanPath)
		sealedList, sErr := artifacts.CollectVerifiedTurnArtifactsForSession(scratch, "asst_stale_2", "Gửi clean.pdf", "Đã gửi clean.pdf", []artifacts.VerifiedArtifactClaim{{
			SessionID:       "asst_stale_2",
			RootTaskID:      "asst_stale_2",
			OperationID:     "op_clean_1",
			ToolID:          "send_file",
			CanonicalTarget: cleanPath,
			ExpectedSHA256:  cleanHash,
			ExplicitSend:    true,
		}}, nil)
		if sErr != nil || len(sealedList) != 1 {
			t.Fatalf("expected clean sealing to succeed: err=%v list=%v", sErr, sealedList)
		}
		// Tamper with sealed file before handoff callback
		_ = os.Chmod(sealedList[0], 0600)
		_, _ = cm.Execute(context.Background(), "write_file", map[string]any{"path": sealedList[0], "content": "CORRUPTED_AFTER_SEAL", "Overwrite": true})
		if vErr := artifacts.VerifyDeliverableIntegrity(sealedList[0]); vErr == nil || !strings.Contains(vErr.Error(), "STALE_ARTIFACT_POSTIMAGE") {
			t.Fatalf("VerifyDeliverableIntegrity failed to reject post-seal tamper: %v", vErr)
		}
	})

	t.Run("03_SessionBCannotReceiveOrReadSessionAAttachment", func(t *testing.T) {
		root := t.TempDir()
		ws := filepath.Join(root, "ws")
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		_ = os.MkdirAll(scratch, 0755)

		extSecretA := filepath.Join(root, "private_contract_A.txt")
		_ = os.WriteFile(extSecretA, []byte("CONFIDENTIAL_SESSION_A_ONLY"), 0644)

		stagedA, _ := artifacts.StageSessionExternalAttachments(ws, scratch, "asst_owner_A", []string{extSecretA})
		if len(stagedA) != 1 {
			t.Fatalf("expected 1 staged attachment for Session A, got %v", stagedA)
		}

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)

		// Session A can read its own staged attachment
		outA, errA := cm.Execute(context.Background(), "read_file", map[string]any{
			"path":        stagedA[0],
			"_session_id": "asst_owner_A",
		})
		if errA != nil || !strings.Contains(outA, "CONFIDENTIAL_SESSION_A_ONLY") {
			t.Fatalf("Session A should read its own staged attachment: err=%v out=%q", errA, outA)
		}

		// Session B MUST be blocked from reading or sending Session A's attachment
		if _, errB := cm.Execute(context.Background(), "read_file", map[string]any{
			"path":        stagedA[0],
			"_session_id": "asst_intruder_B",
		}); errB == nil || !strings.Contains(errB.Error(), "CROSS_SESSION_ARTIFACT_ACCESS_DENIED") {
			t.Fatalf("Session B read Session A's staged attachment! err=%v", errB)
		}
		if _, errSendB := cm.Execute(context.Background(), "send_file", map[string]any{
			"path":        stagedA[0],
			"_session_id": "asst_intruder_B",
		}); errSendB == nil || !strings.Contains(errSendB.Error(), "CROSS_SESSION_ARTIFACT_ACCESS_DENIED") {
			t.Fatalf("Session B send_file accessed Session A's attachment! err=%v", errSendB)
		}

		// CollectVerifiedTurnArtifactsForSession & CollectTurnArtifactsForSession must never give Session B Session A's attachment
		hA, _ := capabilities.FileVersion(stagedA[0])
		gotB, errCol := artifacts.CollectVerifiedTurnArtifactsForSession(scratch, "asst_intruder_B", "Gửi file", "Đã gửi", []artifacts.VerifiedArtifactClaim{{
			SessionID:       "asst_intruder_B",
			RootTaskID:      "asst_intruder_B",
			ToolID:          "send_file",
			CanonicalTarget: stagedA[0],
			ExpectedSHA256:  hA,
			ExplicitSend:    true,
		}}, nil)
		if errCol == nil || len(gotB) != 0 {
			t.Fatalf("Session B collected Session A's attachment: got=%v err=%v", gotB, errCol)
		}
	})

	t.Run("04_ReadOnlyTaskNeverAutoAttachesUnrequestedFiles", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/rotest\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "README.md"), []byte("# Architecture Notes\nSee existing_report.pdf for history.\n"), 0644)

		// Pre-populate valid deliverables in both project root and assistant scratch
		cmSetup := capabilities.NewManager()
		fsTools.RegisterFSTools(cmSetup, ws)
		scratch := filepath.Join(ws, ".ttgide", "assistant", "workspace")
		sessScratch := filepath.Join(scratch, "sessions", capabilities.SessionWorkspaceBucket("asst_readonly_check"))
		_ = os.MkdirAll(sessScratch, 0755)
		oldScratchPDF := filepath.Join(sessScratch, "existing_report.pdf")
		_, _ = cmSetup.Execute(context.Background(), "write_file", map[string]any{"path": oldScratchPDF, "content": "OLD_UNREQUESTED_PDF"})

		var turn int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch atomic.AddInt32(&turn, 1) {
			case 1:
				writeSSENativeToolCall(w, "ro_1", "read_file", map[string]any{"path": "README.md"})
			case 2:
				writeSSENativeToolCall(w, "ro_2", "list_dir", map[string]any{"path": scratch})
			default:
				// Answer mentions existing_report.pdf and README.md, but turn was strictly read-only!
				writeSSEChunks(w, []string{"Trong thư mục hiện có README.md và existing_report.pdf."})
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		plan, err := app.assistant().execute(ctx, "asst_readonly_check", "Kiểm tra xem dự án có tài liệu README.md nào không (chỉ đọc, không tạo file).", nil)
		if err != nil {
			t.Fatalf("read-only turn failed: %v", err)
		}
		if len(plan.Artifacts) != 0 {
			t.Fatalf("read-only task auto-attached unrequested files: %v", plan.Artifacts)
		}
	})

	t.Run("05_ExternalFilePermissionScopedToSessionWorkspaceAndGeneration", func(t *testing.T) {
		root := t.TempDir()
		ws1 := filepath.Join(root, "ws1")
		ws2 := filepath.Join(root, "ws2")
		_ = os.MkdirAll(ws1, 0755)
		_ = os.MkdirAll(ws2, 0755)
		extImg := filepath.Join(root, "ext_chart.png")
		_ = os.WriteFile(extImg, encodeValidPNGBytes(t, 4, 4, color.NRGBA{R: 255, G: 80, B: 20, A: 255}), 0644)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeSSEChunks(w, []string{"OK"})
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws1, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		_ = app.SaveSession("asst_auth_A", "Session A")
		_ = app.SaveSession("asst_auth_B", "Session B")
		_ = app.SaveSetting("assistant_current_session", "asst_auth_A")

		// Authorize external image specifically in Session A on (ws1, gen=1)
		app.authorizeUserSelectedPathsForSession("asst_auth_A", []string{extImg})

		if dataURL, err := app.AssistantReadImage(extImg); err != nil || !strings.HasPrefix(dataURL, "data:image/png;base64,") {
			t.Fatalf("expected authorized Session A to read external image, got err=%v", err)
		}

		// Cross-session check: Session B in the same workspace MUST NOT inherit Session A's external file permission!
		if _, err := app.AssistantReadSessionImage("asst_auth_B", extImg); err == nil {
			t.Fatalf("SECURITY FAILURE: Session B read external file authorized only for Session A!")
		}
		_ = app.SaveSetting("assistant_current_session", "asst_auth_B")
		if _, err := app.AssistantReadImage(extImg); err == nil {
			t.Fatalf("SECURITY FAILURE: active session switch to Session B still allowed reading Session A's external file!")
		}

		// Switch back to Session A -> works until DeleteSession("asst_auth_A") revokes it
		_ = app.SaveSetting("assistant_current_session", "asst_auth_A")
		if _, err := app.AssistantReadImage(extImg); err != nil {
			t.Fatalf("Session A should still have access before DeleteSession: %v", err)
		}
		if err := app.DeleteSession("asst_auth_A"); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		if _, err := app.AssistantReadSessionImage("asst_auth_A", extImg); err == nil {
			t.Fatalf("SECURITY FAILURE: external file permission survived DeleteSession!")
		}

		// Re-authorize on Session B in ws1, then switch workspace to ws2 (advancing workspaceGen) -> MUST NOT survive!
		app.authorizeUserSelectedPathsForSession("asst_auth_B", []string{extImg})
		if _, err := app.AssistantReadSessionImage("asst_auth_B", extImg); err != nil {
			t.Fatalf("Session B pre-switch read failed: %v", err)
		}
		if err := app.SetWorkspace(ws2); err != nil {
			t.Fatalf("SetWorkspace(ws2): %v", err)
		}
		if _, err := app.AssistantReadSessionImage("asst_auth_B", extImg); err == nil {
			t.Fatalf("SECURITY FAILURE: external file permission leaked across SetWorkspace / generation change!")
		}
	})

	t.Run("06_ValidExplicitSendFileWorksEndToEndWithTelegramGateway", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.local/sendok\n\ngo 1.22\n"), 0644)

		var llmTurn int32
		llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch atomic.AddInt32(&llmTurn, 1) {
			case 1:
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"],"expected_deliverables":["Bao_cao_Q1.pdf","metrics.csv"]}`, "sf_1", "send_file", map[string]any{
					"path":    "Bao_cao_Q1.pdf",
					"content": "# Bao cao Q1\nDoanh thu tang 25%",
				})
			case 2:
				writeSSENativeToolCall(w, "wf_2", "write_file", map[string]any{
					"path":    "metrics.csv",
					"content": "metric,value\ngrowth,25\n",
				})
			case 3:
				writeSSENativeToolCall(w, "sf_3", "send_file", map[string]any{
					"path": "metrics.csv",
				})
			default:
				writeSSEChunks(w, []string{"Đã tạo và đính kèm Bao_cao_Q1.pdf cùng metrics.csv."})
			}
		}))
		defer llmSrv.Close()

		app := bootScriptedHardeningApp(t, ws, llmSrv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		// Verify end-to-end delivery through Telegram Gateway HTTP mock as well!
		var mu sync.Mutex
		uploadedDocs := map[string][]byte{}
		tgAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/sendDocument") {
				mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err == nil && strings.HasPrefix(mediaType, "multipart/") {
					mr := multipart.NewReader(r.Body, params["boundary"])
					for {
						part, pErr := mr.NextPart()
						if pErr != nil {
							break
						}
						if part.FormName() == "document" {
							data, _ := io.ReadAll(part)
							mu.Lock()
							uploadedDocs[part.FileName()] = data
							mu.Unlock()
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":101,"chat":{"id":777}}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":100,"chat":{"id":777}}}`))
		}))
		defer tgAPI.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("test_scratch_pdf", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))
		plan, err := app.assistant().execute(ctx, "asst_send_e2e", "Tạo và gửi Bao_cao_Q1.pdf và metrics.csv", nil)
		if err != nil {
			t.Fatalf("explicit send_file turn failed: %v", err)
		}
		if len(plan.Artifacts) != 2 {
			t.Fatalf("expected 2 verified deliverables (Bao_cao_Q1.pdf and metrics.csv), got %v", plan.Artifacts)
		}

		tgClient := telegram.NewClient(tgAPI.URL+"/botTEST_TOKEN", "TEST_TOKEN", "")
		gw := telegram.NewGateway(telegram.GatewayConfig{
			BotToken:      "TEST_TOKEN",
			AllowedUsers:  []string{"42"},
			WorkspaceRoot: ws,
		}, tgClient, func(ctx context.Context, chatID int64, sender, prompt, replyContext, sessionHint string, attachments []string) (telegram.DispatchResult, error) {
			return telegram.DispatchResult{
				Answer:    plan.Answer,
				Artifacts: plan.Artifacts,
				SessionID: "asst_send_e2e",
			}, nil
		})
		// Trigger gateway delivery via a local message through handleMessage/QueuePrompt or direct send check
		_ = gw
		// Exercise Gateway's real artifact handoff via an inbound allowed update on a one-shot client poll
		updatesServed := int32(0)
		pollSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/getMe"):
				_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"username":"ttg_test_bot"}}`))
			case strings.HasSuffix(r.URL.Path, "/getUpdates"):
				if atomic.AddInt32(&updatesServed, 1) == 1 {
					_, _ = w.Write([]byte(`{"ok":true,"result":[{"update_id":1,"message":{"message_id":10,"from":{"id":42,"first_name":"Tester","username":"tester"},"chat":{"id":777,"type":"private"},"text":"Gửi báo cáo"}}]}`))
					return
				}
				time.Sleep(80 * time.Millisecond)
				_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			case strings.HasSuffix(r.URL.Path, "/sendDocument"):
				tgAPI.Config.Handler.ServeHTTP(w, r)
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":100,"chat":{"id":777}}}`))
			}
		}))
		defer pollSrv.Close()

		liveClient := telegram.NewClient(pollSrv.URL+"/botTEST_TOKEN", "TEST_TOKEN", "")
		liveGW := telegram.NewGateway(telegram.GatewayConfig{
			BotToken:              "TEST_TOKEN",
			AllowedUsers:          []string{"42"},
			WorkspaceRoot:         ws,
			PollingTimeoutSeconds: 1,
		}, liveClient, func(ctx context.Context, chatID int64, sender, prompt, replyContext, sessionHint string, attachments []string) (telegram.DispatchResult, error) {
			return telegram.DispatchResult{
				Answer:    plan.Answer,
				Artifacts: plan.Artifacts,
				SessionID: "asst_send_e2e",
				ToolCalls: len(plan.ToolCalls),
			}, nil
		})
		gwCtx, gwCancel := context.WithCancel(context.Background())
		if err := liveGW.Start(gwCtx); err != nil {
			t.Fatalf("liveGW.Start: %v", err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(uploadedDocs)
			mu.Unlock()
			if n >= 2 {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		_ = liveGW.Stop()
		gwCancel()

		mu.Lock()
		defer mu.Unlock()
		if err := fsTools.ValidateDeliverableBytes(".pdf", uploadedDocs["Bao_cao_Q1.pdf"]); err != nil {
			t.Fatalf("Telegram did not receive valid Bao_cao_Q1.pdf: %v (keys=%d)", err, len(uploadedDocs))
		}
		if string(uploadedDocs["metrics.csv"]) != "metric,value\ngrowth,25\n" {
			t.Fatalf("Telegram received wrong metrics.csv: %q", string(uploadedDocs["metrics.csv"]))
		}
	})
}

// =============================================================================
// TASK 3 — REALISTIC ARTIFACT VALIDATION (REAL, TRUNCATED, AND FAKE MAGIC BYTES)
// =============================================================================

func TestPhase2_1_Task3_RealisticArtifactValidation(t *testing.T) {
	t.Run("01_Images_RealDecoded_TruncatedAndFakeMagicRejected", func(t *testing.T) {
		// PNG: 16-byte header stub (exact Architect reproducer), truncated stream, fake magic, and real encoded PNG
		truncated16PNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'}
		if err := fsTools.ValidateDeliverableBytes(".png", truncated16PNG); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted 16-byte truncated PNG header")
		}
		fakeMagicPNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("NOT_A_REAL_PNG_CHUNKS_STREAM")...)
		if err := fsTools.ValidateDeliverableBytes(".png", fakeMagicPNG); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake PNG with valid 8-byte magic")
		}
		realPNG := encodeValidPNGBytes(t, 6, 6, color.NRGBA{R: 10, G: 200, B: 100, A: 255})
		if err := fsTools.ValidateDeliverableBytes(".png", realPNG); err != nil {
			t.Fatalf("expected real encoded PNG to pass, got: %v", err)
		}
		if err := fsTools.ValidateDeliverableBytes(".png", realPNG[:len(realPNG)-6]); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted truncated PNG missing IEND")
		}

		// JPEG: real, truncated, and fake magic
		realJPG := encodeValidJPEGBytes(t, 6, 6)
		if err := fsTools.ValidateDeliverableBytes(".jpg", realJPG); err != nil {
			t.Fatalf("expected real encoded JPEG to pass, got: %v", err)
		}
		if err := fsTools.ValidateDeliverableBytes(".jpg", realJPG[:len(realJPG)/2]); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted truncated JPEG stream")
		}
		if err := fsTools.ValidateDeliverableBytes(".jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F'}); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake JPEG magic header without image scan")
		}

		// GIF: real, truncated, and fake magic
		realGIF := encodeValidGIFBytes(t, 4, 4)
		if err := fsTools.ValidateDeliverableBytes(".gif", realGIF); err != nil {
			t.Fatalf("expected real encoded GIF to pass, got: %v", err)
		}
		if err := fsTools.ValidateDeliverableBytes(".gif", realGIF[:len(realGIF)-3]); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted truncated GIF")
		}
		if err := fsTools.ValidateDeliverableBytes(".gif", []byte("GIF89a\x01\x00\x01\x00not_a_gif")); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake GIF89a magic")
		}

		// WebP: real RIFF/WEBP/VP8L framing vs truncated/fake magic
		realWebP := encodeValidWebPContainerBytes()
		if err := fsTools.ValidateDeliverableBytes(".webp", realWebP); err != nil {
			t.Fatalf("expected valid WebP container to pass: %v", err)
		}
		if err := fsTools.ValidateDeliverableBytes(".webp", []byte("RIFF\xFF\x00\x00\x00WEBPtruncated")); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted truncated WebP RIFF container")
		}
	})

	t.Run("02_PDF_RealStructured_TruncatedAndFakeHeaderObjEOFRejected", func(t *testing.T) {
		// Exact Architect reproducer: header + obj/endobj + %%EOF without /Catalog, /Pages, xref/trailer, or startxref
		fakePDF := []byte("%PDF-1.4\n1 0 obj\nnot a real catalog or page tree\nendobj\n%%EOF\n")
		if err := fsTools.ValidateDeliverableBytes(".pdf", fakePDF); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake PDF lacking /Catalog, /Pages, xref/trailer, and startxref")
		}

		// Out-of-bounds startxref offset must also be rejected
		badXRefPDF := []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n2 0 obj\n<< /Type /Pages /Count 0 /Kids [] >>\nendobj\nxref\n0 3\ntrailer\n<< /Root 1 0 R >>\nstartxref\n999999\n%%EOF\n")
		if err := fsTools.ValidateDeliverableBytes(".pdf", badXRefPDF); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted PDF with out-of-bounds startxref offset")
		}

		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		validPDF := filepath.Join(ws, "real_struct.pdf")
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": validPDF, "content": "Structured PDF Content"}); err != nil {
			t.Fatalf("write_file valid PDF failed: %v", err)
		}
		rawPDF, _ := os.ReadFile(validPDF)
		if err := artifacts.ValidateArtifactFormat(validPDF); err != nil {
			t.Fatalf("expected structured PDF to pass validation: %v", err)
		}
		// Truncated PDF (missing trailer/EOF) rejected
		if err := fsTools.ValidateDeliverableBytes(".pdf", rawPDF[:len(rawPDF)-25]); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted truncated PDF missing trailer/EOF")
		}
	})

	t.Run("03_OOXML_RealPackagesPass_TruncatedAndFakeXMLWithValidZipMagicRejected", func(t *testing.T) {
		buildFakeZip := func(parts map[string]string) []byte {
			var b bytes.Buffer
			zw := zip.NewWriter(&b)
			for k, v := range parts {
				w, _ := zw.Create(k)
				_, _ = w.Write([]byte(v))
			}
			_ = zw.Close()
			return b.Bytes()
		}

		// Exact Architect reproducer: [Content_Types].xml and word/document.xml both containing fake XML
		fakeDocx := buildFakeZip(map[string]string{
			"[Content_Types].xml": `<fakeTypes><item/></fakeTypes>`,
			"word/document.xml":   `<fakeDoc>hello</fakeDoc>`,
		})
		if err := fsTools.ValidateDeliverableBytes(".docx", fakeDocx); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake DOCX with non-OOXML XML elements and missing _rels/.rels")
		}

		// Valid Content_Types + _rels/.rels, but word/document.xml lacks <w:body> or uses wrong namespace
		noBodyDocx := buildFakeZip(map[string]string{
			"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
			"_rels/.rels":         `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`,
			"word/document.xml":   `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:notBody/></w:document>`,
		})
		if err := fsTools.ValidateDeliverableBytes(".docx", noBodyDocx); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted DOCX missing <w:body>")
		}

		fakeXlsx := buildFakeZip(map[string]string{
			"[Content_Types].xml": `<fakeTypes/>`,
			"xl/workbook.xml":     `<fakeWorkbook/>`,
		})
		if err := fsTools.ValidateDeliverableBytes(".xlsx", fakeXlsx); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake XLSX")
		}

		fakePptx := buildFakeZip(map[string]string{
			"[Content_Types].xml":  `<fakeTypes/>`,
			"ppt/presentation.xml": `<fakePresentation/>`,
		})
		if err := fsTools.ValidateDeliverableBytes(".pptx", fakePptx); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted fake PPTX")
		}

		// Real DOCX, XLSX, and PPTX pass and truncated archives fail
		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		realDocxPath := filepath.Join(ws, "real.docx")
		realXlsxPath := filepath.Join(ws, "real.xlsx")
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": realDocxPath, "content": "# Title\nBody text"}); err != nil {
			t.Fatalf("write real.docx: %v", err)
		}
		if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": realXlsxPath, "content": "colA,colB\n1,2\n"}); err != nil {
			t.Fatalf("write real.xlsx: %v", err)
		}
		rawDocx, _ := os.ReadFile(realDocxPath)
		if err := fsTools.ValidateDeliverableBytes(".docx", rawDocx[:len(rawDocx)-18]); err == nil {
			t.Fatalf("ValidateDeliverableBytes accepted truncated DOCX ZIP central directory")
		}
		realPptx := buildValidTestPPTXBytes(t, "Slide Deck")
		if err := fsTools.ValidateDeliverableBytes(".pptx", realPptx); err != nil {
			t.Fatalf("expected valid PPTX to pass: %v", err)
		}
	})
}
