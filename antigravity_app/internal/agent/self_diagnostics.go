// File: internal/agent/self_diagnostics.go
// Purpose: Read-only, session-scoped, secret/PII-redacted Assistant self-diagnostics tool
//          ("diagnose_session") reusing existing ExecutionReceipts, UsageAccumulator,
//          session transcripts, executed_ops ledgers, checkpoints, and optional host SQLite telemetry.
//          Always classifies findings explicitly as VERIFIED, SUSPECTED, or UNKNOWN and never
//          mutates runtime state, configuration, or workspace files.

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"ttgide/internal/capabilities"
)

const (
	DiagnosticStatusVerified  = "VERIFIED"
	DiagnosticStatusSuspected = "SUSPECTED"
	DiagnosticStatusUnknown   = "UNKNOWN"
)

// DiagnosticUsageSummary captures per-role token & model telemetry from host storage or UsageAccumulator.
type DiagnosticUsageSummary struct {
	CallerRole       string   `json:"caller_role"`
	Requests         int      `json:"requests"`
	PromptTokens     int64    `json:"prompt_tokens"`
	CompletionTokens int64    `json:"completion_tokens"`
	TotalTokens      int64    `json:"total_tokens"`
	Models           []string `json:"models,omitempty"`
	Providers        []string `json:"providers,omitempty"`
}

// HostSessionDiagnosticsSnapshot allows the host (e.g. app.go SQLite store) to supply
// authoritative read-only telemetry for the active session without coupling internal/agent to SQLite.
type HostSessionDiagnosticsSnapshot struct {
	SessionID         string                   `json:"session_id"`
	WorkspacePath     string                   `json:"workspace_path,omitempty"`
	MessageCount      int                      `json:"message_count,omitempty"`
	ResumableStatus   string                   `json:"resumable_status,omitempty"`
	UsageByRole       []DiagnosticUsageSummary `json:"usage_by_role,omitempty"`
	TotalRequests     int                      `json:"total_requests,omitempty"`
	TotalPromptTokens int64                    `json:"total_prompt_tokens,omitempty"`
	TotalCompTokens   int64                    `json:"total_completion_tokens,omitempty"`
	TotalTokens       int64                    `json:"total_tokens,omitempty"`
	TelemetrySource   string                   `json:"telemetry_source,omitempty"`
}

// SessionDiagnosticsProvider fetches read-only host diagnostics strictly for sessionID.
type SessionDiagnosticsProvider func(ctx context.Context, sessionID string) (*HostSessionDiagnosticsSnapshot, error)

// DiagnosticFinding represents one evidence-classified diagnostic item.
type DiagnosticFinding struct {
	Category       string `json:"category"`
	Status         string `json:"status"` // VERIFIED | SUSPECTED | UNKNOWN
	Summary        string `json:"summary"`
	EvidenceSource string `json:"evidence_source"`
}

// DiagnosticToolEvent summarizes one observed tool execution for self-diagnosis.
type DiagnosticToolEvent struct {
	CallID         string `json:"call_id,omitempty"`
	Tool           string `json:"tool"`
	Success        bool   `json:"success"`
	Truncated      bool   `json:"truncated,omitempty"`
	ItemsReceived  int    `json:"items_received,omitempty"`
	ItemsDelivered int    `json:"items_delivered,omitempty"`
	DurationMs     int    `json:"duration_ms,omitempty"`
	ErrorSummary   string `json:"error_summary,omitempty"`
	Source         string `json:"source"`
}

// SessionDiagnosticReport is the redacted, session-scoped JSON payload returned by diagnose_session.
type SessionDiagnosticReport struct {
	SessionID          string                   `json:"session_id"`
	Focus              string                   `json:"focus"`
	ReadOnly           bool                     `json:"read_only"`
	Redacted           bool                     `json:"redacted"`
	TaskStatus         string                   `json:"task_status,omitempty"`
	VerificationStatus string                   `json:"verification_status,omitempty"`
	ToolEvents         []DiagnosticToolEvent    `json:"tool_events,omitempty"`
	TruncationCount    int                      `json:"truncation_count"`
	ErrorCount         int                      `json:"error_count"`
	Usage              []DiagnosticUsageSummary `json:"usage_by_role,omitempty"`
	TotalRequests      int                      `json:"total_requests,omitempty"`
	TotalTokens        int64                    `json:"total_tokens,omitempty"`
	Findings           []DiagnosticFinding      `json:"findings"`
}

var (
	diagRedactionPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9\-._~+/]+=*`),
		regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|auth[_-]?token|secret|password|passwd|token)\s*[:=]\s*["']?)([^\s"',;}{]+)`),
		regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|AIza[0-9A-Za-z\-_]{20,}|ghp_[A-Za-z0-9]{20,}|gho_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{16,})\b`),
		regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`),
		regexp.MustCompile(`\b(?:\+?\d{1,3}[\s.-]?)?(?:\(?\d{3}\)?[\s.-]?)\d{3}[\s.-]?\d{4}\b`),
	}
)

// RedactDiagnosticText strips credentials, API keys, bearer tokens, emails, and phone numbers
// before any diagnostic snippet is returned to the model or user.
func RedactDiagnosticText(s string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	out := s
	out = diagRedactionPatterns[0].ReplaceAllString(out, "${1}[REDACTED]")
	out = diagRedactionPatterns[1].ReplaceAllString(out, "${1}[REDACTED]")
	out = diagRedactionPatterns[2].ReplaceAllString(out, "[REDACTED_SECRET]")
	out = diagRedactionPatterns[3].ReplaceAllString(out, "[REDACTED_EMAIL]")
	out = diagRedactionPatterns[4].ReplaceAllString(out, "[REDACTED_PHONE]")
	return out
}

// SetSessionDiagnosticsProvider wires an optional read-only host telemetry provider (e.g. SQLite).
func (h *AgentRuntime) SetSessionDiagnosticsProvider(provider SessionDiagnosticsProvider) {
	if h == nil {
		return
	}
	h.diagMu.Lock()
	h.sessionDiagnostics = provider
	h.diagMu.Unlock()
}

func (h *AgentRuntime) registerSelfDiagnosticsTool() {
	if h == nil || h.capManager == nil {
		return
	}
	h.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "diagnose_session",
			Description: "Inspect read-only, secret-redacted execution diagnostics for the current session (timeline, tool calls, truncation/partial evidence flags, protocol/tool errors, completion obligations, and per-role token usage). Findings are explicitly classified as VERIFIED, SUSPECTED, or UNKNOWN.",
			Category:    "system",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"focus": map[string]any{
						"type":        "string",
						"enum":        []string{"overview", "timeline", "tools", "truncation", "tokens", "errors", "obligations"},
						"description": "Diagnostic lens to prioritize (default: overview).",
					},
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional session ID (must match the active session; cross-session inspection is denied).",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     50,
						"description": "Maximum number of tool/timeline entries to include (default: 20).",
					},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			return h.handleDiagnoseSession(ctx, args)
		},
	})
}

func (h *AgentRuntime) handleDiagnoseSession(ctx context.Context, args map[string]any) (string, error) {
	activeSessionID, _ := ctx.Value(sessionIDContextKey{}).(string)
	activeSessionID = strings.TrimSpace(activeSessionID)
	if activeSessionID == "" && h != nil {
		activeSessionID = strings.TrimSpace(h.sessions.lifecycle.activeSession())
	}

	requestedSessionID, _ := args["session_id"].(string)
	requestedSessionID = strings.TrimSpace(requestedSessionID)
	if requestedSessionID != "" && activeSessionID != "" && requestedSessionID != activeSessionID {
		return "", fmt.Errorf("DIAGNOSE_SESSION_CROSS_SESSION_DENIED: cannot inspect session %q from active session %q", requestedSessionID, activeSessionID)
	}
	targetSessionID := activeSessionID
	if targetSessionID == "" {
		targetSessionID = requestedSessionID
	}
	if targetSessionID == "" {
		return "", fmt.Errorf("DIAGNOSE_SESSION_NO_ACTIVE_SESSION: no active session context available")
	}

	focus, _ := args["focus"].(string)
	focus = strings.ToLower(strings.TrimSpace(focus))
	if focus == "" {
		focus = "overview"
	}
	limit := 20
	if rawLim, ok := args["limit"].(float64); ok && rawLim > 0 {
		limit = int(rawLim)
	}
	if limit > 50 {
		limit = 50
	}

	report := SessionDiagnosticReport{
		SessionID: targetSessionID,
		Focus:     focus,
		ReadOnly:  true,
		Redacted:  true,
		Findings:  make([]DiagnosticFinding, 0, 8),
	}

	// 1. Inspect in-memory session snapshot (latest Plan, receipts, tool calls, verdicts).
	var snap AgentRuntimeSnapshot
	if h != nil {
		snap = h.SnapshotSession(targetSessionID)
	}
	if snap.Plan != nil {
		report.TaskStatus = snap.Plan.TaskStatus
		if snap.Plan.CompletionVerdict != nil {
			report.VerificationStatus = fmt.Sprintf(
				"accepted=%t coverage=%s constraint_satisfaction=%s",
				snap.Plan.CompletionVerdict.Accepted,
				snap.Plan.CompletionVerdict.VerificationCoverage,
				snap.Plan.CompletionVerdict.ConstraintSatisfaction,
			)
			if snap.Plan.CompletionVerdict.ConstraintSatisfaction == ConstraintSatisfactionPartialUnverified ||
				snap.Plan.CompletionVerdict.ConstraintSatisfaction == ConstraintSatisfactionUnsatisfied {
				report.Findings = append(report.Findings, DiagnosticFinding{
					Category:       "obligations",
					Status:         DiagnosticStatusVerified,
					Summary:        RedactDiagnosticText(fmt.Sprintf("Previous run finished with constraint_satisfaction=%s (coverage=%s): %s", snap.Plan.CompletionVerdict.ConstraintSatisfaction, snap.Plan.CompletionVerdict.VerificationCoverage, snap.Plan.CompletionVerdict.Reason)),
					EvidenceSource: "in_memory_plan.completion_verdict",
				})
			}
		}
		for _, tc := range snap.Plan.ToolCalls {
			ev := DiagnosticToolEvent{
				CallID:     tc.ID,
				Tool:       tc.Name,
				Success:    !tc.IsError,
				DurationMs: tc.DurationMs,
				Source:     "in_memory_plan.tool_calls",
			}
			if tc.IsError {
				ev.ErrorSummary = RedactDiagnosticText(truncateUTF8BytesSafe(strings.TrimSpace(tc.Result), 200))
				report.ErrorCount++
			}
			if tc.Receipt != nil && tc.Receipt.Metadata != nil {
				if tc.Receipt.Metadata["fetch_truncated"] == "true" {
					ev.Truncated = true
					report.TruncationCount++
				}
				_, _ = fmt.Sscanf(tc.Receipt.Metadata["fetch_items_received"], "%d", &ev.ItemsReceived)
				_, _ = fmt.Sscanf(tc.Receipt.Metadata["fetch_items_delivered"], "%d", &ev.ItemsDelivered)
			} else if strings.Contains(tc.Result, "truncated=true") || strings.Contains(tc.Result, "[Content truncated") {
				ev.Truncated = true
				report.TruncationCount++
			}
			if len(report.ToolEvents) < limit {
				report.ToolEvents = append(report.ToolEvents, ev)
			}
		}
	}

	// 2. Inspect disk transcript.jsonl for this session (strictly confined to session directory).
	transcriptPaths := h.candidateSessionArtifactPaths(targetSessionID, "transcript.jsonl")
	parsedTranscript := false
	for _, tp := range transcriptPaths {
		if events, truncCount, errCount, ok := readRedactedTranscriptDiagnostics(tp, limit); ok {
			parsedTranscript = true
			if len(report.ToolEvents) == 0 {
				report.ToolEvents = events
			} else if len(events) > 0 {
				// Prefer transcript history when it contains earlier turns in the same session.
				combined := make([]DiagnosticToolEvent, 0, limit)
				seenID := make(map[string]bool)
				for _, ev := range events {
					if ev.CallID != "" {
						seenID[ev.CallID] = true
					}
					if len(combined) < limit {
						combined = append(combined, ev)
					}
				}
				for _, ev := range report.ToolEvents {
					if ev.CallID != "" && seenID[ev.CallID] {
						continue
					}
					if len(combined) < limit {
						combined = append(combined, ev)
					}
				}
				report.ToolEvents = combined
			}
			if truncCount > report.TruncationCount {
				report.TruncationCount = truncCount
			}
			if errCount > report.ErrorCount {
				report.ErrorCount = errCount
			}
			break
		}
	}

	// 3. Query optional host SQLite diagnostics provider (read-only, session-scoped).
	var hostSnap *HostSessionDiagnosticsSnapshot
	if h != nil {
		h.diagMu.RLock()
		provider := h.sessionDiagnostics
		h.diagMu.RUnlock()
		if provider != nil {
			if hs, err := provider(ctx, targetSessionID); err == nil && hs != nil {
				hostSnap = hs
				report.Usage = hs.UsageByRole
				report.TotalRequests = hs.TotalRequests
				report.TotalTokens = hs.TotalTokens
				if report.TaskStatus == "" && hs.ResumableStatus != "" {
					report.TaskStatus = hs.ResumableStatus
				}
			}
		}
	}

	// 4. Fall back to in-memory UsageAccumulator if host SQLite snapshot wasn't attached.
	if hostSnap == nil && h != nil {
		h.usageAccumulatorMu.RLock()
		acc := h.usageAccumulator
		h.usageAccumulatorMu.RUnlock()
		if acc != nil {
			if bySess := acc.TotalsBySession(); bySess != nil {
				if rec, ok := bySess[targetSessionID]; ok && rec.Requests > 0 {
					report.TotalRequests = rec.Requests
					report.TotalTokens = rec.TotalTokens
					report.Usage = []DiagnosticUsageSummary{{
						CallerRole:       "session_total",
						Requests:         rec.Requests,
						PromptTokens:     rec.InputTokens,
						CompletionTokens: rec.OutputTokens,
						TotalTokens:      rec.TotalTokens,
					}}
				}
			}
		}
	}

	// 5. Synthesize explicit VERIFIED / SUSPECTED / UNKNOWN diagnostic findings.
	if report.TruncationCount > 0 {
		report.Findings = append(report.Findings, DiagnosticFinding{
			Category:       "truncation",
			Status:         DiagnosticStatusVerified,
			Summary:        fmt.Sprintf("Observed %d truncated tool payload(s) in this session; truncated responses drop trailing items/fields unless compacted or paginated.", report.TruncationCount),
			EvidenceSource: "session_tool_receipts_and_transcript",
		})
	}
	if report.ErrorCount > 0 {
		report.Findings = append(report.Findings, DiagnosticFinding{
			Category:       "errors",
			Status:         DiagnosticStatusVerified,
			Summary:        fmt.Sprintf("Observed %d failed tool execution(s) in this session; inspect tool_events[*].error_summary for exact causes.", report.ErrorCount),
			EvidenceSource: "session_tool_receipts_and_transcript",
		})
	}
	if len(report.Usage) > 0 {
		report.Findings = append(report.Findings, DiagnosticFinding{
			Category:       "tokens",
			Status:         DiagnosticStatusVerified,
			Summary:        fmt.Sprintf("Recorded %d model request(s) totaling %d tokens across %d caller role(s).", report.TotalRequests, report.TotalTokens, len(report.Usage)),
			EvidenceSource: "usage_ledger",
		})
	} else {
		report.Findings = append(report.Findings, DiagnosticFinding{
			Category:       "tokens",
			Status:         DiagnosticStatusUnknown,
			Summary:        "No persisted model_usage telemetry was found for this session.",
			EvidenceSource: "usage_ledger_unavailable",
		})
	}
	if len(report.ToolEvents) == 0 && !parsedTranscript && hostSnap == nil {
		report.Findings = append(report.Findings, DiagnosticFinding{
			Category:       "timeline",
			Status:         DiagnosticStatusUnknown,
			Summary:        "No prior tool calls or persisted transcript records exist for this session yet.",
			EvidenceSource: "session_runtime_state",
		})
	} else if len(report.Findings) == 0 {
		report.Findings = append(report.Findings, DiagnosticFinding{
			Category:       "overview",
			Status:         DiagnosticStatusVerified,
			Summary:        fmt.Sprintf("Inspected %d tool event(s); 0 truncations and 0 tool errors detected.", len(report.ToolEvents)),
			EvidenceSource: "session_runtime_state",
		})
	}

	// Apply focus filtering cleanly while keeping findings intact.
	if focus == "truncation" {
		filtered := make([]DiagnosticToolEvent, 0)
		for _, ev := range report.ToolEvents {
			if ev.Truncated {
				filtered = append(filtered, ev)
			}
		}
		report.ToolEvents = filtered
	} else if focus == "errors" {
		filtered := make([]DiagnosticToolEvent, 0)
		for _, ev := range report.ToolEvents {
			if !ev.Success || ev.ErrorSummary != "" {
				filtered = append(filtered, ev)
			}
		}
		report.ToolEvents = filtered
	}

	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", fmt.Errorf("failed to marshal session diagnostics: %w", err)
	}
	return RedactDiagnosticText(string(encoded)), nil
}

func (h *AgentRuntime) candidateSessionArtifactPaths(sessionID, filename string) []string {
	if strings.TrimSpace(sessionID) == "" || strings.ContainsAny(sessionID, `/\..`) {
		return nil
	}
	var dirs []string
	if h != nil {
		cfg := h.GetConfig()
		if strings.TrimSpace(cfg.SessionDir) != "" {
			dirs = append(dirs, filepath.Join(cfg.SessionDir, sessionID))
		}
		if strings.TrimSpace(cfg.WorkspaceRoot) != "" {
			dirs = append(dirs, filepath.Join(cfg.WorkspaceRoot, ".ttgide", "sessions", sessionID))
			// Also support assistant workspace root (.ttgide/assistant/workspace -> parent .ttgide/sessions)
			norm := strings.ToLower(filepath.ToSlash(cfg.WorkspaceRoot))
			if strings.HasSuffix(norm, "/.ttgide/assistant/workspace") {
				base := filepath.Clean(filepath.Join(cfg.WorkspaceRoot, "..", ".."))
				dirs = append(dirs, filepath.Join(base, "sessions", sessionID))
			}
		}
	}
	out := make([]string, 0, len(dirs))
	seen := make(map[string]bool)
	for _, d := range dirs {
		p := filepath.Join(d, filename)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func readRedactedTranscriptDiagnostics(path string, limit int) ([]DiagnosticToolEvent, int, int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0, false
	}
	defer f.Close()

	var events []DiagnosticToolEvent
	truncCount := 0
	errCount := 0
	pendingTool := ""

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Data == nil {
			continue
		}
		switch row.Type {
		case "tool_start":
			if name, ok := row.Data["tool"].(string); ok && name != "" {
				pendingTool = name
			} else if name, ok := row.Data["name"].(string); ok && name != "" {
				pendingTool = name
			}
		case "tool_end":
			toolName := pendingTool
			if n, ok := row.Data["tool"].(string); ok && n != "" {
				toolName = n
			} else if n, ok := row.Data["name"].(string); ok && n != "" {
				toolName = n
			}
			pendingTool = ""
			idStr, _ := row.Data["id"].(string)
			errStr, _ := row.Data["error"].(string)
			outStr, _ := row.Data["output"].(string)
			isTrunc := strings.Contains(outStr, "truncated=true") || strings.Contains(outStr, "[Content truncated")
			if isTrunc {
				truncCount++
			}
			okFlag := strings.TrimSpace(errStr) == ""
			if !okFlag {
				errCount++
			}
			ev := DiagnosticToolEvent{
				CallID:       idStr,
				Tool:         toolName,
				Success:      okFlag,
				Truncated:    isTrunc,
				ErrorSummary: RedactDiagnosticText(truncateUTF8BytesSafe(strings.TrimSpace(errStr), 200)),
				Source:       "transcript.jsonl",
			}
			// Extract structured fetch_web_metadata_json item counts if present.
			const startTag = "<fetch_web_metadata_json>\n"
			const endTag = "\n</fetch_web_metadata_json>"
			if s := strings.Index(outStr, startTag); s >= 0 {
				if e := strings.Index(outStr[s+len(startTag):], endTag); e > 0 {
					var fm struct {
						Truncated      bool `json:"truncated"`
						ItemsReceived  int  `json:"items_received"`
						ItemsDelivered int  `json:"items_delivered"`
					}
					if json.Unmarshal([]byte(outStr[s+len(startTag):s+len(startTag)+e]), &fm) == nil {
						ev.ItemsReceived = fm.ItemsReceived
						ev.ItemsDelivered = fm.ItemsDelivered
						if fm.Truncated && !ev.Truncated {
							ev.Truncated = true
							truncCount++
						}
					}
				}
			}
			events = append(events, ev)
		}
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, truncCount, errCount, true
}
