package agent

import (
	"context"
	"strings"
	"testing"

	"ttgide/internal/capabilities"
)

func TestHarnessProfilePinsNativeAndScopesMinimal(t *testing.T) {
	t.Setenv("TTG_HARNESS_PROFILE", "lean")
	t.Setenv("ERTB_CANARY_ENABLED", "1")
	if p, err := ResolveHarnessProfile("", true); p != HarnessAssistant || err != nil {
		t.Fatalf("assistant selection: %q %v", p, err)
	}
	if p, err := ResolveHarnessProfile("", false); p != HarnessCoding || err != nil {
		t.Fatalf("coding selection: %q %v", p, err)
	}
	if p, err := ResolveHarnessProfile(HarnessLegacy, true); p != HarnessLegacy || err != nil {
		t.Fatalf("rollback: %q %v", p, err)
	}
	if _, err := ResolveHarnessProfile("unknown", false); err == nil {
		t.Fatal("unknown profile accepted")
	}
	cfg := DefaultAgentRuntimeConfig()
	cfg.HarnessProfile = HarnessMinimal
	cfg.ERTBCanaryEnabled = true
	if usesERTBTextTransport(cfg) || IsERTBCanaryEnabled(cfg) {
		t.Fatal("profile permitted experimental transport")
	}
	cm := capabilities.NewManager()
	var h AgentRuntime
	ctx := context.WithValue(context.Background(), harnessProfileContextKey{}, HarnessMinimal)
	for _, tool := range []string{"write_file", "run_command", "execute_code", "tool_describe", "spawn_subagent"} {
		err := h.preflightExecutionWithApprovalGate(ctx, "minimal", ToolCall{Name: tool}, cm, false, "")
		if err == nil || !strings.Contains(err.Error(), "HARNESS_PROFILE_TOOL_DISABLED") {
			t.Fatalf("%s denial: %v", tool, err)
		}
	}
}

func TestHarnessProfilePromptAndDisclosure(t *testing.T) {
	all := []map[string]any{}
	for _, name := range []string{"run_command", "read_file", "tool_search", "fetch_web_request", "edit_file", "tool_describe", "ask_question"} {
		all = append(all, map[string]any{"function": map[string]any{"name": name}})
	}
	check := func(profile HarnessProfile, want string) {
		var got []string
		for _, s := range profile.startupSchemas(all) {
			got = append(got, s["function"].(map[string]any)["name"].(string))
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("profile=%q got %v", profile, got)
		}
	}
	check(HarnessMinimal, "read_file,ask_question")
	check(HarnessAssistant, "read_file,tool_search,fetch_web_request,tool_describe,ask_question")
	check(HarnessCoding, "run_command,read_file,tool_search,edit_file,tool_describe,ask_question")
	check(HarnessResearch, "run_command,read_file,tool_search,fetch_web_request,edit_file,tool_describe,ask_question")
	in := PromptComposeInput{Profile: "full", Role: PromptRoleAssistant, DynamicContext: "workspace record", ExtraTurnContext: "clock value"}
	legacy := ProjectPrompt(in)
	in.HarnessProfile = HarnessAssistant
	lean := ProjectPrompt(in)
	in.ExtraTurnContext = "subsequent clock value"
	in.DynamicContext = "updated workspace information"
	next := ProjectPrompt(in)
	if len(lean.StableSystemPrefix) >= len(legacy.StableSystemPrefix) ||
		lean.CachePrefixSHA256 != next.CachePrefixSHA256 ||
		!strings.Contains(lean.DynamicTurnEnvelope, "clock value") ||
		!strings.Contains(lean.SystemMessageContent(), "workspace record") ||
		strings.Contains(lean.StableSystemPrefix, "clock value") {
		t.Fatalf("unexpected prefix or context: %+v", lean)
	}
	t.Logf("legacy_prefix_bytes=%d lean_prefix_bytes=%d", len(legacy.StableSystemPrefix), len(lean.StableSystemPrefix))
}

func TestHarnessProfileReadProjectionKeepsPairingAndEvidence(t *testing.T) {
	raw := strings.Repeat("local record;", 35)
	user := map[string]any{"role": "user", "content": "inspect"}
	result := func(id string) map[string]any {
		return map[string]any{"role": "tool", "tool_call_id": id, "content": raw}
	}
	h := &ContextHistory{messages: []map[string]any{result("old"), user, result("first"), result("again"), result("unknown")}}
	r := []ExecutionReceipt{}
	for _, id := range []string{"old", "first", "again"} {
		r = append(r, ExecutionReceipt{CallID: id, Success: true, Verified: true, Effects: []EffectKind{EffectRead}})
	}
	view := projectRepeatedReadResults(h, r, user)
	if view.messages[0]["content"] != raw || view.messages[2]["content"] != raw ||
		!strings.Contains(view.messages[3]["content"].(string), "first") || view.messages[3]["tool_call_id"] != "again" ||
		view.messages[4]["content"] != raw || h.messages[3]["content"] != raw {
		t.Fatalf("request projection changed correlation or durable evidence: %+v", view.messages)
	}
}

func BenchmarkHarnessProfilePromptProjection(b *testing.B) {
	base := PromptComposeInput{
		Profile: "full", Role: PromptRoleAssistant,
		DynamicContext:    strings.Repeat("tracked project source; ", 64),
		ExtraTurnContext:  "user language and current local clock",
		CapabilitySummary: strings.Repeat("available capability summary; ", 16),
	}
	for _, p := range []HarnessProfile{HarnessLegacy, HarnessAssistant, HarnessCoding, HarnessResearch, HarnessMinimal} {
		b.Run(string(p), func(b *testing.B) {
			in := base
			in.HarnessProfile = p
			b.ReportAllocs()
			var out PromptProjection
			for b.Loop() {
				out = ProjectPrompt(in)
			}
			b.ReportMetric(float64(len(out.StableSystemPrefix)), "prefix_bytes")
		})
	}
}
