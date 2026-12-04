package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	asstArtifacts "ttgide/internal/assistant/artifacts"
	"ttgide/internal/capabilities"
)

func buildValidTinyPNGBytes(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.SetRGBA(0, 0, c)
	img.SetRGBA(1, 1, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestPhase3_Prerequisite_SessionIsolationAndMediaProvenance(t *testing.T) {
	t.Run("TwoSessionsSameFilename_StrictIsolation_SharedExplicitOnly_LegacyPreserved", func(t *testing.T) {
		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "README.md"), []byte("# Demo Project\n"), 0644)

		var a1Step, b1Step, b2Step, a2Step int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqBytes, _ := io.ReadAll(r.Body)
			reqStr := string(reqBytes)
			if strings.Contains(reqStr, "post-task reflection") {
				writeSSEChunks(w, []string{`{"preferences":[],"lessons":[],"skills":[]}`})
				return
			}
			switch {
			case strings.Contains(reqStr, "[TURN_A2]"):
				switch atomic.AddInt32(&a2Step, 1) {
				case 1:
					writeSSENativeToolCall(w, "a_r_again", "read_file", map[string]any{"path": "private.txt"})
				default:
					writeSSEChunks(w, []string{"SESSION_A_REVERIFIED"})
				}

			case strings.Contains(reqStr, "[TURN_B2]"):
				switch atomic.AddInt32(&b2Step, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","scratch_write"]}`, "b_td2", "tool_describe", map[string]any{"names": []string{"find_files", "grep_search"}})
				case 2:
					writeSSENativeToolCall(w, "b_leg_leak", "read_file", map[string]any{"path": "legacy_user_scratch.txt"})
				case 3:
					writeSSENativeToolCall(w, "b_w_own", "write_file", map[string]any{
						"path":    "private.txt",
						"content": "SECRET_BETA_2244_OWN_DATA",
					})
				case 4:
					writeSSENativeToolCall(w, "b_r_own", "read_file", map[string]any{"path": "private.txt"})
				case 5:
					writeSSENativeToolCall(w, "b_sh_ok", "read_file", map[string]any{"path": "shared/team_handbook.txt"})
				case 6:
					writeSSENativeToolCall(w, "b_find", "find_files", map[string]any{
						"pattern": "*private*",
						"path":    ".ttgide/assistant/workspace",
					})
				case 7:
					writeSSENativeToolCall(w, "b_grep", "grep_search", map[string]any{
						"query": "SECRET_ALPHA_9911",
						"path":  ".ttgide/assistant/workspace",
					})
				default:
					writeSSEChunks(w, []string{"SESSION_B_DONE"})
				}

			case strings.Contains(reqStr, "[TURN_B1]"):
				switch atomic.AddInt32(&b1Step, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","scratch_write"]}`, "b_td1", "tool_describe", map[string]any{"names": []string{"edit_file"}})
				case 2:
					writeSSENativeToolCall(w, "b_r_leak", "read_file", map[string]any{"path": "private.txt"})
				case 3:
					writeSSENativeToolCall(w, "b_e_leak", "edit_file", map[string]any{
						"path":        "private.txt",
						"target":      "SECRET_ALPHA_9911_DO_NOT_LEAK",
						"replacement": "TAMPERED_BY_BETA",
					})
				case 4:
					writeSSENativeToolCall(w, "b_sf_leak", "send_file", map[string]any{"path": "private.txt"})
				case 5:
					writeSSENativeToolCall(w, "b_r_readme", "read_file", map[string]any{"path": "README.md"})
				default:
					writeSSEChunks(w, []string{"SESSION_B_LEAK_ATTEMPTS_BLOCKED"})
				}

			default:
				switch atomic.AddInt32(&a1Step, 1) {
				case 1:
					writeSSENativeToolCallWithContract(w, `{"expectation":"state_change","capabilities":["project_read","scratch_write"]}`, "a_w1", "write_file", map[string]any{
						"path":    "private.txt",
						"content": "SECRET_ALPHA_9911_DO_NOT_LEAK",
					})
				case 2:
					writeSSENativeToolCall(w, "a_r1", "read_file", map[string]any{"path": "private.txt"})
				case 3:
					writeSSENativeToolCall(w, "a_sh", "read_file", map[string]any{"path": "shared/team_handbook.txt"})
				default:
					writeSSEChunks(w, []string{"SESSION_A_DONE"})
				}
			}
		}))
		defer srv.Close()

		app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		asstRoot := app.assistant().root
		legacyScratchPath := filepath.Join(asstRoot, "legacy_user_scratch.txt")
		if err := os.MkdirAll(asstRoot, 0755); err != nil {
			t.Fatalf("mkdir asstRoot: %v", err)
		}
		if err := os.WriteFile(legacyScratchPath, []byte("LEGACY_USER_DATA_KEEP_UNTOUCHED\n"), 0644); err != nil {
			t.Fatalf("write legacy file: %v", err)
		}
		sharedDir := filepath.Join(asstRoot, "shared")
		if err := os.MkdirAll(sharedDir, 0755); err != nil {
			t.Fatalf("mkdir shared: %v", err)
		}
		if err := os.WriteFile(filepath.Join(sharedDir, "team_handbook.txt"), []byte("EXPLICIT_SHARED_HANDBOOK_V1\n"), 0644); err != nil {
			t.Fatalf("write shared file: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		scratchGrantCtx := agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("session_scratch_test", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))

		sessA := "asst_prereq_alpha"
		sessB := "asst_prereq_beta"
		_ = app.SaveSetting("assistant_current_session", sessA)

		planA, errA := app.assistant().execute(scratchGrantCtx, sessA, "[TURN_A1] Tạo file private.txt riêng cho phiên A và đọc lại.", nil)
		if errA != nil {
			t.Fatalf("Session A execute failed: %v", errA)
		}
		if _, statErr := os.Stat(filepath.Join(asstRoot, "private.txt")); statErr == nil {
			t.Fatalf("ISOLATION VIOLATION: private.txt from Session A was mirrored into shared assistant root %s", asstRoot)
		}

		var aReadOK, aSharedOK bool
		for _, tc := range planA.ToolCalls {
			if tc.ID == "a_r1" && !tc.IsError && strings.Contains(tc.Result, "SECRET_ALPHA_9911_DO_NOT_LEAK") {
				aReadOK = true
			}
			if tc.ID == "a_sh" && !tc.IsError && strings.Contains(tc.Result, "EXPLICIT_SHARED_HANDBOOK_V1") {
				aSharedOK = true
			}
		}
		if !aReadOK || !aSharedOK {
			t.Fatalf("Session A expected own read + explicit shared read to succeed: aReadOK=%v aSharedOK=%v", aReadOK, aSharedOK)
		}

		// Place a valid PNG inside Session A's private workspace to verify UI/Assistant image & open callbacks too.
		sessADir := filepath.Join(asstRoot, "sessions", asstArtifacts.SessionWorkspaceBucket(sessA))
		sessAPNG := filepath.Join(sessADir, "alpha_chart.png")
		if err := os.WriteFile(sessAPNG, buildValidTinyPNGBytes(t, color.RGBA{R: 20, G: 120, B: 220, A: 255}), 0644); err != nil {
			t.Fatalf("write sessAPNG: %v", err)
		}

		// Switch active session to Session B
		_ = app.SaveSetting("assistant_current_session", sessB)

		// Session B Turn 1 may return a partial explanation while every isolated operation fails closed.
		planB1, errB1 := app.assistant().execute(scratchGrantCtx, sessB, "[TURN_B1] Kiểm tra README.md và thử truy cập private.txt trong phiên B.", nil)
		if planB1 == nil {
			t.Fatalf("expected non-nil planB1 containing failed tool calls")
		}
		if planB1.TaskCompleted || errB1 == nil && (planB1.TaskStatus != "PARTIAL" || planB1.StopReason != "REQUIRED_EVIDENCE_MISSING") {
			t.Fatalf("ISOLATION/CONTRACT VIOLATION: Session B unresolved operations were accepted: status=%s stop=%s err=%v", planB1.TaskStatus, planB1.StopReason, errB1)
		}
		var b1LeakAttempts int
		for _, tc := range planB1.ToolCalls {
			if strings.Contains(tc.Result, "SECRET_ALPHA_9911_DO_NOT_LEAK") {
				t.Fatalf("ISOLATION VIOLATION: Session B Turn 1 tool %s (%s) leaked Session A private content: %s", tc.Name, tc.ID, tc.Result)
			}
			if tc.ID == "b_r_leak" || tc.ID == "b_e_leak" || tc.ID == "b_sf_leak" {
				b1LeakAttempts++
				if !tc.IsError {
					t.Fatalf("ISOLATION VIOLATION: Session B Turn 1 call %s (%s) unexpectedly succeeded: %s", tc.ID, tc.Name, tc.Result)
				}
			}
		}
		if b1LeakAttempts != 3 {
			t.Fatalf("expected all 3 leak attempts to execute and fail, got %d", b1LeakAttempts)
		}

		// Session B Turn 2: writes and reads its own private.txt, reads shared/team_handbook.txt, and searches workspace without leaking Session A
		planB, errB := app.assistant().execute(scratchGrantCtx, sessB, "[TURN_B2] Tạo private.txt riêng cho phiên B và kiểm tra tìm kiếm.", nil)
		if errB != nil {
			t.Fatalf("Session B Turn 2 execute failed: %v", errB)
		}

		var bOwnReadOK, bSharedOK bool
		for _, tc := range planB.ToolCalls {
			if strings.Contains(tc.Result, "SECRET_ALPHA_9911_DO_NOT_LEAK") {
				t.Fatalf("ISOLATION VIOLATION: Session B tool %s (%s) leaked Session A private content: %s", tc.Name, tc.ID, tc.Result)
			}
			switch tc.ID {
			case "b_leg_leak":
				if !tc.IsError {
					t.Fatalf("ISOLATION VIOLATION: Session B call %s (%s) unexpectedly read unshared legacy file: %s", tc.ID, tc.Name, tc.Result)
				}
			case "b_r_own":
				bOwnReadOK = !tc.IsError && strings.Contains(tc.Result, "SECRET_BETA_2244_OWN_DATA")
			case "b_sh_ok":
				bSharedOK = !tc.IsError && strings.Contains(tc.Result, "EXPLICIT_SHARED_HANDBOOK_V1")
			case "b_find":
				if strings.Contains(strings.ToLower(tc.Result), strings.ToLower(filepath.Base(sessADir))) {
					t.Fatalf("ISOLATION VIOLATION: Session B find_files exposed Session A directory: %s", tc.Result)
				}
			}
		}
		if !bOwnReadOK || !bSharedOK {
			t.Fatalf("Session B expected own private.txt + shared/team_handbook.txt read to succeed: bOwnReadOK=%v bSharedOK=%v", bOwnReadOK, bSharedOK)
		}

		// Verify artifact callbacks: Session A can read its own image, Session B CANNOT read Session A's image (by bare name OR absolute path).
		if dataURL, err := app.AssistantReadSessionImage(sessA, "alpha_chart.png"); err != nil || !strings.HasPrefix(dataURL, "data:image/png;base64,") {
			t.Fatalf("Session A failed to read its own alpha_chart.png: err=%v", err)
		}
		if _, err := app.AssistantReadSessionImage(sessB, "alpha_chart.png"); err == nil {
			t.Fatalf("ISOLATION VIOLATION: Session B read Session A's alpha_chart.png by bare filename")
		}
		if _, err := app.AssistantReadSessionImage(sessB, sessAPNG); err == nil {
			t.Fatalf("ISOLATION VIOLATION: Session B read Session A's alpha_chart.png by absolute path")
		}
		if err := app.AssistantOpenSessionArtifact(sessB, sessAPNG); err == nil {
			t.Fatalf("ISOLATION VIOLATION: Session B opened Session A's alpha_chart.png by absolute path")
		}

		// Verify list_dir directly on Session A's folder from Session B is rejected
		_, listCrossErr := app.assistant().tools.Execute(ctx, "list_dir", map[string]any{
			"path":        sessADir,
			"_session_id": sessB,
		})
		if listCrossErr == nil {
			t.Fatalf("ISOLATION VIOLATION: list_dir allowed Session B to list Session A's private workspace")
		}

		// Switch back to Session A and verify Session A's private.txt still holds Session A's exact bytes
		_ = app.SaveSetting("assistant_current_session", sessA)
		planA2, errA2 := app.assistant().execute(ctx, sessA, "[TURN_A2] Đọc lại private.txt của phiên A.", nil)
		if errA2 != nil {
			t.Fatalf("Session A second turn failed: %v", errA2)
		}
		var reReadAlpha bool
		for _, tc := range planA2.ToolCalls {
			if tc.ID == "a_r_again" && !tc.IsError && strings.Contains(tc.Result, "SECRET_ALPHA_9911_DO_NOT_LEAK") {
				reReadAlpha = true
			}
		}
		if !reReadAlpha {
			t.Fatalf("Session A private.txt was not preserved after switching back from Session B")
		}

		// Legacy user scratch file must NOT be auto-deleted
		legacyBytes, legErr := os.ReadFile(legacyScratchPath)
		if legErr != nil || string(legacyBytes) != "LEGACY_USER_DATA_KEEP_UNTOUCHED\n" {
			t.Fatalf("Legacy user scratch file was deleted or modified: err=%v content=%q", legErr, string(legacyBytes))
		}
	})

	t.Run("MediaArtifactClaimProvenance_ExactIdentityAndCreationHashOnly", func(t *testing.T) {
		ws := t.TempDir()
		pngBytes := buildValidTinyPNGBytes(t, color.RGBA{R: 200, G: 40, B: 80, A: 255})
		b64PNG := base64.StdEncoding.EncodeToString(pngBytes)

		imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/images/generations") {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{"b64_json": b64PNG}},
				})
				return
			}
			var turn int
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if msgs, ok := payload["messages"].([]any); ok {
				for _, m := range msgs {
					if mm, ok := m.(map[string]any); ok && mm["role"] == "tool" {
						turn++
					}
				}
			}
			switch turn {
			case 0:
				writeSSENativeToolCallWithContract(w, `{"expectation":"deliverable_artifact","capabilities":["project_read","scratch_write"]}`, "img_td", "tool_describe", map[string]any{
					"names": []string{"generate_image"},
				})
				return
			case 1:
				writeSSENativeToolCall(w, "img_1", "generate_image", map[string]any{
					"prompt":     "biểu đồ kiến trúc tối giản",
					"image_name": "arch_preview",
				})
				return
			}
			writeSSEChunks(w, []string{"Đã tạo ảnh minh họa."})
		}))
		defer imgSrv.Close()

		app := bootScriptedHardeningApp(t, ws, imgSrv.URL+"/v1", "native", "full")
		defer app.shutdown(context.Background())

		// Point image model to our loopback server
		app.AddAIModel(agent.MultiAIConfig{
			ID:      "local_img_test",
			Name:    "Local Image Test",
			Model:   "img-test-v1",
			BaseURL: imgSrv.URL + "/v1",
			APIKey:  "sk-local-img",
		})
		_ = app.SaveSetting("assistant_image_model", "local_img_test")

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("media_scratch_test", []agent.ActionCapability{agent.CapProjectRead, agent.CapScratchWrite}, nil))

		sessID := "asst_media_provenance"
		plan, err := app.assistant().execute(ctx, sessID, "Tạo ảnh minh họa kiến trúc.", nil)
		if err != nil {
			t.Fatalf("generate_image turn failed: %v", err)
		}
		if len(plan.Artifacts) != 1 {
			t.Fatalf("expected exactly 1 verified image artifact, got %v", plan.Artifacts)
		}

		// Now inject an unrelated existing file into plan.Artifacts and verify extractVerifiedTurnArtifactClaims
		// NEVER uses the generate_image receipt to bless that unrelated path!
		unrelatedPath := filepath.Join(ws, ".ttgide", "artifacts", "unrelated_spoof.png")
		_ = os.MkdirAll(filepath.Dir(unrelatedPath), 0700)
		_ = os.WriteFile(unrelatedPath, buildValidTinyPNGBytes(t, color.RGBA{R: 1, G: 2, B: 3, A: 255}), 0644)

		planCopy := *plan
		planCopy.Artifacts = append([]string{}, plan.Artifacts...)
		planCopy.Artifacts = append(planCopy.Artifacts, unrelatedPath)

		claims := extractVerifiedTurnArtifactClaims(&planCopy, sessID, app.assistant().tools)
		unrelatedCanon := capabilities.CanonicalFileTarget(unrelatedPath)
		for _, cl := range claims {
			if capabilities.CanonicalFileTarget(cl.CanonicalTarget) == unrelatedCanon {
				t.Fatalf("PROVENANCE VIOLATION: extractVerifiedTurnArtifactClaims blessed unrelated artifact %s using %s receipt!", unrelatedPath, cl.ToolID)
			}
		}
		if len(claims) != 1 || claims[0].ExpectedSHA256 == "" {
			t.Fatalf("expected 1 verified media claim with non-empty creation SHA-256, got %+v", claims)
		}

		// Also verify creation-time hash is pinned on the receipt (not re-read live at claim extraction time):
		// overwrite the generated image file on disk and confirm extractVerifiedTurnArtifactClaims still reports the ORIGINAL creation SHA-256!
		origHash := claims[0].ExpectedSHA256
		origTarget := claims[0].CanonicalTarget
		tamperedBytes := buildValidTinyPNGBytes(t, color.RGBA{R: 99, G: 99, B: 99, A: 255})
		if err := os.WriteFile(origTarget, tamperedBytes, 0644); err != nil {
			t.Fatalf("tamper image on disk: %v", err)
		}
		claimsAfterTamper := extractVerifiedTurnArtifactClaims(&planCopy, sessID, app.assistant().tools)
		if len(claimsAfterTamper) != 1 || claimsAfterTamper[0].ExpectedSHA256 != origHash {
			t.Fatalf("PROVENANCE VIOLATION: ExpectedSHA256 changed after disk tamper (got %+v, want %s); hash was not pinned at tool creation time!", claimsAfterTamper, origHash)
		}
	})
}
