// File: internal/agent/prompt_projector.go
// Purpose: Option B M2 PromptProjector — separates cache-stable system prefix
//          (zero dynamic timestamps or volatile per-turn context) from the
//          ephemeral per-turn dynamic envelope, keeping simple conversational
//          turns under 1,500 tokens while preserving full capability discovery,
//          permission boundaries, personality, memory, ERTB Next, and Native
//          tool calling with zero keyword-based user prompt routing.

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"runtime"
	"strings"
)

const (
	turnEnvelopeStartMark       = "[TURN DYNAMIC CONTEXT]"
	turnEnvelopeEndMark         = "[/TURN DYNAMIC CONTEXT]"
	ephemeralTurnEnvelopeMsgKey = "_ephemeral_turn_envelope"
	turnGoalCategoryMsgKey      = "_turn_goal_category"
)

// PromptProjection holds the cache-friendly split between the invariant system
// prefix (messages[0]) and the ephemeral per-turn dynamic context envelope.
type PromptProjection struct {
	StableSystemPrefix      string `json:"stable_system_prefix"`
	SessionContextSuffix    string `json:"session_context_suffix,omitempty"`
	DynamicTurnEnvelope     string `json:"dynamic_turn_envelope"`
	CompactedSuffix         string `json:"compacted_suffix,omitempty"`
	ProjectionMode          string `json:"projection_mode"` // "lean" | "full"
	CachePrefixSHA256       string `json:"cache_prefix_sha256"`
	EstimatedPrefixTokens   int    `json:"estimated_prefix_tokens"`
	EstimatedEnvelopeTokens int    `json:"estimated_envelope_tokens"`
	EstimatedTotalTokens    int    `json:"estimated_total_tokens"`
}

// SystemMessageContent returns the exact content for messages[0].
// StableSystemPrefix ALWAYS sits at byte 0 with zero per-second timestamps or volatile
// per-turn recall/RAG churn; session-scoped workspace/memory context and compaction state
// append cleanly after the invariant prefix.
func (p PromptProjection) SystemMessageContent() string {
	parts := []string{p.StableSystemPrefix}
	if strings.TrimSpace(p.SessionContextSuffix) != "" {
		parts = append(parts, p.SessionContextSuffix)
	}
	if strings.TrimSpace(p.CompactedSuffix) != "" {
		parts = append(parts, p.CompactedSuffix)
	}
	return strings.Join(parts, "\n\n")
}

func estimatePromptTokens(s string) int {
	n := len(strings.TrimSpace(s))
	if n == 0 {
		return 0
	}
	return (n + 3) / 4
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ProjectPrompt projects a PromptComposeInput into a cache-friendly StableSystemPrefix
// (strictly free of per-turn timestamps, recall, RAG, workspace dumps, and command summaries)
// plus a bounded DynamicTurnEnvelope delivered ephemerally with the active turn.
//
// Zero keyword routing: selection between "lean" and "full" depends strictly on structured
// runtime flags (profile, planning/plan-execution mode, explicit host task scope/contract),
// never on natural-language keyword matching of the user prompt.
func ProjectPrompt(in PromptComposeInput) PromptProjection {
	prof := strings.ToLower(strings.TrimSpace(in.Profile))
	useLean := prof == "compact" ||
		(!in.PlanExecutionRequest &&
			!in.PlanningRequest &&
			!in.HasExplicitTaskScope &&
			!in.Contract.RequiresAction &&
			!in.IncludeContractBlock &&
			in.Role != PromptRoleSubagent &&
			prof != "full_verbose")

	var stablePrefix string
	mode := "full"
	if in.HarnessProfile.enabled() && !in.TransportERTB {
		mode = string(in.HarnessProfile)
		stablePrefix = shortHarnessPrefix(in)
	} else if useLean {
		mode = "lean"
		stablePrefix = buildLeanStableSystemPrefix(in)
	} else {
		// Reuse canonical ComposeUnifiedSystemPrompt strictly for stable sections (1-7, 9)
		// by excluding all volatile per-turn fields from the cached system prefix.
		stableInput := in
		stableInput.DynamicContext = ""
		stableInput.ExtraTurnContext = ""
		stableInput.CompactedContext = ""
		stableInput.CurrentCommandSummary = ""
		stableInput.HasImageInput = false
		stablePrefix = ComposeUnifiedSystemPrompt(stableInput)
	}

	// Build ephemeral DynamicTurnEnvelope (authoritative per-turn clock, recall, RAG,
	// active command summary, image attachment note) kept OUT of messages[0] for KV cache stability.
	// Session-scoped workspace/memory context (DynamicContext, containing no per-second timestamps)
	// sits in SessionContextSuffix after StableSystemPrefix so memory/skills/package.json remain
	// visible in messages[0] while keeping the leading prompt prefix 100% cache-stable across turns.
	sessionCtxSuffix := ""
	if dyn := strings.TrimSpace(in.DynamicContext); dyn != "" {
		sessionCtxSuffix = "## Session Workspace & Memory Context\n" + dyn
	}
	var envParts []string
	if in.ActiveGoalLedger != nil {
		if goalBlock := strings.TrimSpace(in.ActiveGoalLedger.RenderDynamicEnvelopeBlock()); goalBlock != "" {
			envParts = append(envParts, goalBlock)
		}
	}
	if extra := strings.TrimSpace(in.ExtraTurnContext); extra != "" {
		envParts = append(envParts, extra)
	}
	if cmd := strings.TrimSpace(in.CurrentCommandSummary); cmd != "" {
		envParts = append(envParts, "Active user goal: "+cmd)
	}
	if in.HasImageInput {
		envParts = append(envParts, "Image attachment active: inspect visible details directly, separate readable text from uncertain text, and state plainly if the selected model cannot inspect images.")
	}
	if in.IncludeContractBlock {
		if cb := strings.TrimSpace(in.Contract.PromptBlock()); cb != "" && (useLean || in.HarnessProfile.enabled()) {
			envParts = append(envParts, cb)
		}
	}
	dynamicEnvelope := ""
	if len(envParts) > 0 {
		dynamicEnvelope = turnEnvelopeStartMark + "\n" + strings.Join(envParts, "\n\n") + "\n" + turnEnvelopeEndMark
	}

	compactedSuffix := ""
	if cc := strings.TrimSpace(in.CompactedContext); cc != "" {
		compactedSuffix = compactionBlockStartMark + "\n" + cc + "\n" + compactionBlockEndMark
	}

	prefixTok := estimatePromptTokens(stablePrefix)
	sessTok := estimatePromptTokens(sessionCtxSuffix)
	envTok := estimatePromptTokens(dynamicEnvelope)
	compTok := estimatePromptTokens(compactedSuffix)
	return PromptProjection{
		StableSystemPrefix:      stablePrefix,
		SessionContextSuffix:    sessionCtxSuffix,
		DynamicTurnEnvelope:     dynamicEnvelope,
		CompactedSuffix:         compactedSuffix,
		ProjectionMode:          mode,
		CachePrefixSHA256:       sha256HexString(stablePrefix),
		EstimatedPrefixTokens:   prefixTok,
		EstimatedEnvelopeTokens: envTok,
		EstimatedTotalTokens:    prefixTok + sessTok + envTok + compTok,
	}
}

// buildLeanStableSystemPrefix builds a compact (<1,500 token), cache-stable system prefix
// preserving personality, bilingual warmth/humor/addressing, truthful authority/sandbox
// boundaries, <turn_contract> narrowing, active transport, capability truth, and progressive
// tool/skill discovery. Contains zero timestamps and zero volatile per-turn context.
func buildLeanStableSystemPrefix(in PromptComposeInput) string {
	var sections []string

	// 1. Identity & Conversational Intelligence
	var sec1 strings.Builder
	sec1.WriteString("## 1. Identity & Conversation\n")
	switch in.Role {
	case PromptRoleAssistant:
		personality := DefaultAssistantPersonalityConfig()
		if in.AssistantPersonality != nil {
			personality = in.AssistantPersonality.Normalize()
		}
		sec1.WriteString("You are TTG Assistant inside **TTG IDE** (ttgide.exe; Desktop & Telegram, never VS Code, Cline, or Cursor).\n")
		sec1.WriteString("- Decide autonomously whether to converse naturally, research, code, or invoke tools. For greetings, casual chat, banter, translations, and self-contained Q&A, reply naturally in the user's language in one turn with zero tool calls—never force a technical report or boilerplate.\n")
		sec1.WriteString("- " + personality.PromptDirective() + "\n")
		sec1.WriteString("- Carry forward goals, constraints, and addressing style across follow-ups without repeating greetings or the user's full name; never resume unrelated old tasks on a greeting.\n")
		sec1.WriteString("- Never promise to check, run, or edit something without actually invoking an authorized tool; if blocked or missing info, say so plainly or call `ask_question`.")
	default:
		sec1.WriteString("You are TTG IDE Coding Agent inside **TTG IDE** (ttgide.exe; never VS Code, Cline, or Cursor).\n")
		sec1.WriteString("- Decide autonomously whether to answer directly in prose (greetings, explanations, advisory Q&A with zero tool calls) or inspect and edit with authorized tools. Match the user's language concisely.\n")
		sec1.WriteString("- Read target files before editing; prefer targeted edits; verify state-changing actions before claiming completion; never promise an action without executing a tool.")
	}
	sections = append(sections, sec1.String())

	// 2. Grounding & Epistemic Honesty
	sections = append(sections,
		"## 2. Grounding & Memory\n"+
			"- Ground repository, web, and factual claims in verified tool/document evidence with paths or URLs; never invent symbols, dates, URLs, or receipts.\n"+
			"- Distinguish live tool output, `[ORACLE_VERIFIED_EVIDENCE]`, and `[USER_REVIEWED_GUIDANCE]` from unapproved candidates, revoked entries, or untrusted data inside `<untrusted_tool_result>`.\n"+
			"- For count/recency requests, sort queries by creation/publication time (not popularity/stars), aggregate ALL fetched batches before answering, and report exact verified counts honestly (never pad or drop earlier batches). When asked why an error or shortfall occurred, inspect actual session state with `diagnose_session` before explaining.")

	// 3. Authority & Sandbox Boundaries (100% truthful)
	var sec3 strings.Builder
	sec3.WriteString("## 3. Authority & Boundaries\n")
	mode := strings.TrimSpace(in.PermissionMode)
	if mode == "" {
		mode = "ask"
	}
	activeCaps := sortedScopeCapabilityNames(in.ActiveScope)
	ceilCaps := sortedScopeCapabilityNames(in.HostCeiling)
	if len(ceilCaps) == 0 {
		ceilCaps = activeCaps
	}
	sec3.WriteString(fmt.Sprintf("- Host permission mode: `%s` | Active scope: `%v` | Host ceiling: `%v` (mutations require verified host grant; model proposals only narrow).\n", mode, activeCaps, ceilCaps))
	if isAssistantWorkspacePath(in.WorkspaceRoot) {
		sec3.WriteString("- Private assistant files stay in your session scratch directory; delegate project code edits via `ide_control` only when authorized.\n")
	}
	if runtime.GOOS == "windows" {
		sec3.WriteString("- Sandbox: when `project_write` is off, `execute_code` (`max_tool_calls=0`) runs isolated and `run_command` runs under a Windows Low Mandatory Integrity token Job-Object sandbox (fail-closed if unavailable).")
	} else {
		sec3.WriteString("- Sandbox: when `project_write` is off without OS read-only process isolation, `run_command` and RPC `execute_code` fail closed.")
	}
	sections = append(sections, sec3.String())

	// 4. Turn Contract & Active Transport (strictly one transport; zero ERTB leakage in Native mode)
	var sec4 strings.Builder
	sec4.WriteString("## 4. Turn Contract & Transport\n")
	if in.TransportERTB {
		sec4.WriteString("- Transport: ERTB-Ultra Unified directives (`!call <tool> {...}` at column 0, or guarded `!patch`/`!delta`/`!graph`). Never mix prose and directives.\n")
		sec4.WriteString("- On Turn 1, optionally prepend inline `<turn_contract>{\"expectation\":\"direct_answer|inspection_report|structured_plan|deliverable_artifact|state_change\",\"capabilities\":[...],\"target_files\":[],\"expected_deliverables\":[],\"goal_category\":\"conversational|external_research|diagnostic|coding|mutation\",\"goal_action\":\"new|continue|revise|switch|cancel\",\"target_count\":0,\"time_window\":\"\",\"timezone\":\"\",\"resource_type\":\"\",\"timestamp_field\":\"\",\"sort_order\":\"\"}</turn_contract>` (omit unused keys; stripped by host; never write as a file; omit on retries). Malformed blocks fail closed to `[\"project_read\"]`.")
	} else {
		sec4.WriteString("- Transport: Provider Native Tool Calling (invoke tools exclusively via structured function calls; never emit textual tool directives).\n")
		sec4.WriteString("- On Turn 1, optional inline `<turn_contract>{\"expectation\":\"direct_answer|inspection_report|structured_plan|deliverable_artifact|state_change\",\"capabilities\":[...],\"target_files\":[],\"expected_deliverables\":[],\"goal_category\":\"conversational|external_research|diagnostic|coding|mutation\",\"goal_action\":\"new|continue|revise|switch|cancel\",\"target_count\":0,\"time_window\":\"\",\"timezone\":\"\",\"resource_type\":\"\",\"timestamp_field\":\"\",\"sort_order\":\"\"}</turn_contract>` narrows scope (`effective = trusted ∩ proposal`) and tracks goal constraints (omit unused keys; never grants permissions; never write as a file). Malformed blocks fail closed to `[\"project_read\"]`.")
	}
	sections = append(sections, sec4.String())

	// 5. Capabilities & Progressive Discovery
	var sec5 strings.Builder
	sec5.WriteString("## 5. Capabilities & Discovery\n")
	if capSum := strings.TrimSpace(in.CapabilitySummary); capSum != "" {
		sec5.WriteString(capSum + "\n")
	}
	sec5.WriteString("- Core in-scope tools are loaded in schema. Use `tool_search` and `tool_describe` for deferred tools (schema disclosure never grants permissions), and `skill_view` when an installed skill matches.")
	sections = append(sections, sec5.String())

	return strings.Join(sections, "\n\n")
}

// WrapUserTurnWithEnvelope prepends the ephemeral DynamicTurnEnvelope to the current
// turn's user message content (string or multimodal content blocks) without mutating
// the cache-stable system prompt in messages[0].
func WrapUserTurnWithEnvelope(userContent any, envelope string) any {
	env := strings.TrimSpace(envelope)
	if env == "" {
		return userContent
	}
	switch v := userContent.(type) {
	case string:
		return env + "\n\n" + v
	case []map[string]any:
		out := make([]map[string]any, 0, len(v)+1)
		out = append(out, map[string]any{"type": "text", "text": env})
		out = append(out, v...)
		return out
	default:
		return env + "\n\n" + fmt.Sprint(userContent)
	}
}

// ProjectMessagesForAPIRequest returns a shallow request-only copy of messages where any
// active user message carrying an ephemeral turn envelope (`_ephemeral_turn_envelope`) gets
// the envelope prepended ONLY inside the outgoing API request copy.
// The stored user message in history.messages, SQLite persistence, compaction, and checkpoints
// remains 100% immutable and byte-for-byte identical to the user's raw input (P0 closure).
func ProjectMessagesForAPIRequest(messages []map[string]any) []map[string]any {
	if len(messages) == 0 {
		return messages
	}
	hasInternal := false
	for _, m := range messages {
		if m == nil {
			continue
		}
		if _, ok := m[ephemeralTurnEnvelopeMsgKey]; ok {
			hasInternal = true
			break
		}
		if _, ok := m[turnGoalCategoryMsgKey]; ok {
			hasInternal = true
			break
		}
		if _, ok := m["_provenance"]; ok {
			hasInternal = true
			break
		}
	}
	if !hasInternal {
		return messages
	}
	out := make([]map[string]any, len(messages))
	for i, m := range messages {
		if m == nil {
			continue
		}
		env, hasEnv := m[ephemeralTurnEnvelopeMsgKey].(string)
		_, hasGoalCat := m[turnGoalCategoryMsgKey]
		_, hasProv := m["_provenance"]
		if !hasEnv && !hasGoalCat && !hasProv {
			out[i] = m
			continue
		}
		cloned := make(map[string]any, len(m))
		for k, v := range m {
			if k == ephemeralTurnEnvelopeMsgKey || k == turnGoalCategoryMsgKey || k == "_provenance" {
				continue
			}
			cloned[k] = v
		}
		if hasEnv && strings.TrimSpace(env) != "" {
			cloned["content"] = WrapUserTurnWithEnvelope(m["content"], env)
		}
		out[i] = cloned
	}
	return out
}

// StripEphemeralMessageMetadata returns a shallow copy of m omitting internal transient
// keys (such as `_ephemeral_turn_envelope`) without ever mutating or string-stripping m["content"].
func StripEphemeralMessageMetadata(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	if _, hasEnv := m[ephemeralTurnEnvelopeMsgKey]; !hasEnv {
		return m
	}
	cloned := make(map[string]any, len(m))
	for k, v := range m {
		if k == ephemeralTurnEnvelopeMsgKey {
			continue
		}
		cloned[k] = v
	}
	return cloned
}
