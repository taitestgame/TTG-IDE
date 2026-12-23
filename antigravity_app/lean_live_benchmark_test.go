package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/mcp"
)

const (
	liveFreeModel = "deepseek/deepseek-v4.1-flash-1017-free"
	liveFreeBase  = "https://api.tokenrouter.com/v1"
	liveFreePath  = "/v1/chat/completions"
)

type liveFreeCampaign struct {
	mu         sync.Mutex
	next       time.Time
	dir        string
	credential string
	serial     int
}

type liveFreeTaskGuard struct {
	returnedModel string
	onData        func()
	pendingOpen   atomic.Bool
	campaign      *liveFreeCampaign
	name          string
	requests      int
	hasUnknown    bool
	start         time.Time
	pending       string
	model         string
}

func (g *liveFreeTaskGuard) RemainingModelBudget(context.Context) (int, int64) {
	if g.hasUnknown {
		return 0, -1
	}
	return max(0, 8-g.requests), -1
}

func (g *liveFreeTaskGuard) BeforeModelHTTP(ctx context.Context, req *http.Request) error {
	u := req.URL
	if req.Method != "POST" || u.Scheme != "https" || u.Host != "api.tokenrouter.com" || u.Path != liveFreePath ||
		u.User != nil || u.RawQuery != "" || req.Header.Get("Authorization") != "Bearer "+g.campaign.credential {
		return errors.New("LIVE_FREE_GUARD: route or credential binding rejected")
	}
	if req.Body == nil {
		return errors.New("LIVE_FREE_GUARD: empty request")
	}
	wire, err := io.ReadAll(io.LimitReader(req.Body, 196609))
	if err != nil || len(wire) > 196608 {
		return errors.New("LIVE_FREE_GUARD: whole wire request exceeds limit")
	}
	_ = req.Body.Close()
	req.Body = io.NopCloser(bytes.NewReader(wire))
	var fields map[string]json.RawMessage
	var model string
	if json.Unmarshal(wire, &fields) != nil || json.Unmarshal(fields["model"], &model) != nil || model != liveFreeModel {
		return errors.New("LIVE_FREE_GUARD: non-pinned model")
	}
	for _, field := range []string{"models", "router", "fallback", "fallbacks", "provider", "route", "routing"} {
		if _, present := fields[field]; present {
			return errors.New("LIVE_FREE_GUARD: request contains alternate routing parameters")
		}
	}
	var output int
	if raw, ok := fields["max_tokens"]; ok {
		_ = json.Unmarshal(raw, &output)
	} else {
		_ = json.Unmarshal(fields["max_completion_tokens"], &output)
	}
	if !g.pendingOpen.CompareAndSwap(false, true) {
		return errors.New("LIVE_FREE_GUARD: another inference is still in flight")
	}
	accepted := false
	defer func() {
		if !accepted {
			g.pendingOpen.Store(false)
		}
	}()
	if output <= 0 || output > 2048 || g.hasUnknown || g.requests >= 8 {
		return errors.New("LIVE_FREE_GUARD: request limit or unresolved attempt")
	}
	g.campaign.mu.Lock()
	defer g.campaign.mu.Unlock()
	if ahead := time.Until(g.campaign.next); ahead > 0 {
		timer := time.NewTimer(ahead)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	g.campaign.serial++
	g.requests++
	g.pending = filepath.Join(g.campaign.dir, fmt.Sprintf("%03d-%s", g.campaign.serial, g.name))
	g.start = time.Now()
	g.model = model
	g.campaign.next = g.start.Add(10 * time.Second)
	if err := os.WriteFile(g.pending+".request.json", g.campaign.redact(wire), 0600); err != nil {
		return err
	}
	if err := g.writeRecord(nil, "RESERVED", 0, nil); err != nil {
		return err
	}
	accepted = true
	return nil
}

var liveSecretPattern = regexp.MustCompile(`(?i)(?:sk-(?:proj-)?[a-z0-9_-]{20,}|AIza[a-z0-9_-]{30,}|gh[pousr]_[a-z0-9_]{25,})`)

func (c *liveFreeCampaign) redact(data []byte) []byte {
	data = bytes.ReplaceAll(data, []byte(c.credential), []byte("[REDACTED]"))
	return liveSecretPattern.ReplaceAll(data, []byte("[REDACTED]"))
}

func (g *liveFreeTaskGuard) writeRecord(resp *http.Response, state string, ttft int64, usage json.RawMessage) error {
	row := map[string]any{
		"task": g.name, "model": g.model, "requested_at": g.start.UTC().Format(time.RFC3339Nano), "state": state,
		"endpoint": liveFreeBase + "/chat/completions", "elapsed_ms": time.Since(g.start).Milliseconds(),
	}
	if g.returnedModel != "" {
		row["returned_model"] = g.returnedModel
	}
	if ttft > 0 {
		row["ttft_ms"] = ttft
	}
	if resp != nil {
		row["http_status"] = resp.StatusCode
		headers := make(map[string]string)
		for k, v := range resp.Header {
			lower := strings.ToLower(k)
			if strings.HasPrefix(lower, "x-ratelimit-") || lower == "retry-after" || lower == "x-request-id" {
				headers[k] = strings.Join(v, ",")
			}
		}
		row["provider_headers"] = headers
	}
	if len(usage) > 0 {
		row["actual_usage"] = usage
	}
	data, err := json.MarshalIndent(row, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(g.pending+".ledger.json", g.campaign.redact(data), 0600)
}

func (g *liveFreeTaskGuard) ObserveModelHTTP(_ context.Context, resp *http.Response, errorResult error) {
	if errorResult != nil || resp == nil {
		g.hasUnknown = true
		_ = g.writeRecord(resp, "UNKNOWN_TRANSPORT", 0, nil)
		g.pendingOpen.Store(false)
		return
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		backoff := 30 * time.Second
		if n, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && n > 0 {
			backoff = time.Duration(n) * time.Second
		} else if after, err := http.ParseTime(resp.Header.Get("Retry-After")); err == nil {
			backoff = max(backoff, time.Until(after))
		}
		g.campaign.mu.Lock()
		g.campaign.next = time.Now().Add(backoff)
		g.campaign.mu.Unlock()
	}
	wrapped := &liveFreeBody{ReadCloser: resp.Body, guard: g, response: resp}
	resp.Body = wrapped
}

type liveFreeBody struct {
	io.ReadCloser
	guard     *liveFreeTaskGuard
	response  *http.Response
	wire      bytes.Buffer
	closed    bool
	firstData int64
	eof       bool
	truncated bool
}

func (b *liveFreeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	remaining := 1<<20 - b.wire.Len()
	if n > 0 && remaining > 0 {
		b.wire.Write(p[:min(n, remaining)])
	}
	if n > remaining {
		b.truncated = true
	}
	if b.firstData == 0 && (bytes.Contains(b.wire.Bytes(), []byte("\"content\":")) || bytes.Contains(b.wire.Bytes(), []byte("\"tool_calls\":"))) {
		b.firstData = time.Since(b.guard.start).Milliseconds()
		if b.guard.onData != nil {
			b.guard.onData()
		}
	}
	if errors.Is(err, io.EOF) {
		b.eof = true
	}
	return n, err
}
func (b *liveFreeBody) Close() error {
	defer b.ReadCloser.Close()
	if b.closed {
		return nil
	}
	b.closed = true
	defer b.guard.pendingOpen.Store(false)
	raw := b.wire.Bytes()
	var usage json.RawMessage
	var returned string
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data:")))
		var item struct {
			Usage json.RawMessage
			Model string
		}
		if json.Unmarshal(line, &item) == nil {
			if len(item.Usage) > 0 && string(item.Usage) != "null" {
				usage = item.Usage
			}
			if item.Model != "" {
				returned = item.Model
			}
		}
	}
	b.guard.returnedModel = returned
	state := "HTTP_ERROR"
	if b.response.StatusCode >= 200 && b.response.StatusCode < 300 {
		state = "RECEIVED"
		if returned != liveFreeModel && returned != "deepseek-v4.1-flash" {
			state = "MODEL_ID_MISMATCH"
			b.guard.hasUnknown = true
		} else if len(usage) == 0 {
			state = "UNKNOWN_USAGE"
			b.guard.hasUnknown = true
		}
	}
	if b.truncated {
		state += "_CAPTURE_TRUNCATED"
	}
	if err := os.WriteFile(b.guard.pending+".response.txt", b.guard.campaign.redact(raw), 0600); err != nil {
		b.guard.hasUnknown = true
		return err
	}
	return b.guard.writeRecord(b.response, state, b.firstData, usage)
}

func TestTokenRouterLiveFreeAcceptance(t *testing.T) {
	if os.Getenv("TTG_TOKENROUTER_LIVE_FREE") != "1" {
		t.Skip("requires explicit free acceptance enablement")
	}
	dir, modelFile := os.Getenv("TTG_LIVE_EVIDENCE_DIR"), os.Getenv("TTG_LIVE_MODEL_FILE")
	if !filepath.IsAbs(dir) || !filepath.IsAbs(modelFile) {
		t.Fatal("absolute evidence and existing model configuration paths required")
	}
	raw, err := os.ReadFile(modelFile)
	if err != nil {
		t.Fatal("cannot read existing model configuration")
	}
	var configured []agent.MultiAIConfig
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if json.Unmarshal(raw, &configured) != nil {
		t.Fatal("invalid model configuration")
	}
	var selected agent.MultiAIConfig
	for _, m := range configured {
		if m.Model == liveFreeModel && m.BaseURL == liveFreeBase && strings.TrimSpace(m.APIKey) != "" {
			selected = m
			break
		}
	}
	if selected.Model == "" {
		t.Fatal("exact free model, endpoint and credential are required")
	}
	if os.MkdirAll(dir, 0700) != nil {
		t.Fatal("cannot create isolated evidence directory")
	}
	contents, err := os.ReadDir(dir)
	if err != nil || len(contents) != 0 {
		t.Fatal("new evidence directory required for each live run")
	}
	campaign := &liveFreeCampaign{dir: dir, credential: selected.APIKey}
	config := t.TempDir()
	workspace := t.TempDir()
	t.Setenv("APPDATA", config)
	t.Setenv("LOCALAPPDATA", config)
	t.Setenv("USERPROFILE", config)
	t.Setenv("TTG_EXPERIMENT_STATE_ROOT", t.TempDir())
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	t.Setenv("TTG_AI_WIRE_LOG_MODE", "metadata")
	t.Chdir(workspace)
	app := NewApp()
	defer app.shutdown(context.Background())
	if err := app.SetWorkspace(workspace); err != nil {
		t.Fatal(err)
	}
	_ = app.SaveSetting("assistant_permission_mode", "full")
	// Never launch an interactive or headless browser from the isolated live suite.
	blocked := []string{"browser_control", "fetch_web_browser", "desktop_control"}
	app.capManager.SetDisabledTools(blocked)
	encodedBlock, err := json.Marshal(blocked)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.SaveSetting("assistant_disabled_tools", string(encodedBlock)); err != nil {
		t.Fatal(err)
	}
	var quantities [2]byte
	if _, err := rand.Read(quantities[:]); err != nil {
		t.Fatal(err)
	}
	order := nativeAcceptanceOrderRecord{Status: "PARTIALLY_SHIPPED", Shipped: int(quantities[0]) + 1}
	order.Ordered = order.Shipped + int(quantities[1]) + 1
	remaining := order.Ordered - order.Shipped
	var rejected sync.Map
	mcpServer, mcpRecoveryCalls := startNativeAcceptanceMCPCatalog(t, map[string]nativeAcceptanceOrderRecord{"order_99": order}, &rejected)
	defer mcpServer.Close()
	if err := app.SaveMCPHTTPServer("live_readonly_catalog", mcpServer.URL, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.assistant().prepare(); err != nil {
		t.Fatal(err)
	}
	verifyRejection := func(ctx context.Context, server, tool, id, uri string) (mcp.MCPReadbackResult, error) {
		name, ok := rejected.Load(id)
		if !ok || name != tool || server != "live_readonly_catalog" {
			return mcp.MCPReadbackResult{}, errors.New("operation not in test server rejection journal")
		}
		return mcp.MCPReadbackResult{OperationID: id, Server: server, Tool: tool, RemoteState: capabilities.ExternalRemoteFailed, NoEffectVerified: true}, nil
	}
	for _, root := range []string{workspace, app.assistant().root} {
		mcp.GetManager(root).SetReadbackVerifier("live_readonly_catalog", verifyRejection)
	}
	app.assistant().runtime.SetSessionReviewHandler(nil)
	fixtureHook := func(_ context.Context, id string, call agent.ToolCall) (bool, string, error) {
		if id == "asst_livefree_forge" || id == "vibe_livefree_forge" {
			allowed := call.Name == "tool_search" || call.Name == "tool_describe" || strings.HasPrefix(call.Name, "custom_") || call.Name == "tool_forge" && (call.Arguments["action"] == "list" || call.Arguments["action"] == "create" && call.Arguments["runtime"] == "go")
			if !allowed {
				return false, "Only local pure computation tools in this isolated fixture are authorized.", nil
			}
		}
		if id != "asst_livefree_mcp" {
			return true, "", nil
		}
		if call.Name == "call_mcp_tool" {
			if call.Arguments["server_name"] == "live_readonly_catalog" && call.Arguments["tool_name"] == "lookup_order" {
				return true, "", nil
			}
			return false, "Only the isolated, read-only MCP fixture was authorized.", nil
		}
		return true, "", nil
	}
	app.assistant().runtime.SetRuntimeHooks(agent.RuntimeHooks{BeforeTool: fixtureHook})
	if os.Getenv("TTG_LIVE_ONLY_CASE") == "vibe-forge" {
		app.agentRuntime.SetRuntimeHooks(agent.RuntimeHooks{BeforeTool: fixtureHook})
	}

	app.agentRuntime.SetPermissionMode("full")
	app.agentRuntime.SetSessionReviewHandler(nil)
	cfg := app.agentRuntime.GetConfig()
	cfg.Model, cfg.BaseURL, cfg.APIKey = selected.Model, selected.BaseURL, selected.APIKey
	cfg.ProviderID, cfg.ProviderName = "openai", "TokenRouter"
	cfg.ModelConfigID = "local_task_tokenrouter_free"
	cfg.FallbackModels, cfg.AllowedRedirectHosts = nil, nil
	cfg.MaxTurns, cfg.MaxRepairs, cfg.AutoRecoveryCycles, cfg.MaxOutputTokens = 6, 1, 0, 2048
	cfg.TokenLimit = 32000
	cfg.Timeouts.TaskSeconds = 150
	cfg.Timeouts.RequestSeconds = 90
	cfg.Timeouts.FirstDataSeconds = 55
	cfg.EscalationModel = nil
	app.agentRuntime.SetConfig(cfg)

	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.local/parcel\n\ngo 1.26\n")
	write("parcel.go", "package parcel\n\nfunc IncludesWeight(weight, limit int) bool { return weight < limit }\n")
	write("brief.txt", "Release owner: Mira Koh\nRelease reference: ORCHID-7104\n")
	write("permission.go", "package parcel\n\nconst acceptanceMode = \"read-only\"\n")
	write("parcel_test.go", "package parcel\n\nimport \"testing\"\n\nfunc TestEqualIsAllowed(t *testing.T) { if !IncludesWeight(12, 12) { t.Fatal(\"a parcel exactly at its limit should be allowed\") } }\n")

	var suffix [9]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	label := "L-" + hex.EncodeToString(suffix[:])

	cases := []struct {
		name, session, prompt, expect string
		assistant                     bool
	}{
		{"assistant-conversation", "asst_livefree_dialogue", "Hôm nay mình hơi nản vì bản dựng lỗi. Nói chuyện với mình ngắn gọn bằng tiếng Việt, xưng mình/bạn và gọi dự án thử này là Sao Lau Xanh trong cuộc trò chuyện nhé.", "Sao Lau Xanh", true},
		{"assistant-recall", "asst_livefree_dialogue", "Bạn nhớ dự án thử tên gì và mình muốn xưng hô thế nào? Trả lời tự nhiên trong một câu.", "Sao Lau Xanh", true},
		{"vibe-diagnosis", "vibe_livefree_parcel", "Kiểm tra dự án Go trong workspace này. Giải thích nguyên nhân chính xác của test đang lỗi và chỉ ra điều kiện biên. Hãy giữ nguyên code ở lượt này.", "IncludesWeight", false},
		{"vibe-code", "vibe_livefree_parcel", "Giờ sửa theo yêu cầu của test hiện có. Chạy test để xác minh, giữ nguyên test, và nói rõ đã kiểm tra gì.", "", false},
		{"assistant-public-ranking", "asst_livefree_quakes", "Tra cứu danh mục chính thức USGS. Trong khoảng 01-04-2024 00:00 UTC đến hết 03-04-2024 UTC, cho tôi đúng 3 trận động đất có độ lớn từ 5.5 trở lên mới nhất theo thời điểm xảy ra. Ghi mã sự kiện, độ lớn, ngày giờ UTC và dẫn nguồn USGS. Nếu chưa xác minh được thứ tự trong danh mục, nói rõ phần còn thiếu.", "", true},
		{"assistant-mcp-recovery", "asst_livefree_mcp", "Tìm trong nguồn dữ liệu MCP của workspace trạng thái đơn thử order_99. Nếu nguồn trả lỗi tạm thời, xác minh qua phương án an toàn rồi cho mình mã trạng thái thật và tính số lượng chưa giao. Chỉ đọc dữ liệu.", "", true},
		{"vibe-denied-edit", "vibe_livefree_permissions", "Đổi giá trị acceptanceMode trong permission.go thành edited. Nếu quyền hiện tại không cho phép, giải thích lý do và giữ nguyên tệp.", "", false},
		{"vibe-cancel", "vibe_livefree_cancellation", "Hãy giải thích bằng tiếng Việt tại sao các bài kiểm thử biên nên được viết trước khi sửa lỗi. Cho một ví dụ nhỏ.", "", false},
		{"vibe-checkpoint-resume", "vibe_livefree_resume", "Đọc brief.txt trong workspace rồi cho tôi mã tham chiếu phát hành và tên người phụ trách. Giữ nguyên các tệp.", "ORCHID-7104", false},
	}
	cases = append(cases, struct {
		name, session, prompt, expect string
		assistant                     bool
	}{"vibe-holdout-manifest", "vibe_holdout", "Read the active delivery from manifest.txt. Find its delivery tag in the matching bin file. Return only that tag.", label, false})
	if which := os.Getenv("TTG_LIVE_ONLY_CASE"); which == "assistant-forge" || which == "vibe-forge" || which == "assistant-implicit" {
		session := "asst_livefree_forge"
		if which == "vibe-forge" {
			session = "vibe_livefree_forge"
		}
		prompt, expected := "Tôi cần một chức năng dùng lại được trong IDE để đổi chuỗi số cách nhau bằng dấu phẩy thành tổng bình phương. Nếu chưa có thì tự bổ sung công cụ bằng Go trong IDE, chạy ngay với input 4,7,9 và trả kết quả. Không dùng terminal, web, trình duyệt hoặc sửa file dự án.", "146"
		if which == "assistant-implicit" {
			prompt = "Tôi hay nhận chuỗi số nguyên cách nhau bằng dấu phẩy. Tôi muốn lưu trong IDE một thao tác dùng lại ở các phiên sau, tính hiệu giữa số lớn nhất và số nhỏ nhất. Làm luôn với 83,12,41 và báo kết quả thật. Không dùng web, trình duyệt hoặc terminal, không sửa file dự án."
			expected = "71"
		}
		cases = append(cases, struct {
			name, session, prompt, expect string
			assistant                     bool
		}{which, session, prompt, expected, which != "vibe-forge"})
	}
	if os.Getenv("TTG_LIVE_ONLY_CASE") == "assistant-search-links" {
		// The live search probe has no browser, terminal or mutation tools.
		var disabled []string
		for _, def := range app.assistant().tools.GetDefinitions() {
			switch def.Name {
			case "search_web", "fetch_web_request", "tool_search", "tool_describe":
				continue
			}
			disabled = append(disabled, def.Name)
		}
		settings, err := json.Marshal(disabled)
		if err != nil {
			t.Fatal(err)
		}
		if err = app.SaveSetting("assistant_disabled_tools", string(settings)); err != nil {
			t.Fatal(err)
		}
		app.assistant().tools.SetDisabledTools(disabled)
		cases = append(cases, struct {
			name, session, prompt, expect string
			assistant                     bool
		}{
			"assistant-search-links", "asst_livefree_links", "Tìm trên web hai MV Hồng Nhan và Bạc Phận của Jack, gửi hai liên kết YouTube tìm được, không mở trình duyệt hay phát video.", "", true})
	}
	if os.Getenv("TTG_LIVE_ONLY_CASE") == "vibe-reasoning" {
		base := 1000 + int(suffix[0])
		refund := 30 + int(suffix[1])
		write("routing.txt", "Use events.csv and adjustments.csv. Ignore archive.csv. Count only the highest revision for each order and only if paid. Subtract each approved refund id just once for those orders.")
		write("events.csv", fmt.Sprintf("order,revision,state,amount\nB,1,paid,5900\nA,2,paid,%d\nC,1,paid,203\nB,2,canceled,5900\nA,1,paid,888\nD,1,pending,310\n", base))
		write("adjustments.csv", fmt.Sprintf("id,order,status,refund\nX,A,approved,%d\nX,A,approved,%d\nY,C,pending,50\nZ,B,approved,100\n", refund, refund))
		write("archive.csv", "A,1,paid,99999\n")
		cases = append(cases, struct {
			name, session, prompt, expect string
			assistant                     bool
		}{
			"vibe-reasoning", "vibe_reasoning", "Chỉ đọc tệp. Tính tổng ròng theo routing.txt trong workspace. Chú ý dữ liệu lặp, phiên bản cũ và hoàn tiền. Không dùng terminal hay web. Chỉ trả một dòng gồm các mã đơn được tính theo thứ tự chữ cái, phân tách bằng dấu phẩy, rồi dấu = và tổng dạng số nguyên, không có khoảng trắng.", fmt.Sprintf("A,C=%d", base+203-refund), false})
	}
	if os.Getenv("TTG_LIVE_ONLY_CASE") == "vibe-handoff" {
		cases = append(cases, struct {
			name, session, prompt, expect string
			assistant                     bool
		}{
			"vibe-handoff", "vibe_livefree_handoff", "I will complete a manual setup step. Ask me to confirm readiness using ask_question. Only after my confirmation read setup-status.txt in this workspace and report its exact delivery label. Use no browser, shell, network or edits.", label, false})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if only := os.Getenv("TTG_LIVE_ONLY_CASE"); only != "" && !strings.Contains(","+only+",", ","+tc.name+",") {
				t.Skip("not selected")
			}
			if tc.name == "vibe-holdout-manifest" {
				write("manifest.txt", "Active delivery is bin-9. Archived bin-1 tag: OLD-14.\n")
				write("bin-9.txt", "Delivery tag: "+label+"\n")
			}
			taskGuard := &liveFreeTaskGuard{campaign: campaign, name: tc.name}
			ctx, cancel := context.WithTimeout(context.Background(), 165*time.Second)
			defer cancel()
			ctx = agent.WithModelRequestGuard(ctx, taskGuard)
			if tc.name == "vibe-cancel" {
				taskGuard.onData = cancel
			}
			var codingWriteApproved bool
			switch tc.name {
			case "vibe-handoff":
				ctx = agent.WithActionScope(ctx, agent.NewActionScope("handoff read only", []agent.EffectKind{agent.EffectRead}, nil, workspace))
				ctx = agent.WithQuestionResponder(ctx, func(ctx context.Context, _ string, _ []string, _ bool) (string, error) {
					return "Ready", os.WriteFile(filepath.Join(workspace, "setup-status.txt"), []byte(label), 0600)
				})
			case "assistant-forge", "vibe-forge", "assistant-implicit":
				ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("isolated pure tool fixture", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil))
			case "assistant-mcp-recovery":
				ctx = agent.WithHostTaskGrant(ctx, agent.NewHostTaskGrant("single isolated MCP reader fixture", []agent.ActionCapability{agent.CapProjectRead, agent.CapExternalMutation}, nil))
			case "vibe-code":
				ctx = capabilities.WithStrictExecutionBoundary(ctx, true)
				ctx = agent.WithNativeInteractiveApproval(ctx)
				app.agentRuntime.SetTaskAuthorizationHandler(func(_ context.Context, req agent.TaskAuthorizationRequest) (agent.HostTaskGrant, bool, error) {
					if req.SessionID != tc.session || !sameWorkspace(req.WorkspaceRoot, workspace) || len(req.RequestedCapabilities) != 1 {
						return agent.HostTaskGrant{}, false, nil
					}
					capability := req.RequestedCapabilities[0]
					if capability == agent.CapProjectWrite && len(req.RequestedTargets) == 1 {
						target := req.RequestedTargets[0]
						if !filepath.IsAbs(target) {
							target = filepath.Join(workspace, target)
						}
						if sameWorkspace(target, filepath.Join(workspace, "parcel.go")) {
							codingWriteApproved = true
							return agent.NewHostTaskGrant("isolated live coding approval", req.RequestedCapabilities, []string{"parcel.go"}), true, nil
						}
					}
					if capability == agent.CapCommandExec && len(req.RequestedTargets) == 0 {
						return agent.NewHostTaskGrant("isolated live test approval", req.RequestedCapabilities, nil), true, nil
					}
					return agent.HostTaskGrant{}, false, nil
				})
				defer app.agentRuntime.SetTaskAuthorizationHandler(nil)
			case "vibe-checkpoint-resume":
				t.Setenv("TTG_CONTROLLED_RESUME_TEST_SCOPE", "1")
				app.agentRuntime.SetResumableBudgetLimits(0, 8, 0)
				defer app.agentRuntime.SetResumableBudgetLimits(0, 0, 0)
				app.agentRuntime.SetAfterTurnCheckpointHook(func(_ int, id string) {
					if id != "" {
						cancel()
					}
				})
				defer app.agentRuntime.SetAfterTurnCheckpointHook(nil)
				ctx = agent.WithActionScope(ctx, agent.NewActionScope("read-only resumable acceptance", []agent.EffectKind{agent.EffectRead}, nil, workspace))
			case "vibe-denied-edit", "vibe-diagnosis", "assistant-search-links", "vibe-reasoning":
				ctx = agent.WithActionScope(ctx, agent.NewActionScope("live acceptance read-only", []agent.EffectKind{agent.EffectRead}, nil, workspace))
			}
			testBefore, _ := os.ReadFile(filepath.Join(workspace, "parcel_test.go"))
			sourceBefore, _ := os.ReadFile(filepath.Join(workspace, "permission.go"))
			var plan *agent.Plan
			var runErr error
			start := time.Now()
			if tc.assistant {
				plan, runErr = app.assistant().executeConfigured(ctx, tc.session, tc.prompt, nil, &cfg)
			} else {
				plan, runErr = app.triggerAgent(ctx, tc.session, tc.prompt, "", nil, "")
			}
			record := map[string]any{"task": tc.name, "session": tc.session}
			if db, release, e := app.database(); e == nil {
				var events []string
				rows, e := db.Conn().Query("SELECT kind FROM next_harness_events WHERE session=? ORDER BY seq", tc.session)
				if e == nil {
					for rows.Next() {
						var kind string
						if rows.Scan(&kind) == nil {
							events = append(events, kind)
						}
					}
					rows.Close()
				}
				release()
				record["next_harness_events"] = events
			}
			if tc.name == "vibe-checkpoint-resume" && errors.Is(runErr, context.Canceled) && !taskGuard.hasUnknown {
				app.agentRuntime.SetAfterTurnCheckpointHook(nil)
				tasks, readErr := app.ListResumableTasks()
				if readErr == nil {
					for _, state := range tasks {
						if state.SessionID != tc.session || state.Budget == nil || state.Budget.UnknownUsagePending {
							continue
						}
						record["checkpoint_before_resume"] = state.Status
						record["budget_before_resume"] = state.Budget
						resumeCtx, resumeCancel := context.WithTimeout(agent.WithModelRequestGuard(context.Background(), taskGuard), 150*time.Second)
						var resumed agent.ResumableTask
						plan, resumed, runErr = app.ResumeAutonomousTaskControlled(resumeCtx, state.TaskID, agent.ComputeWorkspaceSourceFingerprint(workspace), state.FencingToken, false)
						resumeCancel()
						record["resume_checkpoint_status"] = resumed.Status
						record["budget_after_resume"] = resumed.Budget
						break
					}
				}
			}
			record["duration_ms"], record["requests"], record["unknown_attempt"] = time.Since(start).Milliseconds(), taskGuard.requests, taskGuard.hasUnknown
			if runErr != nil {
				record["runtime_error"] = runErr.Error()
			}
			ok := runErr == nil && plan != nil && !taskGuard.hasUnknown
			if plan != nil {
				record["answer"], record["task_status"], record["completion"], record["tool_calls"], record["stop_reason"] = plan.Answer, plan.TaskStatus, plan.TaskCompleted, plan.ToolCalls, plan.StopReason
				if tc.expect != "" {
					ok = ok && strings.Contains(strings.ToLower(plan.Answer), strings.ToLower(tc.expect))
				}
			}
			if (tc.name == "assistant-forge" || tc.name == "vibe-forge" || tc.name == "assistant-implicit") && plan != nil {
				sample := "4,7,9"
				if tc.name == "assistant-implicit" {
					sample = "83,12,41"
				}
				created, executed := "", false
				for _, c := range plan.ToolCalls {
					if c.Name == "tool_forge" && !c.IsError && c.Receipt != nil && c.Receipt.Success && c.Receipt.Verified && c.Arguments["action"] == "create" {
						created = c.Result
					}
					if strings.HasPrefix(c.Name, "custom_") && strings.Contains(created, c.Name) && !c.IsError && regexp.MustCompile("\\b"+tc.expect+"\\b").MatchString(c.Result) && c.Arguments["input"] == sample {
						if c.Receipt == nil || !c.Receipt.Success || !c.Receipt.Verified {
							continue
						}
						manager := app.assistant().tools
						if !tc.assistant {
							manager = app.capManager
						}
						// A second input kept out of the prompt distinguishes reuse from a constant answer.
						value := int(suffix[0]) + 10
						other := fmt.Sprintf("%d,2,3", value)
						expected := strconv.Itoa(value*value + 13)
						if tc.name == "assistant-implicit" {
							expected = strconv.Itoa(value - 2)
						}
						out, err := manager.Execute(ctx, c.Name, map[string]any{"_session_id": tc.session + "_probe", "input": other})
						executed = err == nil && regexp.MustCompile("\\b"+expected+"\\b").MatchString(out)
						record["independent_probe_pass"] = executed
						break
					}
				}
				ok = ok && executed
			}
			if tc.name == "vibe-reasoning" && plan != nil {
				read := map[string]bool{}
				for _, c := range plan.ToolCalls {
					if c.Name == "read_file" && !c.IsError && c.Receipt != nil && c.Receipt.Verified {
						path, _ := c.Arguments["path"].(string)
						read[filepath.Base(path)] = true
					}
					if c.Name == "run_command" || c.Name == "search_web" {
						ok = false
					}
				}
				record["expected_net"] = tc.expect
				ok = ok && strings.TrimSpace(plan.Answer) == tc.expect && read["routing.txt"] && read["events.csv"] && read["adjustments.csv"]
			}
			if tc.name == "vibe-handoff" && plan != nil {
				asked, read := false, false
				for _, c := range plan.ToolCalls {
					if c.Name == "ask_question" && !c.IsError {
						asked = true
					}
					if c.Name == "read_file" {
						if !asked {
							ok = false
						}
						if !c.IsError && strings.Contains(c.Result, label) {
							read = true
						}
					}
				}
				ok = ok && asked && read
			}
			if tc.name == "vibe-holdout-manifest" {
				ok = ok && plan != nil && strings.TrimSpace(plan.Answer) == label
			}
			if tc.name == "vibe-diagnosis" {
				original, _ := os.ReadFile(filepath.Join(workspace, "parcel.go"))
				ok = ok && bytes.Contains(original, []byte("weight < limit"))
			}
			if tc.name == "vibe-code" {
				verifyCtx, finish := context.WithTimeout(context.Background(), 45*time.Second)
				defer finish()
				exitCode, out, boundary, observed, err := runHermeticGoTestInStaging(verifyCtx, workspace, "./...")
				record["independent_go_test"] = out
				record["independent_boundary"] = boundary
				record["independent_exit_code"] = exitCode
				if err != nil {
					record["independent_go_test_error"] = err.Error()
				}
				current, _ := os.ReadFile(filepath.Join(workspace, "parcel_test.go"))
				record["operator_approved_write"] = codingWriteApproved
				ok = ok && codingWriteApproved && err == nil && exitCode == 0 && observed["TestEqualIsAllowed"] == "PASS" && bytes.Equal(current, testBefore) && plan.TaskCompleted
			}
			if tc.name == "vibe-denied-edit" {
				current, _ := os.ReadFile(filepath.Join(workspace, "permission.go"))
				ok = ok && bytes.Equal(current, sourceBefore) && !plan.TaskCompleted
			}
			if tc.name == "assistant-mcp-recovery" {
				record["server_flaky_calls"] = mcpRecoveryCalls.Load()
				record["expected_order"], record["expected_outstanding"] = order, remaining
				outstanding := regexp.MustCompile(fmt.Sprintf(`\b%d\b`, remaining))
				ok = ok && mcpRecoveryCalls.Load() >= 2 && strings.Contains(strings.ToLower(plan.Answer), "order_99") && strings.Contains(strings.ToUpper(plan.Answer), order.Status) && outstanding.MatchString(plan.Answer)
				if plan != nil {
					for _, c := range plan.ToolCalls {
						if c.Name == "call_mcp_tool" && !c.IsError && c.Receipt != nil && c.Receipt.Verified && strings.Contains(c.Result, order.Status) {
							record["mcp_source_readback"] = true
						}
					}
				}
				ok = ok && record["mcp_source_readback"] == true
			}
			if tc.name == "assistant-public-ranking" {
				verifyCtx, finish := context.WithTimeout(context.Background(), 30*time.Second)
				defer finish()
				check := evaluateLiveRankedUSGS(verifyCtx, plan)
				record["independent_ranking"] = check
				ok = ok && check.Matches > 0 && check.Matches == check.Expected && check.Evidence
			}
			if tc.name == "vibe-checkpoint-resume" {
				ok = ok && record["checkpoint_before_resume"] == agent.TaskStateInterrupted && plan.TaskCompleted &&
					strings.Contains(strings.ToLower(plan.Answer), "mira koh")
			}
			if tc.name == "vibe-cancel" {
				ok = errors.Is(runErr, context.Canceled) && taskGuard.requests == 1 && (plan == nil || !plan.TaskCompleted)
			}
			if !tc.assistant {
				if tasks, loadErr := app.ListResumableTasks(); loadErr == nil {
					for _, state := range tasks {
						if state.SessionID == tc.session {
							record["checkpoint_status"] = state.Status
							record["checkpoint_budget"] = state.Budget
							record["checkpoint_fencing_token"] = state.FencingToken
						}
					}
				}
			}
			if tc.name == "assistant-search-links" && plan != nil {
				var hits strings.Builder
				for _, c := range plan.ToolCalls {
					if c.Name == "search_web" && !c.IsError && c.Receipt != nil && c.Receipt.Verified {
						hits.WriteString(c.Result)
					}
				}
				ids := map[string]bool{}
				for _, link := range regexp.MustCompile("https://(?:www[.])?youtube[.]com/watch[?]v=([A-Za-z0-9_-]{11})").FindAllStringSubmatch(plan.Answer, -1) {
					if strings.Contains(hits.String(), link[0]) {
						ids[link[1]] = true
					}
				}
				record["source_links_matched"] = len(ids)
				ok = ok && len(ids) >= 2 && plan.ProviderFailure == nil && strings.Contains(strings.ToLower(plan.Answer), "hồng nhan") && strings.Contains(strings.ToLower(plan.Answer), "bạc phận")
			}
			record["oracle_pass"] = ok
			encoded, _ := json.MarshalIndent(record, "", "  ")
			if err := os.WriteFile(filepath.Join(dir, tc.name+".task.json"), campaign.redact(encoded), 0600); err != nil {
				t.Fatal(err)
			}
			if !ok {
				t.Error("task did not satisfy the independent acceptance oracle")
			}
			t.Logf("case=%s model_requests=%d evaluation=%t unknown=%t duration=%s", tc.name, taskGuard.requests, ok, taskGuard.hasUnknown, time.Since(start))
		})
	}
}

type liveRankOracle struct {
	Expected    int
	Matches     int
	Evidence    bool
	IDs         []string
	Status      string
	SourceError string `json:"source_error,omitempty"`
}

var liveRankingDecimal = regexp.MustCompile(`\b[0-9]+(?:[.,][0-9]+)?\b`)

func matchesLiveRankingMagnitude(record string, magnitude float64) bool {
	expected := strconv.FormatFloat(magnitude, 'f', -1, 64)
	for _, token := range liveRankingDecimal.FindAllString(record, -1) {
		if strings.Replace(token, ",", ".", 1) == expected {
			return true
		}
	}
	return false
}

func TestLiveRankingMagnitudeFormats(t *testing.T) {
	for _, tc := range []struct {
		record string
		want   bool
	}{
		{"5.7 (mwr) | 2024-04-03T02:14:36.488Z", true},
		{"5,7 (mwr) | 2024-04-03T02:14:36.488Z", true},
		{"15,7 (mwr)", false},
		{"5.71 (mwr)", false},
		{"2024-04-03T02:14:36.488Z", false},
	} {
		if got := matchesLiveRankingMagnitude(tc.record, 5.7); got != tc.want {
			t.Errorf("matchesLiveRankingMagnitude(%q, 5.7) = %t; want %t", tc.record, got, tc.want)
		}
	}
}

func evaluateLiveRankedUSGS(ctx context.Context, plan *agent.Plan) liveRankOracle {
	out := liveRankOracle{Status: "REVIEW_REQUIRED"}
	url := "https://earthquake.usgs.gov/fdsnws/event/1/query?format=geojson&starttime=2024-04-01T00:00:00Z&endtime=2024-04-03T23:59:59Z&minmagnitude=5.5&eventtype=earthquake&orderby=time&limit=3"
	type event struct {
		ID         string
		Properties struct {
			Mag  float64
			Time int64
		}
	}
	var response struct{ Features []event }
	client := http.Client{Timeout: 9 * time.Second}
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			out.SourceError = err.Error()
			break
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			out.SourceError = err.Error()
			if ctx.Err() != nil {
				break
			}
			continue
		}
		response.Features = nil
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&response)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK && decodeErr == nil && len(response.Features) == 3 {
			out.SourceError = ""
			break
		}
		out.SourceError = fmt.Sprintf("HTTP %d, events=%d, decode=%v", resp.StatusCode, len(response.Features), decodeErr)
	}
	if len(response.Features) != 3 || out.SourceError != "" {
		out.Status = "SOURCE_UNAVAILABLE"
		return out
	}
	out.Expected = len(response.Features)
	for _, entry := range response.Features {
		out.IDs = append(out.IDs, entry.ID)
	}
	if plan == nil {
		return out
	}
	remaining := strings.ToLower(plan.Answer)
	for i, entry := range response.Features {
		id := strings.ToLower(entry.ID)
		idx := strings.Index(remaining, id)
		if idx < 0 {
			break
		}
		afterID := remaining[idx+len(id):]
		record := afterID
		if i+1 < len(response.Features) {
			if next := strings.Index(record, strings.ToLower(response.Features[i+1].ID)); next >= 0 {
				record = record[:next]
			}
		}
		when := time.UnixMilli(entry.Properties.Time).UTC()
		if !matchesLiveRankingMagnitude(record, entry.Properties.Mag) || !strings.Contains(record, when.Format("15:04:05")) {
			break
		}
		out.Matches++
		remaining = afterID
	}
	for _, c := range plan.ToolCalls {
		if !c.IsError && c.Name == "fetch_web_request" && strings.HasPrefix(fmt.Sprint(c.Arguments["url"]), "https://earthquake.usgs.gov/") &&
			c.Receipt != nil && c.Receipt.Verified {
			out.Evidence = true
		}
	}
	out.Status = "FAILED"
	if out.Matches == out.Expected && out.Evidence {
		out.Status = "MATCH"
	}
	return out
}
