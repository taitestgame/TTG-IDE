package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"ttgide/internal/capabilities"
)

func TestM1_D12_UTF8SafeTruncationAndBoundedArtifactStorage(t *testing.T) {
	// 1. Multi-byte Vietnamese + emoji truncation never produces invalid UTF-8 at any cut point.
	sample := strings.Repeat("Tiếng Việt có dấu 🚀 — kiểm tra cắt UTF-8 an toàn! ", 40)
	for cut := 1; cut < 128; cut++ {
		out := truncateUTF8BytesWeb(sample, cut)
		if len(out) > cut {
			t.Fatalf("cut=%d exceeded maxBytes: len=%d", cut, len(out))
		}
		if !utf8.ValidString(out) {
			t.Fatalf("cut=%d produced invalid UTF-8: %x", cut, []byte(out))
		}
	}

	// 2. Oversized UTF-8 HTTP response truncates cleanly on rune boundary and spills bounded artifact inside workspace/.ttgide/fetch_artifacts.
	bigUTF8Body := strings.Repeat("Báo cáo tiếng Việt UTF-8 🇻🇳 — nội dung dài để kiểm tra artifact spill.\n", 300) // ~24KB > 12KB
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(bigUTF8Body))
	}))
	defer srv.Close()

	ws := t.TempDir()
	cm := capabilities.NewManager()
	RegisterHTTPRequestTool(cm, ws)

	// Confirm RequiresAuth remains true (security invariant)
	var foundAuth bool
	for _, def := range cm.GetDefinitions() {
		if def.Name == "fetch_web_request" {
			foundAuth = def.RequiresAuth
		}
	}
	if !foundAuth {
		t.Fatalf("D12 SECURITY FAILURE: fetch_web_request must preserve RequiresAuth=true")
	}

	// 2a. End-to-end fetch_web_request against local test server: verify UTF-8-safe truncation
	// and automatic bounded artifact spill inside workspace/.ttgide/fetch_artifacts.
	res, err := cm.Execute(context.Background(), "fetch_web_request", map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatalf("fetch_web_request local test server failed: %v", err)
	}
	if !utf8.ValidString(res) {
		t.Fatalf("D12 FAILURE: fetch_web_request returned invalid UTF-8 after truncation")
	}
	if !strings.Contains(res, "truncated=true") || !strings.Contains(res, `"artifact_sha256"`) {
		t.Fatalf("D12 FAILURE: expected truncated=true and artifact metadata in response header")
	}
	startMeta := strings.Index(res, "<fetch_web_metadata_json>\n")
	endMeta := strings.Index(res, "\n</fetch_web_metadata_json>")
	if startMeta < 0 || endMeta <= startMeta {
		t.Fatalf("missing <fetch_web_metadata_json> envelope")
	}
	var gotMeta FetchWebMetadata
	if err := json.Unmarshal([]byte(res[startMeta+len("<fetch_web_metadata_json>\n"):endMeta]), &gotMeta); err != nil {
		t.Fatalf("unmarshal FetchWebMetadata: %v", err)
	}
	if gotMeta.ArtifactPath == "" || gotMeta.ArtifactBytes != len(bigUTF8Body) {
		t.Fatalf("expected spilled artifact metadata, got %+v", gotMeta)
	}
	if !strings.HasPrefix(filepath.Clean(gotMeta.ArtifactPath), filepath.Join(filepath.Clean(ws), ".ttgide", "fetch_artifacts")) {
		t.Fatalf("artifact escaped .ttgide/fetch_artifacts containment: %s", gotMeta.ArtifactPath)
	}
	saved, err := os.ReadFile(gotMeta.ArtifactPath)
	if err != nil {
		t.Fatalf("ReadFile spilled artifact: %v", err)
	}
	sum := sha256.Sum256(saved)
	if hex.EncodeToString(sum[:]) != gotMeta.ArtifactSHA256 {
		t.Fatalf("artifact SHA-256 mismatch: got %s want %s", hex.EncodeToString(sum[:]), gotMeta.ArtifactSHA256)
	}

	// 2b. Confirm SSRF protection against cloud metadata & private LAN stays intact.
	for _, blockedURL := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/admin",
		"file:///etc/passwd",
	} {
		if _, ssrfErr := cm.Execute(context.Background(), "fetch_web_request", map[string]any{"url": blockedURL}); ssrfErr == nil {
			t.Fatalf("D12 SECURITY FAILURE: SSRF URL %q was not blocked!", blockedURL)
		}
	}

	// 3. ReadOnlyProjectBoundary routes artifact strictly to AllowedScratchDir, NEVER ProjectRoot.
	projRoot := t.TempDir()
	scratchDir := t.TempDir()
	roCtx := capabilities.WithReadOnlyProjectBoundary(context.Background(), capabilities.ReadOnlyProjectBoundary{
		EnforceReadOnlyProject: true,
		ProjectRoot:            projRoot,
		AllowedScratchDir:      scratchDir,
	})
	roPath, _, _ := spillFetchArtifact(roCtx, projRoot, "application/json", []byte(`{"status":"ok"}`))
	if roPath == "" {
		t.Fatalf("expected read-only boundary artifact spill into AllowedScratchDir")
	}
	if !strings.HasPrefix(filepath.Clean(roPath), filepath.Clean(scratchDir)) {
		t.Fatalf("D12 SECURITY FAILURE: artifact spilled outside AllowedScratchDir: %s", roPath)
	}
	if _, err := os.Stat(filepath.Join(projRoot, ".ttgide", "fetch_artifacts")); !os.IsNotExist(err) {
		t.Fatalf("D12 SECURITY FAILURE: read-only ProjectRoot was mutated by fetch artifact spill")
	}

	// 4. Verify FetchWebMetadata JSON serialization includes artifact fields cleanly.
	meta := FetchWebMetadata{
		FinalURL:       "https://example.com/data",
		StatusCode:     200,
		ContentType:    "application/json",
		RawBytes:       len(bigUTF8Body),
		DeliveredBytes: 12000,
		Truncated:      true,
		ArtifactPath:   gotMeta.ArtifactPath,
		ArtifactBytes:  gotMeta.ArtifactBytes,
		ArtifactSHA256: gotMeta.ArtifactSHA256,
	}
	encoded, err := json.Marshal(meta)
	if err != nil || !strings.Contains(string(encoded), `"artifact_sha256"`) {
		t.Fatalf("expected artifact metadata fields in JSON, got err=%v json=%s", err, string(encoded))
	}
}

func TestBrowserTabInventoryDoesNotLaunchChrome(t *testing.T) {
	t.Setenv("TTGIDE_BROWSER_CDP_URL", "")
	controller := &ChromeController{}
	out, err := controller.Control(context.Background(), "", "", "tabs", nil)
	if err != nil || out != "[]" {
		t.Fatalf("listing without a browser = %q, %v", out, err)
	}
	effects := capabilities.ResolveToolCallEffects(nil, "browser_control", map[string]any{"action": "tabs"})
	if len(effects) != 1 || effects[0] != capabilities.EffectRead {
		t.Fatalf("tab inventory effects = %v", effects)
	}
}

func TestBrowserPageObservationUsesIsolatedReadOnlyRoute(t *testing.T) {
	plain := `document.body.innerText.replace(/\n{2,}/g,'\n').slice(0,3000)`
	summary := `(function(){var t=document.body?document.body.innerText:'';return JSON.stringify({url:location.href,title:document.title,len:t.length,text:t.replace(/\s+\n/g,'\n').slice(0,2500)})})()`
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/list":
			_ = json.NewEncoder(w).Encode([]chromeTarget{{ID: "tab", Type: "page", WebSocketDebuggerURL: "ws://" + r.Host + "/tab"}})
		case "/tab":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			for _, method := range []string{"Page.getFrameTree", "Page.createIsolatedWorld", "Runtime.evaluate"} {
				var request struct {
					ID     int
					Method string
					Params map[string]any
				}
				if err := conn.ReadJSON(&request); err != nil {
					t.Error(err)
					return
				}
				if request.Method != method {
					t.Errorf("CDP method = %q, want %q", request.Method, method)
					return
				}
				var result string
				switch method {
				case "Page.getFrameTree":
					result = `{"frameTree":{"frame":{"id":"frame"}}}`
				case "Page.createIsolatedWorld":
					if request.Params["frameId"] != "frame" {
						t.Errorf("wrong observation frame: %v", request.Params)
					}
					result = `{"executionContextId":42}`
				case "Runtime.evaluate":
					expression, _ := request.Params["expression"].(string)
					if request.Params["contextId"] != float64(42) || !strings.HasPrefix(expression, "(() => { const text =") ||
						(!strings.Contains(expression, "slice(0, 3000)") && !strings.Contains(expression, "slice(0, 2500)") && !strings.Contains(expression, "slice(0, 12000)")) {
						t.Errorf("expected host-owned, bounded script in isolated context, got %v", request.Params)
					}
					result = `{"result":{"value":"visible page text"}}`
				}
				if err := conn.WriteJSON(map[string]any{"id": request.ID, "result": json.RawMessage(result)}); err != nil {
					t.Error(err)
					return
				}
			}
		default:
			t.Errorf("unexpected CDP request %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("TTGIDE_BROWSER_CDP_URL", server.URL)
	controller := NewChromeController("", "")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bindCtx, evidence := capabilities.WithToolEvidenceSink(ctx)
	if _, err := controller.Control(bindCtx, "", "reader", "switch_tab", map[string]any{"target_id": "tab"}); err != nil {
		t.Fatal(err)
	}
	if len(evidence.Snapshot().StateReadbackSHA256) != 64 {
		t.Fatal("tab selection did not record verified session binding")
	}
	for _, args := range []map[string]any{
		{"action": "evaluate", "expression": plain},
		{"action": "evaluate", "expression": summary},
		{"action": "get_text"},
		{"action": "snapshot"},
	} {
		effects := capabilities.ResolveToolCallEffects(nil, "browser_control", args)
		if len(effects) != 1 || effects[0] != capabilities.EffectRead {
			t.Fatalf("expected read-only browser effects, got %v for %v", effects, args)
		}
		out, err := controller.Control(ctx, "", "reader", args["action"].(string), args)
		if err != nil || out != "visible page text" {
			t.Fatalf("reading page with %v = %q, %v", args, out, err)
		}
	}
	for _, expression := range []string{"document.body.remove()", plain + ";document.body.remove()", summary + "\nfetch('/update')"} {
		effects := capabilities.ResolveToolCallEffects(nil, "browser_control", map[string]any{"action": "evaluate", "expression": expression})
		if len(effects) != 2 || effects[1] != capabilities.EffectExternal {
			t.Fatalf("expected mutation protection for %q, got %v", expression, effects)
		}
	}
	if _, err := controller.Control(ctx, "", "other", "get_text", nil); err == nil || !strings.Contains(err.Error(), "no active browser tab") {
		t.Fatalf("read unexpectedly used another session's tab: %v", err)
	}
	t.Setenv("TTGIDE_BROWSER_CDP_URL", "")
	if _, err := controller.Control(ctx, "", "reader", "get_text", nil); err == nil || !strings.Contains(err.Error(), "no active browser tab") {
		t.Fatalf("read unexpectedly tried to launch Chrome: %v", err)
	}
	if _, err := controller.Control(ctx, "", "reader", "switch_tab", map[string]any{"target_id": "tab"}); err == nil || !strings.Contains(err.Error(), "no active browser tab") {
		t.Fatalf("tab selection unexpectedly tried to launch Chrome: %v", err)
	}
}

func TestFetchWebRequestDistinguishesChallengeFromPageContent(t *testing.T) {
	for _, tc := range []struct {
		name, body, header string
		blocked            bool
	}{
		{name: "challenge with HTTP success", body: "<html><head><title> Challenge Validation </title></head><body><script>challenge()</script></body></html>", blocked: true},
		{name: "branded verification redirect", body: "<title>Example-Verification</title><p>To continue, please complete the verification test below.</p>", blocked: true},
		{name: "explicit challenge header", body: "<title>Welcome</title>", header: "challenge", blocked: true},
		{name: "JavaScript shell", body: "<body><noscript>You need to enable JavaScript to run this app.</noscript></body>", blocked: true},
		{name: "ordinary article", body: "<title>Web security</title><script>let captcha = true;</script><h1>Deploying an app with Cloudflare and CAPTCHA</h1>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				if tc.header != "" {
					w.Header().Set("Cf-Mitigated", tc.header)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			manager := capabilities.NewManager()
			RegisterHTTPRequestTool(manager, t.TempDir())
			out, err := manager.Execute(context.Background(), "fetch_web_request", map[string]any{"url": server.URL})
			if tc.blocked {
				if err == nil || !strings.Contains(err.Error(), "REQUEST_BLOCKED: ACCESS_CHALLENGE") || out != "" {
					t.Fatalf("expected explicit challenge without page data, got %q, %v", out, err)
				}
			} else if err != nil || !strings.Contains(out, "Deploying an app") {
				t.Fatalf("ordinary page was not read: %q, %v", out, err)
			}
		})
	}
}

func TestBrowserTabLifecycleReadback(t *testing.T) {
	var creates, closes, reads atomic.Int32
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/version":
			_ = json.NewEncoder(w).Encode(map[string]string{"webSocketDebuggerUrl": "ws://" + r.Host + "/browser"})
		case "/json/list":
			tabs := []chromeTarget{{ID: "unrelated", Type: "page", URL: "https://example.test/"}}
			if creates.Load() > 0 && closes.Load() == 0 {
				actual := "about:blank"
				if reads.Add(1) > 1 {
					actual = "https://example.test/"
				}
				tabs = append(tabs, chromeTarget{ID: "mine", Type: "page", URL: actual})
			}
			_ = json.NewEncoder(w).Encode(tabs)
		case "/browser":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			var req struct {
				ID     int
				Method string
				Params map[string]any
			}
			if err := conn.ReadJSON(&req); err != nil {
				t.Error(err)
				return
			}
			switch req.Method {
			case "Target.createTarget":
				creates.Add(1)
			case "Target.closeTarget":
				if req.Params["targetId"] != "mine" {
					t.Error("wrong target")
				}
				closes.Add(1)
			default:
				t.Error(req.Method)
			}
			_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": map[string]any{"targetId": "mine", "success": true}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("TTGIDE_BROWSER_CDP_URL", server.URL)
	root := t.TempDir()
	c := NewChromeController(root, root)
	for _, action := range []string{"new_tab", "close_tab"} {
		ctx, sink := capabilities.WithToolEvidenceSink(t.Context())
		_, err := c.Control(ctx, root, "test", action, map[string]any{"url": "https://example.test"})
		if err != nil || len(sink.Snapshot().StateReadbackSHA256) != 64 {
			t.Fatalf("%s: %v, missing readback", action, err)
		}
	}
	if _, err := c.Control(t.Context(), root, "test", "close_tab", nil); err == nil {
		t.Fatal("closed nonexistent tab")
	}
	if creates.Load() != 1 || closes.Load() != 1 || reads.Load() < 3 {
		t.Fatal("replayed mutation or wrong target verified")
	}
}

func TestTabMismatchNeverConfirms(t *testing.T) {
	for _, pair := range [][2]string{{"about:blank", "about:other"}, {"https://example.test/a?x=1", "https://example.test/a?x=2"}, {"https://example.test", "https://other.test"}} {
		if sameBrowserURL(pair[0], pair[1]) {
			t.Fatal(pair)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Millisecond)
	defer cancel()
	ctx, sink := capabilities.WithToolEvidenceSink(ctx)
	err := verifyTabChange(ctx, func(context.Context) ([]chromeTarget, error) {
		return []chromeTarget{{ID: "other", Type: "page", URL: "https://example.test"}}, nil
	}, "mine", "https://example.test")
	if err == nil || sink.Snapshot().StateReadbackSHA256 != "" {
		t.Fatal("wrong tab accepted")
	}
}

func TestBrowserNavigationRecordsTargetReadback(t *testing.T) {
	controller := &ChromeController{}
	ctx, sink := capabilities.WithToolEvidenceSink(context.Background())
	call := func(method string, _ any) (json.RawMessage, error) {
		if method != "Runtime.evaluate" {
			t.Fatalf("unexpected CDP method %q", method)
		}
		return json.RawMessage(`{"result":{"value":"https://example.test/search?q=a+b"}}`), nil
	}
	if err := controller.verifyNavigation(ctx, call, "tab", "frame", "https://example.test/search?q=a%20b"); err != nil {
		t.Fatal(err)
	}
	if len(sink.Snapshot().StateReadbackSHA256) != 64 {
		t.Fatal("missing host readback digest")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, sink = capabilities.WithToolEvidenceSink(ctx)
	cancel()
	err := controller.verifyNavigation(ctx, call, "tab", "frame", "https://example.test/another")
	if err == nil || sink.Snapshot().StateReadbackSHA256 != "" {
		t.Fatal("a different URL must not produce verified readback evidence")
	}
}

// =============================================================================
// P0 D12 Adversarial Security Closure Tests (Architect Gate 1)
// Reproduces symlink/junction directory escape, hardlink overwrite, session
// isolation, and concurrent retention safety.
// =============================================================================
func TestM1_P0_D12_AdversarialSymlinkJunctionHardlinkAndConcurrency(t *testing.T) {
	t.Run("RejectsSymlinkOrJunctionDirectoryEscapeBeforeMkdir", func(t *testing.T) {
		ws := t.TempDir()
		outside := t.TempDir()
		ttgideLink := filepath.Join(ws, ".ttgide")

		// Create a symlink (or Windows directory junction if symlink privilege unavailable).
		linkErr := os.Symlink(outside, ttgideLink)
		if linkErr != nil && runtime.GOOS == "windows" {
			cmd := exec.Command("cmd", "/c", "mklink", "/J", ttgideLink, outside)
			if out, jErr := cmd.CombinedOutput(); jErr != nil {
				t.Fatalf("could not create junction for adversarial test: %v (%s)", jErr, string(out))
			}
		} else if linkErr != nil {
			t.Fatalf("os.Symlink failed: %v", linkErr)
		}

		artPath, written, sha := spillFetchArtifact(context.Background(), ws, "text/plain", []byte("ESCAPED_PAYLOAD"))
		if artPath != "" || written != 0 || sha != "" {
			t.Fatalf("P0 SECURITY FAILURE: spillFetchArtifact succeeded through symlink/junction! path=%q", artPath)
		}
		if _, err := os.Stat(filepath.Join(outside, "fetch_artifacts")); !os.IsNotExist(err) {
			t.Fatalf("P0 SECURITY FAILURE: directory created OUTSIDE workspace via symlink/junction before containment check!")
		}
	})

	t.Run("RejectsHardlinkOverwriteOutsideWorkspace", func(t *testing.T) {
		ws := t.TempDir()
		outside := t.TempDir()
		outsideSecret := filepath.Join(outside, "victim.txt")
		const originalSecret = "OUTSIDE_SECRET_MUST_NOT_BE_OVERWRITTEN"
		if err := os.WriteFile(outsideSecret, []byte(originalSecret), 0600); err != nil {
			t.Fatal(err)
		}

		payload := []byte("ATTACKER_CONTROLLED_FETCH_BODY")
		sum := sha256.Sum256(payload)
		sha12 := hex.EncodeToString(sum[:])[:12]

		// Pre-plant a hardlink at the old predictable filename inside .ttgide/fetch_artifacts/default
		artDir := filepath.Join(ws, ".ttgide", "fetch_artifacts", "default")
		if err := os.MkdirAll(artDir, 0700); err != nil {
			t.Fatal(err)
		}
		plantedHardlink := filepath.Join(artDir, fmt.Sprintf("fetch_%s.txt", sha12))
		if err := os.Link(outsideSecret, plantedHardlink); err != nil {
			t.Fatalf("os.Link failed: %v", err)
		}

		artPath, written, _ := spillFetchArtifact(context.Background(), ws, "text/plain", payload)
		if artPath == "" || written != len(payload) {
			t.Fatalf("expected atomic non-overwriting spill to succeed safely, got path=%q written=%d", artPath, written)
		}
		if filepath.Clean(artPath) == filepath.Clean(plantedHardlink) {
			t.Fatalf("P0 SECURITY FAILURE: spill wrote to pre-planted hardlink path %q!", artPath)
		}
		gotOutside, err := os.ReadFile(outsideSecret)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotOutside) != originalSecret {
			t.Fatalf("P0 SECURITY FAILURE: outside file was overwritten through hardlink! got=%q", string(gotOutside))
		}
	})

	t.Run("SessionIsolationAndConcurrentBoundedRetention", func(t *testing.T) {
		ws := t.TempDir()
		ctxA := capabilities.WithTaskCorrelation(context.Background(), "sess_alpha")
		ctxB := capabilities.WithTaskCorrelation(context.Background(), "sess_beta")

		pathA, _, _ := spillFetchArtifact(ctxA, ws, "application/json", []byte(`{"session":"alpha"}`))
		pathB, _, _ := spillFetchArtifact(ctxB, ws, "application/json", []byte(`{"session":"beta"}`))
		if pathA == "" || pathB == "" {
			t.Fatalf("expected session-isolated artifacts, got A=%q B=%q", pathA, pathB)
		}
		if filepath.Dir(pathA) == filepath.Dir(pathB) {
			t.Fatalf("P0 ISOLATION FAILURE: distinct sessions shared artifact dir: %s", filepath.Dir(pathA))
		}

		// Concurrent burst > maxFetchArtifactFiles (48 goroutines) must not race or exceed cap.
		ctxBurst := capabilities.WithTaskCorrelation(context.Background(), "sess_burst")
		var wg sync.WaitGroup
		var mu sync.Mutex
		var burstDir string
		for i := 0; i < 48; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				p, _, _ := spillFetchArtifact(ctxBurst, ws, "text/plain", []byte(fmt.Sprintf("payload-%d-%s", idx, strings.Repeat("x", 128))))
				if p != "" {
					mu.Lock()
					burstDir = filepath.Dir(p)
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		if burstDir == "" {
			t.Fatalf("expected concurrent burst artifacts")
		}
		entries, err := os.ReadDir(burstDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) > maxFetchArtifactFiles {
			t.Fatalf("retention cap exceeded under concurrency: got %d > max %d", len(entries), maxFetchArtifactFiles)
		}
	})
}
