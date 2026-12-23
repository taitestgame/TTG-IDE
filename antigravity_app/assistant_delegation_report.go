package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"ttgide/internal/agent"
	"ttgide/internal/assistant/artifacts"
	"ttgide/internal/capabilities"
	"ttgide/internal/storage/sqlite"
)

const maxDelegationReportBytes = 8 << 10

type delegatedReport struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type delegatedResult struct {
	Summary  string                   `json:"summary"`
	Evidence *childCompletionEvidence `json:"evidence"`
	Report   *delegatedReport         `json:"report,omitempty"`
}

type delegatedVibeTurn struct {
	Plan                  *agent.Plan           `json:"plan"`
	DelegatedVerification delegatedVerification `json:"delegatedVerification"`
}

func decodeDelegatedVibeTurn(raw string) delegatedVibeTurn {
	var turn delegatedVibeTurn
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &fields) != nil {
		return turn
	}
	if _, wrapped := fields["plan"]; wrapped {
		_ = json.Unmarshal([]byte(raw), &turn)
	} else if _, isPlan := fields["goal"]; isPlan {
		_ = json.Unmarshal([]byte(raw), &turn.Plan)
	}
	return turn
}

func delegationReportSegments(rec sqlite.IDEDelegation) []string {
	return []string{".ttgide", "assistant", "workspace", "sessions", artifacts.SessionWorkspaceBucket(rec.Parent), "vibe-reports"}
}

func delegationReportName(rec sqlite.IDEDelegation) string {
	return artifacts.SessionWorkspaceBucket(rec.Child) + ".md"
}

func renderDelegationReport(rec sqlite.IDEDelegation, state string, ev childCompletionEvidence, plan *agent.Plan) string {
	var out strings.Builder
	fmt.Fprintf(&out, "# Báo cáo tác vụ Vibe\n\n- Phiên Vibe: %s\n- Trạng thái: %s\n", rec.Child, state)
	switch {
	case ev.TestsVerified:
		out.WriteString("- Kiểm thử: đạt theo biên nhận.\n")
	case ev.TestsFailed:
		out.WriteString("- Kiểm thử: đã chạy và thất bại.\n")
	case ev.TestsRequired:
		out.WriteString("- Kiểm thử: chưa có biên nhận đạt.\n")
	}
	if ev.FailureReason != "" {
		fmt.Fprintf(&out, "- Chi tiết: %s\n", reportLine(ev.FailureReason, 400))
	}
	if len(ev.FilesChanged) > 0 {
		out.WriteString("\n## Tệp đã ghi nhận\n")
		for _, path := range ev.FilesChanged[:min(12, len(ev.FilesChanged))] {
			if rel, err := filepath.Rel(rec.Workspace, path); err == nil && filepath.IsLocal(rel) {
				path = rel
			}
			fmt.Fprintf(&out, "- %s\n", reportLine(path, 250))
		}
	}
	if plan == nil {
		return out.String()
	}
	out.WriteString("\n## Lệnh và biên nhận\n")
	for _, call := range plan.ToolCalls {
		r := call.Receipt
		if r == nil || r.CanonicalID != "run_command" {
			continue
		}
		command, _ := call.Arguments["command"].(string)
		if command == "" {
			command, _ = call.Arguments["CommandLine"].(string)
		}
		exit := "chưa ghi nhận"
		for _, evidence := range r.Evidence {
			if evidence.Kind == capabilities.EvidenceProcess && evidence.ExitCode != nil {
				exit = fmt.Sprint(*evidence.ExitCode)
				break
			}
		}
		section := fmt.Sprintf("\n    Lệnh: %s\n    Biên nhận: %s / %s\n    Mã thoát: %s\n",
			reportLine(command, 300), r.OperationID, r.Outcome, exit)
		output := truncateUTF8BytesSupervision(agent.RedactDiagnosticText(strings.TrimSpace(call.Result)), 750)
		if output != "" {
			section += "    Output: " + strings.ReplaceAll(output, "\n", "\n    ") + "\n"
		}
		if out.Len()+len(section) > maxDelegationReportBytes-80 {
			out.WriteString("\nXem các lệnh còn lại trong chi tiết phiên Vibe.\n")
			break
		}
		out.WriteString(section)
	}
	return out.String()
}

func reportLine(value string, limit int) string {
	return truncateUTF8BytesSupervision(strings.Join(strings.Fields(agent.RedactDiagnosticText(value)), " "), limit)
}

func saveDelegationReport(rec sqlite.IDEDelegation, content string) (*delegatedReport, error) {
	dir, err := capabilities.EnsureContainedDirectory(rec.Workspace, delegationReportSegments(rec)...)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, delegationReportName(rec))
	if err := capabilities.ValidateLocalStoragePath(path); err != nil {
		return nil, err
	}
	data := []byte(content)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	if old, err := readDelegationReportFile(path); os.IsNotExist(err) {
		if err := atomicWriteFileDurable(path, data, 0600); err != nil {
			return nil, err
		}
	} else if err != nil || !bytes.Equal(old, data) {
		return nil, fmt.Errorf("báo cáo Vibe đã tồn tại với nội dung khác hoặc không đọc được")
	}
	report := &delegatedReport{Path: path, SHA256: sum}
	if _, err := readDelegationReport(rec, report); err != nil {
		return nil, err
	}
	return report, nil
}

func readDelegationReportFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxDelegationReportBytes {
		return nil, fmt.Errorf("tệp báo cáo Vibe không hợp lệ")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxDelegationReportBytes+1))
}

func readDelegationReport(rec sqlite.IDEDelegation, report *delegatedReport) (string, error) {
	segments := append([]string{rec.Workspace}, delegationReportSegments(rec)...)
	expected := filepath.Join(append(segments, delegationReportName(rec))...)
	if report.Path != expected || capabilities.ValidateLocalStoragePath(expected) != nil {
		return "", fmt.Errorf("đường dẫn báo cáo Vibe không thuộc phiên")
	}
	data, err := readDelegationReportFile(expected)
	if err != nil || len(data) > maxDelegationReportBytes || fmt.Sprintf("%x", sha256.Sum256(data)) != report.SHA256 {
		return "", fmt.Errorf("không xác minh được nội dung báo cáo Vibe")
	}
	return string(data), nil
}

func delegationChatAnswer(text string) string {
	text = strings.TrimSpace(assistantReadableAnswer(text))
	const limit = 32 << 10
	if len(text) <= limit {
		return text
	}
	tail := text[len(text)-limit:]
	for len(tail) > 0 && tail[0]&0xc0 == 0x80 {
		tail = tail[1:]
	}
	if n := strings.IndexByte(tail, '\n'); n >= 0 && n < 512 {
		tail = tail[n+1:]
	}
	return "Báo cáo dài. Xem toàn bộ trong phiên Vibe. Phần kết quả cuối:\n\n" + tail
}

// Legacy chat rows contained only the first 1000 bytes. Expand for display
// only when the saved child, parent and exact historical prefix all agree.
func restoreDelegationAnswers(db *sqlite.DB, parent string, rows []sqlite.IDEDelegation, messages []sqlite.MessageRecord) {
	for i := range messages {
		m := &messages[i]
		if m.SessionID != parent || m.Sender != "assistant" || !strings.HasPrefix(m.ID, "delegation_result_") {
			continue
		}
		header, preview, ok := strings.Cut(m.Content, "\n\n")
		if !ok || len(preview) < 997 || len(preview) > 1000 {
			continue
		}
		for _, row := range rows {
			if row.Parent != parent || row.State != "SUCCEEDED" || m.ID != "delegation_result_"+row.Child {
				continue
			}
			var answer string
			if err := db.Conn().QueryRow("SELECT content FROM messages WHERE session_id=? AND sender='assistant' ORDER BY rowid ASC LIMIT 1", row.Child).Scan(&answer); err != nil {
				continue
			}
			full := strings.TrimSpace(assistantReadableAnswer(answer))
			if len(full) > 1000 && truncateUTF8BytesSupervision(full, 1000) == preview {
				m.Content = header + "\n\n" + delegationChatAnswer(full)
			}
			break
		}
	}
}

func encodeDelegatedResult(rec sqlite.IDEDelegation, goal string, plan *agent.Plan, runErr error, text string, verification delegatedVerification) (string, string, childCompletionEvidence) {
	state, ev := evaluateChildCompletion(goal, plan, runErr, text, verification)
	report, err := saveDelegationReport(rec, renderDelegationReport(rec, state, ev, plan))
	summary := delegationChatAnswer(text)
	if err != nil && state == "SUCCEEDED" {
		state = "UNVERIFIED"
		ev.RequestedWorkCompleted = false
		ev.FailureReason = "Không lưu hoặc đọc lại được báo cáo Markdown của Vibe."
		ev.ErrorClass = "report_unavailable"
		summary = ev.FailureReason
	}
	if state != "SUCCEEDED" && ev.FailureReason != "" {
		summary = ev.FailureReason + "\n\n" + summary
	}
	body, _ := json.Marshal(delegatedResult{Summary: summary, Evidence: &ev, Report: report})
	return state, string(body), ev
}
