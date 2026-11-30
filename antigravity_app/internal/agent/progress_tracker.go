// ============================================================================
// TỆP: internal/agent/progress_tracker.go
// MỤC ĐÍCH: Theo dõi sự kiện & tiến độ thực thi công cụ theo cách thuần quan sát
//           (Tool execution success, Task progress, Artifact created, Child task
//           finished, Verification completed) + Khử trùng lặp kết quả đọc không đổi.
//           TUYỆT ĐỐI KHÔNG tự đánh dấu nhiệm vụ COMPLETED và KHÔNG ép model
//           sửa file / giao Coding Agent khi phạm vi hiện tại là chỉ đọc/đánh giá.
// ============================================================================

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

type readDigestEntry struct {
	sha256Hex string
	turnStep  int
	summary   string
}

// taskProgressTracker chỉ ghi nhận các sự kiện quan sát được trong lượt chạy.
// Quyền kết luận nhiệm vụ hoàn thành thuộc duy nhất về CompletionVerifier (VerifyCompletionAgainstContract).
type taskProgressTracker struct {
	Goal                   string
	Stage                  string // INITIAL | INSPECTING | EXECUTING | CHILD_RUNNING | CHILD_FINISHED | VERIFICATION_RECORDED
	AllowFileMutation      bool
	AllowIDEDelegation     bool
	AllowCommandExec       bool
	ToolSuccessCount       int
	ProgressSteps          int
	ArtifactsCreated       int
	ChildTasksFinished     int
	VerificationsCompleted int
	LastChildTaskID        string
	LastChildState         string
	ConsecutiveReads       int
	RedundantReads         int
	ConsecutiveToolErrors  int
	RepairCount            int
	MaxRepairs             int
	LastVerifyFailureSig   string
	UnchangedFailCount     int
	readDigests            map[string]readDigestEntry
	stepCounter            int
}

func newTaskProgressTracker(goal string, maxRepairs int) *taskProgressTracker {
	return newTaskProgressTrackerWithScope(goal, maxRepairs, ActionScope{})
}

func newTaskProgressTrackerWithScope(goal string, maxRepairs int, scope ActionScope) *taskProgressTracker {
	if maxRepairs <= 0 {
		maxRepairs = 2
	}
	p := &taskProgressTracker{
		Goal:        strings.TrimSpace(goal),
		Stage:       "INITIAL",
		MaxRepairs:  maxRepairs,
		readDigests: make(map[string]readDigestEntry),
	}
	p.UpdateScope(scope)
	return p
}

// UpdateScope refreshes observational flags from the active host ActionScope.
func (p *taskProgressTracker) UpdateScope(scope ActionScope) {
	if p == nil {
		return
	}
	p.AllowFileMutation = !scope.Enforced || scope.HasCapability(CapProjectWrite) || scope.HasCapability(CapScratchWrite)
	p.AllowIDEDelegation = (!scope.Enforced || scope.HasCapability(CapAgentDelegation)) && !scope.DisallowIDEDelegation
	p.AllowCommandExec = (!scope.Enforced || scope.HasCapability(CapCommandExec)) && !scope.DisallowCommandExec
}

// isPureReadToolForDedup returns true for read-only/discovery tools whose identical output
// should not be repeatedly re-fetched without state changes.
func isPureReadToolForDedup(canonical string) bool {
	switch canonical {
	case "read_file", "view_file", "list_dir", "list_files", "find_files", "grep_search", "search_code", "extract_symbols", "tool_search", "tool_describe", "skill_list", "skill_view":
		return true
	default:
		return false
	}
}

func canonicalReadKey(canonical string, args map[string]any) string {
	var p string
	for _, k := range []string{"path", "Path", "TargetFile", "targetFile", "AbsolutePath", "file_path", "query", "pattern", "name"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			p = strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(v))))
			break
		}
	}
	if p == "" && len(args) > 0 {
		if raw, err := json.Marshal(args); err == nil {
			p = hashTextSHA256Short(string(raw))
		}
	}
	return fmt.Sprintf("%s|%s", canonical, p)
}

func hashTextSHA256Short(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// ObserveToolResult records structured progress events and returns the (possibly deduplicated) tool result
// string to append to model history, plus whether redundant-read deduplication was applied.
func (p *taskProgressTracker) ObserveToolResult(canonical string, tc ToolCall) (string, bool) {
	if p == nil {
		return tc.Result, false
	}
	p.stepCounter++
	out := tc.Result

	if tc.IsError {
		p.ConsecutiveToolErrors++
		sig := hashTextSHA256Short(canonical + "|" + compactText(strings.TrimSpace(out), 600))
		if sig != "" && sig == p.LastVerifyFailureSig {
			p.UnchangedFailCount++
			if canonical == "run_command" {
				return out + fmt.Sprintf(
					"\n\n[UNCHANGED_TEST_FAILURE count=%d] Command output is identical to the previous failure (%s). Do NOT repeat the exact same failing command without inspecting root cause or adjusting inputs/code within your authorized scope.",
					p.UnchangedFailCount, sig,
				), false
			}
			return out + fmt.Sprintf(
				"\n\n[REPEATED_TOOL_ERROR tool=%s count=%d sig=%s] This tool call failed identically to the previous attempt. Do NOT repeat the same failing call; inspect the error message and tool schema, adjust arguments, or choose another authorized tool available in your session.",
				canonical, p.UnchangedFailCount, sig,
			), false
		}
		p.LastVerifyFailureSig = sig
		p.UnchangedFailCount = 1
		errLow := strings.ToLower(out)
		if strings.Contains(errLow, "invalid") ||
			strings.Contains(errLow, "missing") ||
			strings.Contains(errLow, "required") ||
			strings.Contains(errLow, "execution_boundary_blocked") ||
			strings.Contains(errLow, "unknown tool") ||
			strings.Contains(errLow, "parse") {
			return out + fmt.Sprintf(
				"\n\n[TOOL_ERROR_RECOVERY tool=%s] Review the exact error detail and parameter schema before retrying, or select a different authorized tool suitable for your next step.",
				canonical,
			), false
		}
		return out, false
	}

	// 1. Sự kiện: Tool execution success
	p.ToolSuccessCount++
	p.ConsecutiveToolErrors = 0

	// 2. Xóa cache đọc khi có thao tác thay đổi trạng thái hợp lệ để model đọc được dữ liệu đĩa mới nhất
	if isMutatingToolCall(tc) || canonical == "ide_control" || canonical == "execute_code" || canonical == "git_action" {
		p.readDigests = make(map[string]readDigestEntry)
		p.ConsecutiveReads = 0
		p.RedundantReads = 0
		p.LastVerifyFailureSig = ""
		p.UnchangedFailCount = 0
	}

	// 3. Ghi nhận tạo/sửa Artifact
	if isMutatingToolCall(tc) || canonical == "generate_image" ||
		(canonical == "desktop_control" && strings.EqualFold(fmt.Sprint(tc.Arguments["action"]), "screenshot")) {
		p.ArtifactsCreated++
		p.ProgressSteps++
		p.Stage = "EXECUTING"
	}

	// 4. Ghi nhận tiến độ Child Task (IDE Coding Agent hoặc Subagent)
	if canonical == "ide_control" {
		var payload map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(out)), &payload) == nil {
			if tid, _ := payload["task_id"].(string); tid != "" {
				p.LastChildTaskID = tid
			}
			if st, _ := payload["state"].(string); st != "" {
				p.LastChildState = strings.ToUpper(st)
				switch p.LastChildState {
				case "SUCCEEDED":
					p.ChildTasksFinished++
					p.ProgressSteps++
					p.Stage = "CHILD_FINISHED"
				case "FAILED", "CANCELED", "UNKNOWN_OUTCOME":
					p.ProgressSteps++
					p.Stage = "CHILD_FINISHED"
				case "RUNNING", "STARTING":
					p.Stage = "CHILD_RUNNING"
				}
			}
		}
		return out, false
	}

	if canonical == "spawn_subagent" || canonical == "delegate_task" {
		p.ChildTasksFinished++
		p.ProgressSteps++
		p.Stage = "CHILD_FINISHED"
		return out, false
	}

	// 5. Ghi nhận thực thi lệnh / kiểm chứng (KHÔNG BAO GIỜ tự đánh dấu nhiệm vụ COMPLETED!)
	if canonical == "run_command" {
		p.ConsecutiveReads = 0
		p.LastVerifyFailureSig = ""
		p.UnchangedFailCount = 0
		p.ProgressSteps++
		cmdStr, _ := tc.Arguments["command"].(string)
		if cmdStr == "" {
			cmdStr, _ = tc.Arguments["CommandLine"].(string)
		}
		if isVerificationCommand(cmdStr) {
			p.VerificationsCompleted++
			p.Stage = "VERIFICATION_RECORDED"
		} else if p.Stage == "INITIAL" {
			p.Stage = "EXECUTING"
		}
		return out, false
	}

	// 6. Khử trùng lặp kết quả đọc không đổi (scope-aware, không bao giờ ép edit/delegate khi đang chỉ đọc!)
	if isPureReadToolForDedup(canonical) {
		p.ConsecutiveReads++
		if p.Stage == "INITIAL" {
			p.Stage = "INSPECTING"
		}
		baseKey := canonicalReadKey(canonical, tc.Arguments)
		digest := hashTextSHA256Short(out)
		key := baseKey + "|" + digest
		if prev, exists := p.readDigests[key]; exists && prev.sha256Hex == digest {
			p.RedundantReads++
			if len(out) <= 280 {
				target := extractPathArg(tc.Arguments)
				if target == "" {
					target = baseKey
				}
				return out + fmt.Sprintf(
					"\n[DUPLICATE_READ tool=%s target=%q count=%d] Output is identical to step %d. Avoid repeating unchanged read/discovery calls; advance toward the user's objective with your available tools or report if blocked.",
					canonical, target, p.RedundantReads, prev.turnStep,
				), true
			}
			var resolvedLine, anchorLine string
			for _, line := range strings.Split(out, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "[ERTB_ANCHOR ") && anchorLine == "" {
					anchorLine = trimmed
				} else if strings.HasPrefix(trimmed, "[RESOLVED_PATH:") && resolvedLine == "" {
					resolvedLine = trimmed
				}
			}
			var compact strings.Builder
			if anchorLine != "" {
				compact.WriteString(anchorLine + "\n")
			}
			if resolvedLine != "" {
				compact.WriteString(resolvedLine + "\n")
			}
			target := extractPathArg(tc.Arguments)
			if target == "" {
				target = key
			}
			if !p.AllowFileMutation && !p.AllowIDEDelegation {
				compact.WriteString(fmt.Sprintf(
					"[UNCHANGED_TOOL_RESULT tool=%s target=%q sha256=%s] Content is identical to your earlier read (step %d, %d chars). Do NOT re-read the same unchanged content; inspect another relevant file/symbol if needed, or synthesize your analysis from the gathered evidence.",
					canonical, target, digest, prev.turnStep, len(out),
				))
			} else {
				compact.WriteString(fmt.Sprintf(
					"[UNCHANGED_TOOL_RESULT tool=%s target=%q sha256=%s] Content is identical to your earlier read (step %d, %d chars). Do NOT re-read unchanged files repeatedly; proceed with your next step within scope or deliver a verified response.",
					canonical, target, digest, prev.turnStep, len(out),
				))
			}
			return compact.String(), true
		}
		p.ProgressSteps++
		p.readDigests[key] = readDigestEntry{
			sha256Hex: digest,
			turnStep:  p.stepCounter,
			summary:   compactText(out, 160),
		}
		return out, false
	}

	p.ConsecutiveReads = 0
	p.ProgressSteps++
	if p.Stage == "INITIAL" {
		p.Stage = "EXECUTING"
	}
	return out, false
}

// GuidanceNotice returns a strictly observational progress notice ONLY when redundant reads,
// stalled inspection, or consecutive tool errors accumulate, without claiming task completion
// and without prescribing a hardcoded workflow or pushing unauthorized actions.
func (p *taskProgressTracker) GuidanceNotice() string {
	return p.GuidanceNoticeWithBudget(0, 0)
}

// GuidanceNoticeWithBudget enriches observational lack-of-progress notices with turn budget visibility.
func (p *taskProgressTracker) GuidanceNoticeWithBudget(turnsUsed, maxTurns int) string {
	if p == nil {
		return ""
	}
	budgetSuffix := ""
	if turnsUsed > 0 && maxTurns > 0 {
		remaining := maxTurns - turnsUsed
		if remaining < 0 {
			remaining = 0
		}
		budgetSuffix = fmt.Sprintf(" turn_budget=%d/%d remaining=%d.", turnsUsed, maxTurns, remaining)
	}
	if p.ConsecutiveToolErrors >= 2 {
		return fmt.Sprintf(
			"[PROGRESS_OBSERVATION stage=%s tools_ok=%d consecutive_errors=%d]%s Recent tool calls failed without state progress. Review the exact error responses and your described tool schemas, adjust your approach, or clearly report the blocker if you cannot proceed.",
			p.Stage, p.ToolSuccessCount, p.ConsecutiveToolErrors, budgetSuffix,
		)
	}
	if p.RedundantReads >= 2 || p.ConsecutiveReads >= 4 {
		if !p.AllowFileMutation && !p.AllowIDEDelegation {
			return fmt.Sprintf(
				"[PROGRESS_OBSERVATION stage=%s tools_ok=%d progress_steps=%d consecutive_reads=%d redundant_reads=%d]%s Multiple reads returned unchanged information. Avoid repeating identical reads; inspect another relevant target if needed or synthesize your report from verified evidence.",
				p.Stage, p.ToolSuccessCount, p.ProgressSteps, p.ConsecutiveReads, p.RedundantReads, budgetSuffix,
			)
		}
		return fmt.Sprintf(
			"[PROGRESS_OBSERVATION stage=%s tools_ok=%d artifacts=%d child_done=%d verifications=%d consecutive_reads=%d redundant_reads=%d]%s Avoid repeating unchanged read/discovery calls; use your available authorized tools to make concrete progress toward the user's objective or report clearly if blocked.",
			p.Stage, p.ToolSuccessCount, p.ArtifactsCreated, p.ChildTasksFinished, p.VerificationsCompleted, p.ConsecutiveReads, p.RedundantReads, budgetSuffix,
		)
	}
	return ""
}
