package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"ttgide/internal/agent"
	asstArtifacts "ttgide/internal/assistant/artifacts"
	asstPrompt "ttgide/internal/assistant/prompt"
	"ttgide/internal/capabilities"
	agentTool "ttgide/internal/capabilities/tools/agent"
	desktopTool "ttgide/internal/capabilities/tools/desktop"
	fsTool "ttgide/internal/capabilities/tools/fs"
	gitTool "ttgide/internal/capabilities/tools/git"
	mcpTool "ttgide/internal/capabilities/tools/mcp"
	searchTool "ttgide/internal/capabilities/tools/search"
	termTool "ttgide/internal/capabilities/tools/terminal"
	webTool "ttgide/internal/capabilities/tools/web"
	tfContext "ttgide/internal/context"
	"ttgide/internal/modelrouter"
)

func phase5CollectProductionDecls(t *testing.T) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	decls := make(map[string][]string)
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "frontend" || name == "audit_phase0" || name == "docs" || name == "skills" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		rel := filepath.ToSlash(path)
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name != nil {
					decls[d.Name.Name] = append(decls[d.Name.Name], rel)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if vs, ok := spec.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							decls[n.Name] = append(decls[n.Name], rel)
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk production go files: %v", err)
	}
	return decls
}

// H01 + H04 + H05 + H10: Banned legacy classifiers, schema-guessing helpers, and dead string-state helpers must not exist in production code.
func TestPhase5_H01_H04_H05_H10_BannedLegacySymbolsRemoved(t *testing.T) {
	decls := phase5CollectProductionDecls(t)
	banned := []string{
		"IsSimpleGreeting",
		"IsToolFreeRequest",
		"RequestsIDEDelegation",
		"explicitIDEDelegation",
		"isPendingPlanAction",
		"goalRequiresCodeEdit",
		"isStandaloneGreetingPrompt",
		"artifactReferencedInTurn",
		"legacyParameterSchema",
		"isNumericLegacyParameter",
		"isOptionalLegacyParameter",
		"receiptPriceOptionPattern",
		"parseStructuredPriceOptions",
		"evaluatePriceOptionCohortFairness",
		"goalRequiresSuperlativeComparison",
		"answerHasEpistemicQualification",
		"isSubstantiveFinalAnswer",
		"approvedPlanImpliesCommandExec",
		"isTrivialMemoryQuery",
	}
	for _, sym := range banned {
		if files := decls[sym]; len(files) > 0 {
			t.Errorf("banned legacy symbol %q still present in production files: %v", sym, files)
		}
	}
}

// H02 + H03: Generic Completion Verifier must have zero SGN/PQC or price-benchmark hardcodes and must allow concise answers.
func TestPhase5_H02_H03_GenericCompletionVerifierNoBenchmarkHardcode(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "agent", "planning.go"))
	if err != nil {
		t.Fatalf("read planning.go: %v", err)
	}
	src := string(raw)
	forbidden := []string{
		"route:SGN->PQC",
		"wantsSGN",
		"wantsPQC",
		"phú quốc",
		"rẻ nhất",
		"giá rẻ nhất",
	}
	for _, tok := range forbidden {
		if strings.Contains(strings.ToLower(src), strings.ToLower(tok)) {
			t.Errorf("planning.go still contains benchmark-specific token %q", tok)
		}
	}

	// Short valid answer (e.g. "42") on a tool-free question must not be rejected by a >=16 rune length heuristic.
	contract := agent.CompletionContract{
		Outcome:        "What is 6 * 7?",
		RequiresAction: false,
	}
	verdict := agent.EvaluateCompletionVerdict(contract, agent.ActionScope{}, nil, "42")
	if !verdict.Accepted {
		t.Errorf("concise valid answer '42' was rejected by completion verifier: reason=%s", verdict.Reason)
	}
}

// H04: Artifact delivery must NOT attach a file merely because its basename appears in prompt/answer or prompt has keywords.
func TestPhase5_H04_ArtifactDeliveryEvidenceOnly(t *testing.T) {
	root := t.TempDir()
	sessID := "asst_phase5_h04"
	sessDir := filepath.Join(root, "sessions", asstArtifacts.SessionWorkspaceBucket(sessID))
	if err := os.MkdirAll(sessDir, 0700); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(sessDir, "old_report.txt")
	if err := os.WriteFile(stray, []byte("old content"), 0600); err != nil {
		t.Fatal(err)
	}

	// Even when prompt says "gửi báo cáo old_report.txt" and answer mentions "old_report.txt",
	// with NO VerifiedArtifactClaim, CollectVerifiedTurnArtifactsForSession must NOT attach stray files.
	arts, err := asstArtifacts.CollectVerifiedTurnArtifactsForSession(
		root,
		sessID,
		"Hãy gửi file báo cáo old_report.txt",
		"Tôi đang nói về old_report.txt từ phiên trước.",
		nil,
		nil,
	)
	if err != nil {
		t.Fatalf("CollectVerifiedTurnArtifactsForSession error: %v", err)
	}
	if len(arts) != 0 {
		t.Errorf("expected 0 artifacts without verified claims, got %v", arts)
	}

	// Also verify delivery.go no longer checks prompt keywords like "báo cáo" / "tệp" / "gửi" for artifact role classification.
	raw, err := os.ReadFile(filepath.Join("internal", "assistant", "artifacts", "delivery.go"))
	if err != nil {
		t.Fatalf("read delivery.go: %v", err)
	}
	if strings.Contains(string(raw), `"báo cáo"`) || strings.Contains(string(raw), `"tệp"`) {
		t.Errorf("delivery.go still contains Vietnamese prompt keyword heuristics")
	}
}

// H05: Every registered production tool must expose an explicit JSON Schema (type=object, properties map) — zero flat legacy maps.
func TestPhase5_H05_AllProductionToolsHaveExplicitJSONSchema(t *testing.T) {
	root := t.TempDir()
	cm := capabilities.NewManager()
	fsTool.RegisterFSTools(cm, root)
	gitTool.RegisterGitTools(cm, root)
	searchTool.RegisterSearchTools(cm, root)
	termTool.RegisterTerminalTools(cm, root)
	webTool.RegisterWebTools(cm, root)
	webTool.RegisterGenerateImageTool(cm, root)
	desktopTool.RegisterDesktopTools(cm, root)
	mcpTool.RegisterMCPTools(cm, root)
	agentTool.RegisterAgentTools(cm, nil)

	defs := cm.GetAllDefinitions()
	if len(defs) == 0 {
		t.Fatal("expected registered tools, got 0")
	}
	for _, def := range defs {
		if def.Parameters == nil {
			t.Errorf("tool %q has nil Parameters", def.Name)
			continue
		}
		typ, _ := def.Parameters["type"].(string)
		props, hasProps := def.Parameters["properties"].(map[string]any)
		if typ != "object" || !hasProps || props == nil {
			t.Errorf("tool %q still uses legacy flat-map schema instead of explicit JSON Schema (type=%q, hasProps=%v)", def.Name, typ, hasProps)
		}
	}
}

// H06: internal/modelrouter.Router must NOT expose fake Complete() returning canned success string.
func TestPhase5_H06_ModelRouterNoFakeComplete(t *testing.T) {
	r := modelrouter.NewRouter()
	m := reflect.ValueOf(r).MethodByName("Complete")
	if m.IsValid() {
		t.Errorf("modelrouter.Router still exposes fake Complete() stub")
	}
}

// H07 + H13 + H14: Desktop InspectControl must not unconditionally claim Installed/Ready for missing agent-desktop,
// and desktop launch target must not substring-match "opencode" to VS Code.
func TestPhase5_H07_H13_H14_DesktopTruthAndExactAppResolution(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "capabilities", "tools", "desktop", "desktop_tools.go"))
	if err != nil {
		t.Fatalf("read desktop_tools.go: %v", err)
	}
	src := string(raw)
	if strings.Contains(src, `strings.Contains(lower, "code")`) || strings.Contains(src, `strings.Contains(lower, "chrome")`) {
		t.Errorf("desktop_tools.go still uses arbitrary substring matching for app launch/process resolution")
	}
	if strings.Contains(src, `Installed:     true,`) && strings.Contains(src, `Ready:         true,`) && strings.Contains(src, `Accessibility: "native-mcp"`) {
		t.Errorf("desktop_tools.go InspectControl still hardcodes Installed=true, Ready=true, Accessibility='native-mcp'")
	}
}

// H08: System prompt must not hardcode Asia/Ho_Chi_Minh timezone and must preserve valid UTF-8 on compact truncation.
func TestPhase5_H08_NoHardcodedTimezoneAndUTF8SafeTruncation(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "assistant", "prompt", "system_prompt.go"))
	if err != nil {
		t.Fatalf("read system_prompt.go: %v", err)
	}
	if strings.Contains(string(raw), "Asia/Ho_Chi_Minh") || strings.Contains(string(raw), "7*3600") {
		t.Errorf("system_prompt.go still hardcodes Asia/Ho_Chi_Minh / +07:00 timezone")
	}

	// Build a Vietnamese string whose byte offset 1200 lands inside a 3-byte UTF-8 rune.
	vn := strings.Repeat("ệ", 600) // 1800 bytes
	out := asstPrompt.BuildTurnSystemPromptForProfile("compact", vn, vn, time.Now().UTC())
	if !utf8.ValidString(out) {
		t.Errorf("BuildTurnSystemPromptForProfile produced invalid UTF-8 after compact truncation")
	}
}

// H09: Telegram handler in app.go must not wrap userGoal in localized Vietnamese prefixes.
func TestPhase5_H09_NoNewLocalizedTelegramEnvelopeMutation(t *testing.T) {
	raw, err := os.ReadFile("app.go")
	if err != nil {
		t.Fatalf("read app.go: %v", err)
	}
	src := string(raw)
	if strings.Contains(src, `[Tin nhắn được reply — dữ liệu tham chiếu]:`) {
		t.Errorf("app.go still constructs localized '[Tin nhắn được reply — dữ liệu tham chiếu]:' envelope")
	}
	if strings.Contains(src, `[Tin nhắn người dùng đang trả lời]:`) {
		t.Errorf("app.go still constructs localized '[Tin nhắn người dùng đang trả lời]:' envelope")
	}
}

// H11: memory_quality.go must support structured MemoryQualityMetadata evaluation rather than relying solely on typo phrases.
func TestPhase5_H11_StructuredMemoryQuality(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "context", "memory_quality.go"))
	if err != nil {
		t.Fatalf("read memory_quality.go: %v", err)
	}
	src := string(raw)
	if strings.Contains(src, `"có lẽ là lỗi gõ"`) || strings.Contains(src, `"was interpreted as"`) {
		t.Errorf("memory_quality.go still uses hardcoded speculative typo phrases as quality classifier")
	}
	// Secret filtering must remain active.
	if !tfContext.IsRuntimeLocationMemory(`C:\Users\dev\secret\workspace`) {
		t.Errorf("expected absolute user path memory safety guard to remain active")
	}
}

// H12: Schedule verification must use structured ScheduleEvidence with readback, not prose substring matching.
func TestPhase5_H12_ScheduleVerificationUsesStructuredEvidence(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "agent", "planning.go"))
	if err != nil {
		t.Fatalf("read planning.go: %v", err)
	}
	src := string(raw)
	if strings.Contains(src, `receiptScheduleIDPattern`) || strings.Contains(src, `strings.Contains(lowerOut, "lịch")`) {
		t.Errorf("planning.go still verifies schedule mutations via prose regex/substring matching")
	}
}

// H15: Quota limits must distinguish provenance (configured vs conservative default vs unknown) and must not hardcode Gemini RPD=480 blocking paid accounts.
func TestPhase5_H15_QuotaProvenanceNoHardcodedGeminiRPDBlock(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "agent", "provider_rate_limiter.go"))
	if err != nil {
		t.Fatalf("read provider_rate_limiter.go: %v", err)
	}
	src := string(raw)
	if !strings.Contains(src, "QuotaLimitProvenance") && !strings.Contains(src, "QuotaProvenance") {
		t.Errorf("provider_rate_limiter.go does not model QuotaLimitProvenance")
	}
	if strings.Contains(src, "rpd = 480") {
		t.Errorf("provider_rate_limiter.go still hardcodes Gemini free-tier rpd = 480 for all accounts")
	}
}

// H17: AI wire logger must default to metadata-only mode (never dumping raw prompt/secrets by default) and use restricted permissions.
func TestPhase5_H17_WireLoggerDefaultsToMetadataOnlyNoRawSecretLeak(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("TTG_AI_WIRE_LOG_MODE", "")
	secretPrompt := "SUPER_SECRET_USER_DOC_CONTENT_XYZ987654321 and private code func topSecret() {}"
	agent.LogAIWireTraffic(
		ws,
		"https://example.invalid/v1/chat/completions",
		"test-model",
		"sess_phase5_h17",
		map[string]any{"messages": []map[string]any{{"role": "user", "content": secretPrompt}}},
		&agent.ParsedModelOutput{
			ContentText: "PRIVATE_MODEL_REPLY_ABC123",
			Usage: &agent.ModelUsage{
				CorrelationID: "corr_phase5_h17",
			},
		},
		0.015,
		200,
		nil,
	)
	logPath := filepath.Join(ws, "ai_traffic.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("expected structured metadata wire log at %s: %v", logPath, err)
	}
	content := string(data)
	if strings.Contains(content, "SUPER_SECRET_USER_DOC_CONTENT_XYZ987654321") {
		t.Errorf("default wire logger leaked raw user prompt content into ai_traffic.log")
	}
	if strings.Contains(content, "PRIVATE_MODEL_REPLY_ABC123") {
		t.Errorf("default wire logger leaked raw model response body into ai_traffic.log")
	}
	if !strings.Contains(content, "corr_phase5_h17") {
		t.Errorf("expected structured metadata log to retain correlation_id")
	}
}

// H18: Workspace snapshot must record ExcludedPaths and terminal env sanitizer must strip host credentials.
func TestPhase5_H18_SnapshotCoverageAndTerminalEnvBoundary(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "node_modules", "pkg"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "node_modules", "pkg", "index.js"), []byte("module.exports = 1"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	snap := agent.CaptureWorkspaceSnapshot(ws, agent.WorkspaceSnapshotOptions{})
	raw, _ := json.Marshal(snap.Coverage)
	if !strings.Contains(string(raw), "node_modules") {
		t.Errorf("WorkspaceSnapshot Coverage does not record excluded path 'node_modules': %s", string(raw))
	}

	// Verify low_integrity_windows.go uses Job Object and strips host API keys from child env.
	liRaw, err := os.ReadFile(filepath.Join("internal", "capabilities", "tools", "terminal", "low_integrity_windows.go"))
	if err != nil {
		t.Fatalf("read low_integrity_windows.go: %v", err)
	}
	liSrc := string(liRaw)
	if !strings.Contains(liSrc, "SanitizeChildProcessEnv") {
		t.Errorf("low_integrity_windows.go does not sanitize child process environment credentials")
	}
	if !strings.Contains(liSrc, "CreateJobObject") {
		t.Errorf("low_integrity_windows.go does not bind child process tree to a Windows Job Object")
	}
}

// Section 14 Mandatory Runtime & Holdout Scenarios + 12-Combination Prompt/Wire Exporter
func TestPhase5_Section14_RuntimeInvariantsAndHoldouts(t *testing.T) {
	// 1. Quota provenance distinguishes conservative default vs configured vs unknown (no fake Gemini RPD=480 block).
	t.Setenv("TTG_PROVIDER_RPD", "")
	t.Setenv("TTG_PROVIDER_TPM", "")
	geminiSnap := agent.InspectProviderQuotaLimits("https://generativelanguage.googleapis.com/v1beta/openai/chat/completions")
	if geminiSnap.RPD != 0 || geminiSnap.RPDProvenance != agent.QuotaProvenanceUnknown {
		t.Errorf("expected unconfigured Gemini RPD=0 (UNKNOWN_QUOTA), got rpd=%d prov=%s", geminiSnap.RPD, geminiSnap.RPDProvenance)
	}
	if geminiSnap.TPMProvenance != agent.QuotaProvenanceConservativeDefault {
		t.Errorf("expected conservative default TPM provenance, got %s", geminiSnap.TPMProvenance)
	}
	t.Setenv("TTG_PROVIDER_RPD", "1000")
	cfgSnap := agent.InspectProviderQuotaLimits("https://generativelanguage.googleapis.com/v1beta/openai/chat/completions")
	if cfgSnap.RPD != 1000 || cfgSnap.RPDProvenance != agent.QuotaProvenanceConfigured {
		t.Errorf("expected configured RPD=1000 (CONFIGURED_LIMIT), got rpd=%d prov=%s", cfgSnap.RPD, cfgSnap.RPDProvenance)
	}

	// 2. Structured memory quality metadata rejects unverified model-inferred candidates without evidence,
	//    and accepts user-approved or evidence-backed durable lessons.
	if ok, _ := tfContext.EvaluateMemoryCandidateQuality("prefer tabs", tfContext.MemoryQualityMetadata{
		Provenance:         "model_inferred",
		Scope:              "project",
		VerificationStatus: "UNVERIFIED",
		UserApproved:       false,
	}); ok {
		t.Errorf("expected unverified model_inferred memory candidate without evidence to be rejected")
	}
	if ok, reason := tfContext.EvaluateMemoryCandidateQuality("Use Go 1.24 table-driven tests", tfContext.MemoryQualityMetadata{
		Provenance:         "tool_verified",
		Scope:              "project",
		EvidenceRefs:       []string{"go.mod"},
		VerificationStatus: "VERIFIED",
		UserApproved:       true,
	}); !ok {
		t.Errorf("expected verified memory candidate to be accepted, got %s", reason)
	}

	// 3. Desktop InspectControl does not claim Installed=true when agent-desktop binary is absent.
	health := desktopTool.InspectControl(nil)
	if health.Version == "native-mcp" {
		t.Errorf("InspectControl still reports fake version 'native-mcp'")
	}

	// 4. Terminal child environment sanitizer strips API keys, tokens, and TTG/Telegram secrets.
	sanitized := termTool.SanitizeChildProcessEnv([]string{
		"PATH=C:\\Windows\\System32",
		"OPENAI_API_KEY=sk-secret-123",
		"TELEGRAM_BOT_TOKEN=12345:ABC",
		"TTGIDE_SECRET=xyz",
		"GITHUB_TOKEN=ghp_12345678901234567890",
		"SAFE_VAR=hello",
	})
	joined := strings.Join(sanitized, "\n")
	for _, leaked := range []string{"OPENAI_API_KEY", "TELEGRAM_BOT_TOKEN", "TTGIDE_SECRET", "GITHUB_TOKEN"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("SanitizeChildProcessEnv failed to strip %s", leaked)
		}
	}
	if !strings.Contains(joined, "SAFE_VAR=hello") {
		t.Errorf("SanitizeChildProcessEnv stripped benign env var SAFE_VAR")
	}

	// 5. XLSX >26 columns & multi-page PDF validation.
	tmp := t.TempDir()
	cm := capabilities.NewManager()
	fsTool.RegisterFSTools(cm, tmp)
	var cols []string
	for i := 0; i < 30; i++ {
		cols = append(cols, "c")
	}
	xlsxPath := filepath.Join(tmp, "wide.xlsx")
	if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": xlsxPath, "content": strings.Join(cols, ",") + "\n" + strings.Join(cols, ",")}); err != nil {
		t.Fatalf("write_file 30-col xlsx failed: %v", err)
	}
	if err := fsTool.ValidateDeliverableFile(xlsxPath); err != nil {
		t.Errorf("30-col xlsx failed deliverable validation: %v", err)
	}
	var manyLines []string
	for i := 0; i < 65; i++ {
		manyLines = append(manyLines, "Line content for multi-page PDF test")
	}
	pdfPath := filepath.Join(tmp, "multi.pdf")
	if _, err := cm.Execute(context.Background(), "write_file", map[string]any{"path": pdfPath, "content": strings.Join(manyLines, "\n")}); err != nil {
		t.Fatalf("write_file multi-page pdf failed: %v", err)
	}
	if err := fsTool.ValidateDeliverableFile(pdfPath); err != nil {
		t.Errorf("multi-page pdf failed deliverable validation: %v", err)
	}
	pdfRaw, _ := os.ReadFile(pdfPath)
	if !strings.Contains(string(pdfRaw), "/Count 2") {
		t.Errorf("expected 65-line PDF to produce 2 pages (/Count 2), got single-page truncation")
	}

	// 6. Schedule verification fails closed without structured host ScheduleEvidence readback.
	schedCall := agent.ToolCall{
		ID:        "tc_sched_fake",
		Name:      "schedule",
		Arguments: map[string]any{"Action": "create", "CronExpression": "0 7 * * *", "Prompt": "Daily check"},
		Result:    "Recurring schedule created (ID: cron_fake_123)",
		IsError:   false,
	}
	rec := agent.BuildExecutionReceipt(schedCall, cm)
	if rec.Verified {
		t.Errorf("schedule receipt was marked verified from prose alone without host ScheduleEvidence readback")
	}

	// 7. Parent-child ActionScope intersection never expands parent capabilities.
	parentScope := agent.NewActionScope("parent_readonly", []agent.EffectKind{agent.EffectRead}, nil, tmp)
	childProposed := agent.NewActionScope("child_write", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSchedule}, nil, tmp)
	effectiveChild := agent.IntersectChildActionScope(parentScope, childProposed, "child_task")
	if effectiveChild.HasCapability(agent.CapProjectWrite) || effectiveChild.HasCapability(agent.CapCommandExec) {
		t.Errorf("child scope expanded beyond parent read-only scope: %+v", effectiveChild)
	}
}

// Section 13: Export redacted System Prompts & wire payload samples for all 12 role × profile × transport combinations.
func TestPhase5_Export12PromptCombinations(t *testing.T) {
	exportDir := strings.TrimSpace(os.Getenv("TTG_PHASE5_EXPORT_PROMPTS_DIR"))
	roles := []agent.PromptAgentRole{agent.PromptRoleAssistant, agent.PromptRoleCodingAgent, agent.PromptRoleSubagent}
	profiles := []string{"full", "compact"}
	transports := []struct {
		name string
		ertb bool
	}{
		{name: "native", ertb: false},
		{name: "ertb", ertb: true},
	}

	type benchEntry struct {
		Role       string `json:"role"`
		Profile    string `json:"profile"`
		Transport  string `json:"transport"`
		Bytes      int    `json:"bytes"`
		EstTokens  int    `json:"estimated_tokens"`
		HasERTBLek bool   `json:"has_ertb_leak_in_native"`
	}
	var bench []benchEntry

	scope := agent.NewActionScope("trusted_readonly", []agent.EffectKind{agent.EffectRead}, nil, "/workspace/demo")
	for _, role := range roles {
		for _, prof := range profiles {
			for _, tr := range transports {
				sysPrompt := agent.ComposeUnifiedSystemPrompt(agent.PromptComposeInput{
					Role:                 role,
					Profile:              prof,
					TransportERTB:        tr.ertb,
					PermissionMode:       "ask",
					WorkspaceRoot:        "/workspace/demo",
					ActiveScope:          scope,
					HostCeiling:          scope,
					HasExplicitTaskScope: true,
					Contract:             agent.CompletionContract{Outcome: "Inspect main.go and summarize architecture"},
					CapabilitySummary:    "Core read tools available; deferred tools discoverable via tool_search.",
					ExtraTurnContext:     asstPrompt.BuildTurnSystemPromptForProfile(prof, "", "", time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)),
				})
				if strings.TrimSpace(sysPrompt) == "" {
					t.Fatalf("empty system prompt for %s/%s/%s", role, prof, tr.name)
				}
				ertbLeak := !tr.ertb && (strings.Contains(sysPrompt, "!call ") || strings.Contains(sysPrompt, "!patch"))
				if ertbLeak {
					t.Errorf("native prompt for %s/%s leaked ERTB directives", role, prof)
				}
				entry := benchEntry{
					Role:       string(role),
					Profile:    prof,
					Transport:  tr.name,
					Bytes:      len(sysPrompt),
					EstTokens:  (len(sysPrompt) + 3) / 4,
					HasERTBLek: ertbLeak,
				}
				bench = append(bench, entry)
				if exportDir != "" {
					_ = os.MkdirAll(exportDir, 0755)
					fname := filepath.Join(exportDir, string(role)+"_"+prof+"_"+tr.name+".json")
					wireSample := map[string]any{
						"combination": entry,
						"wire_payload_redacted": map[string]any{
							"model": "redacted-model",
							"messages": []map[string]any{
								{"role": "system", "content": sysPrompt},
								{"role": "user", "content": "Inspect main.go and summarize architecture."},
							},
						},
					}
					if raw, err := json.MarshalIndent(wireSample, "", "  "); err == nil {
						_ = os.WriteFile(fname, raw, 0644)
					}
				}
			}
		}
	}
	if len(bench) != 12 {
		t.Fatalf("expected 12 prompt combinations, got %d", len(bench))
	}
	if exportDir != "" {
		if raw, err := json.MarshalIndent(map[string]any{"combinations": bench}, "", "  "); err == nil {
			_ = os.WriteFile(filepath.Join(filepath.Dir(exportDir), "PROMPT_BENCHMARK.json"), raw, 0644)
		}
	}
}

// =============================================================================
// PHASE 05.1 CORRECTNESS GATE TESTS (TASKS 1–4)
// =============================================================================

func TestPhase5_1_Task1_ChildCompletionCorrectness(t *testing.T) {
	ws := t.TempDir()
	targetFile := filepath.Join(ws, "calc.go")
	_ = os.WriteFile(targetFile, []byte("package calc\nfunc Add(a, b int) int { return a + b }\n"), 0644)
	postHash, err := capabilities.FileVersion(targetFile)
	if err != nil {
		t.Fatalf("FileVersion: %v", err)
	}

	// 1. Child only calls read_file in a mutation contract -> must NOT be SUCCEEDED.
	mutReadOnlyPlan := &agent.Plan{
		ID:            "p51_mut_ro",
		Goal:          "Fix calc.go",
		Answer:        "Inspected calc.go",
		TaskCompleted: true,
		CompletionContract: &agent.CompletionContract{
			Outcome:               "Fix calc.go",
			Expectation:           agent.ExpectationStateChange,
			RequiresAction:        true,
			RequiresStateMutation: true,
			TargetFiles:           []string{"calc.go"},
		},
		ToolCalls: []agent.ToolCall{{
			ID:        "tc_r1",
			Name:      "read_file",
			Arguments: map[string]any{"path": targetFile},
			Result:    "package calc...",
			Receipt: &agent.ExecutionReceipt{
				CanonicalID:     "read_file",
				SessionID:       "child_1",
				Effects:         []agent.EffectKind{agent.EffectRead},
				CanonicalTarget: targetFile,
				Success:         true,
				Verified:        true,
			},
		}},
	}
	if state, _ := evaluateChildCompletion("Fix calc.go", mutReadOnlyPlan, nil, mutReadOnlyPlan.Answer); state == "SUCCEEDED" {
		t.Errorf("mutation contract with read_file only must NOT be SUCCEEDED, got %s", state)
	}

	// 2. Child only calls read_file in an inspection contract -> SUCCEEDED.
	inspPlan := &agent.Plan{
		ID:            "p51_insp",
		Goal:          "Review calc.go",
		Answer:        "calc.go implements Add(a, b) cleanly.",
		TaskCompleted: true,
		CompletionContract: &agent.CompletionContract{
			Outcome:        "Review calc.go",
			Expectation:    agent.ExpectationInspectionReport,
			RequiresAction: true,
		},
		ToolCalls: mutReadOnlyPlan.ToolCalls,
	}
	if state, _ := evaluateChildCompletion("Review calc.go", inspPlan, nil, inspPlan.Answer); state != "SUCCEEDED" {
		t.Errorf("inspection contract with verified read_file should be SUCCEEDED, got %s", state)
	}

	// 3. echo "test passed" must NOT be treated as TestsVerified.
	exitZero := 0
	echoPlan := &agent.Plan{
		ID:            "p51_echo",
		Goal:          "Verify calc.go",
		Answer:        "Done",
		TaskCompleted: true,
		CompletionContract: &agent.CompletionContract{
			Outcome:     "Verify calc.go",
			Expectation: agent.ExpectationInspectionReport,
			GateCommand: "go test ./...",
		},
		ToolCalls: []agent.ToolCall{{
			ID:        "tc_echo",
			Name:      "run_command",
			Arguments: map[string]any{"command": `echo "test passed"`},
			Result:    "test passed",
			Receipt: &agent.ExecutionReceipt{
				CanonicalID: "run_command",
				SessionID:   "child_echo",
				Success:     true,
				Verified:    true,
				Evidence:    []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, ExitCode: &exitZero}},
			},
		}},
	}
	_, echoEv := evaluateChildCompletion("Verify calc.go", echoPlan, nil, echoPlan.Answer)
	if echoEv.TestsVerified {
		t.Errorf(`echo "test passed" must NEVER set TestsVerified=true`)
	}

	// 4. Artifact missing receipt or postimage hash (or bare plan.Artifacts) must NOT be verified.
	unverifiedArtPlan := &agent.Plan{
		ID:            "p51_unver_art",
		Goal:          "Edit calc.go",
		Answer:        "Edited calc.go",
		TaskCompleted: true,
		Artifacts:     []string{targetFile},
		CompletionContract: &agent.CompletionContract{
			Outcome:               "Edit calc.go",
			Expectation:           agent.ExpectationStateChange,
			RequiresAction:        true,
			RequiresStateMutation: true,
		},
		ToolCalls: []agent.ToolCall{{
			ID:        "tc_w_no_hash",
			Name:      "write_file",
			Arguments: map[string]any{"path": targetFile},
			Result:    "ok",
			Receipt: &agent.ExecutionReceipt{
				CanonicalID:     "write_file",
				SessionID:       "child_nohash",
				Effects:         []agent.EffectKind{agent.EffectFileWrite},
				CanonicalTarget: targetFile,
				PostimageSHA256: "", // missing hash!
				Success:         true,
				Verified:        true,
			},
		}},
	}
	stUnver, evUnver := evaluateChildCompletion("Edit calc.go", unverifiedArtPlan, nil, unverifiedArtPlan.Answer)
	if evUnver.ArtifactsVerified || stUnver == "SUCCEEDED" {
		t.Errorf("artifact missing postimage hash must NOT be verified/SUCCEEDED: state=%s ev=%+v", stUnver, evUnver)
	}

	// 5. Child edits exact file with verified receipt + runs registered GateCommand with exit 0 -> SUCCEEDED.
	validEditPlan := &agent.Plan{
		ID:            "p51_valid_edit",
		Goal:          "Fix calc.go",
		Answer:        "Updated calc.go and ran go test ./...",
		TaskCompleted: true,
		CompletionContract: &agent.CompletionContract{
			Outcome:               "Fix calc.go",
			Expectation:           agent.ExpectationStateChange,
			RequiresAction:        true,
			RequiresStateMutation: true,
			TargetFiles:           []string{"calc.go"},
			GateCommand:           "go test ./...",
		},
		ToolCalls: []agent.ToolCall{
			{
				ID:        "tc_w_ok",
				Name:      "edit_file",
				Arguments: map[string]any{"path": targetFile},
				Result:    "edited",
				Receipt: &agent.ExecutionReceipt{
					CanonicalID:     "edit_file",
					SessionID:       "child_ok",
					Effects:         []agent.EffectKind{agent.EffectFileWrite},
					CanonicalTarget: targetFile,
					PostimageSHA256: postHash,
					Success:         true,
					Verified:        true,
				},
			},
			{
				ID:        "tc_test_ok",
				Name:      "run_command",
				Arguments: map[string]any{"command": "go test ./..."},
				Result:    "ok calc 0.01s",
				Receipt: &agent.ExecutionReceipt{
					CanonicalID: "run_command",
					SessionID:   "child_ok",
					Success:     true,
					Verified:    true,
					Evidence:    []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, ExitCode: &exitZero}},
				},
			},
		},
	}
	stOK, evOK := evaluateChildCompletion("Fix calc.go", validEditPlan, nil, validEditPlan.Answer)
	if stOK != "SUCCEEDED" || !evOK.ArtifactsVerified || !evOK.TestsVerified {
		t.Errorf("expected valid child edit+oracle to SUCCEED with verified artifacts and tests, got state=%s ev=%+v", stOK, evOK)
	}
}

func TestPhase5_1_Task2_VerdictOwnershipAndScopeInsufficiency(t *testing.T) {
	ws := t.TempDir()
	// 1. Having GateCommand in contract without running it must NOT claim SemanticQualityHostOracle.
	readScope := agent.NewActionScope("readonly", []agent.EffectKind{agent.EffectRead}, nil, ws)
	contractWithGate := agent.CompletionContract{
		Outcome:        "Verify build",
		RequiresAction: false,
		GateCommand:    "go test ./...",
	}
	verdict := agent.EvaluateCompletionVerdict(contractWithGate, readScope, nil, "Checked code.")
	if verdict.SemanticQuality == agent.SemanticQualityHostOracle {
		t.Errorf("unexecuted GateCommand must NOT produce SemanticQualityHostOracle, got %+v", verdict)
	}

	// 2. Mutation contract under read-only ActionScope must fail with REJECTED_SCOPE_INSUFFICIENT_FOR_REQUIRED_EFFECT.
	mutContract := agent.CompletionContract{
		Outcome:               "Modify main.go",
		Expectation:           agent.ExpectationStateChange,
		RequiresAction:        true,
		RequiresStateMutation: true,
	}
	readReceipt := agent.ExecutionReceipt{
		CanonicalID:     "read_file",
		SessionID:       "s_ro",
		Effects:         []agent.EffectKind{agent.EffectRead},
		CanonicalTarget: filepath.Join(ws, "main.go"),
		Success:         true,
		Verified:        true,
	}
	mutVerdict := agent.EvaluateCompletionVerdict(mutContract, readScope, []agent.ExecutionReceipt{readReceipt}, "Could not edit.")
	if mutVerdict.Accepted || !strings.Contains(mutVerdict.Reason, "REJECTED_SCOPE_INSUFFICIENT_FOR_REQUIRED_EFFECT") {
		t.Errorf("expected REJECTED_SCOPE_INSUFFICIENT_FOR_REQUIRED_EFFECT when scope lacks write cap, got %+v", mutVerdict)
	}
}

func TestPhase5_1_Task3_CapabilityTruthNoFakeReady(t *testing.T) {
	ws := t.TempDir()
	cm := capabilities.NewManager()
	fsTool.RegisterFSTools(cm, ws)
	desktopTool.RegisterDesktopTools(cm, ws)
	webTool.RegisterWebTools(cm, ws)
	rt := agent.NewAgentRuntime(nil, cm, nil, nil)
	scope := agent.NewActionScope("full", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem, agent.EffectExternal}, nil, ws)
	entries := rt.InspectCapabilityTruth(agent.AgentRuntimeConfig{}, scope)
	for _, e := range entries {
		switch e.Tool {
		case "desktop_control", "browser_control", "search_web":
			if e.PrimaryState == agent.CapStateReady {
				t.Errorf("unprobed backend tool %q must NOT report PrimaryState=READY, got %+v", e.Tool, e)
			}
		}
	}
}

// Capture the native IDE wire for each role and profile, including installations
// that still have a stored ERTB transport preference.
func TestPhase5_1_Task4_RealHTTPWirePayloadCapture_12Combinations(t *testing.T) {
	captureDir := strings.TrimSpace(os.Getenv("TTG_PHASE5_1_CAPTURE_DIR"))
	roles := []string{"assistant", "coding_agent", "subagent"}
	profiles := []string{"full", "compact"}
	transports := []string{"native", "ertb"}

	capturedCount := 0
	for _, role := range roles {
		for _, profile := range profiles {
			for _, transport := range transports {
				ws := t.TempDir()
				_ = os.WriteFile(filepath.Join(ws, "demo.go"), []byte("package demo\n"), 0644)

				var mu sync.Mutex
				var rawBody []byte
				var parentRequests int
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					if isBackgroundReviewReq(string(body)) {
						replyEmptyReviewSSE(w)
						return
					}
					worker := strings.Contains(string(body), "specialized subagent of TTG IDE")
					mu.Lock()
					step := 0
					if role == "subagent" && !worker {
						parentRequests++
						step = parentRequests
					}
					if len(rawBody) == 0 && (role != "subagent" || worker) {
						rawBody = body
					}
					mu.Unlock()
					switch step {
					case 1:
						writeSSENativeToolCallWithContract(w, `{"expectation":"inspection_report","capabilities":["project_read"]}`,
							"wire_describe", "tool_describe", map[string]any{"names": []string{"spawn_subagent"}})
						return
					case 2:
						writeSSENativeToolCall(w, "wire_worker", "spawn_subagent", map[string]any{"task": "Explain mutex in Go"})
						return
					}
					writeP4SSEText(w, `<turn_contract>{"expectation":"direct_answer","capabilities":["project_read"]}</turn_contract>`+"\nDirect answer from scripted local server.")
				}))

				transportVal := "native"
				if transport == "ertb" {
					transportVal = "text"
				}
				app := bootScriptedHardeningApp(t, ws, srv.URL+"/v1", transportVal, "full")
				_ = app.SaveSetting("assistant_prompt_profile", profile)
				rt := app.currentAgentRuntime()
				cfg := rt.GetConfig()
				cfg.AssistantPromptProfile = profile
				cfg.ERTBToolTransport = transportVal
				rt.SetConfig(cfg)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)

				var runErr error
				id := role + "_wire_" + profile + "_" + transport
				switch role {
				case "assistant":
					_, runErr = app.assistant().execute(ctx, "asst_"+id, "What is a mutex in Go?", nil)
				default:
					mustNoErr(t, "save wire session", app.SaveSession(id, "Native wire capture"))
					_, runErr = app.nativeSession(ctx, app.currentWorkspaceGeneration(), ws, rt, id, "", "What is a mutex in Go?", "", nil, cfg)
				}

				cancel()
				app.shutdown(context.Background())
				srv.Close()
				if runErr != nil {
					t.Errorf("native request failed for %s/%s/%s: %v", role, profile, transport, runErr)
					continue
				}

				mu.Lock()
				captured := rawBody
				mu.Unlock()
				if len(captured) == 0 {
					t.Errorf("failed to capture real HTTP wire body for %s/%s/%s", role, profile, transport)
					continue
				}
				var parsed map[string]any
				if err := json.Unmarshal(captured, &parsed); err != nil {
					t.Errorf("captured wire body for %s/%s/%s is not valid JSON: %v", role, profile, transport, err)
					continue
				}
				if _, hasMsgs := parsed["messages"]; !hasMsgs {
					t.Errorf("captured wire body for %s/%s/%s missing 'messages' field", role, profile, transport)
					continue
				}
				capturedCount++
				if captureDir != "" {
					_ = os.MkdirAll(captureDir, 0755)
					outObj := map[string]any{
						"capture_kind":      "REAL_HTTP_WIRE_CAPTURE",
						"role":              role,
						"profile":           profile,
						"stored_preference": transport,
						"transport":         "native",
						"http_request":      parsed,
					}
					if pretty, err := json.MarshalIndent(outObj, "", "  "); err == nil {
						_ = os.WriteFile(filepath.Join(captureDir, role+"_"+profile+"_"+transport+".json"), pretty, 0644)
					}
				}
			}
		}
	}
	if capturedCount != 12 {
		t.Fatalf("expected 12 real HTTP wire captures, got %d", capturedCount)
	}
}

// =============================================================================
// PHASE 05.2 MINIMAL COMPLETION CORRECTNESS GATE TESTS (TASKS 1–3)
// =============================================================================

func TestPhase5_2_Task1_CanonicalTargetIdentity(t *testing.T) {
	ws := t.TempDir()
	otherWS := t.TempDir()
	frontDir := filepath.Join(ws, "frontend")
	backDir := filepath.Join(ws, "backend")
	scratchDir := filepath.Join(ws, ".ttgide", "assistant", "workspace", "sessions", "s1")
	_ = os.MkdirAll(frontDir, 0755)
	_ = os.MkdirAll(backDir, 0755)
	_ = os.MkdirAll(scratchDir, 0755)
	_ = os.MkdirAll(filepath.Join(otherWS, "frontend"), 0755)

	frontFile := filepath.Join(frontDir, "config.go")
	backFile := filepath.Join(backDir, "config.go")
	otherFile := filepath.Join(otherWS, "frontend", "config.go")
	scratchFile := filepath.Join(scratchDir, "config.go")
	_ = os.WriteFile(frontFile, []byte("package frontend\n"), 0644)
	_ = os.WriteFile(backFile, []byte("package backend\n"), 0644)
	_ = os.WriteFile(otherFile, []byte("package other\n"), 0644)
	_ = os.WriteFile(scratchFile, []byte("package scratch\n"), 0644)

	frontHash, _ := capabilities.FileVersion(frontFile)
	backHash, _ := capabilities.FileVersion(backFile)
	otherHash, _ := capabilities.FileVersion(otherFile)
	scratchHash, _ := capabilities.FileVersion(scratchFile)

	scope := agent.NewActionScope("full", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite}, nil, ws)
	contract := agent.CompletionContract{
		Outcome:               "Edit frontend/config.go",
		Expectation:           agent.ExpectationStateChange,
		RequiresAction:        true,
		RequiresStateMutation: true,
		TargetFiles:           []string{"frontend/config.go"},
		RequiredCapabilities:  []agent.ActionCapability{agent.CapProjectWrite},
	}

	// 1. Same basename in different directory (backend/config.go != frontend/config.go) must be REJECTED.
	backRec := agent.ExecutionReceipt{
		CanonicalID:     "edit_file",
		SessionID:       "s1",
		WorkspaceRoot:   ws,
		Effects:         []agent.EffectKind{agent.EffectFileWrite},
		TargetObject:    backFile,
		CanonicalTarget: backFile,
		PostimageSHA256: backHash,
		Success:         true,
		Verified:        true,
	}
	if v := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{backRec}, "Edited backend/config.go"); v.Accepted {
		t.Errorf("backend/config.go falsely matched target frontend/config.go via basename fallback: %+v", v)
	}

	// 2. Same relative path in foreign workspace must be REJECTED.
	otherRec := agent.ExecutionReceipt{
		CanonicalID:     "edit_file",
		SessionID:       "s1",
		WorkspaceRoot:   otherWS,
		Effects:         []agent.EffectKind{agent.EffectFileWrite},
		TargetObject:    otherFile,
		CanonicalTarget: otherFile,
		PostimageSHA256: otherHash,
		Success:         true,
		Verified:        true,
	}
	if v := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{otherRec}, "Edited other ws"); v.Accepted {
		t.Errorf("foreign workspace frontend/config.go falsely accepted: %+v", v)
	}

	// 3. Scratch file with same basename must NOT satisfy project target frontend/config.go.
	scratchRec := agent.ExecutionReceipt{
		CanonicalID:     "write_file",
		SessionID:       "s1",
		WorkspaceRoot:   ws,
		Effects:         []agent.EffectKind{agent.EffectFileWrite},
		TargetObject:    scratchFile,
		CanonicalTarget: scratchFile,
		PostimageSHA256: scratchHash,
		Success:         true,
		Verified:        true,
	}
	if v := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{scratchRec}, "Wrote scratch config.go"); v.Accepted {
		t.Errorf("scratch config.go falsely satisfied project target frontend/config.go: %+v", v)
	}

	// 4. Valid canonical alias (e.g. ./frontend/../frontend/config.go) MUST match.
	aliasPath := filepath.Join(ws, "frontend", "..", "frontend", "config.go")
	frontRec := agent.ExecutionReceipt{
		CanonicalID:     "edit_file",
		SessionID:       "s1",
		WorkspaceRoot:   ws,
		Effects:         []agent.EffectKind{agent.EffectFileWrite},
		TargetObject:    aliasPath,
		CanonicalTarget: capabilities.CanonicalFileTarget(aliasPath),
		PostimageSHA256: frontHash,
		Success:         true,
		Verified:        true,
	}
	if v := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{frontRec}, "Edited frontend/config.go"); !v.Accepted {
		t.Errorf("valid canonical alias for frontend/config.go was rejected: %+v", v)
	}

	// 5. Multiple mandatory TargetFiles: editing only 1 of 2 must NOT satisfy completion.
	multiContract := contract
	multiContract.TargetFiles = []string{"frontend/config.go", "backend/config.go"}
	if v := agent.EvaluateCompletionVerdict(multiContract, scope, []agent.ExecutionReceipt{frontRec}, "Edited one file"); v.Accepted {
		t.Errorf("editing only 1 of 2 mandatory target files falsely accepted: %+v", v)
	}
	if v := agent.EvaluateCompletionVerdict(multiContract, scope, []agent.ExecutionReceipt{frontRec, backRec}, "Edited both files"); !v.Accepted {
		t.Errorf("editing both mandatory target files was rejected: %+v", v)
	}
}

func TestPhase5_2_Task2_MandatoryOracleVerification(t *testing.T) {
	ws := t.TempDir()
	mainFile := filepath.Join(ws, "main.go")
	_ = os.WriteFile(mainFile, []byte("package main\n"), 0644)
	mainHash, _ := capabilities.FileVersion(mainFile)

	scope := agent.NewActionScope("full", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
	scope.ExpectedFileSHA256 = map[string]string{mainFile: mainHash}

	contract := agent.CompletionContract{
		Outcome:               "Edit main.go and pass go test ./...",
		Expectation:           agent.ExpectationStateChange,
		RequiresAction:        true,
		RequiresStateMutation: true,
		TargetFiles:           []string{"main.go"},
		GateCommand:           "go test ./...",
	}
	writeRec := agent.ExecutionReceipt{
		CanonicalID:     "edit_file",
		SessionID:       "s2",
		WorkspaceRoot:   ws,
		Effects:         []agent.EffectKind{agent.EffectFileWrite},
		TargetObject:    mainFile,
		CanonicalTarget: mainFile,
		PostimageSHA256: mainHash,
		Success:         true,
		Verified:        true,
	}

	// 1. Contract with GateCommand="go test ./..." and ONLY a file-write receipt (no command receipt)
	//    must NOT be accepted and must NEVER report SemanticQualityHostOracle!
	vNoGate := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{writeRec}, "Edited main.go")
	if vNoGate.Accepted || vNoGate.SemanticQuality == agent.SemanticQualityHostOracle {
		t.Errorf("mandatory GateCommand without command receipt was falsely accepted/host-oracle verified: %+v", vNoGate)
	}

	// 2. Gate ran BEFORE the final mutation (stale gate order) must be REJECTED.
	exitZero := 0
	gateRec := agent.ExecutionReceipt{
		CanonicalID:   "run_command",
		SessionID:     "s2",
		WorkspaceRoot: ws,
		Effects:       []agent.EffectKind{agent.EffectSystem},
		Arguments:     map[string]any{"command": "go test ./..."},
		Success:       true,
		Verified:      true,
		Evidence:      []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, ExitCode: &exitZero}},
	}
	vStaleGate := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{gateRec, writeRec}, "Ran tests then edited")
	if vStaleGate.Accepted || vStaleGate.SemanticQuality == agent.SemanticQualityHostOracle {
		t.Errorf("gate executed BEFORE last file mutation must be rejected as stale: %+v", vStaleGate)
	}

	// 3. Gate with wrong case arguments (e.g. "go test ./SRC" vs "go test ./src") must NOT match via EqualFold.
	caseContract := contract
	caseContract.GateCommand = "go test ./src"
	wrongCaseGate := gateRec
	wrongCaseGate.Arguments = map[string]any{"command": "go test ./SRC"}
	if vCase := agent.EvaluateCompletionVerdict(caseContract, scope, []agent.ExecutionReceipt{writeRec, wrongCaseGate}, "Done"); vCase.Accepted {
		t.Errorf("case-mismatched gate command arguments falsely matched via EqualFold: %+v", vCase)
	}

	// 4. Write followed by matching gate with ProcessEvidence exit 0 -> ACCEPTED + SemanticQualityHostOracle.
	vOK := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{writeRec, gateRec}, "Edited main.go and verified go test ./...")
	if !vOK.Accepted || vOK.SemanticQuality != agent.SemanticQualityHostOracle {
		t.Errorf("expected valid write + post-mutation gate exit 0 to PASS as host oracle, got %+v", vOK)
	}
}

func TestPhase5_2_Task3_ChildAndDelegationCompletion(t *testing.T) {
	ws := t.TempDir()
	scope := agent.NewActionScope("full", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
	if scope.Capabilities == nil {
		scope.Capabilities = map[agent.ActionCapability]bool{}
	}
	scope.Capabilities[agent.CapAgentDelegation] = true

	// 1. Bare ide_control(action="run_task") without delegated_artifacts must NOT satisfy project modification even when TargetFiles is empty!
	projContract := agent.CompletionContract{
		Outcome:               "Modify project code",
		Expectation:           agent.ExpectationStateChange,
		RequiresAction:        true,
		RequiresStateMutation: true,
		RequiredCapabilities:  []agent.ActionCapability{agent.CapProjectWrite},
	}
	bareDelegRec := agent.ExecutionReceipt{
		CanonicalID:   "ide_control",
		SessionID:     "s3",
		WorkspaceRoot: ws,
		Effects:       []agent.EffectKind{agent.EffectSystem},
		Arguments:     map[string]any{"action": "run_task", "goal": "Fix bug"},
		Success:       true,
		Verified:      true,
		Metadata:      map[string]string{}, // NO delegated_artifacts!
	}
	if v := agent.EvaluateCompletionVerdict(projContract, scope, []agent.ExecutionReceipt{bareDelegRec}, "Delegated"); v.Accepted {
		t.Errorf("bare ide_control run_task without delegated_artifacts falsely satisfied project modification: %+v", v)
	}

	// 2. Delegation-only contract (CapAgentDelegation without CapProjectWrite) IS satisfied by verified ide_control run_task.
	delegOnlyContract := agent.CompletionContract{
		Outcome:               "Delegate review to IDE",
		Expectation:           agent.ExpectationStateChange,
		RequiresAction:        true,
		RequiresStateMutation: true,
		RequiredCapabilities:  []agent.ActionCapability{agent.CapAgentDelegation},
	}
	if v := agent.EvaluateCompletionVerdict(delegOnlyContract, scope, []agent.ExecutionReceipt{bareDelegRec}, "Delegated review"); !v.Accepted {
		t.Errorf("delegation-only contract should be satisfied by verified ide_control run_task, got %+v", v)
	}

	// 3. contractRequiresProjectEdit must NOT require project file edits for desktop control, schedule, or scratch deliverable contracts.
	desktopPlan := &agent.Plan{
		ID:            "p52_desktop",
		Goal:          "Open Calculator",
		Answer:        "Opened Calculator",
		TaskCompleted: true,
		CompletionContract: &agent.CompletionContract{
			Outcome:               "Open Calculator",
			Expectation:           agent.ExpectationStateChange,
			RequiresAction:        true,
			RequiresStateMutation: true,
			RequiredCapabilities:  []agent.ActionCapability{agent.CapDesktopControl},
		},
	}
	if st, ev := evaluateChildCompletion("Open Calculator", desktopPlan, nil, desktopPlan.Answer); st != "SUCCEEDED" || ev.GoalRequiresEdit {
		t.Errorf("desktop control ExpectationStateChange must NOT require project edit: state=%s ev=%+v", st, ev)
	}

	docPlan := &agent.Plan{
		ID:            "p52_doc",
		Goal:          "Create summary.docx in scratch",
		Answer:        "Created summary.docx",
		TaskCompleted: true,
		CompletionContract: &agent.CompletionContract{
			Outcome:                     "Create summary.docx",
			Expectation:                 agent.ExpectationDeliverableArtifact,
			RequiresAction:              true,
			RequiresDeliverableArtifact: true,
			RequiredCapabilities:        []agent.ActionCapability{agent.CapScratchWrite},
		},
	}
	if st, ev := evaluateChildCompletion("Create summary.docx", docPlan, nil, docPlan.Answer); st != "SUCCEEDED" || ev.GoalRequiresEdit {
		t.Errorf("scratch document contract must NOT require project edit: state=%s ev=%+v", st, ev)
	}
}
