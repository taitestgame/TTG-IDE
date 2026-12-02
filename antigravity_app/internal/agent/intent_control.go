// File: internal/agent/intent_control.go
// Purpose: Language-independent orthogonal ActionScope capabilities, model-proposed
//          turn contract clamping (monotonic narrowing only), child ActionScope
//          intersection, shared slot quotas, and lexical quote/code span stripping.
//          Contains zero natural-language keyword/phrase classifiers.

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent/ertb"
	"unicode"
)

// ActionCapability represents an orthogonal host-governed execution capability.
type ActionCapability string

const (
	CapProjectRead      ActionCapability = "project_read"
	CapProjectWrite     ActionCapability = "project_write"
	CapScratchWrite     ActionCapability = "scratch_write"
	CapCommandExec      ActionCapability = "command_exec"
	CapDesktopControl   ActionCapability = "desktop_control"
	CapExternalMutation ActionCapability = "external_mutation"
	CapAgentDelegation  ActionCapability = "agent_delegation"
	CapScheduleWrite    ActionCapability = "schedule_write"
)

var allKnownActionCapabilities = map[ActionCapability]bool{
	CapProjectRead: true, CapProjectWrite: true, CapScratchWrite: true, CapCommandExec: true,
	CapDesktopControl: true, CapExternalMutation: true, CapAgentDelegation: true, CapScheduleWrite: true,
}

// CompletionExpectation defines the host verification mode for the active turn.
type CompletionExpectation string

const (
	ExpectationDefault             CompletionExpectation = ""
	ExpectationDirectAnswer        CompletionExpectation = "direct_answer"
	ExpectationInspectionReport    CompletionExpectation = "inspection_report"
	ExpectationStructuredPlan      CompletionExpectation = "structured_plan"
	ExpectationDeliverableArtifact CompletionExpectation = "deliverable_artifact"
	ExpectationStateChange         CompletionExpectation = "state_change"
)

// TurnExecutionProposal is the optional structured plan/scope declaration emitted by
// the model in its reasoning/planning turn (<turn_contract>{...}</turn_contract>).
// The host intersects it against the session ActionScope ceiling; it can NEVER expand authority.
type TurnExecutionProposal struct {
	Expectation          CompletionExpectation `json:"expectation,omitempty"`
	Capabilities         []ActionCapability    `json:"capabilities,omitempty"`
	TargetFiles          []string              `json:"target_files,omitempty"`
	ExpectedDeliverables []string              `json:"expected_deliverables,omitempty"`
	RequiresToolEvidence bool                  `json:"requires_tool_evidence,omitempty"`
	// M3 GoalLedger optional structured goal/constraint fields (model-driven, host-validated).
	GoalCategory   GoalCategory `json:"goal_category,omitempty"`
	GoalAction     GoalAction   `json:"goal_action,omitempty"`
	Objective      string       `json:"objective,omitempty"`
	TargetCount    int          `json:"target_count,omitempty"`
	TimeWindow     string       `json:"time_window,omitempty"`
	Timezone       string       `json:"timezone,omitempty"`
	TimestampField string       `json:"timestamp_field,omitempty"`
	ResourceType   string       `json:"resource_type,omitempty"`
	SortOrder      string       `json:"sort_order,omitempty"`
}

type (
	turnProposalContextKey       struct{}
	hostOperationGrantContextKey struct{}
	hostTaskGrantContextKey      struct{}
)

// HostTaskGrant represents a verifiable, host-issued task-level capability grant
// (Tier 2: Trusted Task Authorization). Because hostTaskGrantContextKey is private,
// model text, tool arguments, RAG snippets, and MCP payloads can never forge it.
type HostTaskGrant struct {
	Source                   string
	Capabilities             []ActionCapability
	TargetFiles              []string
	AllowAllWorkspaceTargets bool
	MaxMutatingOps           int
}

// NewHostTaskGrant constructs a least-privilege HostTaskGrant for a task.
func NewHostTaskGrant(source string, capabilities []ActionCapability, targetFiles []string) HostTaskGrant {
	seen := make(map[ActionCapability]bool, len(capabilities)+1)
	caps := make([]ActionCapability, 0, len(capabilities)+1)
	seen[CapProjectRead] = true
	caps = append(caps, CapProjectRead)
	for _, c := range capabilities {
		if allKnownActionCapabilities[c] && !seen[c] {
			seen[c] = true
			caps = append(caps, c)
		}
	}
	var targets []string
	for _, tf := range targetFiles {
		if trimmed := strings.TrimSpace(tf); trimmed != "" {
			targets = appendUniqueString(targets, trimmed)
		}
	}
	if strings.TrimSpace(source) == "" {
		source = "explicit_host_task_grant"
	}
	return HostTaskGrant{
		Source:       strings.TrimSpace(source),
		Capabilities: caps,
		TargetFiles:  targets,
	}
}

// WithHostTaskGrant binds a verifiable HostTaskGrant onto ctx.
func WithHostTaskGrant(ctx context.Context, grant HostTaskGrant) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cloned := grant
	cloned.Capabilities = append([]ActionCapability(nil), grant.Capabilities...)
	cloned.TargetFiles = append([]string(nil), grant.TargetFiles...)
	if strings.TrimSpace(cloned.Source) == "" {
		cloned.Source = "explicit_host_task_grant"
	}
	return context.WithValue(ctx, hostTaskGrantContextKey{}, cloned)
}

// HostTaskGrantFromContext retrieves a HostTaskGrant if one was attached by host code.
func HostTaskGrantFromContext(ctx context.Context) (HostTaskGrant, bool) {
	if ctx == nil {
		return HostTaskGrant{}, false
	}
	g, ok := ctx.Value(hostTaskGrantContextKey{}).(HostTaskGrant)
	if !ok {
		return HostTaskGrant{}, false
	}
	g.Capabilities = append([]ActionCapability(nil), g.Capabilities...)
	g.TargetFiles = append([]string(nil), g.TargetFiles...)
	return g, true
}

// TaskAuthorizationRequest describes the capability upgrade proposed by a valid Turn 1
// <turn_contract> when the task has no pre-established mutation grant. A host-wired
// TaskAuthorizationHandler may approve or deny at the task level (at most once per task).
type TaskAuthorizationRequest struct {
	SessionID             string
	RequestID             string
	PermissionMode        string
	WorkspaceRoot         string
	ProposedExpectation   CompletionExpectation
	RequestedCapabilities []ActionCapability
	RequestedTargets      []string
}

// TaskAuthorizationHandler is an optional host callback invoked at most once per task
// when a valid Turn 1 <turn_contract> requests capabilities within HostCeiling that
// are not yet present in TrustedTaskScope. Returning approved=false keeps TrustedTaskScope read-only.
type TaskAuthorizationHandler func(ctx context.Context, req TaskAuthorizationRequest) (grant HostTaskGrant, approved bool, err error)

// TaskAuthorization explicitly separates Tier 1 (HostCeiling) from Tier 2 (TrustedTaskScope).
type TaskAuthorization struct {
	HostCeiling             ActionScope
	TrustedTaskScope        ActionScope
	Provenance              string
	HasExplicitTaskGrant    bool
	AllowInteractiveUpgrade bool
}

// WithTurnExecutionProposal attaches a structured TurnExecutionProposal to ctx so
// ResolveTrustedActionScope monotonically narrows the host ceiling.
func WithTurnExecutionProposal(ctx context.Context, proposal TurnExecutionProposal) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, turnProposalContextKey{}, cloneTurnProposal(proposal))
}

// TurnExecutionProposalFromContext retrieves a TurnExecutionProposal if present.
func TurnExecutionProposalFromContext(ctx context.Context) (TurnExecutionProposal, bool) {
	if ctx == nil {
		return TurnExecutionProposal{}, false
	}
	p, ok := ctx.Value(turnProposalContextKey{}).(TurnExecutionProposal)
	if !ok {
		return TurnExecutionProposal{}, false
	}
	return cloneTurnProposal(p), true
}

// WithHostOperationGrant marks ctx with a deterministic host-level operation grant
// (e.g., approved plan execution, byte-0 !patch wire, or explicit verifyCmd).
func WithHostOperationGrant(ctx context.Context, source string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, hostOperationGrantContextKey{}, strings.TrimSpace(source))
}

func hostOperationGrantFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(hostOperationGrantContextKey{}).(string)
	return strings.TrimSpace(s)
}

func cloneTurnProposal(p TurnExecutionProposal) TurnExecutionProposal {
	p.Capabilities = append([]ActionCapability(nil), p.Capabilities...)
	p.TargetFiles = append([]string(nil), p.TargetFiles...)
	p.ExpectedDeliverables = append([]string(nil), p.ExpectedDeliverables...)
	return p
}

var (
	fencedBlockRe        = regexp.MustCompile("(?s)```.*?```|~~~.*?~~~")
	inlineCodeSpanRe     = regexp.MustCompile("`[^`\n]+`")
	turnContractRe       = regexp.MustCompile(`(?is)<turn_contract>\s*(\{.*?\})\s*</turn_contract>`)
	turnContractAnyTagRe = regexp.MustCompile(`(?is)<turn_contract>(.*?)</turn_contract>`)
	turnContractOpenRe   = regexp.MustCompile(`(?i)<turn_contract>`)
	turnContractDangleRe = regexp.MustCompile(`(?i)<turn_contract>[^\n]*`)
)

// TurnContractStatus classifies the structural and semantic validity of a model's
// <turn_contract> proposal so missing, malformed, or conflicting proposals fail closed.
type TurnContractStatus string

const (
	TurnContractAbsent      TurnContractStatus = "absent"
	TurnContractValid       TurnContractStatus = "valid"
	TurnContractMalformed   TurnContractStatus = "malformed"
	TurnContractConflicting TurnContractStatus = "conflicting"
)

// StripQuotedAndCodeSpans removes Markdown fenced code blocks, blockquote lines (> ...),
// inline code spans (`...`), and multi-word quoted literals so structural extractors
// (@file mentions, anchor patterns, explicit protocol prefixes) ignore quoted examples.
func StripQuotedAndCodeSpans(raw string) (unquoted string, quotedSpans []string) {
	active := extractActiveGoalForIntent(raw)
	if strings.TrimSpace(active) == "" {
		return "", nil
	}
	s := fencedBlockRe.ReplaceAllStringFunc(active, func(m string) string {
		quotedSpans = append(quotedSpans, m)
		return " "
	})
	var keptLines []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimLeft(line, " \t"); strings.HasPrefix(trimmed, ">") {
			quotedSpans = append(quotedSpans, trimmed)
			continue
		}
		keptLines = append(keptLines, line)
	}
	s = inlineCodeSpanRe.ReplaceAllStringFunc(strings.Join(keptLines, "\n"), func(m string) string {
		quotedSpans = append(quotedSpans, strings.TrimSpace(strings.Trim(m, "`")))
		return " "
	})
	s = stripBalancedQuotedLiterals(s, &quotedSpans)
	return strings.TrimSpace(s), quotedSpans
}

func stripBalancedQuotedLiterals(input string, spans *[]string) string {
	closingQuote := map[rune]rune{'"': '"', '\'': '\'', '“': '”', '‘': '’'}
	runes := []rune(input)
	var out strings.Builder
	for i := 0; i < len(runes); {
		closeCh, isOpen := closingQuote[runes[i]]
		if isOpen && !(runes[i] == '\'' && i > 0 && unicode.IsLetter(runes[i-1]) && i+1 < len(runes) && unicode.IsLetter(runes[i+1])) {
			end := -1
			for j := i + 1; j < len(runes); j++ {
				if runes[j] == '\\' && j+1 < len(runes) {
					j++
					continue
				}
				if runes[j] == closeCh {
					end = j
					break
				}
			}
			if end > i+1 {
				if inner := strings.TrimSpace(string(runes[i+1 : end])); len(strings.Fields(inner)) >= 2 || strings.HasPrefix(inner, "!") {
					*spans = append(*spans, inner)
					out.WriteRune(' ')
					i = end + 1
					continue
				}
			}
		}
		out.WriteRune(runes[i])
		i++
	}
	return out.String()
}

// ParseTurnContractText extracts and validates a <turn_contract>{...}</turn_contract>
// JSON block and returns the parsed TurnExecutionProposal along with cleaned text.
func ParseTurnContractText(text string) (TurnExecutionProposal, string, bool) {
	prop, cleaned, status, _ := inspectTurnContractInText(text)
	return prop, cleaned, status == TurnContractValid
}

// StripTurnContractBlocks removes top-level <turn_contract>...</turn_contract> metadata
// blocks (including malformed or unclosed top-level tags) while preserving literal examples
// inside Markdown code fences, inline code spans, blockquotes, !call JSON arguments, and
// ERTB multiline patch/delta/graph bodies.
func StripTurnContractBlocks(text string) string {
	if !strings.Contains(strings.ToLower(text), "<turn_contract>") {
		return text
	}
	_, cleaned, _, _ := inspectTurnContractInText(text)
	return cleaned
}

const (
	turnContractOpenTag  = "<turn_contract>"
	turnContractCloseTag = "</turn_contract>"
)

// indexASCIICaseInsensitive returns the exact byte offset of pure-ASCII lowercase needle
// inside s without allocating or altering UTF-8 byte lengths (immune to U+FFFD / Turkish-I
// length expansion when strings.ToLower is called on arbitrary byte sequences).
func indexASCIICaseInsensitive(s, lowerNeedle string) int {
	nLen := len(lowerNeedle)
	if nLen == 0 {
		return 0
	}
	if nLen > len(s) {
		return -1
	}
	limit := len(s) - nLen
	first := lowerNeedle[0]
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		matched := true
		for j := 1; j < nLen; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func equalFoldASCII(a, lowerB string) bool {
	if len(a) != len(lowerB) {
		return false
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerB[i] {
			return false
		}
	}
	return true
}

func isERTBDirectiveStartAt(s string) bool {
	t := strings.TrimLeft(s, " \t")
	if t == "" || t[0] != '!' {
		return false
	}
	cls, _, _ := ertb.ClassifyERTBLineWithMode(t, ertb.OutputModeAuto)
	if cls == ertb.ERTBLineToolCall || cls == ertb.ERTBLineMultilineDirective {
		return true
	}
	// Also detect multiline !call headers whose JSON object closes on subsequent lines.
	return strings.HasPrefix(t, "!call ") || strings.HasPrefix(t, "!call\t")
}

func extractCallJSONBodyForProtection(callLine string) string {
	rest := strings.TrimPrefix(callLine, "!call")
	rest = strings.TrimLeft(rest, " \t")
	_, payload, ok := strings.Cut(rest, " ")
	if !ok {
		_, payload, _ = strings.Cut(rest, "\t")
	}
	payload = strings.TrimSpace(payload)
	if strings.HasPrefix(payload, "{") {
		return payload
	}
	return ""
}

// inspectTurnContractInText performs a single-pass, context-aware scan for top-level
// <turn_contract>...</turn_contract> metadata blocks, synchronized directly with the
// canonical ERTB grammar/lexer (ertb.ClassifyERTBLineWithMode + ertb.DecodeERTBUltraUnified).
// It NEVER strips or parses <turn_contract> inside:
//   - Markdown fenced code blocks (``` / ~~~)
//   - Inline backtick code spans (`...`)
//   - Markdown blockquotes (> ...)
//   - Single-line or multiline !call JSON arguments
//   - ERTB multiline block bodies (!patch / !delta / !graph, including custom <<<TAG/>>>TAG
//     delimiters, len=<bytes>, and nested inner patch blocks inside !graph)
func inspectTurnContractInText(text string) (TurnExecutionProposal, string, TurnContractStatus, string) {
	if text == "" || indexASCIICaseInsensitive(text, turnContractOpenTag) < 0 {
		return TurnExecutionProposal{}, text, TurnContractAbsent, ""
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(norm, "\n")

	var outLines []string
	var rawBodies []string
	malformedReason := ""

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	inERTBBlock := false
	var ertbBlockBuf strings.Builder

	inERTBMultilineCall := false
	var ertbCallBuf strings.Builder

	inContract := false
	var contractBuf strings.Builder

	for lineIdx := 0; lineIdx < len(lines); lineIdx++ {
		line := lines[lineIdx]
		trimmedLeft := strings.TrimLeft(line, " \t")

		if inContract {
			closeIdx := indexASCIICaseInsensitive(line, turnContractCloseTag)
			openIdx := indexASCIICaseInsensitive(line, turnContractOpenTag)
			if openIdx >= 0 && (closeIdx < 0 || openIdx < closeIdx) {
				if malformedReason == "" {
					malformedReason = "nested <turn_contract> tag"
				}
			}
			if closeIdx < 0 {
				contractBuf.WriteByte('\n')
				contractBuf.WriteString(line)
				continue
			}
			contractBuf.WriteByte('\n')
			contractBuf.WriteString(line[:closeIdx])
			rawBodies = append(rawBodies, contractBuf.String())
			contractBuf.Reset()
			inContract = false

			// Process any remainder on the same line after </turn_contract> by re-entering the
			// line loop so inline ERTB directives (!patch/!delta/!graph/!call) immediately
			// transition into ERTB block/call protection state.
			rest := line[closeIdx+len(turnContractCloseTag):]
			if isERTBDirectiveStartAt(rest) {
				rest = strings.TrimLeft(rest, " \t")
			}
			if strings.TrimSpace(rest) != "" {
				lines[lineIdx] = rest
				lineIdx--
			}
			continue
		}

		// 1. Track ERTB multiline blocks (!patch / !delta / !graph) using canonical ERTB decoder
		//    (matches ERTBStreamingGateway: custom <<<TAG/>>>TAG delimiters, len=<bytes>, and
		//    nested inner patch blocks inside !graph).
		if inERTBBlock {
			outLines = append(outLines, line)
			ertbBlockBuf.WriteString(line)
			ertbBlockBuf.WriteByte('\n')
			trimmed := strings.TrimSpace(line)
			if trimmed == ">>>" || strings.HasPrefix(trimmed, ">>>") {
				block := strings.TrimSpace(ertbBlockBuf.String())
				if _, err := ertb.DecodeERTBUltraUnified(block); err == nil {
					inERTBBlock = false
					ertbBlockBuf.Reset()
				}
			}
			continue
		}

		// 2. Track multiline !call JSON argument continuations.
		if inERTBMultilineCall {
			outLines = append(outLines, line)
			ertbCallBuf.WriteByte('\n')
			ertbCallBuf.WriteString(line)
			t := strings.TrimSpace(line)
			if t == ">>>" || json.Valid([]byte(extractCallJSONBodyForProtection(ertbCallBuf.String()))) {
				inERTBMultilineCall = false
				ertbCallBuf.Reset()
			}
			continue
		}

		// 3. Track Markdown code fences (up to 3 leading spaces).
		leadingSpaces := len(line) - len(strings.TrimLeft(line, " "))
		if leadingSpaces <= 3 {
			ts := strings.TrimLeft(line, " ")
			if len(ts) >= 3 && (ts[0] == '`' || ts[0] == '~') {
				ch := ts[0]
				runLen := 0
				for runLen < len(ts) && ts[runLen] == ch {
					runLen++
				}
				if runLen >= 3 {
					if !inFence {
						inFence = true
						fenceChar = ch
						fenceLen = runLen
						outLines = append(outLines, line)
						continue
					} else if ch == fenceChar && runLen >= fenceLen && strings.TrimSpace(ts[runLen:]) == "" {
						inFence = false
						fenceChar = 0
						fenceLen = 0
						outLines = append(outLines, line)
						continue
					}
				}
			}
		}
		if inFence {
			outLines = append(outLines, line)
			continue
		}

		// 4. Synchronize column-0 ERTB directive detection with canonical ERTB lexer/classifier.
		if len(line) > 0 && line[0] == '!' {
			cls, _, _ := ertb.ClassifyERTBLineWithMode(line, ertb.OutputModeAuto)
			if cls == ertb.ERTBLineMultilineDirective {
				inERTBBlock = true
				ertbBlockBuf.Reset()
				ertbBlockBuf.WriteString(line)
				ertbBlockBuf.WriteByte('\n')
				outLines = append(outLines, line)
				continue
			}
			if cls == ertb.ERTBLineToolCall || strings.HasPrefix(line, "!call ") || strings.HasPrefix(line, "!call\t") || line == "!call" {
				outLines = append(outLines, line)
				if payload := extractCallJSONBodyForProtection(line); payload != "" && !json.Valid([]byte(payload)) {
					inERTBMultilineCall = true
					ertbCallBuf.Reset()
					ertbCallBuf.WriteString(line)
				}
				continue
			}
		}

		// 5. Protect Markdown blockquotes (> ...).
		if strings.HasPrefix(trimmedLeft, ">") {
			outLines = append(outLines, line)
			continue
		}

		// 6. Scan line outside inline backtick spans for top-level <turn_contract>.
		if indexASCIICaseInsensitive(line, turnContractOpenTag) < 0 {
			outLines = append(outLines, line)
			continue
		}

		var rebuilt strings.Builder
		pos := 0
		inBacktick := false
		backtickLen := 0
		lineHadContract := false
		reprocessDirective := false
		for pos < len(line) {
			if line[pos] == '`' {
				runEnd := pos
				for runEnd < len(line) && line[runEnd] == '`' {
					runEnd++
				}
				run := runEnd - pos
				if !inBacktick {
					inBacktick = true
					backtickLen = run
				} else if run == backtickLen {
					inBacktick = false
					backtickLen = 0
				}
				rebuilt.WriteString(line[pos:runEnd])
				pos = runEnd
				continue
			}
			if !inBacktick && len(line)-pos >= len(turnContractOpenTag) && equalFoldASCII(line[pos:pos+len(turnContractOpenTag)], turnContractOpenTag) {
				lineHadContract = true
				bodyStart := pos + len(turnContractOpenTag)
				closeRel := indexASCIICaseInsensitive(line[bodyStart:], turnContractCloseTag)
				nestedRel := indexASCIICaseInsensitive(line[bodyStart:], turnContractOpenTag)
				if nestedRel >= 0 && (closeRel < 0 || nestedRel < closeRel) {
					if malformedReason == "" {
						malformedReason = "nested <turn_contract> tag"
					}
				}
				if closeRel >= 0 {
					rawBodies = append(rawBodies, line[bodyStart:bodyStart+closeRel])
					pos = bodyStart + closeRel + len(turnContractCloseTag)
					// If an ERTB directive (!patch/!delta/!graph/!call) immediately follows on
					// the same line after a leading <turn_contract> header, trim leading horizontal
					// whitespace and re-process it through the column-0 ERTB classifier so
					// inERTBBlock / inERTBMultilineCall state transitions engage atomically!
					if strings.TrimSpace(rebuilt.String()) == "" && isERTBDirectiveStartAt(line[pos:]) {
						lines[lineIdx] = strings.TrimLeft(line[pos:], " \t")
						lineIdx--
						reprocessDirective = true
						break
					}
					continue
				}
				// Multiline or unclosed <turn_contract> starting on this line.
				inContract = true
				contractBuf.Reset()
				contractBuf.WriteString(line[bodyStart:])
				pos = len(line)
				continue
			}
			rebuilt.WriteByte(line[pos])
			pos++
		}
		if reprocessDirective {
			continue
		}
		if !lineHadContract || strings.TrimSpace(rebuilt.String()) != "" {
			outLines = append(outLines, rebuilt.String())
		}
	}

	cleaned := strings.TrimSpace(strings.Join(outLines, "\n"))
	if inContract {
		return TurnExecutionProposal{}, cleaned, TurnContractMalformed, "unclosed or truncated <turn_contract> tag"
	}
	if len(rawBodies) == 0 {
		// All occurrences were inside protected code/arguments/quotes.
		return TurnExecutionProposal{}, text, TurnContractAbsent, ""
	}
	if malformedReason != "" {
		return TurnExecutionProposal{}, cleaned, TurnContractMalformed, malformedReason
	}

	var first TurnExecutionProposal
	for i, raw := range rawBodies {
		inner := strings.TrimSpace(raw)
		prop, status, reason := decodeAndValidateTurnProposalJSON(inner)
		if status != TurnContractValid {
			return TurnExecutionProposal{}, cleaned, status, reason
		}
		if i == 0 {
			first = prop
			continue
		}
		if !sameTurnProposalAuthority(first, prop) {
			return TurnExecutionProposal{}, cleaned, TurnContractConflicting, "multiple <turn_contract> blocks in one turn declare conflicting expectations or capabilities"
		}
	}
	return first, cleaned, TurnContractValid, ""
}

func sameTurnProposalAuthority(a, b TurnExecutionProposal) bool {
	if a.Expectation != b.Expectation || len(a.Capabilities) != len(b.Capabilities) {
		return false
	}
	aSet := make(map[ActionCapability]bool, len(a.Capabilities))
	for _, c := range a.Capabilities {
		aSet[c] = true
	}
	for _, c := range b.Capabilities {
		if !aSet[c] {
			return false
		}
	}
	return true
}

// InspectTurnExecutionProposal evaluates <turn_contract> declarations across pre-normalized
// provider metadata (TurnContractStatus / TurnProposal), ContentText, and ThinkingText,
// stripping top-level contract tags from user-visible text and returning explicit status
// (absent, valid, malformed, or conflicting).
func InspectTurnExecutionProposal(output *ParsedModelOutput) (TurnExecutionProposal, TurnContractStatus, string) {
	if output == nil {
		return TurnExecutionProposal{}, TurnContractAbsent, ""
	}
	if output.TurnContractStatus == TurnContractMalformed || output.TurnContractStatus == TurnContractConflicting {
		output.ContentText = StripTurnContractBlocks(output.ContentText)
		output.ThinkingText = StripTurnContractBlocks(output.ThinkingText)
		return TurnExecutionProposal{}, output.TurnContractStatus, output.TurnContractIssue
	}
	var candidates []TurnExecutionProposal
	if output.TurnProposal != nil {
		prop := cloneTurnProposal(*output.TurnProposal)
		if status, reason := validateProposalSemantics(prop); status != TurnContractValid {
			output.ContentText = StripTurnContractBlocks(output.ContentText)
			output.ThinkingText = StripTurnContractBlocks(output.ThinkingText)
			return TurnExecutionProposal{}, status, reason
		}
		candidates = append(candidates, prop)
	}
	cProp, cClean, cStatus, cReason := inspectTurnContractInText(output.ContentText)
	output.ContentText = cClean
	tProp, tClean, tStatus, tReason := inspectTurnContractInText(output.ThinkingText)
	output.ThinkingText = tClean

	for _, st := range []struct {
		status TurnContractStatus
		reason string
		prop   TurnExecutionProposal
	}{
		{cStatus, cReason, cProp},
		{tStatus, tReason, tProp},
	} {
		switch st.status {
		case TurnContractMalformed, TurnContractConflicting:
			return TurnExecutionProposal{}, st.status, st.reason
		case TurnContractValid:
			candidates = append(candidates, st.prop)
		}
	}
	if len(candidates) == 0 {
		return TurnExecutionProposal{}, TurnContractAbsent, ""
	}
	primary := candidates[0]
	for i := 1; i < len(candidates); i++ {
		if !sameTurnProposalAuthority(primary, candidates[i]) {
			return TurnExecutionProposal{}, TurnContractConflicting, "conflicting <turn_contract> proposals between reasoning and content"
		}
	}
	return primary, TurnContractValid, ""
}

// ExtractTurnExecutionProposal inspects a ParsedModelOutput for a valid, non-conflicting
// <turn_contract> block, stripping any contract tags from user-visible text.
func ExtractTurnExecutionProposal(output *ParsedModelOutput) (TurnExecutionProposal, bool) {
	prop, status, _ := InspectTurnExecutionProposal(output)
	return prop, status == TurnContractValid
}

func decodeAndValidateTurnProposalJSON(rawJSON string) (TurnExecutionProposal, TurnContractStatus, string) {
	var wire struct {
		Expectation          string   `json:"expectation"`
		Mode                 string   `json:"mode"`
		Capabilities         []string `json:"capabilities"`
		TargetFiles          []string `json:"target_files"`
		Targets              []string `json:"targets"`
		ExpectedDeliverables []string `json:"expected_deliverables"`
		Deliverables         []string `json:"deliverables"`
		RequiresToolEvidence *bool    `json:"requires_tool_evidence"`
		GoalCategory         string   `json:"goal_category"`
		GoalAction           string   `json:"goal_action"`
		Objective            string   `json:"objective"`
		TargetCount          *int     `json:"target_count"`
		TimeWindow           string   `json:"time_window"`
		Timezone             string   `json:"timezone"`
		TimestampField       string   `json:"timestamp_field"`
		ResourceType         string   `json:"resource_type"`
		SortOrder            string   `json:"sort_order"`
	}
	if strings.TrimSpace(rawJSON) == "" {
		return TurnExecutionProposal{}, TurnContractMalformed, "empty <turn_contract> body"
	}
	if err := json.Unmarshal([]byte(rawJSON), &wire); err != nil {
		return TurnExecutionProposal{}, TurnContractMalformed, "invalid JSON in <turn_contract>: " + err.Error()
	}
	expField := strings.ToLower(strings.TrimSpace(wire.Expectation))
	modeField := strings.ToLower(strings.TrimSpace(wire.Mode))
	if expField != "" && modeField != "" && expField != modeField {
		return TurnExecutionProposal{}, TurnContractConflicting, fmt.Sprintf("conflicting expectation %q vs mode %q", expField, modeField)
	}
	expRaw := expField
	if expRaw == "" {
		expRaw = modeField
	}
	var out TurnExecutionProposal
	if expRaw != "" {
		switch CompletionExpectation(expRaw) {
		case ExpectationDirectAnswer, ExpectationInspectionReport, ExpectationStructuredPlan, ExpectationDeliverableArtifact, ExpectationStateChange:
			out.Expectation = CompletionExpectation(expRaw)
		default:
			return TurnExecutionProposal{}, TurnContractMalformed, fmt.Sprintf("unknown expectation %q in <turn_contract>", expRaw)
		}
	}
	if catRaw := strings.ToLower(strings.TrimSpace(wire.GoalCategory)); catRaw != "" {
		c := GoalCategory(catRaw)
		if !isValidGoalCategory(c) {
			return TurnExecutionProposal{}, TurnContractMalformed, fmt.Sprintf("unknown goal_category %q in <turn_contract>", catRaw)
		}
		out.GoalCategory = c
	}
	if actRaw := strings.ToLower(strings.TrimSpace(wire.GoalAction)); actRaw != "" {
		a := GoalAction(actRaw)
		if !isValidGoalAction(a) {
			return TurnExecutionProposal{}, TurnContractMalformed, fmt.Sprintf("unknown goal_action %q in <turn_contract>", actRaw)
		}
		out.GoalAction = a
	}
	out.Objective = strings.TrimSpace(wire.Objective)
	if wire.TargetCount != nil {
		if *wire.TargetCount < 0 || *wire.TargetCount > 10000 {
			return TurnExecutionProposal{}, TurnContractMalformed, fmt.Sprintf("invalid target_count %d in <turn_contract>", *wire.TargetCount)
		}
		out.TargetCount = *wire.TargetCount
	}
	out.TimeWindow = strings.TrimSpace(wire.TimeWindow)
	out.Timezone = strings.TrimSpace(wire.Timezone)
	if tsf := strings.ToLower(strings.TrimSpace(wire.TimestampField)); tsf != "" {
		switch tsf {
		case "created_at", "published_at", "updated_at":
			out.TimestampField = tsf
		default:
			return TurnExecutionProposal{}, TurnContractMalformed, fmt.Sprintf("unknown timestamp_field %q in <turn_contract>", tsf)
		}
	}
	out.ResourceType = strings.TrimSpace(wire.ResourceType)
	out.SortOrder = strings.ToLower(strings.TrimSpace(wire.SortOrder))

	seenCap := make(map[ActionCapability]bool)
	for _, rawCap := range wire.Capabilities {
		c := ActionCapability(strings.ToLower(strings.TrimSpace(rawCap)))
		if c == "" || !allKnownActionCapabilities[c] {
			return TurnExecutionProposal{}, TurnContractMalformed, fmt.Sprintf("unknown capability %q in <turn_contract>", rawCap)
		}
		if !seenCap[c] {
			seenCap[c] = true
			out.Capabilities = append(out.Capabilities, c)
		}
	}
	for _, t := range append(wire.TargetFiles, wire.Targets...) {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			out.TargetFiles = appendUniqueString(out.TargetFiles, trimmed)
		}
	}
	for _, d := range append(wire.ExpectedDeliverables, wire.Deliverables...) {
		if trimmed := strings.TrimSpace(d); trimmed != "" {
			out.ExpectedDeliverables = appendUniqueString(out.ExpectedDeliverables, trimmed)
		}
	}
	if wire.RequiresToolEvidence != nil {
		out.RequiresToolEvidence = *wire.RequiresToolEvidence
	} else if out.Expectation == ExpectationDeliverableArtifact || out.Expectation == ExpectationStateChange || out.TargetCount > 0 {
		out.RequiresToolEvidence = true
	}
	if status, reason := validateProposalSemantics(out); status != TurnContractValid {
		return TurnExecutionProposal{}, status, reason
	}
	return out, TurnContractValid, ""
}

func validateProposalSemantics(p TurnExecutionProposal) (TurnContractStatus, string) {
	if p.SortOrder != "" && p.SortOrder != "timestamp_desc" && p.SortOrder != "timestamp_asc" {
		return TurnContractMalformed, fmt.Sprintf("unknown sort_order %q", p.SortOrder)
	}
	if p.GoalCategory != "" && !isValidGoalCategory(p.GoalCategory) {
		return TurnContractMalformed, fmt.Sprintf("unknown goal_category %q", p.GoalCategory)
	}
	if p.GoalAction != "" && !isValidGoalAction(p.GoalAction) {
		return TurnContractMalformed, fmt.Sprintf("unknown goal_action %q", p.GoalAction)
	}
	if p.TargetCount < 0 || p.TargetCount > 10000 {
		return TurnContractMalformed, fmt.Sprintf("invalid target_count %d", p.TargetCount)
	}
	if p.GoalCategory == GoalCategoryConversational {
		if p.Expectation == ExpectationStateChange || p.Expectation == ExpectationDeliverableArtifact {
			return TurnContractConflicting, fmt.Sprintf("goal_category %q conflicts with expectation %q", p.GoalCategory, p.Expectation)
		}
		for _, c := range p.Capabilities {
			if c != CapProjectRead {
				return TurnContractConflicting, fmt.Sprintf("goal_category %q conflicts with mutating capability %q", p.GoalCategory, c)
			}
		}
	}
	switch p.Expectation {
	case ExpectationDirectAnswer:
		for _, c := range p.Capabilities {
			if c != CapProjectRead {
				return TurnContractConflicting, fmt.Sprintf("expectation %q conflicts with mutating capability %q", p.Expectation, c)
			}
		}
		if len(p.TargetFiles) > 0 || len(p.ExpectedDeliverables) > 0 {
			return TurnContractConflicting, "expectation \"direct_answer\" conflicts with target_files or expected_deliverables"
		}
	case ExpectationStructuredPlan:
		for _, c := range p.Capabilities {
			if c != CapProjectRead {
				return TurnContractConflicting, fmt.Sprintf("expectation %q conflicts with mutating capability %q", p.Expectation, c)
			}
		}
	case ExpectationInspectionReport:
		for _, c := range p.Capabilities {
			switch c {
			case CapProjectWrite, CapDesktopControl, CapExternalMutation, CapScheduleWrite:
				return TurnContractConflicting, fmt.Sprintf("expectation %q conflicts with mutating capability %q", p.Expectation, c)
			}
		}
	}
	return TurnContractValid, ""
}

// SharedSlotBudget tracks aggregate operation limits across a parent ActionScope
// and all spawned child scopes so spawning multiple children cannot multiply quotas.
type SharedSlotBudget struct {
	mu           sync.Mutex
	parent       *SharedSlotBudget
	toolLimits   map[string]int
	effectLimits map[EffectKind]int
	toolUsed     map[string]int
	effectUsed   map[EffectKind]int
	claimedOps   map[string]bool
}

func newSharedSlotBudget(parent *SharedSlotBudget, byTool map[string]int, byEffect map[EffectKind]int) *SharedSlotBudget {
	if parent == nil && len(byTool) == 0 && len(byEffect) == 0 {
		return nil
	}
	b := &SharedSlotBudget{
		parent: parent, toolLimits: make(map[string]int, len(byTool)), effectLimits: maps.Clone(byEffect),
		toolUsed: make(map[string]int), effectUsed: make(map[EffectKind]int), claimedOps: make(map[string]bool),
	}
	if b.effectLimits == nil {
		b.effectLimits = make(map[EffectKind]int)
	}
	for k, v := range byTool {
		b.toolLimits[strings.ToLower(strings.TrimSpace(k))] = v
	}
	return b
}

func (b *SharedSlotBudget) hasLocalCapacityLocked(opKey, lowerTool string, effects []EffectKind) bool {
	if opKey != "" && b.claimedOps[opKey] {
		return true
	}
	if capLimit, ok := lookupToolSlotCap(b.toolLimits, lowerTool); ok && b.toolUsed[lowerTool] >= capLimit {
		return false
	}
	for _, eff := range effects {
		if capLimit, ok := b.effectLimits[eff]; ok && b.effectUsed[eff] >= capLimit {
			return false
		}
	}
	return true
}

// CanClaim checks whether this budget and all ancestor budgets still have remaining capacity.
func (b *SharedSlotBudget) CanClaim(opKey, canonicalTool string, effects []EffectKind) bool {
	if b == nil {
		return true
	}
	lowerTool, key := strings.ToLower(strings.TrimSpace(canonicalTool)), strings.TrimSpace(opKey)
	b.mu.Lock()
	ok, parent := b.hasLocalCapacityLocked(key, lowerTool, effects), b.parent
	b.mu.Unlock()
	return ok && (parent == nil || parent.CanClaim(key, lowerTool, effects))
}

// TryClaim atomically verifies capacity across self + ancestors and claims one slot for opKey.
func (b *SharedSlotBudget) TryClaim(opKey, canonicalTool string, effects []EffectKind) bool {
	if b == nil {
		return true
	}
	if !b.CanClaim(opKey, canonicalTool, effects) {
		return false
	}
	lowerTool, key := strings.ToLower(strings.TrimSpace(canonicalTool)), strings.TrimSpace(opKey)
	if b.parent != nil && !b.parent.TryClaim(key, lowerTool, effects) {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if key != "" && b.claimedOps[key] {
		return true
	}
	if !b.hasLocalCapacityLocked(key, lowerTool, effects) {
		return false
	}
	if key != "" {
		b.claimedOps[key] = true
	}
	b.toolUsed[lowerTool]++
	for _, eff := range effects {
		b.effectUsed[eff]++
	}
	return true
}

func lookupToolSlotCap(limits map[string]int, lowerTool string) (int, bool) {
	if n, ok := limits[lowerTool]; ok {
		return n, true
	}
	n, ok := limits["*"]
	return n, ok
}

func isAssistantWorkspacePath(root string) bool {
	slash := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(root))))
	return strings.HasSuffix(slash, "/.ttgide/assistant/workspace") || strings.Contains(slash, "/.ttgide/assistant/workspace/")
}

func ownerProjectRootForScope(root string) string {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	slashOrig := filepath.ToSlash(cleaned)
	slashLower := strings.ToLower(slashOrig)
	for _, marker := range []string{"/.ttgide/assistant/workspace", "/.ttgide/worktrees/", "/.ttgide/sandboxes/"} {
		if idx := strings.Index(slashLower, marker); idx > 0 {
			return filepath.Clean(filepath.FromSlash(slashOrig[:idx]))
		}
	}
	return cleaned
}

// ResolveHostCeilingScope computes the maximum ActionScope ceiling authorized by
// host configuration (permissionMode, planOnly, targetFiles, and workspace boundary).
func ResolveHostCeilingScope(permissionMode string, planOnly bool, targetFiles []string, workspaceRoot string) ActionScope {
	if planOnly || permissionMode == "plan" {
		sc := ReadOnlyActionScope("session_plan_only_mode")
		sc.WorkspaceRoot = workspaceRoot
		return sc
	}
	isAsst := isAssistantWorkspacePath(workspaceRoot)
	sc := ActionScope{
		Enforced: true,
		Source:   "session_permission_" + permissionMode,
		Capabilities: map[ActionCapability]bool{
			CapProjectRead: true, CapProjectWrite: !isAsst, CapScratchWrite: true, CapCommandExec: true,
			CapDesktopControl: true, CapExternalMutation: true, CapAgentDelegation: true, CapScheduleWrite: true,
		},
		AllowedTargets:                  append([]string(nil), targetFiles...),
		RestrictTargets:                 len(targetFiles) > 0,
		WorkspaceRoot:                   workspaceRoot,
		ExpiresAt:                       time.Now().Add(15 * time.Minute),
		DelegatedProjectWriteAuthorized: isAsst,
	}
	if permissionMode != "full" {
		sc.RequireApprovalFor = map[EffectKind]bool{
			EffectFileWrite: true, EffectSystem: true, EffectExternal: true, EffectSchedule: true,
		}
	}
	sc.SyncEffectsFromCapabilities()
	return sc
}

// IntersectScopeWithCeiling clamps a caller-provided ActionScope against hostCeiling
// without stripping top-level CapAgentDelegation when both scopes permit it.
func IntersectScopeWithCeiling(hostCeiling ActionScope, candidate ActionScope) ActionScope {
	if !hostCeiling.Enforced {
		return cloneActionScope(candidate)
	}
	if !candidate.Enforced {
		return cloneActionScope(hostCeiling)
	}
	out := cloneActionScope(candidate)
	if out.WorkspaceRoot == "" {
		out.WorkspaceRoot = hostCeiling.WorkspaceRoot
	}
	out.SessionID = firstNonEmptyString(out.SessionID, hostCeiling.SessionID)
	out.RequestID = firstNonEmptyString(out.RequestID, hostCeiling.RequestID)
	out.ExpiresAt = earliestNonZeroTime(hostCeiling.ExpiresAt, candidate.ExpiresAt, time.Now().Add(15*time.Minute))

	ceilCaps := hostCeiling.EffectiveCapabilities()
	candCaps := candidate.EffectiveCapabilities()
	merged := make(map[ActionCapability]bool, len(allKnownActionCapabilities))
	for c := range allKnownActionCapabilities {
		if ceilCaps[c] && candCaps[c] {
			merged[c] = true
		}
	}
	out.Capabilities = merged
	out.DelegatedProjectWriteAuthorized = hostCeiling.DelegatedProjectWriteAuthorized && candidate.DelegatedProjectWriteAuthorized && merged[CapAgentDelegation]
	out.SyncEffectsFromCapabilities()
	for eff := range out.AllowedEffects {
		if !hostCeiling.AllowedEffects[eff] || (candidate.AllowedEffects != nil && !candidate.AllowedEffects[eff]) {
			delete(out.AllowedEffects, eff)
		}
	}
	out.DisallowCommandExec = hostCeiling.DisallowCommandExec || candidate.DisallowCommandExec || !merged[CapCommandExec]
	out.DisallowIDEDelegation = hostCeiling.DisallowIDEDelegation || candidate.DisallowIDEDelegation || !merged[CapAgentDelegation]
	out.AllowedTargets, out.RestrictTargets = intersectTargetSlices(
		out.WorkspaceRoot,
		hostCeiling.AllowedTargets, hostCeiling.RestrictTargets || len(hostCeiling.AllowedTargets) > 0,
		candidate.AllowedTargets, candidate.RestrictTargets || len(candidate.AllowedTargets) > 0,
	)
	if len(hostCeiling.RequireApprovalFor) > 0 && !candidate.TaskGrantApproved {
		if out.RequireApprovalFor == nil {
			out.RequireApprovalFor = make(map[EffectKind]bool, len(hostCeiling.RequireApprovalFor))
		}
		for k, v := range hostCeiling.RequireApprovalFor {
			if v {
				out.RequireApprovalFor[k] = true
			}
		}
	}
	out.AuthorizedSlotsByTool = intersectToolSlotMaps(hostCeiling.AuthorizedSlotsByTool, candidate.AuthorizedSlotsByTool)
	out.AuthorizedSlotsByEffect = intersectEffectSlotMaps(hostCeiling.AuthorizedSlotsByEffect, candidate.AuthorizedSlotsByEffect)
	if len(out.AuthorizedSlotsByTool) > 0 || len(out.AuthorizedSlotsByEffect) > 0 || candidate.sharedBudget != nil {
		out.sharedBudget = newSharedSlotBudget(candidate.sharedBudget, out.AuthorizedSlotsByTool, out.AuthorizedSlotsByEffect)
	}
	return out
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ApplyHostTaskGrantToCeiling derives a least-privilege TrustedTaskScope (Tier 2) by
// intersecting a verifiable HostTaskGrant with hostCeiling (Tier 1).
func ApplyHostTaskGrantToCeiling(hostCeiling ActionScope, grant HostTaskGrant) ActionScope {
	out := cloneActionScope(hostCeiling)
	ceilCaps := hostCeiling.EffectiveCapabilities()
	wanted := make(map[ActionCapability]bool, len(grant.Capabilities)+1)
	if ceilCaps[CapProjectRead] {
		wanted[CapProjectRead] = true
	}
	rawGrantWantsProjectWrite := false
	for _, c := range grant.Capabilities {
		if c == CapProjectWrite {
			rawGrantWantsProjectWrite = true
		}
		if ceilCaps[c] {
			wanted[c] = true
		}
	}
	out.Capabilities = wanted
	out.DelegatedProjectWriteAuthorized = hostCeiling.DelegatedProjectWriteAuthorized && wanted[CapAgentDelegation] && rawGrantWantsProjectWrite
	out.TaskGrantApproved = true
	approvedCaps := make(map[ActionCapability]bool, len(grant.Capabilities))
	for _, c := range grant.Capabilities {
		if ceilCaps[c] {
			approvedCaps[c] = true
		}
	}
	if ceilCaps[CapProjectRead] {
		approvedCaps[CapProjectRead] = true
	}
	out.ApprovedCapabilities = approvedCaps
	out.RequireApprovalFor = nil
	out.SyncEffectsFromCapabilities()
	if len(grant.TargetFiles) > 0 && !grant.AllowAllWorkspaceTargets {
		out.AllowedTargets, out.RestrictTargets = intersectTargetSlices(
			out.WorkspaceRoot,
			hostCeiling.AllowedTargets, hostCeiling.RestrictTargets || len(hostCeiling.AllowedTargets) > 0,
			grant.TargetFiles, true,
		)
	}
	if grant.MaxMutatingOps > 0 {
		if out.AuthorizedSlotsByEffect == nil {
			out.AuthorizedSlotsByEffect = make(map[EffectKind]int)
		}
		if cur, ok := out.AuthorizedSlotsByEffect[EffectFileWrite]; !ok || grant.MaxMutatingOps < cur {
			out.AuthorizedSlotsByEffect[EffectFileWrite] = grant.MaxMutatingOps
		}
		out = out.WithSharedSlotBudget()
	}
	src := strings.TrimSpace(grant.Source)
	if src == "" {
		src = "explicit_host_task_grant"
	}
	out.Source = hostCeiling.Source + "/task_grant:" + src
	return out
}

// MissingProposedCapabilities returns capabilities requested in proposal that are
// permitted by hostCeiling (or delegated project write on Assistant) yet absent from trustedScope.
func MissingProposedCapabilities(trustedScope, hostCeiling ActionScope, proposal TurnExecutionProposal) []ActionCapability {
	trustedCaps := trustedScope.EffectiveCapabilities()
	ceilCaps := hostCeiling.EffectiveCapabilities()
	var missing []ActionCapability
	for _, c := range proposal.Capabilities {
		if c == CapProjectRead {
			continue
		}
		if c == CapProjectWrite && isAssistantWorkspacePath(hostCeiling.WorkspaceRoot) {
			if hostCeiling.DelegatedProjectWriteAuthorized && !trustedScope.DelegatedProjectWriteAuthorized {
				missing = appendUniqueCapability(missing, CapProjectWrite)
			}
			continue
		}
		if ceilCaps[c] && !trustedCaps[c] {
			missing = appendUniqueCapability(missing, c)
		}
	}
	if proposal.Expectation == ExpectationStateChange && isAssistantWorkspacePath(hostCeiling.WorkspaceRoot) &&
		slicesContainsCap(proposal.Capabilities, CapAgentDelegation) &&
		hostCeiling.DelegatedProjectWriteAuthorized && !trustedScope.DelegatedProjectWriteAuthorized {
		missing = appendUniqueCapability(missing, CapProjectWrite)
	}
	return missing
}

func slicesContainsCap(caps []ActionCapability, want ActionCapability) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

// ResolveTaskAuthorization computes Tier 1 (HostCeiling) and Tier 2 (TrustedTaskScope)
// strictly from verifiable host provenance. Partial host sources (verifyCmd, targetFiles,
// RequestedPatch, approved plan, WithIDEDelegationRequired, WithHostOperationGrant) grant
// ONLY the specific capabilities/targets justified by that source and NEVER open full hostCeiling.
// Ungranted tasks default to [CapProjectRead].
func ResolveTaskAuthorization(
	ctx context.Context,
	permissionMode string,
	hostCeiling ActionScope,
	planningRequest bool,
	planExecutionRequest bool,
	approvedPlan *Plan,
	requestedPatch *ertb.V4PatchDirective,
	verifyCmd string,
	scopeTargetFiles []string,
	workspaceRoot string,
) TaskAuthorization {
	readOnlyFromCeiling := func(reason string) ActionScope {
		ro := NarrowActionScopeByProposal(hostCeiling, TurnExecutionProposal{
			Expectation:  ExpectationInspectionReport,
			Capabilities: []ActionCapability{CapProjectRead},
		})
		ro.DelegatedProjectWriteAuthorized = false
		ro.TaskGrantApproved = false
		ro.AllowReadOnlySubagent = hostCeiling.HasCapability(CapAgentDelegation)
		ro.Source = hostCeiling.Source + "/" + reason
		return ro
	}

	if ctx != nil {
		if callerSc, hasCallerSc := ctx.Value(actionScopeContextKey{}).(ActionScope); hasCallerSc && callerSc.Enforced {
			clamped := IntersectScopeWithCeiling(hostCeiling, callerSc)
			return TaskAuthorization{
				HostCeiling:          hostCeiling,
				TrustedTaskScope:     clamped,
				Provenance:           "explicit_action_scope:" + callerSc.Source,
				HasExplicitTaskGrant: true,
			}
		}
	}

	if planningRequest || permissionMode == "plan" {
		ro := ReadOnlyActionScope("session_plan_only_mode")
		ro.WorkspaceRoot = workspaceRoot
		ro.SessionID = hostCeiling.SessionID
		ro.RequestID = hostCeiling.RequestID
		return TaskAuthorization{
			HostCeiling:          hostCeiling,
			TrustedTaskScope:     ro,
			Provenance:           "session_plan_only_mode",
			HasExplicitTaskGrant: true,
		}
	}

	if ctx != nil {
		if taskGrant, hasTaskGrant := HostTaskGrantFromContext(ctx); hasTaskGrant {
			granted := ApplyHostTaskGrantToCeiling(hostCeiling, taskGrant)
			return TaskAuthorization{
				HostCeiling:          hostCeiling,
				TrustedTaskScope:     granted,
				Provenance:           "host_task_grant:" + taskGrant.Source,
				HasExplicitTaskGrant: true,
			}
		}
		if ctxProp, hasCtxProp := TurnExecutionProposalFromContext(ctx); hasCtxProp {
			if status, _ := validateProposalSemantics(ctxProp); status != TurnContractValid {
				return TaskAuthorization{
					HostCeiling:          hostCeiling,
					TrustedTaskScope:     readOnlyFromCeiling("invalid_context_proposal_readonly"),
					Provenance:           "invalid_context_proposal_readonly",
					HasExplicitTaskGrant: true,
				}
			}
			narrowed := NarrowActionScopeByProposal(hostCeiling, ctxProp)
			narrowed.Source = hostCeiling.Source + "/host_context_proposal"
			return TaskAuthorization{
				HostCeiling:          hostCeiling,
				TrustedTaskScope:     narrowed,
				Provenance:           "host_context_proposal",
				HasExplicitTaskGrant: true,
			}
		}
	}

	hasApprovedPlanExec := planExecutionRequest && approvedPlan != nil && approvedPlan.IsApproved()
	ideDelegReq := requireIDEDelegation(ctx)
	legacyGrant := hostOperationGrantFromContext(ctx)
	hasVerifyCmd := strings.TrimSpace(verifyCmd) != ""
	hasTargetFiles := len(scopeTargetFiles) > 0

	if hasApprovedPlanExec || requestedPatch != nil || hasVerifyCmd || hasTargetFiles || ideDelegReq || legacyGrant != "" {
		isAsst := isAssistantWorkspacePath(workspaceRoot)
		ceilCaps := hostCeiling.EffectiveCapabilities()
		partialCaps := map[ActionCapability]bool{
			CapProjectRead: ceilCaps[CapProjectRead],
		}
		var partialTargets []string
		partialRestrict := false
		var reasons []string
		maxMutOps := 0

		if requestedPatch != nil {
			reasons = append(reasons, "explicit_user_patch")
			if isAsst || strings.Contains(strings.ToLower(filepath.ToSlash(requestedPatch.TargetFile)), "/.ttgide/") {
				partialCaps[CapScratchWrite] = ceilCaps[CapScratchWrite]
			} else {
				partialCaps[CapProjectWrite] = ceilCaps[CapProjectWrite]
			}
			partialTargets, partialRestrict = intersectTargetSlices(workspaceRoot, partialTargets, partialRestrict, []string{requestedPatch.TargetFile}, true)
			maxMutOps = 1
		}
		if hasApprovedPlanExec {
			reasons = append(reasons, "approved_plan_execution")
			if isAsst {
				partialCaps[CapScratchWrite] = ceilCaps[CapScratchWrite]
			} else {
				partialCaps[CapProjectWrite] = ceilCaps[CapProjectWrite]
			}
			var planTargets []string
			allStepsSpecifyFiles := len(approvedPlan.Steps) > 0
			for _, st := range approvedPlan.Steps {
				if len(st.Files) == 0 {
					allStepsSpecifyFiles = false
				} else {
					for _, f := range st.Files {
						planTargets = appendUniqueString(planTargets, f)
					}
				}
			}
			if allStepsSpecifyFiles && len(planTargets) > 0 {
				partialTargets, partialRestrict = intersectTargetSlices(workspaceRoot, partialTargets, partialRestrict, planTargets, true)
			}
			if hasVerifyCmd {
				partialCaps[CapCommandExec] = ceilCaps[CapCommandExec]
			}
		}
		if hasTargetFiles {
			reasons = append(reasons, "explicit_target_files")
			if isAsst {
				partialCaps[CapScratchWrite] = ceilCaps[CapScratchWrite]
			} else {
				partialCaps[CapProjectWrite] = ceilCaps[CapProjectWrite]
			}
			partialTargets, partialRestrict = intersectTargetSlices(workspaceRoot, partialTargets, partialRestrict, scopeTargetFiles, true)
		}
		if hasVerifyCmd {
			reasons = append(reasons, "explicit_verify_cmd")
			partialCaps[CapCommandExec] = ceilCaps[CapCommandExec]
		}
		if ideDelegReq {
			reasons = append(reasons, "explicit_ide_delegation_prefix")
			partialCaps[CapAgentDelegation] = ceilCaps[CapAgentDelegation]
		}
		if legacyGrant != "" {
			reasons = append(reasons, "grant_"+legacyGrant)
			switch strings.ToLower(legacyGrant) {
			case "verify_command", "command_exec":
				partialCaps[CapCommandExec] = ceilCaps[CapCommandExec]
			case "scratch_write":
				partialCaps[CapScratchWrite] = ceilCaps[CapScratchWrite]
			case "ide_delegation", "agent_delegation":
				partialCaps[CapAgentDelegation] = ceilCaps[CapAgentDelegation]
			case "readonly", "project_read":
				// keep read-only
			default:
				if isAsst {
					partialCaps[CapScratchWrite] = ceilCaps[CapScratchWrite]
				} else {
					partialCaps[CapProjectWrite] = ceilCaps[CapProjectWrite]
				}
			}
		}

		out := cloneActionScope(hostCeiling)
		out.Capabilities = partialCaps
		// Partial grants NEVER authorize delegated project writes unless explicitly granted via HostTaskGrant.
		out.DelegatedProjectWriteAuthorized = false
		if hasApprovedPlanExec || requestedPatch != nil {
			out.TaskGrantApproved = true
			out.RequireApprovalFor = nil
		}
		out.SyncEffectsFromCapabilities()
		out.AllowedTargets, out.RestrictTargets = intersectTargetSlices(
			workspaceRoot,
			hostCeiling.AllowedTargets, hostCeiling.RestrictTargets || len(hostCeiling.AllowedTargets) > 0,
			partialTargets, partialRestrict,
		)
		if requestedPatch != nil {
			patchCopy := *requestedPatch
			out.RequestedPatch = &patchCopy
		}
		if maxMutOps > 0 {
			if out.AuthorizedSlotsByEffect == nil {
				out.AuthorizedSlotsByEffect = make(map[EffectKind]int)
			}
			out.AuthorizedSlotsByEffect[EffectFileWrite] = maxMutOps
			out = out.WithSharedSlotBudget()
		}
		provenance := strings.Join(reasons, "+")
		out.Source = hostCeiling.Source + "/" + provenance
		return TaskAuthorization{
			HostCeiling:          hostCeiling,
			TrustedTaskScope:     out,
			Provenance:           provenance,
			HasExplicitTaskGrant: true,
		}
	}

	return TaskAuthorization{
		HostCeiling:             hostCeiling,
		TrustedTaskScope:        readOnlyFromCeiling("ungranted_default_readonly"),
		Provenance:              "ungranted_default_readonly",
		HasExplicitTaskGrant:    false,
		AllowInteractiveUpgrade: permissionMode != "plan",
	}
}

// ResolveTaskAuthorizationScope preserves the two-value helper signature around ResolveTaskAuthorization.
func ResolveTaskAuthorizationScope(
	ctx context.Context,
	permissionMode string,
	hostCeiling ActionScope,
	planningRequest bool,
	planExecutionRequest bool,
	approvedPlan *Plan,
	requestedPatch *ertb.V4PatchDirective,
	verifyCmd string,
	scopeTargetFiles []string,
	workspaceRoot string,
) (ActionScope, bool) {
	auth := ResolveTaskAuthorization(
		ctx,
		permissionMode,
		hostCeiling,
		planningRequest,
		planExecutionRequest,
		approvedPlan,
		requestedPatch,
		verifyCmd,
		scopeTargetFiles,
		workspaceRoot,
	)
	return auth.TrustedTaskScope, auth.HasExplicitTaskGrant
}

// NarrowActionScopeByProposal monotonically intersects ceiling with proposal.
// Callers MUST pass TrustedTaskScope (Tier 2) — never raw HostCeiling on an ungranted task!
func NarrowActionScopeByProposal(ceiling ActionScope, proposal TurnExecutionProposal) ActionScope {
	if !ceiling.Enforced {
		return ceiling
	}
	out := cloneActionScope(ceiling)
	ceilCaps := ceiling.EffectiveCapabilities()
	requested := make(map[ActionCapability]bool, len(proposal.Capabilities)+1)
	for _, c := range proposal.Capabilities {
		if allKnownActionCapabilities[c] {
			requested[c] = true
		}
	}
	if len(requested) == 0 || ceilCaps[CapProjectRead] {
		requested[CapProjectRead] = ceilCaps[CapProjectRead]
	}
	narrowed := make(map[ActionCapability]bool, len(ceilCaps))
	for k, allowed := range ceilCaps {
		if allowed && requested[k] {
			narrowed[k] = true
		}
	}
	out.Capabilities = narrowed
	out.DelegatedProjectWriteAuthorized = ceiling.DelegatedProjectWriteAuthorized && narrowed[CapAgentDelegation] &&
		(requested[CapProjectWrite] || proposal.Expectation == ExpectationStateChange)
	out.SyncEffectsFromCapabilities()
	out.AllowReadOnlySubagent = !narrowed[CapAgentDelegation] && narrowed[CapProjectRead] && (ceilCaps[CapAgentDelegation] || ceiling.AllowReadOnlySubagent) && proposal.Expectation != ExpectationDirectAnswer
	if len(proposal.TargetFiles) > 0 && (narrowed[CapProjectWrite] || out.DelegatedProjectWriteAuthorized) {
		out.AllowedTargets, out.RestrictTargets = intersectTargetSlices(
			out.WorkspaceRoot, out.AllowedTargets, out.RestrictTargets || len(out.AllowedTargets) > 0, proposal.TargetFiles, true,
		)
	}
	if proposal.Expectation != "" {
		out.Source = ceiling.Source + "/turn_contract_" + string(proposal.Expectation)
	} else {
		out.Source = ceiling.Source + "/turn_contract_narrowed"
	}
	return out
}

func scopeHasAnyMutationCapability(scope ActionScope) bool {
	caps := scope.EffectiveCapabilities()
	return caps[CapProjectWrite] || caps[CapScratchWrite] || caps[CapExternalMutation] ||
		caps[CapScheduleWrite] || caps[CapDesktopControl] ||
		(caps[CapAgentDelegation] && scope.DelegatedProjectWriteAuthorized)
}

// RefineCompletionContractByProposal applies structured objective predicates from
// the model's TurnExecutionProposal, strictly clamped to effectiveScope (Tier 4) so
// an unauthorized model proposal can never impose mutating obligations on a read-only scope.
func RefineCompletionContractByProposal(base CompletionContract, proposal TurnExecutionProposal, effectiveScope ActionScope) CompletionContract {
	out := base
	canMutate := scopeHasAnyMutationCapability(effectiveScope)
	canDeliverArtifact := effectiveScope.HasCapability(CapScratchWrite) || effectiveScope.HasCapability(CapProjectWrite)

	effectiveExp := proposal.Expectation
	if effectiveExp == ExpectationStateChange && !canMutate {
		effectiveExp = ExpectationInspectionReport
	}
	if effectiveExp == ExpectationDeliverableArtifact && !canDeliverArtifact {
		effectiveExp = ExpectationInspectionReport
	}
	if out.Expectation == ExpectationDefault && effectiveExp != ExpectationDefault {
		out.Expectation = effectiveExp
	}
	if (proposal.RequiresToolEvidence && (effectiveExp != ExpectationInspectionReport || base.RequiresAction)) ||
		effectiveExp == ExpectationDeliverableArtifact || effectiveExp == ExpectationStateChange {
		out.RequiresAction = true
	}
	for _, capName := range proposal.Capabilities {
		if effectiveScope.HasCapability(capName) && capName != CapProjectRead {
			out.RequiredCapabilities = appendUniqueCapability(out.RequiredCapabilities, capName)
		}
	}
	if effectiveExp == ExpectationStateChange && canMutate {
		out.RequiresStateMutation = true
		if len(proposal.TargetFiles) > 0 {
			if effectiveScope.Enforced && (effectiveScope.RestrictTargets || len(effectiveScope.AllowedTargets) > 0) {
				clamped, _ := intersectTargetSlices(effectiveScope.WorkspaceRoot, effectiveScope.AllowedTargets, true, proposal.TargetFiles, true)
				for _, tf := range clamped {
					out.TargetFiles = appendUniqueString(out.TargetFiles, tf)
				}
			} else {
				for _, tf := range proposal.TargetFiles {
					out.TargetFiles = appendUniqueString(out.TargetFiles, tf)
				}
			}
		}
	}
	if effectiveExp == ExpectationDeliverableArtifact || (canDeliverArtifact && len(proposal.ExpectedDeliverables) > 0) {
		out.RequiresDeliverableArtifact = true
		out.RequiresAction = true
		for _, deliv := range proposal.ExpectedDeliverables {
			out.ExpectedDeliverables = appendUniqueString(out.ExpectedDeliverables, deliv)
		}
	}
	return out
}

func appendUniqueCapability(list []ActionCapability, item ActionCapability) []ActionCapability {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}

func appendUniqueString(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" {
		return list
	}
	for _, existing := range list {
		if strings.EqualFold(existing, item) {
			return list
		}
	}
	return append(list, item)
}

func cloneActionScope(s ActionScope) ActionScope {
	out := s
	out.AllowedTargets = append([]string(nil), s.AllowedTargets...)
	out.AllowedEffects = maps.Clone(s.AllowedEffects)
	out.Capabilities = maps.Clone(s.Capabilities)
	out.ApprovedCapabilities = maps.Clone(s.ApprovedCapabilities)
	out.RequireApprovalFor = maps.Clone(s.RequireApprovalFor)
	out.ExpectedFileSHA256 = maps.Clone(s.ExpectedFileSHA256)
	out.AuthorizedSlotsByTool = maps.Clone(s.AuthorizedSlotsByTool)
	out.AuthorizedSlotsByEffect = maps.Clone(s.AuthorizedSlotsByEffect)
	if s.RequestedPatch != nil {
		patchCopy := *s.RequestedPatch
		out.RequestedPatch = &patchCopy
	}
	return out
}

func intersectTargetSlices(wsRoot string, a []string, aConstrained bool, b []string, bConstrained bool) ([]string, bool) {
	switch {
	case !aConstrained && !bConstrained:
		return nil, false
	case aConstrained && !bConstrained:
		return append([]string(nil), a...), true
	case !aConstrained && bConstrained:
		return append([]string(nil), b...), true
	}
	bCanon := make(map[string]bool, len(b))
	for _, item := range b {
		if strings.TrimSpace(item) != "" {
			bCanon[strings.ToLower(scopeTargetPath(wsRoot, item))] = true
		}
	}
	seen := make(map[string]bool, len(a))
	var out []string
	for _, item := range a {
		if strings.TrimSpace(item) == "" {
			continue
		}
		if key := strings.ToLower(scopeTargetPath(wsRoot, item)); bCanon[key] && !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
	}
	// Crucial: when len(out) == 0, RestrictTargets remains true so A ∩ B = ∅ blocks all writes!
	return out, true
}

func rebasePathForChild(rawPath, parentRoot, childRoot string) string {
	if !filepath.IsAbs(rawPath) || parentRoot == "" || childRoot == "" {
		return rawPath
	}
	if rel, err := filepath.Rel(parentRoot, rawPath); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Join(childRoot, rel)
	}
	return rawPath
}

// IntersectChildActionScope guarantees that any spawned Child Agent (Subagent or
// delegated IDE Coding Agent) never exceeds its Parent ActionScope across effects,
// orthogonal capabilities, targets (preserving empty intersections), workspace identity,
// approval requirements, expiration, slot limits, shared aggregate budgets, exact patches,
// and file postconditions.
func IntersectChildActionScope(parent ActionScope, childDefault ActionScope, childWorkspaceRoot string) ActionScope {
	if !parent.Enforced {
		out := cloneActionScope(childDefault)
		if strings.TrimSpace(childWorkspaceRoot) != "" {
			out.WorkspaceRoot = childWorkspaceRoot
		}
		return out
	}
	targetWS := strings.TrimSpace(childWorkspaceRoot)
	if targetWS == "" {
		targetWS = strings.TrimSpace(childDefault.WorkspaceRoot)
	}
	if targetWS == "" {
		targetWS = strings.TrimSpace(parent.WorkspaceRoot)
	}

	child := cloneActionScope(childDefault)
	child.Enforced = true
	child.Source = "child_inherited(" + parent.Source + ")"
	child.WorkspaceRoot = targetWS

	// 1. Expiration: preserve earliest non-zero deadline (including already-expired deadlines).
	child.ExpiresAt = earliestNonZeroTime(parent.ExpiresAt, childDefault.ExpiresAt, time.Now().Add(15*time.Minute))

	// 2. Workspace identity: child workspace must belong to the same owner project root.
	parentOwner := ownerProjectRootForScope(parent.WorkspaceRoot)
	if parentOwner != "" && targetWS != "" && !isPathContainedInWorkspace(parentOwner, targetWS) {
		child.AllowedEffects = map[EffectKind]bool{}
		child.Capabilities = map[ActionCapability]bool{}
		child.AllowedTargets = nil
		child.RestrictTargets = true
		child.DisallowCommandExec = true
		child.DisallowIDEDelegation = true
		child.AllowReadOnlySubagent = false
		child.Source = "child_foreign_workspace_blocked(" + parent.Source + ")"
		return child
	}

	// 3. Capabilities & AllowedEffects intersection.
	parentCaps, childCaps := parent.EffectiveCapabilities(), childDefault.EffectiveCapabilities()
	mergedCaps := make(map[ActionCapability]bool, len(allKnownActionCapabilities))
	for c := range allKnownActionCapabilities {
		if parentCaps[c] && childCaps[c] {
			mergedCaps[c] = true
		}
	}
	if isAssistantWorkspacePath(parent.WorkspaceRoot) && !isAssistantWorkspacePath(targetWS) &&
		parent.DelegatedProjectWriteAuthorized && parentCaps[CapAgentDelegation] && !parent.DisallowIDEDelegation && childCaps[CapProjectWrite] {
		mergedCaps[CapProjectWrite] = true
	}
	if parent.AllowReadOnlySubagent && !parentCaps[CapAgentDelegation] {
		mergedCaps = map[ActionCapability]bool{CapProjectRead: parentCaps[CapProjectRead] && childCaps[CapProjectRead]}
	}
	mergedCaps[CapAgentDelegation] = false
	child.Capabilities = mergedCaps
	child.DelegatedProjectWriteAuthorized = false
	child.TaskGrantApproved = parent.TaskGrantApproved && (len(parent.RequireApprovalFor) == 0)
	if len(parent.ApprovedCapabilities) > 0 {
		childApproved := make(map[ActionCapability]bool, len(mergedCaps))
		for c, ok := range mergedCaps {
			if ok && (parent.ApprovedCapabilities[c] || (c == CapProjectWrite && parent.DelegatedProjectWriteAuthorized && parent.ApprovedCapabilities[CapAgentDelegation])) {
				childApproved[c] = true
			}
		}
		child.ApprovedCapabilities = childApproved
	}
	child.SyncEffectsFromCapabilities()

	for k := range child.AllowedEffects {
		if !childDefault.AllowedEffects[k] {
			delete(child.AllowedEffects, k)
		}
		if !parent.AllowedEffects[k] && !(k == EffectFileWrite && mergedCaps[CapProjectWrite] && isAssistantWorkspacePath(parent.WorkspaceRoot)) {
			delete(child.AllowedEffects, k)
		}
	}
	child.DisallowCommandExec = parent.DisallowCommandExec || childDefault.DisallowCommandExec || !mergedCaps[CapCommandExec]
	child.DisallowIDEDelegation = true
	child.AllowReadOnlySubagent = false
	child.TrustDynamicMCPEffects = parent.TrustDynamicMCPEffects && childDefault.TrustDynamicMCPEffects && mergedCaps[CapExternalMutation]

	// 4. RequireApprovalFor union.
	if len(parent.RequireApprovalFor) > 0 || len(childDefault.RequireApprovalFor) > 0 {
		req := make(map[EffectKind]bool)
		for k, v := range childDefault.RequireApprovalFor {
			if v {
				req[k] = true
			}
		}
		for k, v := range parent.RequireApprovalFor {
			if v {
				req[k] = true
			}
		}
		child.RequireApprovalFor = req
	}

	// 5. AllowedTargets intersection (preserving empty intersection via RestrictTargets=true).
	rebaseBase := parentOwner
	if rebaseBase == "" {
		rebaseBase = parent.WorkspaceRoot
	}
	rebasedParent := make([]string, 0, len(parent.AllowedTargets))
	for _, t := range parent.AllowedTargets {
		rebasedParent = append(rebasedParent, rebasePathForChild(t, rebaseBase, targetWS))
	}
	child.AllowedTargets, child.RestrictTargets = intersectTargetSlices(
		targetWS,
		rebasedParent, parent.RestrictTargets || len(parent.AllowedTargets) > 0,
		childDefault.AllowedTargets, childDefault.RestrictTargets || len(childDefault.AllowedTargets) > 0,
	)

	// 6. Per-tool & per-effect slot limits + shared aggregate parent-child budget.
	child.AuthorizedSlotsByTool = intersectToolSlotMaps(parent.AuthorizedSlotsByTool, childDefault.AuthorizedSlotsByTool)
	child.AuthorizedSlotsByEffect = intersectEffectSlotMaps(parent.AuthorizedSlotsByEffect, childDefault.AuthorizedSlotsByEffect)
	if len(child.AuthorizedSlotsByTool) > 0 || len(child.AuthorizedSlotsByEffect) > 0 || parent.sharedBudget != nil {
		child.sharedBudget = newSharedSlotBudget(parent.sharedBudget, child.AuthorizedSlotsByTool, child.AuthorizedSlotsByEffect)
	}

	// 7 & 8. Exact ERTB patch & ExpectedFileSHA256 postconditions inheritance + conflict revocation.
	hasConflict := false
	switch {
	case parent.RequestedPatch != nil && childDefault.RequestedPatch != nil:
		if *parent.RequestedPatch != *childDefault.RequestedPatch {
			hasConflict = true
		} else {
			pCopy := *parent.RequestedPatch
			child.RequestedPatch = &pCopy
		}
	case parent.RequestedPatch != nil:
		pCopy := *parent.RequestedPatch
		child.RequestedPatch = &pCopy
	case childDefault.RequestedPatch != nil:
		pCopy := *childDefault.RequestedPatch
		child.RequestedPatch = &pCopy
	}
	if len(parent.ExpectedFileSHA256) > 0 || len(childDefault.ExpectedFileSHA256) > 0 {
		mergedHashes := make(map[string]string, len(parent.ExpectedFileSHA256)+len(childDefault.ExpectedFileSHA256))
		canonHashes := make(map[string]string)
		for p, h := range childDefault.ExpectedFileSHA256 {
			mergedHashes[p] = h
			canonHashes[strings.ToLower(scopeTargetPath(targetWS, p))] = strings.ToLower(strings.TrimSpace(h))
		}
		for p, h := range parent.ExpectedFileSHA256 {
			rebased := rebasePathForChild(p, rebaseBase, targetWS)
			canon := strings.ToLower(scopeTargetPath(targetWS, rebased))
			wantLower := strings.ToLower(strings.TrimSpace(h))
			if existing, exists := canonHashes[canon]; exists && existing != wantLower {
				hasConflict = true
			}
			canonHashes[canon] = wantLower
			mergedHashes[rebased] = h
		}
		child.ExpectedFileSHA256 = mergedHashes
	}
	if hasConflict {
		delete(child.AllowedEffects, EffectFileWrite)
		child.Capabilities[CapProjectWrite] = false
		child.Capabilities[CapScratchWrite] = false
		child.SyncEffectsFromCapabilities()
	}
	return child
}

func earliestNonZeroTime(a, b, fallback time.Time) time.Time {
	switch {
	case !a.IsZero() && !b.IsZero():
		if a.Before(b) {
			return a
		}
		return b
	case !a.IsZero():
		return a
	case !b.IsZero():
		return b
	default:
		return fallback
	}
}

func intersectToolSlotMaps(parentMap, childMap map[string]int) map[string]int {
	if len(parentMap) == 0 && len(childMap) == 0 {
		return nil
	}
	keys := make(map[string]bool)
	for k := range parentMap {
		keys[strings.ToLower(strings.TrimSpace(k))] = true
	}
	for k := range childMap {
		keys[strings.ToLower(strings.TrimSpace(k))] = true
	}
	out := make(map[string]int, len(keys))
	for k := range keys {
		pVal, pOK := lookupToolSlotCap(parentMap, k)
		cVal, cOK := lookupToolSlotCap(childMap, k)
		if pOK && cOK {
			out[k] = min(pVal, cVal)
		} else if pOK {
			out[k] = pVal
		} else if cOK {
			out[k] = cVal
		}
	}
	return out
}

func intersectEffectSlotMaps(parentMap, childMap map[EffectKind]int) map[EffectKind]int {
	if len(parentMap) == 0 && len(childMap) == 0 {
		return nil
	}
	out := maps.Clone(childMap)
	if out == nil {
		out = make(map[EffectKind]int, len(parentMap))
	}
	for k, pVal := range parentMap {
		if cVal, ok := out[k]; ok {
			out[k] = min(pVal, cVal)
		} else {
			out[k] = pVal
		}
	}
	return out
}

// NarrowSubagentActionScope constructs a parent-bounded ActionScope for a Subagent.
func NarrowSubagentActionScope(parentCtx context.Context, permissionMode, workspaceRoot string) ActionScope {
	allowMutate := permissionMode != "plan"
	childBase := ActionScope{
		Enforced: true,
		Source:   "subagent_default_" + permissionMode,
		Capabilities: map[ActionCapability]bool{
			CapProjectRead: true, CapProjectWrite: allowMutate && !isAssistantWorkspacePath(workspaceRoot),
			CapScratchWrite: allowMutate, CapCommandExec: allowMutate, CapDesktopControl: false,
			CapExternalMutation: allowMutate, CapAgentDelegation: false, CapScheduleWrite: false,
		},
		WorkspaceRoot: workspaceRoot,
		ExpiresAt:     time.Now().Add(15 * time.Minute),
	}
	if permissionMode != "full" && permissionMode != "plan" {
		childBase.RequireApprovalFor = map[EffectKind]bool{
			EffectFileWrite: true, EffectSystem: true, EffectExternal: true, EffectSchedule: true,
		}
	}
	childBase.SyncEffectsFromCapabilities()
	if parentCtx != nil {
		if parentScope, ok := parentCtx.Value(actionScopeContextKey{}).(ActionScope); ok && parentScope.Enforced {
			return IntersectChildActionScope(parentScope, childBase, workspaceRoot)
		}
	}
	return childBase
}

// NarrowIDEDelegationActionScope verifies that the parent ActionScope permits IDE
// Coding Agent delegation and returns the strictly intersected child ActionScope.
func NarrowIDEDelegationActionScope(parentCtx context.Context, childPermissionMode, projectWorkspaceRoot string) (ActionScope, error) {
	childBase := ResolveHostCeilingScope(childPermissionMode, childPermissionMode == "plan", nil, projectWorkspaceRoot)
	if parentCtx == nil {
		return childBase, nil
	}
	parentScope, ok := parentCtx.Value(actionScopeContextKey{}).(ActionScope)
	if !ok || !parentScope.Enforced {
		return childBase, nil
	}
	if !parentScope.AllowedEffects[EffectSystem] || parentScope.DisallowIDEDelegation || !parentScope.HasCapability(CapAgentDelegation) {
		return ActionScope{}, fmt.Errorf("ACTION_OUT_OF_SCOPE: parent ActionScope (source=%s) prohibits IDE Coding Agent delegation", parentScope.Source)
	}
	child := IntersectChildActionScope(parentScope, childBase, projectWorkspaceRoot)
	if child.HasCapability(CapProjectRead) {
		child.AllowReadOnlySubagent = true
	}
	return child, nil
}
