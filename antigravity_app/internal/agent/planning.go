// ============================================================================
// TỆP: internal/agent/planning.go
// MỤC ĐÍCH: Bộ lập kế hoạch (Planner), quản lý danh sách việc cần làm (Todo
//           Checklist), kiểm tra điều kiện hoàn thành và cơ chế tự kiểm chứng
//           (Verifier / Self-Healing).
// ============================================================================

package agent

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	tfContext "ttgide/internal/context"
	"ttgide/internal/skills"
)

// =============================================================================
// PLANNING, CHECKLIST, COMPLETION & VERIFICATION
// =============================================================================

// -----------------------------------------------------------------------------
// Section: planner.go
// -----------------------------------------------------------------------------

// Planner chịu trách nhiệm phân tích và chia nhỏ mục tiêu phức tạp thành các bước hành động cụ thể
// [Planner] Cấu trúc dữ liệu (struct) biểu diễn planner (internal/agent/planning.go).
type Planner struct{}

// NewPlanner khởi tạo một bộ lập kế hoạch mới
// [NewPlanner] Tác dụng: Khởi tạo đối tượng mới cho planner | Tệp: internal/agent/planning.go.
func NewPlanner() *Planner {
	return &Planner{}
}

// GeneratePlan tạo ra một Kế hoạch (Plan) dựa trên mục tiêu của người dùng
// [Planner.GeneratePlan] Tác dụng: Xử lý nghiệp vụ generate kế hoạch thực thi (Plan) | Gọi tới: UnixMilli, ExtractStepsFromText.
func (p *Planner) GeneratePlan(ctx context.Context, goal string, contextData string) (*Plan, error) {
	planID := fmt.Sprintf("plan_%d", time.Now().UnixMilli())
	return &Plan{
		ID:          planID,
		Goal:        goal,
		CurrentStep: 0,
		CreatedAt:   time.Now(),
	}, nil
}

// -----------------------------------------------------------------------------
// Section: plan_submission.go
// -----------------------------------------------------------------------------

// [planSubmissionToolSchema] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) submission công cụ (Tool Call) schema | Tệp: internal/agent/planning.go.
func planSubmissionToolSchema() map[string]any {
	fileArray := map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 8}
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        "submit_plan",
			"description": "Submit the final, user-reviewable structured plan after read-only project inspection. Include 3–6 concise, concrete ordered steps. This tool does not execute any step.",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"goal":                map[string]any{"type": "string", "description": "Short title for the requested outcome."},
					"summary":             map[string]any{"type": "string", "description": "Concise summary grounded in inspected project files."},
					"assumptions":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 8},
					"acceptance_criteria": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 10},
					"steps": map[string]any{
						"type": "array", "minItems": 3, "maxItems": 8,
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"title":        map[string]any{"type": "string"},
								"description":  map[string]any{"type": "string"},
								"files":        fileArray,
								"verification": map[string]any{"type": "string"},
							},
							"required":             []string{"title", "description", "files", "verification"},
							"additionalProperties": false,
						},
					},
				},
				"required":             []string{"goal", "summary", "acceptance_criteria", "steps"},
				"additionalProperties": false,
			},
		},
	}
}

// [planWorkspaceSnapshot] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) không gian làm việc (Workspace) snapshot | Gọi tới: os.Stat, rootInfo.IsDir, out.WriteString, os.ReadDir, entry.Name, filepath.Rel, entry.IsDir, walk, out.Len, os.ReadFile, out.String.
func planWorkspaceSnapshot(root string) (string, bool) {
	if root == "" {
		return "", false
	}
	rootInfo, err := os.Stat(root)
	if err != nil || !rootInfo.IsDir() {
		return "", false
	}
	var out strings.Builder
	out.WriteString("\n\n[Verified read-only project snapshot]\nFiles:\n")
	ignored := map[string]bool{".git": true, ".ttgide": true, "node_modules": true, "dist": true, "build": true, "vendor": true}
	count := 0
	var walk func(string, int)
	walk = func(dir string, depth int) {
		if depth > 3 || count >= 80 {
			return
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			return
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || ignored[name] {
				continue
			}
			path := filepath.Join(dir, name)
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				continue
			}
			if entry.IsDir() {
				out.WriteString("- " + filepath.ToSlash(rel) + "/\n")
				count++
				walk(path, depth+1)
			} else {
				out.WriteString("- " + filepath.ToSlash(rel) + "\n")
				count++
			}
			if count >= 80 {
				out.WriteString("- ... (file list truncated)\n")
				return
			}
		}
	}
	walk(root, 0)

	candidates := []string{
		"README.md", "package.json", "go.mod", "index.html", "src/App.tsx", "src/App.jsx", "src/App.js",
		"src/main.tsx", "src/main.jsx", "src/main.js", "src/index.css", "src/App.css",
		"frontend/package.json", "frontend/src/App.tsx", "frontend/src/App.jsx", "frontend/src/App.js",
		"frontend/src/main.tsx", "frontend/src/main.jsx", "frontend/src/index.css", "frontend/src/App.css",
		"app/page.tsx", "app/globals.css", "vite.config.ts", "vite.config.js",
	}
	read := 0
	for _, rel := range candidates {
		if read >= 10 || out.Len() >= 14000 {
			break
		}
		data, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if readErr != nil || len(data) == 0 {
			continue
		}
		if len(data) > 2400 {
			data = data[:2400]
		}
		remaining := 14000 - out.Len()
		if remaining <= 0 {
			break
		}
		if len(data) > remaining {
			data = data[:remaining]
		}
		out.WriteString("\n[" + filepath.ToSlash(rel) + "]\n```\n" + string(data) + "\n```\n")
		read++
	}
	return out.String(), read > 0
}

// [readOnlyPlanToolSchemas] Tác dụng: Đọc dữ liệu only kế hoạch thực thi (Plan) công cụ (Tool Call) schemas | Gọi tới: isReadOnlyPlanToolName.
func readOnlyPlanToolSchemas(schemas []map[string]any) []map[string]any {
	filtered := make([]map[string]any, 0, len(schemas))
	for _, schema := range schemas {
		fn, _ := schema["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if isReadOnlyPlanToolName(name) {
			filtered = append(filtered, schema)
		}
	}
	return filtered
}

// [planningToolSchemas] Tác dụng: Xử lý nghiệp vụ planning công cụ (Tool Call) schemas | Gọi tới: planSubmissionToolSchema.
func planningToolSchemas(schemas []map[string]any, snapshotAvailable bool) []map[string]any {
	if snapshotAvailable {
		return []map[string]any{planSubmissionToolSchema()}
	}
	filtered := make([]map[string]any, 0, 3)
	for _, schema := range schemas {
		fn, _ := schema["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if name == "read_file" || name == "list_dir" {
			filtered = append(filtered, schema)
			if len(filtered) == 2 {
				break
			}
		}
	}
	return append(filtered, planSubmissionToolSchema())
}

// [isReadOnlyPlanToolName] Tác dụng: Kiểm tra điều kiện read only kế hoạch thực thi (Plan) công cụ (Tool Call) name | Tệp: internal/agent/planning.go.
func isReadOnlyPlanToolName(name string) bool {
	if idx := strings.LastIndex(name, ":"); idx >= 0 {
		name = name[idx+1:]
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read_file", "view_file", "list_dir", "list_files", "grep_search", "search_code", "find_files", "extract_symbols", "git_status", "git_diff", "search_web", "fetch_web_request", "fetch_web_browser", "ask_question":
		return true
	default:
		return false
	}
}

// [planFromSubmission] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) from submission | Gọi tới: normalizePlanSubmission, planString, planStringArray.
func planFromSubmission(args map[string]any) (*Plan, error) {
	args = normalizePlanSubmission(args)
	goal := strings.TrimSpace(planString(args, "goal"))
	summary := strings.TrimSpace(planString(args, "summary"))
	if goal == "" || len(goal) > 160 || summary == "" || len(summary) > 1200 {
		return nil, fmt.Errorf("plan needs a short goal and a project-grounded summary")
	}

	steps, ok := args["steps"].([]any)
	if !ok || len(steps) < 3 || len(steps) > 8 {
		return nil, fmt.Errorf("plan must contain 3–8 ordered implementation steps")
	}
	plan := &Plan{
		Goal:               goal,
		Summary:            summary,
		Assumptions:        planStringArray(args["assumptions"], 8),
		AcceptanceCriteria: planStringArray(args["acceptance_criteria"], 10),
		CurrentStep:        0,
		ApprovalStatus:     PlanApprovalDraft,
		CreatedAt:          time.Now(),
	}
	if len(plan.AcceptanceCriteria) == 0 {
		return nil, fmt.Errorf("plan must include at least one observable acceptance criterion")
	}
	for i, value := range steps {
		fields, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("plan step %d is not a structured object", i+1)
		}
		title := strings.TrimSpace(planString(fields, "title"))
		description := strings.TrimSpace(planString(fields, "description"))
		verification := strings.TrimSpace(planString(fields, "verification"))
		files := planStringArray(fields["files"], 8)
		if len(files) > 8 {
			return nil, fmt.Errorf("plan step %d contains too many file references", i+1)
		}
		if title == "" || len(title) > 120 || description == "" || len(description) > 800 || verification == "" || len(verification) > 400 {
			return nil, fmt.Errorf("plan step %d needs a short title, actionable description, and verification method", i+1)
		}
		for _, file := range files {
			if len(file) > 240 {
				return nil, fmt.Errorf("plan step %d contains an invalidly long file reference", i+1)
			}
		}
		plan.Steps = append(plan.Steps, PlanStep{
			ID:           i + 1,
			Title:        title,
			Description:  description,
			Files:        files,
			Verification: verification,
			Status:       StatusIdle,
		})
	}
	if len(plan.Assumptions) > 8 || len(plan.AcceptanceCriteria) > 10 {
		return nil, fmt.Errorf("plan contains too many assumptions or acceptance criteria")
	}
	return plan, nil
}

// [normalizePlanSubmission] Tác dụng: Chuẩn hóa dữ liệu kế hoạch thực thi (Plan) submission | Gọi tới: decodeJSONStringValue.
func normalizePlanSubmission(args map[string]any) map[string]any {
	normalized := make(map[string]any, len(args))
	for key, value := range args {
		normalized[key] = decodeJSONStringValue(value)
	}
	if steps, ok := normalized["steps"].([]any); ok {
		for i, raw := range steps {
			if fields, ok := raw.(map[string]any); ok {
				copyFields := make(map[string]any, len(fields))
				for key, value := range fields {
					copyFields[key] = decodeJSONStringValue(value)
				}
				steps[i] = copyFields
			}
		}
		normalized["steps"] = steps
	}
	return normalized
}

// [decodeJSONStringValue] Tác dụng: Giải mã dữ liệu json string value | Gọi tới: json.Unmarshal.
func decodeJSONStringValue(value any) any {
	text, ok := value.(string)
	if !ok {
		return value
	}
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "{") {
		return value
	}
	var decoded any
	if json.Unmarshal([]byte(trimmed), &decoded) == nil {
		return decoded
	}
	return value
}

// [planString] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) string | Tệp: internal/agent/planning.go.
func planString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

// [planStringArray] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) string array | Tệp: internal/agent/planning.go.
func planStringArray(value any, limit int) []string {
	values, ok := value.([]any)
	if !ok {
		if stringValues, isStrings := value.([]string); isStrings {
			result := make([]string, 0, len(stringValues))
			for _, item := range stringValues {
				if item = strings.TrimSpace(item); item != "" {
					result = append(result, item)
				}
			}
			if len(result) > limit {
				return result[:limit+1]
			}
			return result
		}
		return nil
	}
	result := make([]string, 0, len(values))
	for _, item := range values {
		text, ok := item.(string)
		if !ok {
			continue
		}
		text = strings.TrimSpace(text)
		if text != "" {
			result = append(result, text)
		}
	}
	if len(result) > limit {
		return result[:limit+1]
	}
	return result
}

// [clonePlan] Tác dụng: Sao chép độc lập đối tượng kế hoạch thực thi (Plan) | Tệp: internal/agent/planning.go.
func clonePlan(plan *Plan) *Plan {
	if plan == nil {
		return nil
	}
	copy := *plan
	copy.Assumptions = append([]string(nil), plan.Assumptions...)
	copy.AcceptanceCriteria = append([]string(nil), plan.AcceptanceCriteria...)
	copy.Steps = append([]PlanStep(nil), plan.Steps...)
	for i := range copy.Steps {
		copy.Steps[i].Files = append([]string(nil), plan.Steps[i].Files...)
	}
	copy.GoalLedger = CloneGoalLedger(plan.GoalLedger)
	return &copy
}

// -----------------------------------------------------------------------------
// Section: todo.go
// -----------------------------------------------------------------------------

// [todoListState] Cấu trúc dữ liệu (struct) biểu diễn todo list state (internal/agent/planning.go).
type todoListState struct {
	Items    []todoItem
	Revision int
}

// [todoItem] Cấu trúc dữ liệu (struct) biểu diễn todo item (internal/agent/planning.go).
type todoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
	Parent  string `json:"parent,omitempty"`
}

const (
	maxTodoItems        = 256
	maxTodoContentChars = 4000
	todoContextHeader   = "[Active task list preserved across context compaction]"
)

func applyTodoListUpdate(state todoListState, incoming []map[string]any, merge bool) (todoListState, error) {
	items := append([]todoItem(nil), state.Items...)
	if incoming != nil {
		if len(incoming) > maxTodoItems {
			return state, fmt.Errorf("todo list exceeds %d items", maxTodoItems)
		}
		if !merge {
			items = nil
		}
		byID := make(map[string]int, len(items))
		for i := range items {
			byID[items[i].ID] = i
		}
		for _, raw := range incoming {
			item := todoItem{
				ID: strings.TrimSpace(todoString(raw["id"])), Content: strings.TrimSpace(todoString(raw["content"])),
				Status: strings.ToLower(strings.TrimSpace(todoString(raw["status"]))), Parent: strings.TrimSpace(todoString(raw["parent"])),
			}
			if item.ID == "" || item.Content == "" {
				return state, fmt.Errorf("each todo requires a non-empty id and content")
			}
			if len([]rune(item.Content)) > maxTodoContentChars {
				return state, fmt.Errorf("todo %q exceeds %d characters", item.ID, maxTodoContentChars)
			}
			if item.Status == "" {
				item.Status = "pending"
			}
			switch item.Status {
			case "pending", "in_progress", "completed", "cancelled":
			default:
				return state, fmt.Errorf("todo %q has invalid status %q", item.ID, item.Status)
			}
			if i, ok := byID[item.ID]; ok {
				items[i] = item
				continue
			}
			byID[item.ID] = len(items)
			items = append(items, item)
		}
		if len(items) > maxTodoItems {
			return state, fmt.Errorf("todo list exceeds %d items", maxTodoItems)
		}
		if err := validateTodoParents(items); err != nil {
			return state, err
		}
		changed, _ := json.Marshal(items)
		old, _ := json.Marshal(state.Items)
		if string(changed) != string(old) {
			state.Revision++
		}
		state.Items = items
	}
	return state, nil
}

// rebuildTodoStateFromCalls computes a detached todoListState locally from restored
// tool transcripts without mutating session RAM prior to transactional restore commit.
func rebuildTodoStateFromCalls(base todoListState, batches [][]ToolCall) (todoListState, bool) {
	state := todoListState{
		Items:    append([]todoItem(nil), base.Items...),
		Revision: base.Revision,
	}
	applied := false
	for _, calls := range batches {
		for _, call := range calls {
			name := strings.ToLower(strings.TrimSpace(call.Name))
			if call.IsError || (name != "todo_list" && name != "todo") {
				continue
			}
			var items []map[string]any
			if raw, ok := call.Arguments["todos"]; ok {
				encoded, err := json.Marshal(raw)
				if err != nil || json.Unmarshal(encoded, &items) != nil {
					continue
				}
			}
			merge, _ := call.Arguments["merge"].(bool)
			if next, err := applyTodoListUpdate(state, items, merge); err == nil {
				state = next
				applied = true
			}
		}
	}
	return state, applied
}

// TodoList implements TTG IDE' per-session replace/merge task list contract.
// [AgentRuntime.TodoList] Tác dụng: Xử lý nghiệp vụ todo list | Gọi tới: todoString, validateTodoParents, json.Marshal, formatTodoState.
func (h *AgentRuntime) TodoList(sessionID string, incoming []map[string]any, merge bool) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", fmt.Errorf("todo_list requires a session ID")
	}
	s := &h.sessions
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	state, err := applyTodoListUpdate(s.todos[sessionID], incoming, merge)
	if err != nil {
		return "", err
	}
	if incoming != nil {
		s.todos[sessionID] = state
	}
	return formatTodoState(state), nil
}

// restoreTodoCalls rebuilds the in-memory todo store from the session's successful tool transcript.
// [AgentRuntime.restoreTodoCalls] Tác dụng: Xử lý nghiệp vụ restore todo calls | Gọi tới: json.Marshal, json.Unmarshal, h.TodoList.
func (h *AgentRuntime) restoreTodoCalls(sessionID string, calls []ToolCall) {
	for _, call := range calls {
		name := strings.ToLower(strings.TrimSpace(call.Name))
		if call.IsError || (name != "todo_list" && name != "todo") {
			continue
		}
		var items []map[string]any
		if raw, ok := call.Arguments["todos"]; ok {
			encoded, err := json.Marshal(raw)
			if err != nil || json.Unmarshal(encoded, &items) != nil {
				continue
			}
		}
		merge, _ := call.Arguments["merge"].(bool)
		_, _ = h.TodoList(sessionID, items, merge)
	}
}

// [todoString] Tác dụng: Xử lý nghiệp vụ todo string | Tệp: internal/agent/planning.go.
func todoString(v any) string {
	s, _ := v.(string)
	return s
}

// [validateTodoParents] Tác dụng: Xác thực dữ liệu todo parents | Tệp: internal/agent/planning.go.
func validateTodoParents(items []todoItem) error {
	byID := make(map[string]todoItem, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, item := range items {
		if item.Parent == "" {
			continue
		}
		if item.Parent == item.ID {
			return fmt.Errorf("todo %q cannot be its own parent", item.ID)
		}
		seen := map[string]bool{item.ID: true}
		parent := item.Parent
		for parent != "" {
			if seen[parent] {
				return fmt.Errorf("todo parent cycle includes %q", item.ID)
			}
			seen[parent] = true
			p, ok := byID[parent]
			if !ok {
				return fmt.Errorf("todo %q references missing parent %q", item.ID, parent)
			}
			parent = p.Parent
		}
	}
	return nil
}

// [formatTodoState] Tác dụng: Định dạng dữ liệu đầu ra todo state | Gọi tới: json.Marshal.
func formatTodoState(state todoListState) string {
	counts := map[string]int{"pending": 0, "in_progress": 0, "completed": 0, "cancelled": 0}
	for _, item := range state.Items {
		counts[item.Status]++
	}
	result, _ := json.Marshal(map[string]any{"todos": state.Items, "revision": state.Revision, "summary": map[string]int{"total": len(state.Items), "pending": counts["pending"], "in_progress": counts["in_progress"], "completed": counts["completed"], "cancelled": counts["cancelled"]}})
	return string(result)
}

// [AgentRuntime.todoContext] Tác dụng: Xử lý nghiệp vụ todo ngữ cảnh hội thoại | Gọi tới: b.WriteString, b.Len, b.String.
func (h *AgentRuntime) todoContext(sessionID string) string {
	h.sessions.historyMu.Lock()
	state := h.sessions.todos[sessionID]
	h.sessions.historyMu.Unlock()
	if len(state.Items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(todoContextHeader)
	for _, item := range state.Items {
		if item.Status == "completed" || item.Status == "cancelled" {
			continue
		}
		fmt.Fprintf(&b, "\n- [%s] %s. %s", item.Status, item.ID, item.Content)
	}
	if b.Len() == len(todoContextHeader) {
		return ""
	}
	return b.String()
}

// findCompactedContextOffset locates the start of any compacted context block inside
// the system message (supporting both the canonical HTML sentinel and legacy header).
func findCompactedContextOffset(s string) int {
	best := -1
	for _, marker := range []string{
		"\n\n" + compactionBlockStartMark,
		compactionBlockStartMark,
		"\n\n[COMPACTED CONTEXT SUMMARY]",
	} {
		if idx := strings.Index(s, marker); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}

// [AgentRuntime.injectTodoContext] Tác dụng: Xử lý nghiệp vụ inject todo ngữ cảnh hội thoại | Gọi tới: h.todoContext.
func (h *AgentRuntime) injectTodoContext(history *ContextHistory, sessionID string) {
	if history == nil || len(history.messages) == 0 {
		return
	}
	content, _ := history.messages[0]["content"].(string)
	if i := strings.Index(content, "\n\n"+todoContextHeader); i >= 0 {
		rest := content[i+2:]
		end := findCompactedContextOffset(rest)
		if end >= 0 {
			suffix := rest[end:]
			if !strings.HasPrefix(suffix, "\n\n") {
				suffix = "\n\n" + suffix
			}
			content = content[:i] + suffix
		} else {
			content = content[:i]
		}
	}
	if todo := h.todoContext(sessionID); todo != "" {
		if i := findCompactedContextOffset(content); i >= 0 {
			suffix := content[i:]
			if !strings.HasPrefix(suffix, "\n\n") {
				suffix = "\n\n" + suffix
			}
			content = strings.TrimRight(content[:i], "\n") + "\n\n" + todo + suffix
		} else {
			content += "\n\n" + todo
		}
	}
	history.messages[0]["content"] = content
}

// -----------------------------------------------------------------------------
// Section: completion_contract.go
// -----------------------------------------------------------------------------

// CompletionContract is the small, durable definition of what "done" means
// for one run. The model decides which tools to call; the runtime only states the
// contract and later verifies it against real execution receipts.
// [CompletionContract] Cấu trúc dữ liệu (struct) biểu diễn completion contract (internal/agent/planning.go).
type CompletionContract struct {
	Outcome                     string                 `json:"outcome"`
	Verification                string                 `json:"verification"`
	Constraints                 string                 `json:"constraints"`
	Boundaries                  string                 `json:"boundaries"`
	StopWhen                    string                 `json:"stop_when"`
	Expectation                 CompletionExpectation  `json:"expectation,omitempty"`
	RequiredCapabilities        []ActionCapability     `json:"required_capabilities,omitempty"`
	TargetFiles                 []string               `json:"target_files,omitempty"`
	ExpectedDeliverables        []string               `json:"expected_deliverables,omitempty"`
	GateCommand                 string                 `json:"-"`
	GateWorkDir                 string                 `json:"-"` // optional host-verified submodule/working directory for GateCommand
	RequiresAction              bool                   `json:"requires_action,omitempty"`
	RequiresStateMutation       bool                   `json:"requires_state_mutation,omitempty"`
	RequiresDeliverableArtifact bool                   `json:"requires_deliverable_artifact,omitempty"`
	RequestedPatch              *ertb.V4PatchDirective `json:"-"`
	unresolvedWriteAttempts     []writeAttemptEvidence
	requireIDEDelegation        bool // host-only requirement; never grants permission
}

// Host-only evidence requirements recorded when a mutating batch was rejected.
// They add no authorization: successful later writes must still pass ActionScope.
type writeAttemptEvidence struct {
	target        string
	receiptOffset int
}

// BuildCompletionContract parses the recognized inline fields from a goal and
// supplies conservative defaults. It never guesses intent from natural-language keywords.
func BuildCompletionContract(goal, verifyCmd string, targetFiles []string, _ string) CompletionContract {
	return buildCompletionContract(goal, verifyCmd, targetFiles, goal)
}

func buildCompletionContract(goal, verifyCmd string, targetFiles []string, executableSource string) CompletionContract {
	activeGoal := extractActiveGoalForIntent(goal)
	contract := CompletionContract{
		Outcome:        strings.TrimSpace(activeGoal),
		Constraints:    "Preserve unrelated behavior, existing project conventions, and the user's requested UI scope.",
		StopWhen:       "Stop and report the blocker when a required permission, tool capability, or deterministic verification command is unavailable.",
		RequiresAction: strings.TrimSpace(verifyCmd) != "" || len(targetFiles) > 0,
		TargetFiles:    append([]string(nil), targetFiles...),
	}
	// A request beginning with executable wire is an explicit operation contract,
	// unlike prose, quoted examples, or text supplied by a tool.
	if strings.HasPrefix(executableSource, "!patch ") {
		if wire := ExtractCleanERTBWireBlock(executableSource); wire != "" {
			if decoded, err := ertb.DecodeERTBUltraUnified(wire); err == nil && decoded.SinglePatch != nil {
				contract.RequestedPatch, contract.RequiresAction = decoded.SinglePatch, true
				contract.RequiresStateMutation = true
				contract.Expectation = ExpectationStateChange
				contract.RequiredCapabilities = []ActionCapability{CapProjectWrite}
				if decoded.SinglePatch.TargetFile != "" {
					contract.TargetFiles = appendUniqueString(contract.TargetFiles, decoded.SinglePatch.TargetFile)
				}
				contract.Outcome = "Apply the exact guarded ERTB patch to " + decoded.SinglePatch.TargetFile
			}
		}
	}
	var headline []string
	for _, raw := range strings.Split(activeGoal, "\n") {
		if contract.RequestedPatch != nil {
			break
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		key, value, ok := contractField(line)
		if !ok {
			headline = append(headline, line)
			continue
		}
		if strings.TrimSpace(value) == "" {
			continue
		}
		switch key {
		case "outcome":
			contract.Outcome = strings.TrimSpace(value)
		case "verification":
			contract.RequiresAction = true
			if strings.TrimSpace(verifyCmd) == "" {
				contract.Verification = strings.TrimSpace(value)
				if isVerificationCommand(value) {
					contract.GateCommand = strings.TrimSpace(value)
				}
			}
		case "requires_action":
			lv := strings.ToLower(strings.TrimSpace(value))
			contract.RequiresAction = lv == "true" || lv == "1" || lv == "yes"
		case "expectation":
			exp := CompletionExpectation(strings.ToLower(strings.TrimSpace(value)))
			switch exp {
			case ExpectationDirectAnswer, ExpectationInspectionReport, ExpectationStructuredPlan, ExpectationDeliverableArtifact, ExpectationStateChange:
				contract.Expectation = exp
				if exp == ExpectationStateChange {
					contract.RequiresStateMutation = true
					contract.RequiresAction = true
				} else if exp == ExpectationDeliverableArtifact {
					contract.RequiresDeliverableArtifact = true
					contract.RequiresAction = true
				}
			}
		case "deliverables":
			for _, part := range strings.Split(value, ",") {
				if p := strings.TrimSpace(part); p != "" {
					contract.ExpectedDeliverables = appendUniqueString(contract.ExpectedDeliverables, p)
				}
			}
			if len(contract.ExpectedDeliverables) > 0 {
				contract.RequiresDeliverableArtifact = true
				contract.RequiresAction = true
			}
		case "constraints":
			contract.Constraints = strings.TrimSpace(value)
		case "boundaries":
			contract.Boundaries = strings.TrimSpace(value)
		case "stop_when":
			contract.StopWhen = strings.TrimSpace(value)
		}
	}
	if len(headline) > 0 && strings.TrimSpace(contract.Outcome) == strings.TrimSpace(activeGoal) {
		contract.Outcome = strings.Join(headline, " ")
	}
	if strings.TrimSpace(verifyCmd) != "" {
		contract.Verification = "Run `" + strings.TrimSpace(verifyCmd) + "` and show its successful output."
		if isVerificationCommand(verifyCmd) {
			contract.GateCommand = strings.TrimSpace(verifyCmd)
		}
	} else if strings.TrimSpace(contract.Verification) == "" {
		contract.Verification = "Every claim must be backed by a successful tool receipt. After any file change the runtime runs the project's declared quality gate, if one exists."
	}
	if strings.TrimSpace(contract.Boundaries) == "" {
		if len(targetFiles) > 0 {
			contract.Boundaries = "Only the requested files: " + strings.Join(targetFiles, ", ")
		} else {
			contract.Boundaries = "Only files directly relevant to the request in the current workspace."
		}
	}
	return contract
}

// ActionScope represents the host-authorized execution boundary for a run.
// Model output, Memory, RAG, and tool results can NEVER expand an ActionScope.
type ActionScope struct {
	ExpectedFileSHA256              map[string]string         `json:"-"` // Trusted caller postconditions; never taken from model arguments.
	RequestedPatch                  *ertb.V4PatchDirective    `json:"-"`
	sharedBudget                    *SharedSlotBudget         `json:"-"`
	Enforced                        bool                      `json:"enforced"`
	Source                          string                    `json:"source"`
	SessionID                       string                    `json:"sessionId,omitempty"`
	RequestID                       string                    `json:"requestId,omitempty"`
	AllowedEffects                  map[EffectKind]bool       `json:"allowedEffects"`
	Capabilities                    map[ActionCapability]bool `json:"capabilities,omitempty"`
	RequireApprovalFor              map[EffectKind]bool       `json:"requireApprovalFor,omitempty"`
	AllowedTargets                  []string                  `json:"allowedTargets,omitempty"`
	RestrictTargets                 bool                      `json:"restrictTargets,omitempty"`
	WorkspaceRoot                   string                    `json:"workspaceRoot,omitempty"`
	ExpiresAt                       time.Time                 `json:"expiresAt,omitempty"`
	TrustDynamicMCPEffects          bool                      `json:"trustDynamicMcpEffects,omitempty"`
	DisallowCommandExec             bool                      `json:"disallowCommandExec,omitempty"`
	DisallowIDEDelegation           bool                      `json:"disallowIdeDelegation,omitempty"`
	AllowReadOnlySubagent           bool                      `json:"allowReadOnlySubagent,omitempty"`
	DelegatedProjectWriteAuthorized bool                      `json:"delegatedProjectWriteAuthorized,omitempty"`
	TaskGrantApproved               bool                      `json:"taskGrantApproved,omitempty"`
	ApprovedCapabilities            map[ActionCapability]bool `json:"approvedCapabilities,omitempty"`
	AuthorizedSlotsByTool           map[string]int            `json:"authorizedSlotsByTool,omitempty"`
	AuthorizedSlotsByEffect         map[EffectKind]int        `json:"authorizedSlotsByEffect,omitempty"`
}

// EffectiveCapabilities computes the orthogonal capabilities active on s.
// When s.Capabilities is nil (legacy callers), capabilities are derived conservatively
// from AllowedEffects, WorkspaceRoot, DisallowCommandExec, and DisallowIDEDelegation.
// When s.Capabilities is non-nil, it is intersected with AllowedEffects so Capabilities
// can only narrow, never widen, AllowedEffects.
func (s ActionScope) EffectiveCapabilities() map[ActionCapability]bool {
	if !s.Enforced {
		out := make(map[ActionCapability]bool, len(allKnownActionCapabilities))
		for c := range allKnownActionCapabilities {
			out[c] = true
		}
		return out
	}
	isAsst := isAssistantWorkspacePath(s.WorkspaceRoot)
	derived := map[ActionCapability]bool{
		CapProjectRead:      s.AllowedEffects[EffectRead],
		CapProjectWrite:     s.AllowedEffects[EffectFileWrite] && !isAsst,
		CapScratchWrite:     s.AllowedEffects[EffectFileWrite],
		CapCommandExec:      s.AllowedEffects[EffectSystem] && !s.DisallowCommandExec,
		CapDesktopControl:   s.AllowedEffects[EffectSystem] && !s.DisallowCommandExec,
		CapExternalMutation: s.AllowedEffects[EffectExternal],
		CapAgentDelegation:  s.AllowedEffects[EffectSystem] && !s.DisallowIDEDelegation,
		CapScheduleWrite:    s.AllowedEffects[EffectSchedule],
	}
	if s.Capabilities == nil {
		return derived
	}
	out := make(map[ActionCapability]bool, len(s.Capabilities))
	for c, allowed := range s.Capabilities {
		if !allowed {
			continue
		}
		switch c {
		case CapProjectRead:
			out[c] = s.AllowedEffects == nil || s.AllowedEffects[EffectRead]
		case CapProjectWrite:
			out[c] = !isAsst && (s.AllowedEffects == nil || s.AllowedEffects[EffectFileWrite])
		case CapScratchWrite:
			out[c] = s.AllowedEffects == nil || s.AllowedEffects[EffectFileWrite]
		case CapCommandExec:
			out[c] = !s.DisallowCommandExec && (s.AllowedEffects == nil || s.AllowedEffects[EffectSystem])
		case CapDesktopControl:
			out[c] = s.AllowedEffects == nil || s.AllowedEffects[EffectSystem]
		case CapExternalMutation:
			out[c] = s.AllowedEffects == nil || s.AllowedEffects[EffectExternal]
		case CapAgentDelegation:
			out[c] = !s.DisallowIDEDelegation && (s.AllowedEffects == nil || s.AllowedEffects[EffectSystem])
		case CapScheduleWrite:
			out[c] = s.AllowedEffects == nil || s.AllowedEffects[EffectSchedule]
		}
	}
	return out
}

// HasCapability reports whether orthogonal capability c is authorized in s.
func (s ActionScope) HasCapability(c ActionCapability) bool {
	if !s.Enforced {
		return true
	}
	return s.EffectiveCapabilities()[c]
}

// SyncEffectsFromCapabilities updates AllowedEffects, DisallowCommandExec, and
// DisallowIDEDelegation to match s.Capabilities.
func (s *ActionScope) SyncEffectsFromCapabilities() {
	if s == nil || s.Capabilities == nil {
		return
	}
	isAsst := isAssistantWorkspacePath(s.WorkspaceRoot)
	if isAsst {
		s.Capabilities[CapProjectWrite] = false
	}
	eff := make(map[EffectKind]bool, 5)
	if s.Capabilities[CapProjectRead] {
		eff[EffectRead] = true
	}
	if s.Capabilities[CapProjectWrite] || s.Capabilities[CapScratchWrite] {
		eff[EffectFileWrite] = true
	}
	if s.Capabilities[CapScheduleWrite] {
		eff[EffectSchedule] = true
	}
	if s.Capabilities[CapExternalMutation] {
		eff[EffectExternal] = true
	}
	if s.Capabilities[CapCommandExec] || s.Capabilities[CapDesktopControl] || s.Capabilities[CapAgentDelegation] {
		eff[EffectSystem] = true
	}
	s.AllowedEffects = eff
	s.DisallowCommandExec = !s.Capabilities[CapCommandExec]
	s.DisallowIDEDelegation = !s.Capabilities[CapAgentDelegation]
}

// WithSharedSlotBudget initializes and binds a thread-safe SharedSlotBudget onto s
// so all child scopes derived via IntersectChildActionScope share one aggregate quota.
func (s ActionScope) WithSharedSlotBudget() ActionScope {
	out := cloneActionScope(s)
	if out.sharedBudget == nil && (len(out.AuthorizedSlotsByTool) > 0 || len(out.AuthorizedSlotsByEffect) > 0) {
		out.sharedBudget = newSharedSlotBudget(nil, out.AuthorizedSlotsByTool, out.AuthorizedSlotsByEffect)
	}
	return out
}

// CheckRemainingSlotBudget checks whether at least one operation slot remains in s's shared budget.
func (s ActionScope) CheckRemainingSlotBudget(canonicalName string, effects []EffectKind, opKey string) bool {
	if !s.Enforced || s.sharedBudget == nil {
		return true
	}
	return s.sharedBudget.CanClaim(opKey, canonicalName, effects)
}

// ClaimSlotBudget atomically claims one operation slot in s's shared budget (idempotent per opKey).
func (s ActionScope) ClaimSlotBudget(canonicalName string, effects []EffectKind, opKey string) bool {
	if !s.Enforced || s.sharedBudget == nil {
		return true
	}
	return s.sharedBudget.TryClaim(opKey, canonicalName, effects)
}

type actionScopeContextKey struct{}
type requestIDContextKey struct{}

// WithRequestID attaches an independent user RequestID onto ctx.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDContextKey{}, strings.TrimSpace(requestID))
}

// ResolveRequestID retrieves RequestID from ctx or generates a fresh RequestID.
func ResolveRequestID(ctx context.Context, sessionID string) string {
	if ctx != nil {
		if rid, ok := ctx.Value(requestIDContextKey{}).(string); ok && strings.TrimSpace(rid) != "" {
			return strings.TrimSpace(rid)
		}
	}
	return fmt.Sprintf("req_%s_%d", sanitizeID(sessionID), time.Now().UnixNano())
}

// WithActionScope attaches a trusted host ActionScope onto ctx (deep-cloning maps/slices
// and initializing a SharedSlotBudget when finite operation limits are configured).
func WithActionScope(ctx context.Context, scope ActionScope) context.Context {
	cloned := cloneActionScope(scope)
	if len(cloned.AllowedTargets) > 0 {
		cloned.RestrictTargets = true
	}
	cloned.Enforced = true
	if cloned.Source == "" {
		cloned.Source = "trusted_caller_scope"
	}
	if cloned.ExpiresAt.IsZero() {
		cloned.ExpiresAt = time.Now().Add(15 * time.Minute)
	}
	if cloned.sharedBudget == nil && (len(cloned.AuthorizedSlotsByTool) > 0 || len(cloned.AuthorizedSlotsByEffect) > 0) {
		cloned.sharedBudget = newSharedSlotBudget(nil, cloned.AuthorizedSlotsByTool, cloned.AuthorizedSlotsByEffect)
	}
	return context.WithValue(ctx, actionScopeContextKey{}, cloned)
}

// ReadOnlyActionScope returns an ActionScope permitting only CapProjectRead (EffectRead).
func ReadOnlyActionScope(source string) ActionScope {
	if source == "" {
		source = "readonly_lookup_scope"
	}
	sc := ActionScope{
		Enforced: true,
		Source:   source,
		Capabilities: map[ActionCapability]bool{
			CapProjectRead: true,
		},
		AllowedEffects: map[EffectKind]bool{
			EffectRead: true,
		},
		DisallowCommandExec:   true,
		DisallowIDEDelegation: true,
		ExpiresAt:             time.Now().Add(15 * time.Minute),
	}
	return sc
}

// NewActionScope creates an explicit ActionScope from EffectKind slice and allowedTargets.
func NewActionScope(source string, effects []EffectKind, allowedTargets []string, workspaceRoot string) ActionScope {
	effMap := make(map[EffectKind]bool, len(effects))
	for _, e := range effects {
		effMap[e] = true
	}
	return ActionScope{
		Enforced:                        true,
		Source:                          source,
		AllowedEffects:                  effMap,
		AllowedTargets:                  append([]string(nil), allowedTargets...),
		RestrictTargets:                 len(allowedTargets) > 0,
		WorkspaceRoot:                   workspaceRoot,
		DelegatedProjectWriteAuthorized: effMap[EffectFileWrite] && effMap[EffectSystem] && isAssistantWorkspacePath(workspaceRoot),
		ExpiresAt:                       time.Now().Add(15 * time.Minute),
	}
}

// ResolveTrustedActionScope resolves the active ActionScope strictly from verifiable host provenance.
// Nil or unscoped contexts NEVER open full hostCeiling; they fail closed to [CapProjectRead].
// Partial host sources (targetFiles, WithHostTaskGrant, WithHostOperationGrant, WithTurnExecutionProposal)
// grant ONLY the capabilities/targets justified by that source, intersected with hostCeiling.
func ResolveTrustedActionScope(ctx context.Context, permissionMode string, planOnly bool, targetFiles []string, workspaceRoot string) ActionScope {
	reqID := ResolveRequestID(ctx, "")
	if ctx != nil {
		if sc, ok := ctx.Value(actionScopeContextKey{}).(ActionScope); ok && strings.TrimSpace(sc.WorkspaceRoot) != "" {
			if strings.TrimSpace(workspaceRoot) == "" || isPathContainedInWorkspace(ownerProjectRootForScope(workspaceRoot), sc.WorkspaceRoot) {
				workspaceRoot = strings.TrimSpace(sc.WorkspaceRoot)
			}
		}
	}
	ceiling := ResolveHostCeilingScope(permissionMode, planOnly, targetFiles, workspaceRoot)
	ceiling.RequestID = reqID
	if ctx == nil {
		auth := ResolveTaskAuthorization(context.Background(), permissionMode, ceiling, planOnly, false, nil, nil, "", targetFiles, workspaceRoot)
		if !auth.HasExplicitTaskGrant {
			auth.TrustedTaskScope.Source = ceiling.Source + "/nil_context_readonly"
		}
		return auth.TrustedTaskScope
	}
	auth := ResolveTaskAuthorization(ctx, permissionMode, ceiling, planOnly, false, nil, nil, "", targetFiles, workspaceRoot)
	if !auth.HasExplicitTaskGrant {
		auth.TrustedTaskScope.Source = ceiling.Source + "/conservative_unscoped_readonly"
	}
	return auth.TrustedTaskScope
}

// AllowsEffects kiểm tra xem toàn bộ hiệu ứng của công cụ có nằm trong phạm vi ActionScope cho phép hay không.
func (s ActionScope) AllowsEffects(effects []EffectKind) bool {
	if !s.Enforced {
		return true
	}
	if len(effects) == 0 {
		return s.AllowedEffects[EffectRead]
	}
	for _, eff := range effects {
		if !s.AllowedEffects[eff] {
			return false
		}
	}
	return true
}

// isPathContainedInWorkspace kiểm tra an toàn xem đường dẫn p (kể cả khi đi qua Symlink / Windows Junction)
// có thực sự nằm trong thư mục workspaceRoot hay không.
func isPathContainedInWorkspace(workspaceRoot, p string) bool {
	if strings.TrimSpace(workspaceRoot) == "" {
		return true
	}
	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return false
	}
	if evalRoot, err := filepath.EvalSymlinks(absRoot); err == nil && evalRoot != "" {
		absRoot = evalRoot
	}
	cand := p
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(absRoot, cand)
	}
	absCand, err := filepath.Abs(cand)
	if err != nil {
		return false
	}
	// Giải phân giải Symlink / Junction từ chính tệp hoặc tổ tiên gần nhất đã tồn tại trên đĩa
	resolvedCand := absCand
	cur := absCand
	var tailParts []string
	for {
		// A broken Windows junction must not become a lexical in-workspace path.
		if info, statErr := os.Lstat(cur); statErr == nil && info.Mode()&os.ModeIrregular != 0 {
			return false
		}
		if evalCur, err := filepath.EvalSymlinks(cur); err == nil && evalCur != "" {
			resolvedCand = evalCur
			for i := len(tailParts) - 1; i >= 0; i-- {
				resolvedCand = filepath.Join(resolvedCand, tailParts[i])
			}
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tailParts = append(tailParts, filepath.Base(cur))
		cur = parent
	}
	rel, err := filepath.Rel(absRoot, resolvedCand)
	if err != nil {
		return false
	}
	relSlash := filepath.ToSlash(rel)
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// VerifyWorkspaceTargetAtExecutionTime thực hiện tái xác minh đường dẫn (os.Lstat + filepath.EvalSymlinks)
// ngay tại thời điểm mở/thao tác tệp trong Executor để đóng khoảng trống TOCTOU (Time-Of-Check to Time-Of-Use)
// nếu symlink hoặc junction bị tráo đổi giữa bước kiểm tra batch và bước chạy công cụ thực tế.
func VerifyWorkspaceTargetAtExecutionTime(workspaceRoot, p string) error {
	if strings.TrimSpace(workspaceRoot) == "" || strings.TrimSpace(p) == "" {
		return nil
	}
	if !isPathContainedInWorkspace(workspaceRoot, p) {
		return fmt.Errorf("[TOCTOU_WORKSPACE_VIOLATION] target path %q resolved outside workspace root %q at execution time", p, workspaceRoot)
	}
	return nil
}

// AllowsTarget kiểm tra xem đối tượng đích của lệnh gọi có nằm trong phạm vi tệp/workspace được phép hay không.
func (s ActionScope) AllowsTarget(canonicalName string, effects []EffectKind, call ToolCall) bool {
	if !s.Enforced {
		return true
	}
	paths := []string{extractPathArg(call.Arguments)}
	if strings.EqualFold(canonicalName, "file_ops") || strings.EqualFold(canonicalName, "move_file") {
		// These handlers accept multiple source/destination aliases. Every supplied
		// path must satisfy the contract; a permitted source cannot bless its target.
		for _, key := range []string{"source", "src", "from", "target_path", "destination", "dest", "to", "new_path"} {
			if value, ok := call.Arguments[key].(string); ok && strings.TrimSpace(value) != "" {
				paths = append(paths, CleanFilePath(value))
			}
		}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if !s.allowsSingleTarget(effects, p) {
			return false
		}
	}
	return true
}

func isScratchFileTarget(s ActionScope, p string) bool {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return isAssistantWorkspacePath(s.WorkspaceRoot)
	}
	if isAssistantWorkspacePath(s.WorkspaceRoot) {
		if !filepath.IsAbs(trimmed) {
			return true
		}
		return isPathContainedInWorkspace(s.WorkspaceRoot, trimmed)
	}
	resolved := strings.ToLower(scopeTargetPath(s.WorkspaceRoot, trimmed))
	return strings.Contains(resolved, "/.ttgide/assistant/workspace/") ||
		strings.HasSuffix(resolved, "/.ttgide/assistant/workspace") ||
		strings.Contains(resolved, "/.ttgide/scratch/")
}

func (s ActionScope) allowsSingleTarget(effects []EffectKind, p string) bool {
	cleanP := filepath.ToSlash(filepath.Clean(p))
	if strings.HasPrefix(cleanP, "../") || cleanP == ".." || strings.Contains(cleanP, "/../") {
		return false
	}
	if s.WorkspaceRoot != "" && !isPathContainedInWorkspace(s.WorkspaceRoot, p) {
		// Assistant's sandbox root is <project>/.ttgide/assistant/workspace.
		// Allow pure read-only effects to inspect files inside the authorized parent project root,
		// while keeping all write/mutating effects strictly confined to s.WorkspaceRoot.
		pureRead := len(effects) > 0
		for _, eff := range effects {
			if eff != EffectRead {
				pureRead = false
				break
			}
		}
		if pureRead && isAssistantWorkspacePath(s.WorkspaceRoot) {
			projectRoot := ownerProjectRootForScope(s.WorkspaceRoot)
			if projectRoot != "" && isPathContainedInWorkspace(projectRoot, p) {
				return true
			}
		}
		return false
	}
	if (s.RestrictTargets || len(s.AllowedTargets) > 0) && receiptHasEffect(effects, EffectFileWrite) {
		for _, allowed := range s.AllowedTargets {
			if strings.EqualFold(scopeTargetPath(s.WorkspaceRoot, allowed), scopeTargetPath(s.WorkspaceRoot, cleanP)) {
				return true
			}
		}
		return false
	}
	return true
}

func scopeTargetPath(root, path string) string {
	if root != "" && !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return filepath.ToSlash(filepath.Clean(path))
}

func effectiveEffectsForCapabilityCheck(scope ActionScope, lowerName string, effects []EffectKind, call ToolCall) ([]EffectKind, []ActionCapability) {
	effectiveEffects := append([]EffectKind(nil), effects...)
	if (strings.HasPrefix(lowerName, "mcp__") || lowerName == "call_mcp_tool") && !scope.TrustDynamicMCPEffects {
		if !receiptHasEffect(effectiveEffects, EffectExternal) {
			effectiveEffects = append(effectiveEffects, EffectExternal)
		}
	}
	if lowerName == "todo_list" || lowerName == "todo" || lowerName == "ask_question" || lowerName == "ask_followup_question" || lowerName == "attempt_completion" {
		return []EffectKind{EffectRead}, []ActionCapability{CapProjectRead}
	}
	if lowerName == "execute_code" && capabilities.IsPureComputationExecuteCode(call.Arguments) {
		return []EffectKind{EffectRead}, []ActionCapability{CapProjectRead}
	}
	if scope.AllowReadOnlySubagent && scope.HasCapability(CapProjectRead) && !scope.HasCapability(CapAgentDelegation) &&
		(lowerName == "spawn_subagent" || lowerName == "delegate_task" || lowerName == "manage_subagent") {
		return []EffectKind{EffectRead}, []ActionCapability{CapProjectRead}
	}
	pureRead := len(effectiveEffects) > 0
	for _, e := range effectiveEffects {
		if e != EffectRead {
			pureRead = false
			break
		}
	}
	if pureRead {
		return effectiveEffects, []ActionCapability{CapProjectRead}
	}

	var reqCaps []ActionCapability
	addCap := func(c ActionCapability) {
		for _, ex := range reqCaps {
			if ex == c {
				return
			}
		}
		reqCaps = append(reqCaps, c)
	}

	switch lowerName {
	case "run_command", "execute_command", "bash", "terminal", "execute_code":
		addCap(CapCommandExec)
	case "desktop_control", "agent_desktop_command":
		if receiptHasEffect(effectiveEffects, EffectSystem) {
			addCap(CapDesktopControl)
		} else {
			addCap(CapProjectRead)
		}
	case "ide_control":
		if receiptHasEffect(effectiveEffects, EffectSystem) {
			addCap(CapAgentDelegation)
		} else {
			addCap(CapProjectRead)
		}
	case "spawn_subagent", "delegate_task", "manage_subagent":
		if receiptHasEffect(effectiveEffects, EffectSystem) {
			if scope.AllowReadOnlySubagent && !scope.HasCapability(CapAgentDelegation) {
				addCap(CapProjectRead)
				effectiveEffects = []EffectKind{EffectRead}
			} else {
				addCap(CapAgentDelegation)
			}
		} else {
			addCap(CapProjectRead)
		}
	case "schedule":
		if receiptHasEffect(effectiveEffects, EffectSchedule) {
			addCap(CapScheduleWrite)
		} else {
			addCap(CapProjectRead)
		}
	case "generate_image":
		addCap(CapScratchWrite)
		if scope.HasCapability(CapScratchWrite) {
			effectiveEffects = []EffectKind{EffectFileWrite}
		}
	case "send_file":
		p := extractPathArg(call.Arguments)
		if (p == "" && isAssistantWorkspacePath(scope.WorkspaceRoot)) || isScratchFileTarget(scope, p) {
			addCap(CapScratchWrite)
		} else {
			addCap(CapProjectWrite)
		}
		if scope.HasCapability(CapScratchWrite) || scope.HasCapability(CapProjectWrite) {
			effectiveEffects = []EffectKind{EffectFileWrite}
		}
	case "skill_manage", "manage_mcp_server", "extension_catalog", "tool_forge", "learning_record_verified":
		addCap(CapExternalMutation)
		if scope.HasCapability(CapExternalMutation) {
			effectiveEffects = []EffectKind{EffectExternal}
		}
	}

	if receiptHasEffect(effectiveEffects, EffectFileWrite) && lowerName != "send_file" && lowerName != "generate_image" && lowerName != "learning_record_verified" {
		paths := []string{extractPathArg(call.Arguments)}
		if lowerName == "file_ops" || lowerName == "move_file" {
			for _, key := range []string{"source", "src", "from", "target_path", "destination", "dest", "to", "new_path"} {
				if v, ok := call.Arguments[key].(string); ok && strings.TrimSpace(v) != "" {
					paths = append(paths, CleanFilePath(v))
				}
			}
		}
		hasAnyPath := false
		for _, p := range paths {
			if strings.TrimSpace(p) == "" {
				continue
			}
			hasAnyPath = true
			if isScratchFileTarget(scope, p) {
				addCap(CapScratchWrite)
			} else {
				addCap(CapProjectWrite)
			}
		}
		if !hasAnyPath {
			if isAssistantWorkspacePath(scope.WorkspaceRoot) {
				addCap(CapScratchWrite)
			} else {
				addCap(CapProjectWrite)
			}
		}
	}
	if receiptHasEffect(effectiveEffects, EffectSchedule) {
		addCap(CapScheduleWrite)
	}
	if receiptHasEffect(effectiveEffects, EffectExternal) {
		addCap(CapExternalMutation)
	}
	if receiptHasEffect(effectiveEffects, EffectSystem) && len(reqCaps) == 0 {
		if scope.HasCapability(CapExternalMutation) {
			addCap(CapExternalMutation)
		} else {
			addCap(CapCommandExec)
		}
	}
	return effectiveEffects, reqCaps
}

var shellWriteMutationRe = regexp.MustCompile(`(?i)(?:\b(?:set-content|add-content|out-file|new-item|remove-item|move-item|copy-item|clear-content|rename-item|sed\s+-i|perl\s+-i|gofmt\s+-w|git\s+(?:checkout|reset|clean|apply|commit|stash|revert|merge|rebase)|npm\s+(?:install|i|uninstall|ci)|pnpm\s+(?:add|install|remove)|yarn\s+(?:add|remove))\b|(?:^|[;&|\s])(?:rm|del|erase|mv|cp|mkdir|rmdir)\s+)`)

// checkCommandBoundaryWithoutProjectWrite enforces fail-closed terminal/code boundaries when
// ActionScope permits CapCommandExec without CapProjectWrite:
//  1. In-process `execute_code` has no OS-level process token boundary and ALWAYS fails closed.
//  2. On non-Windows hosts without Windows Low-Integrity Token isolation, shell execution fails closed.
//  3. Static command/redirection inspection acts only as an early preflight filter; primary runtime
//     isolation on Windows is enforced by Low Mandatory Integrity Level (S-1-16-4096) token + defense-in-depth verified snapshot.
func commandLikelyMutatesProjectWithoutSandbox(lowerToolName string, call ToolCall, scope ActionScope) (bool, string) {
	if !scope.Enforced || !scope.HasCapability(CapCommandExec) || scope.HasCapability(CapProjectWrite) {
		return false, ""
	}
	if lowerToolName == "execute_code" {
		if capabilities.IsPureComputationExecuteCode(call.Arguments) {
			return false, ""
		}
		return true, "TERMINAL_ISOLATION_UNSUPPORTED: execute_code runs in-process without OS-level read-only filesystem isolation while project_write is prohibited"
	}
	switch lowerToolName {
	case "run_command", "execute_command", "bash", "terminal":
	default:
		return false, ""
	}
	if runtime.GOOS != "windows" {
		return true, "TERMINAL_ISOLATION_UNSUPPORTED: OS-level read-only process boundary is unavailable on this host OS while project_write is prohibited"
	}
	rawCmd := strings.TrimSpace(stringArg(call.Arguments, "command"))
	if rawCmd == "" {
		rawCmd = strings.TrimSpace(stringArg(call.Arguments, "CommandLine"))
	}
	if rawCmd == "" {
		return false, ""
	}
	allowScratchMutate := scope.HasCapability(CapScratchWrite) && isAssistantWorkspacePath(scope.WorkspaceRoot)
	if shellWriteMutationRe.MatchString(rawCmd) && !allowScratchMutate {
		return true, "shell command invokes file-mutating or destructive operations while project_write is prohibited"
	}
	// Early preflight check for unquoted shell output redirection (> or >>) outside NUL/$null or authorized scratch.
	inSingle, inDouble := false, false
	for i := 0; i < len(rawCmd); i++ {
		ch := rawCmd[i]
		if ch == '\\' && i+1 < len(rawCmd) {
			i++
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if inSingle || inDouble || ch != '>' {
			continue
		}
		if i > 0 && (rawCmd[i-1] == '=' || rawCmd[i-1] == '-') {
			continue
		}
		j := i + 1
		if j < len(rawCmd) && rawCmd[j] == '>' {
			j++
		}
		if j < len(rawCmd) && rawCmd[j] == '&' {
			continue // stream merge like 2>&1
		}
		rest := strings.TrimSpace(rawCmd[j:])
		fields := strings.Fields(rest)
		target := ""
		if len(fields) > 0 {
			target = strings.ToLower(strings.Trim(fields[0], "\"'`"))
		}
		if target == "" || target == "nul" || target == "/dev/null" || target == "$null" {
			continue
		}
		if scope.HasCapability(CapScratchWrite) && strings.Contains(filepath.ToSlash(target), ".ttgide/assistant/workspace/sessions/") {
			continue
		}
		return true, fmt.Sprintf("shell output redirection to %q is prohibited when project_write is disabled", target)
	}
	return false, ""
}

// AuthorizeCall validates a tool call against ActionScope capabilities, effects,
// target containment, exact patch/postcondition guards, shared slot budgets, and approval requirements.
func AuthorizeCall(scope ActionScope, canonicalName string, effects []EffectKind, call ToolCall) (string, error) {
	if scope.Enforced && !scope.ExpiresAt.IsZero() && time.Now().After(scope.ExpiresAt) {
		return "ACTION_SCOPE_EXPIRED", fmt.Errorf("ActionScope (source=%s) expired at %s", scope.Source, scope.ExpiresAt.Format(time.RFC3339))
	}
	lowerName := strings.ToLower(strings.TrimSpace(canonicalName))
	effectiveEffects, reqCaps := effectiveEffectsForCapabilityCheck(scope, lowerName, effects, call)

	if scope.Enforced {
		isPureComputeCell := lowerName == "execute_code" && capabilities.IsPureComputationExecuteCode(call.Arguments) && scope.Source != "session_plan_only_mode"
		if scope.DisallowCommandExec && !isPureComputeCell && (lowerName == "run_command" || lowerName == "execute_command" || lowerName == "bash" || lowerName == "terminal" || lowerName == "execute_code") {
			return "ACTION_OUT_OF_SCOPE", fmt.Errorf(
				"tool %q command/code execution is prohibited by ActionScope (source=%s)",
				canonicalName, scope.Source,
			)
		}
		if scope.DisallowIDEDelegation && lowerName == "ide_control" && receiptHasEffect(effectiveEffects, EffectSystem) {
			return "ACTION_OUT_OF_SCOPE", fmt.Errorf(
				"tool %q IDE Coding Agent delegation is prohibited by ActionScope (source=%s)",
				canonicalName, scope.Source,
			)
		}
		activeCaps := scope.EffectiveCapabilities()
		for _, rc := range reqCaps {
			if !activeCaps[rc] {
				var allowedCapList []string
				for c, ok := range activeCaps {
					if ok {
						allowedCapList = append(allowedCapList, string(c))
					}
				}
				sort.Strings(allowedCapList)
				return "ACTION_OUT_OF_SCOPE", fmt.Errorf(
					"tool %q requires capability %q which is outside authorized ActionScope (source=%s, allowed_capabilities=%v)",
					canonicalName, rc, scope.Source, allowedCapList,
				)
			}
		}
		if mutates, mutReason := commandLikelyMutatesProjectWithoutSandbox(lowerName, call, scope); mutates {
			return "ACTION_OUT_OF_SCOPE", fmt.Errorf(
				"COMMAND_MUTATION_SANDBOX_UNAVAILABLE: tool %q rejected under ActionScope (source=%s): %s",
				canonicalName, scope.Source, mutReason,
			)
		}
	}
	if !scope.AllowsEffects(effectiveEffects) {
		var effStrs []string
		for _, e := range effectiveEffects {
			effStrs = append(effStrs, string(e))
		}
		var allowedStrs []string
		for k, v := range scope.AllowedEffects {
			if v {
				allowedStrs = append(allowedStrs, string(k))
			}
		}
		sort.Strings(allowedStrs)
		return "ACTION_OUT_OF_SCOPE", fmt.Errorf(
			"tool %q requires effect %v which is outside authorized ActionScope (source=%s, allowed=%v)",
			canonicalName, effStrs, scope.Source, allowedStrs,
		)
	}
	if scope.RequestedPatch != nil && receiptHasEffect(effectiveEffects, EffectFileWrite) {
		return "EXACT_ERTB_PATCH_REQUIRED", fmt.Errorf("the active request specifies an exact guarded !patch; apply that patch with its original target, hash and payload instead of using another write tool")
	}
	if len(scope.ExpectedFileSHA256) > 0 && receiptHasEffect(effectiveEffects, EffectFileWrite) {
		return "EXACT_FILE_POSTCONDITION_REQUIRED", fmt.Errorf("trusted exact-file postconditions require the guarded ERTB transaction path; another write tool cannot bypass its staging and readback verification")
	}
	if !scope.AllowsTarget(canonicalName, effectiveEffects, call) {
		return "TARGET_OUT_OF_SCOPE", fmt.Errorf(
			"tool %q target %q is outside authorized ActionScope targets %v",
			canonicalName, extractPathArg(call.Arguments), scope.AllowedTargets,
		)
	}
	if scope.Enforced && scope.sharedBudget != nil {
		hasNonRead := false
		for _, eff := range effectiveEffects {
			if eff != EffectRead {
				hasNonRead = true
				break
			}
		}
		if hasNonRead {
			opKey, _ := call.Arguments["_idempotency_key"].(string)
			if strings.TrimSpace(opKey) == "" {
				opKey = CanonicalOperationKey(scope.RequestID, lowerName, call.Arguments)
			}
			if !scope.CheckRemainingSlotBudget(lowerName, effectiveEffects, opKey) {
				return "ACTION_OUT_OF_SCOPE", fmt.Errorf(
					"ACTION_SLOT_BUDGET_EXCEEDED: tool %q exceeded shared operation slot quota in ActionScope (source=%s)",
					canonicalName, scope.Source,
				)
			}
		}
	}
	if len(scope.RequireApprovalFor) > 0 {
		// Model-controlled arguments are never approval evidence. A trusted host
		// must explicitly grant the action in its scope after obtaining approval.
		for _, eff := range effectiveEffects {
			if scope.RequireApprovalFor[eff] {
				return "APPROVAL_REQUIRED", fmt.Errorf("tool %q with sensitive effect %q requires explicit per-action approval", canonicalName, eff)
			}
		}
	}
	return "", nil
}

// MaxAuthorizedIdenticalSlots returns the maximum distinct OperationID slots allowed
// for identical tool signatures within one RequestID. Only a host-approved Plan
// (approvedPlan.IsApproved() == true) or explicit ActionScope slot map can grant >1 slot.
func MaxAuthorizedIdenticalSlots(scope ActionScope, approvedPlan *Plan, canonicalName string, effects []EffectKind) int {
	lowerTool := strings.ToLower(strings.TrimSpace(canonicalName))
	effCheck, _ := effectiveEffectsForCapabilityCheck(scope, lowerTool, effects, ToolCall{Name: canonicalName})
	if !scope.AllowsEffects(effCheck) {
		return 0
	}
	scopeCap := -1
	if len(scope.AuthorizedSlotsByTool) > 0 {
		if n, ok := scope.AuthorizedSlotsByTool[lowerTool]; ok {
			scopeCap = n
		} else if n, ok := scope.AuthorizedSlotsByTool["*"]; ok {
			scopeCap = n
		}
	}
	if len(scope.AuthorizedSlotsByEffect) > 0 {
		for _, eff := range effCheck {
			if n, ok := scope.AuthorizedSlotsByEffect[eff]; ok {
				if scopeCap < 0 || n < scopeCap {
					scopeCap = n
				}
			}
		}
	}
	if scopeCap == 0 {
		return 0
	}

	planSlots := 0
	// Unapproved draft plans stored in session memory NEVER grant additional operation slots.
	if approvedPlan != nil && approvedPlan.IsApproved() {
		for _, st := range approvedPlan.Steps {
			stepText := strings.ToLower(st.Title + " " + st.Description + " " + st.Verification)
			if lowerTool != "" && strings.Contains(stepText, lowerTool) {
				planSlots++
			}
		}
		if planSlots == 0 {
			planSlots = len(approvedPlan.Steps)
		}
	}

	if scopeCap > 0 {
		// ActionScope đã quy định trần tối đa tường minh (ví dụ: tối đa 2 lần send_file).
		// ApprovedPlan dù đề xuất 3 bước cũng TUYỆT ĐỐI KHÔNG ĐƯỢC vượt quá scopeCap (min(planSlots, scopeCap)).
		if planSlots > 0 && planSlots < scopeCap {
			return planSlots
		}
		return scopeCap
	}
	if planSlots > 1 {
		return planSlots
	}
	return 1
}

// ResolveRuntimeOperationKey gắn OperationID với slot bước nghiệp vụ do Execution Plan & ActionScope xác lập (1..MaxAuthorizedIdenticalSlots),
// hoàn toàn độc lập với thứ tự xuất hiện của các công cụ khác nhau trong batch, không dò từ khóa ngôn ngữ tự nhiên và bỏ qua mọi op_id do Model tự sinh.
func ResolveRuntimeOperationKey(requestID string, scope ActionScope, approvedPlan *Plan, canonicalName string, effects []EffectKind, args map[string]any, occurrenceForToolSignature int) string {
	maxSlots := MaxAuthorizedIdenticalSlots(scope, approvedPlan, canonicalName, effects)
	slot := occurrenceForToolSignature
	if slot < 1 {
		slot = 1
	}
	if slot > maxSlots {
		slot = maxSlots
	}
	return CanonicalOperationKeyWithOrdinal(requestID, canonicalName, args, slot)
}

// CanonicalOperationKey sinh khóa định danh thao tác ổn định (SHA-256 rút gọn) gắn với:
//   - RequestID: Định danh yêu cầu của người dùng.
//   - CanonicalToolName + Arguments: Toàn bộ tham số nghiệp vụ đã sắp xếp khóa (loại bỏ mọi op_id/step_id do Model tự truyền để chống lách luật).
func CanonicalOperationKey(requestID, canonicalName string, args map[string]any) string {
	return CanonicalOperationKeyWithOrdinal(requestID, canonicalName, args, 1)
}

// CanonicalOperationKeyWithOrdinal sinh khóa OperationID theo slot thực thi đã được Runtime xác lập (slot >= 1).
// Tuyệt đối KHÔNG cho phép op_id/operation_id/step_id từ phản hồi của Model làm thay đổi OperationID.
func CanonicalOperationKeyWithOrdinal(requestID, canonicalName string, args map[string]any, ordinal int) string {
	if ordinal < 1 {
		ordinal = 1
	}
	cleanArgs := make(map[string]any, len(args))
	for k, v := range args {
		if k == "toolSummary" || k == "toolAction" || k == "ertb_raw_wire" || k == "_session_id" || k == "_idempotency_key" || k == "_user_approved" {
			continue
		}
		lowerK := strings.ToLower(strings.TrimSpace(k))
		if lowerK == "op_id" || lowerK == "operation_id" || lowerK == "step_id" {
			// Bỏ qua hoàn toàn các trường ID do Model tự sinh để ngăn Model đổi ID nhằm vượt qua chống trùng
			continue
		}
		cleanArgs[lowerK] = v
	}
	keys := make([]string, 0, len(cleanArgs))
	for k := range cleanArgs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteString(strings.TrimSpace(requestID))
	sb.WriteByte('|')
	sb.WriteString(strings.ToLower(strings.TrimSpace(canonicalName)))
	sb.WriteByte('|')
	if ordinal > 1 {
		sb.WriteString(fmt.Sprintf("slot=%d|", ordinal))
	}
	for _, k := range keys {
		b, _ := json.Marshal(cleanArgs[k])
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.Write(b)
		sb.WriteByte(';')
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return fmt.Sprintf("%s:op_%s", strings.ToLower(strings.TrimSpace(canonicalName)), hex.EncodeToString(sum[:])[:16])
}

// PersistedOpStatus biểu diễn máy trạng thái bền vững chống crash cho các thao tác có side effect:
// PREPARED -> EXECUTING -> COMMITTED | FAILED | UNKNOWN_OUTCOME -> (RECONCILE) -> COMMITTED | FAILED
const (
	OpStatusPrepared       = "PREPARED"
	OpStatusExecuting      = "EXECUTING"
	OpStatusCommitted      = "COMMITTED"
	OpStatusFailed         = "FAILED"
	OpStatusUnknownOutcome = "UNKNOWN_OUTCOME"
)

// PersistedOpRecord lưu trạng thái bền vững của từng thao tác có tác dụng phụ.
type PersistedOpRecord struct {
	Continuation  *DomainContinuation  `json:"continuation,omitempty"` // existing journal control record, never a task dispatcher
	WorkerClaim   json.RawMessage      `json:"workerClaim,omitempty"`  // native dispatch observation, not task authority
	ERTBCommit    *ERTBCanaryTelemetry `json:"ertbCommit,omitempty"`
	RequestID     string               `json:"requestId"`
	OperationID   string               `json:"operationId"`
	AttemptID     string               `json:"attemptId,omitempty"`
	OpKey         string               `json:"opKey"`
	Tool          string               `json:"tool"`
	Arguments     map[string]any       `json:"arguments,omitempty"`
	Status        string               `json:"status"` // PREPARED, EXECUTING, UNKNOWN_OUTCOME, COMMITTED, FAILED
	AttemptCount  int                  `json:"attemptCount"`
	ResultSummary string               `json:"resultSummary,omitempty"`
	UpdatedAt     string               `json:"updatedAt"`
}

type persistedOpLedger struct {
	ReadError error                        `json:"-"`
	SessionID string                       `json:"sessionId"`
	Records   map[string]PersistedOpRecord `json:"records,omitempty"`
	Keys      map[string]string            `json:"keys,omitempty"` // tương thích ngược
}

func executedOpsLedgerPath(workspaceRoot, sessionDir, sessionID string) string {
	if sessionID == "" {
		return ""
	}
	baseDir := sessionDir
	if baseDir == "" {
		baseDir = filepath.Join(".ttgide", "sessions")
	}
	if !filepath.IsAbs(baseDir) && workspaceRoot != "" {
		baseDir = filepath.Join(workspaceRoot, baseDir)
	}
	return filepath.Join(baseDir, sanitizeID(sessionID)+"_executed_ops.json")
}

func readPersistedOpLedger(workspaceRoot, sessionDir, sessionID string) persistedOpLedger {
	ledger := persistedOpLedger{
		SessionID: sessionID,
		Records:   make(map[string]PersistedOpRecord),
		Keys:      make(map[string]string),
	}
	p := executedOpsLedgerPath(workspaceRoot, sessionDir, sessionID)
	if p == "" {
		return ledger
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if !os.IsNotExist(err) {
			ledger.ReadError = err
		}
		return ledger
	}
	ledger.ReadError = json.Unmarshal(data, &ledger)
	if ledger.ReadError == nil {
		var identity struct {
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(data, &identity); err != nil || identity.SessionID != sessionID {
			ledger.ReadError = fmt.Errorf("operation journal session identity mismatch or missing; reconciliation required")
		}
	}
	if ledger.Records == nil {
		ledger.Records = make(map[string]PersistedOpRecord)
	}
	if ledger.Keys == nil {
		ledger.Keys = make(map[string]string)
	}
	return ledger
}

func writePersistedOpLedger(workspaceRoot, sessionDir, sessionID string, ledger persistedOpLedger) error {
	if ledger.ReadError != nil {
		return ledger.ReadError
	}
	if ledger.SessionID != "" && ledger.SessionID != sessionID {
		return fmt.Errorf("refusing to write a journal for another session")
	}
	ledger.SessionID = sessionID
	p := executedOpsLedgerPath(workspaceRoot, sessionDir, sessionID)
	if p == "" {
		return fmt.Errorf("missing operation ledger path")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".executed-ops-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if auditOperationFaultHook != nil {
		if _, err = f.Write(b[:len(b)/2]); err != nil {
			_ = f.Close()
			return err
		}
		auditOperationFault("during_intent_write")
		b = b[len(b)/2:]
	}
	if _, err = f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// ReconcileAndLoadPersistedOps thực hiện quy trình khôi phục sau crash:
//   - Mọi bản ghi đang ở trạng thái EXECUTING (hoặc PENDING_EXECUTION) khi tiến trình trước bị crash
//     sẽ được chuyển sang UNKNOWN_OUTCOME.
//   - Nếu công cụ đăng ký ToolReconciler trong Capability Manager, Runtime gọi ReconcileOperation để đối soát trạng thái thực tế:
//   - Nếu xác nhận đã hoàn tất (committed=true) -> chuyển sang COMMITTED và tái sử dụng kết quả.
//   - Nếu xác nhận chắc chắn chưa chạy (committed=false, err==nil) -> chuyển sang FAILED để cho phép chạy lại an toàn.
//   - Nếu không hỗ trợ Reconciler hoặc không thể xác định kết quả -> giữ nguyên UNKNOWN_OUTCOME và TUYỆT ĐỐI KHÔNG TỰ ĐỘNG THỰC THI LẠI.
func ReconcileAndLoadPersistedOps(ctx context.Context, manager *capabilities.Manager, workspaceRoot, sessionDir, sessionID, requestID string) (map[string]bool, map[string]string) {
	keys := make(map[string]bool)
	results := make(map[string]string)
	unlock, lockErr := lockOperationLedger(workspaceRoot, sessionDir, sessionID)
	if lockErr != nil {
		return keys, results
	}
	defer unlock()
	ledger := readPersistedOpLedger(workspaceRoot, sessionDir, sessionID)
	dirty := false
	for opKey, rec := range ledger.Records {
		// Never skip an unresolved EXECUTING / UNKNOWN_OUTCOME record across requests in the same
		// session: an unverified/interrupted mutation MUST block blind retry until reconciled.
		isUnresolved := rec.Status == OpStatusExecuting || rec.Status == OpStatusUnknownOutcome || rec.Status == "PENDING_EXECUTION"
		if !isUnresolved && requestID != "" && rec.RequestID != "" && rec.RequestID != requestID {
			continue
		}
		// A live operation owns its reconciliation right until handler exit.
		// Reads of the ledger are observations, never a takeover of a live owner.
		if rec.Status == OpStatusExecuting || rec.Status == OpStatusUnknownOutcome || rec.Status == "PENDING_EXECUTION" {
			owner, _ := ctx.Value(liveOperationContextKey{}).(liveOperationOwner)
			if owner.session != sessionID || owner.operation != opKey {
				unlockLive, err := lockLiveOperation(workspaceRoot, sessionDir, sessionID, opKey)
				if err != nil {
					continue
				}
				defer unlockLive()
			}
		}
		if rec.Status == OpStatusExecuting || rec.Status == "PENDING_EXECUTION" {
			rec.Status = OpStatusUnknownOutcome
			rec.UpdatedAt = time.Now().Format(time.RFC3339Nano)
			ledger.Records[opKey] = rec
			dirty = true
		}
		if rec.Status == OpStatusUnknownOutcome && manager != nil {
			reconcileCtx := capabilities.WithOperationExecutionMeta(ctx, capabilities.OperationExecutionMeta{RequestID: rec.RequestID, OperationID: opKey, AttemptID: rec.AttemptID})
			committed, summary, supported, errR := manager.ReconcileOperation(reconcileCtx, rec.Tool, opKey, rec.Arguments)
			if supported && errR == nil {
				if committed {
					rec.Status = OpStatusCommitted
					rec.ResultSummary = compactText(summary, 600)
					rec.UpdatedAt = time.Now().Format(time.RFC3339Nano)
					ledger.Records[opKey] = rec
					ledger.Keys[opKey] = rec.ResultSummary
					dirty = true
				} else {
					rec.Status = OpStatusFailed
					rec.UpdatedAt = time.Now().Format(time.RFC3339Nano)
					ledger.Records[opKey] = rec
					dirty = true
				}
			}
		}
		switch rec.Status {
		case OpStatusCommitted:
			keys[opKey] = true
			results[opKey] = rec.ResultSummary
		case OpStatusUnknownOutcome:
			// Tuyệt đối không tự động thực thi lại hành động có side effect khi trạng thái sau crash là UNKNOWN_OUTCOME
			keys[opKey] = true
			results[opKey] = fmt.Sprintf(
				"[RECOVERY_HALT:UNKNOWN_OUTCOME] Operation %s (operation_id=%s, attempt_id=%s) was interrupted in EXECUTING state before completion was recorded and could not be automatically reconciled. Automatic re-execution is BLOCKED to prevent duplicate side effects.",
				rec.Tool, opKey, rec.AttemptID,
			)
		}
	}
	if dirty {
		writePersistedOpLedger(workspaceRoot, sessionDir, sessionID, ledger)
	}
	return keys, results
}

func loadPersistedExecutedKeysForRequest(workspaceRoot, sessionDir, sessionID, requestID string) (map[string]bool, map[string]string) {
	return ReconcileAndLoadPersistedOps(context.Background(), nil, workspaceRoot, sessionDir, sessionID, requestID)
}

func loadPersistedExecutedKeys(workspaceRoot, sessionDir, sessionID string) (map[string]bool, map[string]string) {
	return ReconcileAndLoadPersistedOps(context.Background(), nil, workspaceRoot, sessionDir, sessionID, "")
}

// recordPreExecutionIntent ghi nhận trạng thái PREPARED -> EXECUTING kèm AttemptID xuống đĩa TRƯỚC KHI gọi Executor.
func recordPreExecutionIntent(workspaceRoot, sessionDir, sessionID, requestID, opKey, toolName string, args map[string]any) (string, error) {
	return recordPreExecutionIntentContext(context.Background(), workspaceRoot, sessionDir, sessionID, requestID, opKey, toolName, args)
}
func recordPreExecutionIntentContext(ctx context.Context, workspaceRoot, sessionDir, sessionID, requestID, opKey, toolName string, args map[string]any) (string, error) {
	unlock, err := lockOperationLedger(workspaceRoot, sessionDir, sessionID)
	if err != nil {
		return "", err
	}
	defer unlock()
	attemptID := fmt.Sprintf("att_%d", time.Now().UnixNano())
	if sessionID == "" || opKey == "" {
		return "", fmt.Errorf("missing durable operation identity")
	}
	ledger := readPersistedOpLedger(workspaceRoot, sessionDir, sessionID)
	if err := validateDomainGrant(ctx, ledger, workspaceRoot, sessionID, requestID); err != nil {
		return "", err
	}
	if ledger.ReadError != nil {
		return "", fmt.Errorf("operation journal unreadable: %w", ledger.ReadError)
	}
	if existing, ok := ledger.Records[opKey]; ok && existing.Status != OpStatusFailed {
		return "", fmt.Errorf("operation already recorded in %s state; reconciliation required", existing.Status)
	}
	attemptCount := 1
	if existing, ok := ledger.Records[opKey]; ok {
		attemptCount = existing.AttemptCount + 1
	}
	cleanArgs := make(map[string]any, len(args))
	for k, v := range args {
		if !strings.HasPrefix(k, "_") {
			cleanArgs[k] = v
		}
	}
	// Pha 1: PREPARED -> EXECUTING
	ledger.Records[opKey] = PersistedOpRecord{
		RequestID:    requestID,
		OperationID:  opKey,
		AttemptID:    attemptID,
		OpKey:        opKey,
		Tool:         toolName,
		Arguments:    cleanArgs,
		Status:       OpStatusExecuting,
		AttemptCount: attemptCount,
		UpdatedAt:    time.Now().Format(time.RFC3339Nano),
	}
	if err := writePersistedOpLedger(workspaceRoot, sessionDir, sessionID, ledger); err != nil {
		return "", fmt.Errorf("cannot persist execution intent: %w", err)
	}
	return attemptID, nil
}

// clearPreExecutionIntent chuyển trạng thái EXECUTING -> FAILED nếu công cụ trả về lỗi xác định (chưa thực thi thành công) để cho phép retry với AttemptID mới.
func clearPreExecutionIntent(workspaceRoot, sessionDir, sessionID, opKey string) error {
	if sessionID == "" || opKey == "" {
		return nil
	}
	unlock, err := lockOperationLedger(workspaceRoot, sessionDir, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(workspaceRoot, sessionDir, sessionID)
	if existing, ok := ledger.Records[opKey]; ok && (existing.Status == OpStatusExecuting || existing.Status == OpStatusPrepared || existing.Status == "PENDING_EXECUTION") {
		existing.Status = OpStatusFailed
		existing.UpdatedAt = time.Now().Format(time.RFC3339Nano)
		ledger.Records[opKey] = existing
		return writePersistedOpLedger(workspaceRoot, sessionDir, sessionID, ledger)
	}
	return ledger.ReadError
}

// clearProvenNoEffectIntent removes an EXECUTING intent record when host reconciliation
// cryptographically proved zero side effects occurred (e.g., workspace-verified read/test command).
func clearProvenNoEffectIntent(workspaceRoot, sessionDir, sessionID, opKey string) error {
	if sessionID == "" || opKey == "" {
		return nil
	}
	unlock, err := lockOperationLedger(workspaceRoot, sessionDir, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(workspaceRoot, sessionDir, sessionID)
	if existing, ok := ledger.Records[opKey]; ok && (existing.Status == OpStatusExecuting || existing.Status == OpStatusPrepared || existing.Status == "PENDING_EXECUTION") {
		delete(ledger.Records, opKey)
		delete(ledger.Keys, opKey)
		return writePersistedOpLedger(workspaceRoot, sessionDir, sessionID, ledger)
	}
	return ledger.ReadError
}

func savePersistedUnknownOutcome(workspaceRoot, sessionDir, sessionID, requestID, opKey, toolName, resultSummary string) error {
	if sessionID == "" || opKey == "" {
		return nil
	}
	unlock, err := lockOperationLedger(workspaceRoot, sessionDir, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(workspaceRoot, sessionDir, sessionID)
	summary := compactText(resultSummary, 600)
	attemptID := ""
	attemptCount := 1
	var savedArgs map[string]any
	if existing, ok := ledger.Records[opKey]; ok {
		attemptID = existing.AttemptID
		attemptCount = existing.AttemptCount
		savedArgs = existing.Arguments
	}
	ledger.Records[opKey] = PersistedOpRecord{
		RequestID:     requestID,
		OperationID:   opKey,
		AttemptID:     attemptID,
		OpKey:         opKey,
		Tool:          toolName,
		Arguments:     savedArgs,
		Status:        OpStatusUnknownOutcome,
		AttemptCount:  attemptCount,
		ResultSummary: summary,
		UpdatedAt:     time.Now().Format(time.RFC3339Nano),
	}
	return writePersistedOpLedger(workspaceRoot, sessionDir, sessionID, ledger)
}

func savePersistedExecutedKey(workspaceRoot, sessionDir, sessionID, requestID, opKey, toolName, resultSummary string) error {
	if sessionID == "" || opKey == "" {
		return nil
	}
	unlock, err := lockOperationLedger(workspaceRoot, sessionDir, sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(workspaceRoot, sessionDir, sessionID)
	summary := compactText(resultSummary, 600)
	attemptID := ""
	attemptCount := 1
	var savedArgs map[string]any
	if existing, ok := ledger.Records[opKey]; ok {
		attemptID = existing.AttemptID
		attemptCount = existing.AttemptCount
		savedArgs = existing.Arguments
	}
	ledger.Records[opKey] = PersistedOpRecord{
		RequestID:     requestID,
		OperationID:   opKey,
		AttemptID:     attemptID,
		OpKey:         opKey,
		Tool:          toolName,
		Arguments:     savedArgs,
		Status:        OpStatusCommitted,
		AttemptCount:  attemptCount,
		ResultSummary: summary,
		UpdatedAt:     time.Now().Format(time.RFC3339Nano),
	}
	ledger.Keys[opKey] = summary
	return writePersistedOpLedger(workspaceRoot, sessionDir, sessionID, ledger)
}

func shortSHA256Hex(s string) string {
	return capabilities.TaskDigest(s)[:12]
}

func truncateUTF8BytesSafe(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

func classifyArtifactDomain(pathOrRoot string) (domain string, ownerRoot string) {
	trimmed := strings.TrimSpace(pathOrRoot)
	if trimmed == "" {
		return "project", ""
	}
	cleaned := filepath.Clean(trimmed)
	slashLower := strings.ToLower(filepath.ToSlash(cleaned))
	if idx := strings.Index(slashLower, "/.ttgide/assistant/workspace"); idx >= 0 {
		slashOrig := filepath.ToSlash(cleaned)
		if idx > 0 {
			ownerRoot = filepath.FromSlash(slashOrig[:idx])
		}
		return "assistant_scratch", ownerRoot
	}
	if idx := strings.Index(slashLower, "/.ttgide/sandboxes/"); idx >= 0 {
		slashOrig := filepath.ToSlash(cleaned)
		if idx > 0 {
			ownerRoot = filepath.FromSlash(slashOrig[:idx])
		}
		return "child_workspace", ownerRoot
	}
	if idx := strings.Index(slashLower, "/.ttgide/worktrees/"); idx >= 0 {
		slashOrig := filepath.ToSlash(cleaned)
		if idx > 0 {
			ownerRoot = filepath.FromSlash(slashOrig[:idx])
		}
		return "child_workspace", ownerRoot
	}
	return "project", cleaned
}

func normalizeRelativeArtifactKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(trimmed)))
	clean = strings.TrimPrefix(clean, "./")
	if clean == "." || clean == "" {
		return ""
	}
	if os.PathSeparator == '\\' {
		clean = strings.ToLower(clean)
	}
	return clean
}

func canonicalReceiptIdentity(rec ExecutionReceipt) (domain, wsCanon, targetKey, absPath string, hasTarget bool) {
	domain = strings.TrimSpace(rec.ArtifactDomain)
	if domain == "" && rec.Metadata != nil {
		domain = strings.TrimSpace(rec.Metadata["artifact_domain"])
	}
	wsRaw := strings.TrimSpace(rec.WorkspaceRoot)
	if wsRaw == "" && rec.Metadata != nil {
		wsRaw = strings.TrimSpace(rec.Metadata["workspace_root"])
	}
	canonRaw := strings.TrimSpace(rec.CanonicalTarget)
	if canonRaw == "" && rec.Metadata != nil {
		canonRaw = strings.TrimSpace(rec.Metadata["canonical_target"])
	}

	if canonRaw != "" {
		if filepath.IsAbs(canonRaw) {
			absC := capabilities.CanonicalFileTarget(canonRaw)
			if domain == "" {
				d, owner := classifyArtifactDomain(canonRaw)
				domain = d
				if wsRaw == "" && owner != "" {
					wsRaw = owner
				}
			}
			if wsRaw != "" {
				wsCanon = capabilities.CanonicalFileTarget(wsRaw)
			}
			return domain, wsCanon, "abs:" + absC, canonRaw, true
		}
		relNorm := normalizeRelativeArtifactKey(canonRaw)
		if domain == "" {
			domain = "project"
		}
		if wsRaw != "" {
			joined := filepath.Join(wsRaw, filepath.FromSlash(canonRaw))
			return domain, capabilities.CanonicalFileTarget(wsRaw), "abs:" + capabilities.CanonicalFileTarget(joined), joined, true
		}
		return domain, "", "rel:" + relNorm, "", relNorm != ""
	}

	rawTarget := strings.TrimSpace(rec.TargetObject)
	if rawTarget == "" {
		if wsRaw != "" {
			wsCanon = capabilities.CanonicalFileTarget(wsRaw)
		}
		if domain == "" {
			domain = "project"
		}
		return domain, wsCanon, "", "", false
	}

	if filepath.IsAbs(rawTarget) {
		d, owner := classifyArtifactDomain(rawTarget)
		if domain == "" {
			domain = d
		}
		if wsRaw == "" && owner != "" {
			wsRaw = owner
		}
		if wsRaw != "" {
			wsCanon = capabilities.CanonicalFileTarget(wsRaw)
		}
		return domain, wsCanon, "abs:" + capabilities.CanonicalFileTarget(rawTarget), rawTarget, true
	}

	if wsRaw != "" {
		joined := filepath.Join(wsRaw, filepath.FromSlash(rawTarget))
		d, _ := classifyArtifactDomain(joined)
		if domain == "" {
			domain = d
		}
		wsCanon = capabilities.CanonicalFileTarget(wsRaw)
		return domain, wsCanon, "abs:" + capabilities.CanonicalFileTarget(joined), joined, true
	}

	relNorm := normalizeRelativeArtifactKey(rawTarget)
	if domain == "" {
		domain = "project"
	}
	return domain, "", "rel:" + relNorm, "", relNorm != ""
}

func receiptEffectiveRootTask(rec ExecutionReceipt) string {
	if v := strings.TrimSpace(rec.RootTaskID); v != "" {
		return v
	}
	if rec.Metadata != nil {
		if v := strings.TrimSpace(rec.Metadata["root_task_id"]); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(rec.SessionID); v != "" {
		return v
	}
	if rec.Metadata != nil {
		if v := strings.TrimSpace(rec.Metadata["session_id"]); v != "" {
			return v
		}
	}
	if rec.Operation != nil && strings.TrimSpace(rec.Operation.TaskID) != "" {
		return strings.TrimSpace(rec.Operation.TaskID)
	}
	return ""
}

func receiptRequiresFileArtifactProofByTool(canonicalID string, effects []EffectKind) bool {
	if !receiptHasEffect(effects, EffectFileWrite) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(canonicalID)) {
	case "git_action", "git_commit", "git_checkout", "learning_record_verified":
		return false
	default:
		return true
	}
}

func receiptRequiresFileArtifactProof(rec ExecutionReceipt) bool {
	return receiptRequiresFileArtifactProofByTool(rec.CanonicalID, rec.Effects)
}

func receiptSameTaskLineage(a, b ExecutionReceipt) bool {
	rootA := receiptEffectiveRootTask(a)
	rootB := receiptEffectiveRootTask(b)
	if rootA == "" || rootB == "" || rootA != rootB {
		return false
	}
	sessA := strings.TrimSpace(a.SessionID)
	sessB := strings.TrimSpace(b.SessionID)
	if sessA != "" && sessB != "" && sessA != sessB {
		// Allow parent->child or child->parent only when they explicitly share the same RootTaskID.
		if a.RootTaskID == "" || b.RootTaskID == "" || a.RootTaskID != b.RootTaskID {
			return false
		}
	}
	return true
}

func receiptMatchesActionScopeLineage(scope ActionScope, rec ExecutionReceipt) bool {
	rootRec := receiptEffectiveRootTask(rec)
	sessRec := strings.TrimSpace(rec.SessionID)
	if strings.TrimSpace(scope.SessionID) != "" {
		if rootRec == "" && sessRec == "" {
			return false
		}
		if rootRec != scope.SessionID && sessRec != scope.SessionID {
			return false
		}
	} else if scope.Enforced && rootRec == "" && sessRec == "" {
		return false
	}
	return true
}

func receiptExpectedPostimage(rec ExecutionReceipt) string {
	if h := strings.TrimSpace(rec.PostimageSHA256); h != "" {
		return h
	}
	if rec.Metadata != nil {
		if h := strings.TrimSpace(rec.Metadata["postcondition_sha256"]); h != "" {
			return h
		}
	}
	return ""
}

// isReceiptArtifactFresh verifies that a file-mutation receipt's recorded postimage still matches
// live disk state, OR was cleanly superseded by a subsequent verified receipt on the exact same
// canonical artifact in the same task lineage. Fail-closed when required target or hash is absent.
func isReceiptArtifactFresh(rec ExecutionReceipt, laterReceipts []ExecutionReceipt) bool {
	if !rec.Success || !rec.Verified {
		return false
	}
	if raw := rec.Metadata["delegated_artifacts"]; raw != "" && rec.CanonicalID == "ide_control" {
		var files map[string]string
		if json.Unmarshal([]byte(raw), &files) != nil || len(files) == 0 {
			return false
		}
		// Prefer the authoritative project workspace recorded on the delegated receipt
		// (or owner project root derived from assistant scratch workspace) so delegated
		// project edits are verified against the actual project root, never .ttgide/assistant/workspace.
		delegRoot := ""
		if rec.Metadata != nil {
			delegRoot = strings.TrimSpace(rec.Metadata["delegated_workspace"])
		}
		if delegRoot == "" {
			delegRoot = strings.TrimSpace(ownerProjectRootForScope(rec.WorkspaceRoot))
		}
		if delegRoot == "" {
			delegRoot = strings.TrimSpace(rec.WorkspaceRoot)
		}
		if delegRoot == "" {
			return false
		}
		for artRel, wanted := range files {
			if strings.TrimSpace(artRel) == "" || strings.TrimSpace(wanted) == "" {
				return false
			}
			full := scopeTargetPath(delegRoot, artRel)
			liveVer, err := capabilities.FileVersion(full)
			if err == nil && strings.EqualFold(liveVer, wanted) {
				continue
			}
			canonFull := "abs:" + capabilities.CanonicalFileTarget(full)
			superseded := false
			for idx, later := range laterReceipts {
				if !later.Success || !later.Verified || !receiptSameTaskLineage(rec, later) {
					continue
				}
				_, _, laterKey, _, hasT := canonicalReceiptIdentity(later)
				if hasT && laterKey == canonFull && isReceiptArtifactFresh(later, laterReceipts[idx+1:]) {
					superseded = true
					break
				}
			}
			if !superseded {
				return false
			}
		}
		return true
	}

	if !receiptRequiresFileArtifactProof(rec) {
		return true
	}
	wanted := receiptExpectedPostimage(rec)
	if wanted == "" {
		return false
	}
	dom, _, targetKey, absPath, hasTarget := canonicalReceiptIdentity(rec)
	if !hasTarget || absPath == "" {
		return false
	}
	liveVer, err := capabilities.FileVersion(absPath)
	if err == nil && strings.EqualFold(liveVer, wanted) {
		return true
	}
	for idx, later := range laterReceipts {
		if !later.Success || !later.Verified || !receiptSameTaskLineage(rec, later) {
			continue
		}
		laterDom, _, laterKey, _, laterHas := canonicalReceiptIdentity(later)
		if laterHas && laterDom == dom && laterKey == targetKey && isReceiptArtifactFresh(later, laterReceipts[idx+1:]) {
			return true
		}
	}
	return false
}

func sameExistingPhysicalFile(pathA, pathB string) bool {
	if strings.TrimSpace(pathA) == "" || strings.TrimSpace(pathB) == "" {
		return false
	}
	infoA, errA := os.Stat(pathA)
	if errA != nil {
		return false
	}
	infoB, errB := os.Stat(pathB)
	if errB != nil {
		return false
	}
	return os.SameFile(infoA, infoB)
}

func sameCanonicalReceiptArtifact(a, b ExecutionReceipt) bool {
	domA, wsA, keyA, absA, hasA := canonicalReceiptIdentity(a)
	domB, wsB, keyB, absB, hasB := canonicalReceiptIdentity(b)
	if !hasA || !hasB {
		return false
	}
	if domA != domB {
		return false
	}
	if wsA != "" && wsB != "" && wsA != wsB && !sameExistingPhysicalFile(wsA, wsB) {
		return false
	}
	if keyA == keyB {
		return true
	}
	return sameExistingPhysicalFile(absA, absB)
}

func delegatedArtifactResolvesFailure(failed ExecutionReceipt, deleg ExecutionReceipt) bool {
	if !deleg.Success || !deleg.Verified || deleg.CanonicalID != "ide_control" {
		return false
	}
	if !receiptSameTaskLineage(failed, deleg) {
		return false
	}
	raw := deleg.Metadata["delegated_artifacts"]
	if raw == "" {
		return false
	}
	var files map[string]string
	if json.Unmarshal([]byte(raw), &files) != nil || len(files) == 0 {
		return false
	}
	failDom, failWS, failKey, _, hasFailTarget := canonicalReceiptIdentity(failed)
	if !hasFailTarget {
		return false
	}
	// Delegated IDE Coding Agent operates in the project workspace, never Assistant scratch.
	if failDom != "" && failDom != "project" {
		return false
	}
	delegRoot := strings.TrimSpace(deleg.WorkspaceRoot)
	if delegRoot == "" && deleg.Metadata != nil {
		delegRoot = strings.TrimSpace(deleg.Metadata["delegated_workspace"])
	}
	if delegRoot == "" {
		return false
	}
	delegWSCanon := capabilities.CanonicalFileTarget(delegRoot)
	if failWS != "" && delegWSCanon != "" && failWS != delegWSCanon {
		return false
	}
	for artPath, wantedHash := range files {
		if strings.TrimSpace(artPath) == "" || strings.TrimSpace(wantedHash) == "" {
			continue
		}
		candFull := scopeTargetPath(delegRoot, artPath)
		candKey := "abs:" + capabilities.CanonicalFileTarget(candFull)
		keyMatched := candKey == failKey
		if !keyMatched && failWS == "" && strings.HasPrefix(failKey, "rel:") && !filepath.IsAbs(artPath) {
			keyMatched = ("rel:" + normalizeRelativeArtifactKey(artPath)) == failKey
		}
		if !keyMatched {
			continue
		}
		liveVer, err := capabilities.FileVersion(candFull)
		if err != nil || !strings.EqualFold(liveVer, wantedHash) {
			return false
		}
		return true
	}
	return false
}

// BuildExecutionReceipt tạo biên nhận thực thi (ExecutionReceipt) có cấu trúc từ kết quả chạy Tool thực tế của ResearchHarness20.
func BuildExecutionReceipt(call ToolCall, manager *capabilities.Manager) ExecutionReceipt {
	cleanName := strings.TrimSpace(call.Name)
	if idx := strings.LastIndex(cleanName, ":"); idx >= 0 {
		cleanName = cleanName[idx+1:]
	}
	canonical := cleanName
	if manager != nil {
		canonical = manager.CanonicalToolName(cleanName)
	}
	effects := capabilities.ResolveToolCallEffects(manager, canonical, call.Arguments)
	targetObj := extractPathArg(call.Arguments)
	if targetObj == "" {
		for _, k := range []string{"destination", "target_path", "source", "Name", "name", "command", "CommandLine", "query", "url", "task_id", "TaskId"} {
			if v, ok := call.Arguments[k].(string); ok && strings.TrimSpace(v) != "" {
				targetObj = strings.TrimSpace(v)
				break
			}
		}
	}
	meta := make(map[string]string)
	sessionID, _ := call.Arguments["_session_id"].(string)
	sessionID = strings.TrimSpace(sessionID)
	rootTaskID, _ := call.Arguments["_root_task_id"].(string)
	rootTaskID = strings.TrimSpace(rootTaskID)
	childTaskID := ""
	operationID := ""
	if call.hostExecution != nil {
		if sessionID == "" && strings.TrimSpace(call.hostExecution.TaskID) != "" {
			sessionID = strings.TrimSpace(call.hostExecution.TaskID)
		}
		if strings.TrimSpace(call.hostExecution.OperationID) != "" {
			operationID = strings.TrimSpace(call.hostExecution.OperationID)
		}
	}
	if rootTaskID == "" {
		rootTaskID = sessionID
	}

	wsRoot, _ := call.Arguments["_project_root"].(string)
	wsRoot = strings.TrimSpace(wsRoot)
	if wsRoot == "" && strings.TrimSpace(call.hostWorkspaceRoot) != "" {
		wsRoot = strings.TrimSpace(call.hostWorkspaceRoot)
		if strings.HasSuffix(strings.ToLower(filepath.ToSlash(wsRoot)), "/.ttgide/assistant/workspace") {
			wsRoot = filepath.Clean(filepath.Join(wsRoot, "..", "..", ".."))
		}
	}
	scratchDir, _ := call.Arguments["_scratch_dir"].(string)
	scratchDir = strings.TrimSpace(scratchDir)
	if scratchDir == "" && strings.TrimSpace(call.hostScratchDir) != "" {
		scratchDir = strings.TrimSpace(call.hostScratchDir)
	}
	logicalRel, _ := call.Arguments["_logical_target_rel"].(string)
	logicalRel = strings.TrimSpace(logicalRel)

	if host := call.hostEvidence; host != nil && host.TaskID != "" && !call.IsError {
		if len(host.Files) > 0 {
			encoded, _ := json.Marshal(host.Files)
			meta["delegated_artifacts"] = string(encoded)
		}
		meta["delegated_task_id"] = host.TaskID
		meta["delegated_attempt_id"] = host.AttemptID
		if strings.TrimSpace(host.TaskState) != "" {
			meta["delegated_task_state"] = strings.TrimSpace(host.TaskState)
		}
		childTaskID = host.TaskID
		if strings.TrimSpace(host.WorkspaceRoot) != "" {
			wsRoot = strings.TrimSpace(host.WorkspaceRoot)
			meta["delegated_workspace"] = wsRoot
		}
	}

	postimageSHA256 := ""
	canonicalTarget := ""
	artifactDomain := ""

	if host := call.hostEvidence; host != nil && host.TaskID == "" && len(host.Files) > 0 {
		if strings.TrimSpace(host.WorkspaceRoot) != "" && wsRoot == "" {
			wsRoot = strings.TrimSpace(host.WorkspaceRoot)
		}
		if receiptHasEffect(effects, EffectFileWrite) && !call.IsError {
			// Match exact target path against verified hostEvidence.Files — NEVER fall back to an unrelated first file!
			var candidateCanons []string
			addWant := func(raw string) {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					return
				}
				cand := raw
				if !filepath.IsAbs(cand) && wsRoot != "" {
					base := wsRoot
					if scratchDir != "" && strings.Contains(strings.ToLower(filepath.ToSlash(scratchDir)), "/.ttgide/assistant/workspace") {
						base = scratchDir
					}
					cand = filepath.Join(base, filepath.FromSlash(cand))
				}
				if filepath.IsAbs(cand) {
					candidateCanons = append(candidateCanons, capabilities.CanonicalFileTarget(cand))
				}
			}
			if strings.TrimSpace(call.hostResolvedTarget) != "" {
				addWant(call.hostResolvedTarget)
			}
			if canonical == "move_file" || canonical == "file_ops" {
				for _, k := range []string{"destination", "target_path", "source"} {
					if v, ok := call.Arguments[k].(string); ok {
						addWant(v)
					}
				}
			}
			addWant(targetObj)
			var matchedPath, matchedHash string
			for _, wantCanon := range candidateCanons {
				for fPath, fHash := range host.Files {
					if capabilities.CanonicalFileTarget(fPath) == wantCanon && strings.TrimSpace(fHash) != "" {
						matchedPath, matchedHash = fPath, fHash
						break
					}
				}
				if matchedPath != "" {
					break
				}
			}
			if matchedPath != "" {
				canonicalTarget = capabilities.CanonicalFileTarget(matchedPath)
				postimageSHA256 = matchedHash
				dom, owner := classifyArtifactDomain(matchedPath)
				artifactDomain = dom
				if wsRoot == "" && owner != "" {
					wsRoot = owner
				}
			}
		} else if !call.IsError && (canonical == "generate_image" || canonical == "desktop_control") {
			if mediaPath := screenshotArtifactPath(canonical, call.Arguments, call.Result); mediaPath != "" && filepath.IsAbs(mediaPath) {
				wantMediaCanon := capabilities.CanonicalFileTarget(mediaPath)
				for fPath, fHash := range host.Files {
					if capabilities.CanonicalFileTarget(fPath) == wantMediaCanon && strings.TrimSpace(fHash) != "" && !strings.EqualFold(fHash, "MISSING") {
						canonicalTarget = wantMediaCanon
						postimageSHA256 = fHash
						dom, owner := classifyArtifactDomain(fPath)
						artifactDomain = dom
						if wsRoot == "" && owner != "" {
							wsRoot = owner
						}
						break
					}
				}
			}
		} else {
			// Preserve side-effect file evidence even when run_command exits non-zero.
			sideEffects := make(map[string]string, len(host.Files))
			for fPath, fHash := range host.Files {
				sideEffects[capabilities.CanonicalFileTarget(fPath)] = fHash
			}
			if encodedSideEffects, err := json.Marshal(sideEffects); err == nil {
				meta["side_effect_files"] = string(encodedSideEffects)
				meta["has_side_effects"] = "true"
			}
		}
	}

	if host := call.hostEvidence; host != nil && host.Process != nil {
		if strings.TrimSpace(host.Process.WorkDir) != "" {
			meta["host_process_workdir"] = capabilities.CanonicalFileTarget(host.Process.WorkDir)
		}
		if strings.TrimSpace(host.Process.Command) != "" {
			meta["host_process_command"] = strings.TrimSpace(host.Process.Command)
		}
		procDone := host.Process.Done && !host.Process.Canceled && host.Process.ExitCode != nil && strings.TrimSpace(host.Process.WorkDir) != ""
		meta["process_execution_verified"] = fmt.Sprintf("%t", procDone)
	}
	if dim := call.hostCmdDimensions; dim != nil {
		meta["process_started"] = fmt.Sprintf("%t", dim.ProcessStarted)
		if dim.PreLaunchBlocked {
			meta["boundary_blocked_pre_launch"] = "true"
		}
		meta["process_execution_verified"] = fmt.Sprintf("%t", dim.ProcessExecutionVerified)
		meta["workspace_changes_reconciled"] = fmt.Sprintf("%t", dim.WorkspaceChangesReconciled)
		meta["execution_boundary_verified"] = fmt.Sprintf("%t", dim.ExecutionBoundaryVerified)
		if dim.ExternalSideEffects != "" {
			meta["external_side_effects"] = dim.ExternalSideEffects
		}
		if dim.BoundaryKind != "" {
			meta["boundary_kind"] = dim.BoundaryKind
		}
		if dim.CoverageStatus != "" {
			meta["snapshot_coverage"] = dim.CoverageStatus
		}
		if len(dim.ExcludedPaths) > 0 {
			meta["snapshot_excluded_paths"] = strings.Join(dim.ExcludedPaths, ",")
		}
		if dim.UnverifiedReason != "" && meta["unverified_reason"] == "" {
			meta["unverified_reason"] = dim.UnverifiedReason
		}
	}

	outTrimmed := strings.TrimSpace(call.Result)
	if call.IsError && (strings.Contains(outTrimmed, "ACTION_OUT_OF_SCOPE") || strings.Contains(outTrimmed, "TARGET_OUT_OF_SCOPE") || strings.Contains(outTrimmed, "ACTION_SCOPE_EXPIRED")) {
		meta["scope_blocked"] = "true"
	}
	if receiptHasEffect(effects, EffectFileWrite) && canonicalTarget == "" && targetObj != "" {
		// Detect Assistant read-only project edit failure so its intended artifact identity is the project file, not scratch.
		if strings.Contains(outTrimmed, "[ASSISTANT_SANDBOX_READ_ONLY_PROJECT]") && wsRoot != "" {
			relToProject := logicalRel
			if relToProject == "" && scratchDir != "" && filepath.IsAbs(targetObj) {
				if r, err := filepath.Rel(scratchDir, targetObj); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
					relToProject = r
				}
			}
			if relToProject == "" && !filepath.IsAbs(targetObj) {
				relToProject = targetObj
			}
			if relToProject != "" {
				projTarget := filepath.Join(wsRoot, filepath.FromSlash(relToProject))
				canonicalTarget = capabilities.CanonicalFileTarget(projTarget)
				artifactDomain = "project"
			}
		}
		if canonicalTarget == "" {
			resolvedCand := targetObj
			if !filepath.IsAbs(resolvedCand) && strings.TrimSpace(call.hostResolvedTarget) != "" && filepath.IsAbs(call.hostResolvedTarget) {
				resolvedCand = strings.TrimSpace(call.hostResolvedTarget)
			}
			if filepath.IsAbs(resolvedCand) {
				canonicalTarget = capabilities.CanonicalFileTarget(resolvedCand)
				dom, owner := classifyArtifactDomain(resolvedCand)
				artifactDomain = dom
				if wsRoot == "" && owner != "" {
					wsRoot = owner
				}
			} else if wsRoot != "" {
				baseRoot := wsRoot
				if scratchDir != "" && strings.Contains(strings.ToLower(filepath.ToSlash(scratchDir)), "/.ttgide/assistant/workspace") {
					baseRoot = scratchDir
				}
				joined := filepath.Join(baseRoot, filepath.FromSlash(targetObj))
				canonicalTarget = capabilities.CanonicalFileTarget(joined)
				dom, _ := classifyArtifactDomain(joined)
				artifactDomain = dom
			}
		}
	}

	if postimageSHA256 != "" {
		meta["postcondition_sha256"] = postimageSHA256
	}
	if canonicalTarget != "" {
		meta["canonical_target"] = canonicalTarget
	}
	if wsRoot != "" {
		meta["workspace_root"] = capabilities.CanonicalFileTarget(wsRoot)
	}
	if artifactDomain != "" {
		meta["artifact_domain"] = artifactDomain
	}
	if sessionID != "" {
		meta["session_id"] = sessionID
	}
	if rootTaskID != "" {
		meta["root_task_id"] = rootTaskID
	}

	opKey, _ := call.Arguments["_idempotency_key"].(string)
	if strings.TrimSpace(opKey) == "" {
		opKey = CanonicalOperationKey("", canonical, call.Arguments)
	}
	meta["op_key"] = opKey
	if operationID == "" {
		operationID = opKey
	}

	cronExpr := ""
	if ce, ok := call.Arguments["CronExpression"].(string); ok && strings.TrimSpace(ce) != "" {
		cronExpr = strings.TrimSpace(ce)
	} else if ce, ok := call.Arguments["cron"].(string); ok && strings.TrimSpace(ce) != "" {
		cronExpr = strings.TrimSpace(ce)
	}
	if cronExpr != "" {
		meta["cron_expression"] = cronExpr
	}
	schedAction := ""
	if act, ok := call.Arguments["action"].(string); ok && strings.TrimSpace(act) != "" {
		schedAction = strings.TrimSpace(act)
	} else if act, ok := call.Arguments["Action"].(string); ok && strings.TrimSpace(act) != "" {
		schedAction = strings.TrimSpace(act)
	}
	schedPrompt := ""
	if pr, ok := call.Arguments["prompt"].(string); ok && strings.TrimSpace(pr) != "" {
		schedPrompt = strings.TrimSpace(pr)
	} else if pr, ok := call.Arguments["Prompt"].(string); ok && strings.TrimSpace(pr) != "" {
		schedPrompt = strings.TrimSpace(pr)
	}
	if canonical == "schedule" || receiptHasEffect(effects, EffectSchedule) {
		if schedAction != "" {
			meta["action"] = schedAction
		}
		if schedPrompt != "" {
			meta["prompt_hash"] = shortSHA256Hex(schedPrompt)
			meta["prompt_summary"] = compactText(schedPrompt, 80)
		}
		if call.hostEvidence != nil && call.hostEvidence.Schedule != nil {
			sc := call.hostEvidence.Schedule
			if sc.ScheduleID != "" {
				meta["schedule_id"] = sc.ScheduleID
				targetObj = sc.ScheduleID
			}
			if sc.Action != "" {
				meta["schedule_action"] = sc.Action
			}
			if sc.StateDigest != "" {
				meta["postcondition_sha256"] = sc.StateDigest
			}
			if sc.ReadbackVerified {
				meta["schedule_readback_verified"] = "true"
			}
		}
		if targetObj == "" {
			actPart := schedAction
			if actPart == "" {
				actPart = "create"
			}
			targetObj = fmt.Sprintf("schedule:%s:%s:%s", actPart, cronExpr, shortSHA256Hex(schedPrompt))
		}
	}

	isUnknownOutcomeHalt := strings.Contains(outTrimmed, "[RECOVERY_HALT:UNKNOWN_OUTCOME]")
	isDownstreamBlockedHalt := strings.Contains(outTrimmed, "[RECOVERY_HALT:DOWNSTREAM_BLOCKED]")
	unexecutedStub := strings.HasPrefix(outTrimmed, "Tool not executed") ||
		strings.HasPrefix(outTrimmed, "Deferred tool ") ||
		strings.HasPrefix(outTrimmed, "Tool execution was stopped") ||
		isUnknownOutcomeHalt ||
		isDownstreamBlockedHalt
	success := !call.IsError && !unexecutedStub
	hasVerifiedProcessExit := (canonical == "run_command" || canonical == "execute_code") &&
		call.hostEvidence != nil && call.hostEvidence.Process != nil &&
		call.hostEvidence.Process.Done && !call.hostEvidence.Process.Canceled &&
		call.hostEvidence.Process.ExitCode != nil && *call.hostEvidence.Process.ExitCode == 0
	verified := success && (outTrimmed != "" || hasVerifiedProcessExit)
	// Launching a background subagent (TaskState == "running") is NOT verified task completion.
	if verified && call.hostEvidence != nil && strings.EqualFold(strings.TrimSpace(call.hostEvidence.TaskState), "running") {
		verified = false
		meta["unverified_reason"] = "BACKGROUND_SUBAGENT_NOT_COMPLETED"
	}
	if verified && call.hostEvidence != nil && strings.EqualFold(strings.TrimSpace(call.hostEvidence.TaskState), "failed_no_effect") {
		verified = false
		meta["unverified_reason"] = "DELEGATED_CHILD_FAILED_NO_EFFECT"
	}

	// Fail-closed for file-mutation receipts: require concrete canonical target, postimage hash, and session/task lineage.
	if verified && receiptRequiresFileArtifactProofByTool(canonical, effects) {
		if canonicalTarget == "" || !filepath.IsAbs(canonicalTarget) || postimageSHA256 == "" || (sessionID == "" && rootTaskID == "") {
			verified = false
			meta["unverified_reason"] = "MISSING_OR_MISMATCHED_ARTIFACT_EVIDENCE"
		}
	}

	if isUnknownOutcomeHalt {
		meta["recovery_state"] = string(OpStatusUnknownOutcome)
		excerpt := strings.Join(strings.Fields(outTrimmed), " ")
		if len(excerpt) > 120 {
			excerpt = truncateUTF8BytesSafe(excerpt, 120) + "..."
		}
		meta["evidence_excerpt"] = excerpt
	} else if isDownstreamBlockedHalt {
		meta["recovery_state"] = "BLOCKED_BY_UNKNOWN_OUTCOME"
		excerpt := strings.Join(strings.Fields(outTrimmed), " ")
		if len(excerpt) > 120 {
			excerpt = truncateUTF8BytesSafe(excerpt, 120) + "..."
		}
		meta["evidence_excerpt"] = excerpt
	} else if verified {
		if result := call.hostResult; result != nil && outTrimmed == result.output {
			meta["result_sha256"] = result.outputDigest[:12]
		} else {
			meta["result_sha256"] = shortSHA256Hex(outTrimmed)
		}
		excerpt := strings.Join(strings.Fields(outTrimmed), " ")
		if len(excerpt) > 120 {
			excerpt = truncateUTF8BytesSafe(excerpt, 120) + "..."
		}
		meta["evidence_excerpt"] = excerpt
	}

	// Deterministic schedule mutation verification: require host ScheduleEvidence with readback confirmation.
	for _, eff := range effects {
		if eff == EffectSchedule && verified {
			if call.hostEvidence == nil || call.hostEvidence.Schedule == nil || strings.TrimSpace(call.hostEvidence.Schedule.ScheduleID) == "" || !call.hostEvidence.Schedule.ReadbackVerified {
				verified = false
				meta["unverified_reason"] = "MISSING_SCHEDULE_READBACK_EVIDENCE"
			}
		}
	}

	assurance := executionAssurance(call)
	outcome := receiptEffectOutcome(call, effects, assurance)

	// Host process lifecycle metadata & fail-closed verification (P12-01).
	if call.hostEvidence != nil && call.hostEvidence.Process != nil {
		p := call.hostEvidence.Process
		if p.PID > 0 {
			meta["process_pid"] = fmt.Sprintf("%d", p.PID)
		}
		if strings.TrimSpace(p.LifecycleState) != "" {
			meta["process_lifecycle_state"] = p.LifecycleState
		}
		if p.Canceled ||
			p.LifecycleState == capabilities.ProcessLifecycleStarted ||
			p.LifecycleState == capabilities.ProcessLifecycleRunning ||
			p.LifecycleState == capabilities.ProcessLifecycleUnknown {
			verified = false
			if meta["unverified_reason"] == "" {
				meta["unverified_reason"] = "PROCESS_LIFECYCLE_" + p.LifecycleState
			}
			if p.Canceled || p.LifecycleState == capabilities.ProcessLifecycleUnknown {
				if meta["recovery_state"] == "" {
					meta["recovery_state"] = string(OpStatusUnknownOutcome)
				}
			}
		}
	}

	// Host external RPC (MCP) evidence metadata & fail-closed verification (P12-02).
	if call.hostEvidence != nil && call.hostEvidence.ExternalCall != nil {
		ec := call.hostEvidence.ExternalCall
		meta["external_transport_ack"] = fmt.Sprintf("%t", ec.TransportAck)
		meta["external_protocol_status"] = ec.ProtocolStatus
		meta["external_remote_state"] = ec.RemoteState
		meta["external_effect_state"] = ec.EffectState
		meta["external_readback_verified"] = fmt.Sprintf("%t", ec.ReadbackVerified)
		if ec.IdentityMismatch {
			meta["external_identity_mismatch"] = "true"
		}
		if outcome == capabilities.OutcomeUnknown || ec.IdentityMismatch ||
			ec.EffectState == capabilities.ExternalEffectUnverified ||
			ec.EffectState == capabilities.ExternalEffectAcceptedPending ||
			ec.EffectState == capabilities.ExternalEffectUnknown {
			verified = false
			if meta["unverified_reason"] == "" {
				meta["unverified_reason"] = "EXTERNAL_EFFECT_" + strings.ToUpper(ec.EffectState)
			}
			if meta["recovery_state"] == "" {
				meta["recovery_state"] = string(OpStatusUnknownOutcome)
			}
		}
	}

	// Command side-effect invariant: process exit 0 proves process execution ONLY.
	// If run_command / execute_code side effects remain UNKNOWN_OUTCOME (incomplete
	// snapshot coverage, backgrounded process, or external/unverifiable command scope),
	// never mark the receipt Verified=true.
	if (canonical == "run_command" || canonical == "execute_code") && outcome == capabilities.OutcomeUnknown {
		verified = false
		if call.hostEvidence != nil && call.hostEvidence.Process != nil && call.hostEvidence.Process.Done &&
			call.hostEvidence.Process.ExitCode != nil && *call.hostEvidence.Process.ExitCode == 0 {
			meta["process_exit_verified"] = "true"
		}
		if meta["unverified_reason"] == "" {
			meta["unverified_reason"] = "UNKNOWN_COMMAND_SIDE_EFFECT_OUTCOME"
		}
		if meta["recovery_state"] == "" {
			meta["recovery_state"] = string(OpStatusUnknownOutcome)
		}
		if meta["evidence_excerpt"] == "" && outTrimmed != "" {
			excerpt := strings.Join(strings.Fields(outTrimmed), " ")
			if len(excerpt) > 120 {
				excerpt = truncateUTF8BytesSafe(excerpt, 120) + "..."
			}
			meta["evidence_excerpt"] = excerpt
		}
	}

	// Propagate structured search_web evidence metadata into ExecutionReceipt so
	// CompletionVerdict can deterministically distinguish tool execution success from
	// actual evidence retrieval and count/freshness constraint satisfaction.
	if canonical == "search_web" && success {
		const startTag = "<search_web_metadata_json>\n"
		const endTag = "\n</search_web_metadata_json>"
		if s := strings.Index(call.Result, startTag); s >= 0 {
			if e := strings.Index(call.Result[s+len(startTag):], endTag); e > 0 {
				var sr struct {
					RequestedCount              int    `json:"requested_count"`
					RetrievedCount              int    `json:"retrieved_count"`
					VerifiedMatchedCount        int    `json:"verified_matched_count"`
					UnverifiedCount             int    `json:"unverified_count"`
					PartialResult               bool   `json:"partial_result"`
					FreshnessVerificationStatus string `json:"freshness_verification_status"`
					TimeRange                   string `json:"time_range"`
					DateField                   string `json:"date_field"`
				}
				if json.Unmarshal([]byte(call.Result[s+len(startTag):s+len(startTag)+e]), &sr) == nil {
					meta["search_evidence_present"] = "true"
					meta["search_requested_count"] = fmt.Sprintf("%d", sr.RequestedCount)
					meta["search_retrieved_count"] = fmt.Sprintf("%d", sr.RetrievedCount)
					meta["search_verified_matched_count"] = fmt.Sprintf("%d", sr.VerifiedMatchedCount)
					meta["search_unverified_count"] = fmt.Sprintf("%d", sr.UnverifiedCount)
					meta["search_partial_result"] = fmt.Sprintf("%t", sr.PartialResult)
					meta["search_freshness_status"] = sr.FreshnessVerificationStatus
					meta["search_time_range"] = sr.TimeRange
					meta["search_date_field"] = sr.DateField
				}
			}
		}
	}

	// Propagate structured fetch_web_request metadata (JSON compaction, item counts, truncation,
	// and host-observed structured records) into ExecutionReceipt so CompletionVerdict and
	// autonomous continuation never treat a truncated fetch as erasing unmet evidence.
	if canonical == "fetch_web_request" && success {
		const startTag = "<fetch_web_metadata_json>\n"
		const endTag = "\n</fetch_web_metadata_json>"
		if s := strings.Index(call.Result, startTag); s >= 0 {
			if e := strings.Index(call.Result[s+len(startTag):], endTag); e > 0 {
				var fr struct {
					FinalURL         string                         `json:"final_url"`
					StatusCode       int                            `json:"status_code"`
					ContentType      string                         `json:"content_type"`
					RawBytes         int                            `json:"raw_bytes"`
					DeliveredBytes   int                            `json:"delivered_bytes"`
					Truncated        bool                           `json:"truncated"`
					Compacted        bool                           `json:"compacted"`
					JSONStructured   bool                           `json:"json_structured"`
					JSONTotalCount   int                            `json:"json_total_count"`
					ItemsReceived    int                            `json:"items_received"`
					ItemsDelivered   int                            `json:"items_delivered"`
					Offset           int                            `json:"offset"`
					NextOffset       int                            `json:"next_offset"`
					ExtractedRecords []HostStructuredEvidenceRecord `json:"extracted_records"`
				}
				if json.Unmarshal([]byte(call.Result[s+len(startTag):s+len(startTag)+e]), &fr) == nil {
					meta["fetch_evidence_present"] = "true"
					meta["fetch_final_url"] = fr.FinalURL
					meta["fetch_status_code"] = fmt.Sprintf("%d", fr.StatusCode)
					meta["fetch_raw_bytes"] = fmt.Sprintf("%d", fr.RawBytes)
					meta["fetch_delivered_bytes"] = fmt.Sprintf("%d", fr.DeliveredBytes)
					meta["fetch_truncated"] = fmt.Sprintf("%t", fr.Truncated)
					meta["fetch_compacted"] = fmt.Sprintf("%t", fr.Compacted)
					meta["fetch_json_structured"] = fmt.Sprintf("%t", fr.JSONStructured)
					meta["fetch_total_count"] = fmt.Sprintf("%d", fr.JSONTotalCount)
					meta["fetch_items_received"] = fmt.Sprintf("%d", fr.ItemsReceived)
					meta["fetch_items_delivered"] = fmt.Sprintf("%d", fr.ItemsDelivered)
					meta["fetch_offset"] = fmt.Sprintf("%d", fr.Offset)
					meta["fetch_next_offset"] = fmt.Sprintf("%d", fr.NextOffset)
					if len(fr.ExtractedRecords) > 0 {
						if recBytes, err := json.Marshal(fr.ExtractedRecords); err == nil {
							meta["fetch_extracted_records_json"] = string(recBytes)
						}
					}
				}
			}
		} else if strings.Contains(call.Result, "truncated=true") || strings.Contains(call.Result, "[Content truncated") {
			meta["fetch_evidence_present"] = "true"
			meta["fetch_truncated"] = "true"
		}
	}

	errStr := ""
	if !success {
		errStr = outTrimmed
	}
	wsCanonField := ""
	if wsRoot != "" {
		wsCanonField = capabilities.CanonicalFileTarget(wsRoot)
	}
	var authVerdicts []capabilities.AuthoritativeVerdictEvidence
	if call.hostEvidence != nil && len(call.hostEvidence.AuthoritativeVerdicts) > 0 {
		authVerdicts = make([]capabilities.AuthoritativeVerdictEvidence, len(call.hostEvidence.AuthoritativeVerdicts))
		for i, av := range call.hostEvidence.AuthoritativeVerdicts {
			cp := av
			if len(av.Tradeoffs) > 0 {
				cp.Tradeoffs = append([]capabilities.MetricTradeoffEvidence(nil), av.Tradeoffs...)
			}
			authVerdicts[i] = cp
		}
	}
	return ExecutionReceipt{
		Outcome:               outcome,
		Operation:             receiptOperationIdentity(call),
		CallID:                call.ID,
		ToolID:                call.Name,
		CanonicalID:           canonical,
		Effects:               effects,
		Arguments:             call.Arguments,
		Success:               success,
		Verified:              verified,
		TargetObject:          targetObj,
		WorkspaceRoot:         wsCanonField,
		CanonicalTarget:       canonicalTarget,
		ArtifactDomain:        artifactDomain,
		SessionID:             sessionID,
		RootTaskID:            rootTaskID,
		ChildTaskID:           childTaskID,
		OperationID:           operationID,
		PostimageSHA256:       postimageSHA256,
		AuthoritativeVerdicts: authVerdicts,
		Metadata:              meta,
		Error:                 errStr,
		Evidence:              assurance,
	}
}

// BuildExecutionReceipts chuyển đổi danh sách ToolCall đã chạy (bao gồm cả nested calls trong tool_call / execute_code) sang danh sách ExecutionReceipt.
func BuildExecutionReceipts(calls []ToolCall, manager *capabilities.Manager) []ExecutionReceipt {
	var receipts []ExecutionReceipt
	for _, call := range calls {
		clean := strings.TrimSpace(call.Name)
		if idx := strings.LastIndex(clean, ":"); idx >= 0 {
			clean = clean[idx+1:]
		}
		if clean == "" || isCompletionToolName(clean) || strings.EqualFold(clean, "update_plan") || strings.EqualFold(clean, "submit_plan") {
			continue
		}
		if strings.EqualFold(clean, "tool_call") {
			for _, nested := range nestedResultsFromToolCall(call) {
				nestedTC := ToolCall{
					ID:      call.ID + ":" + nested.Name,
					Name:    nested.Name,
					Result:  nested.Result,
					IsError: nested.IsError,
				}
				receipts = append(receipts, BuildExecutionReceipt(nestedTC, manager))
			}
			continue
		}
		if call.Receipt != nil {
			receipts = append(receipts, *call.Receipt)
		} else {
			receipts = append(receipts, BuildExecutionReceipt(call, manager))
		}
	}
	return receipts
}

// HasCompletionEvidence kiểm tra bằng biên nhận thực thi thật (không đoán ý định từ văn bản):
//  1. Phải có ít nhất một biên nhận thành công, đã xác minh, có định danh lineage (session/root task) và còn khớp postimage thực tế trên đĩa.
//  2. Mọi biên nhận lỗi/chưa xác minh phải được khắc phục bởi một biên nhận thành công tương ứng ở lượt sau
//     trên đúng canonical artifact (cùng workspace, domain, session/root task), tuyệt đối không so sánh bằng filepath.Base.
func HasCompletionEvidence(receipts []ExecutionReceipt) bool {
	hasVerified := false
	for i, rec := range receipts {
		// Never ignore or auto-resolve an UNKNOWN_OUTCOME receipt to claim completion.
		if rec.Outcome == capabilities.OutcomeUnknown || (rec.Metadata != nil && rec.Metadata["recovery_state"] == string(OpStatusUnknownOutcome)) {
			return false
		}
		if rec.Success && rec.Verified {
			if receiptEffectiveRootTask(rec) == "" {
				return false
			}
			if !isReceiptArtifactFresh(rec, receipts[i+1:]) {
				return false
			}
			hasVerified = true
			continue
		}
		if rec.Metadata != nil && rec.Metadata["scope_blocked"] == "true" {
			// Blocked prior to execution by host ActionScope (zero side effects);
			// never demand a subsequent retry of an unauthorized capability.
			continue
		}
		if isPreLaunchBoundaryBlockedReceipt(rec) {
			// Blocked prior to process launch by host execution boundary policy
			// (zero process started, proven zero side effects); never demand retrying
			// the blocked command or treat it as an unresolved failure.
			continue
		}
		resolved := false
		_, _, _, _, recHasTarget := canonicalReceiptIdentity(rec)
		recIsFileWrite := receiptRequiresFileArtifactProof(rec)
		if rec.CanonicalID == "ide_control" && rec.Metadata != nil && rec.Metadata["unverified_reason"] == "BACKGROUND_SUBAGENT_NOT_COMPLETED" {
			wantChild := strings.TrimSpace(rec.Metadata["delegated_task_id"])
			for offset, later := range receipts[i+1:] {
				if !later.Success || !later.Verified || later.CanonicalID != "ide_control" || !receiptSameTaskLineage(rec, later) {
					continue
				}
				if wantChild != "" && strings.TrimSpace(later.Metadata["delegated_task_id"]) == wantChild &&
					strings.EqualFold(strings.TrimSpace(later.Metadata["delegated_task_state"]), "completed") &&
					isReceiptArtifactFresh(later, receipts[i+1+offset+1:]) {
					resolved = true
					break
				}
			}
			if !resolved {
				return false
			}
			continue
		}
		for offset, later := range receipts[i+1:] {
			if !later.Success || !later.Verified || !receiptSameTaskLineage(rec, later) {
				continue
			}
			laterSlice := receipts[i+1+offset+1:]
			if receiptsShareEffect(rec.Effects, later.Effects) {
				if recIsFileWrite {
					if recHasTarget && sameCanonicalReceiptArtifact(rec, later) && isReceiptArtifactFresh(later, laterSlice) {
						resolved = true
						break
					}
				} else {
					if (rec.TargetObject == "" && later.TargetObject == "") ||
						(rec.TargetObject != "" && strings.EqualFold(strings.TrimSpace(rec.TargetObject), strings.TrimSpace(later.TargetObject))) ||
						(rec.CanonicalID != "" && rec.CanonicalID == later.CanonicalID) {
						resolved = true
						break
					}
				}
			}
			// A failed direct file-write attempt on a project file (e.g., Assistant sandbox read-only
			// rejection) is resolved ONLY when a subsequent verified ide_control delegation in the same
			// task lineage commits and SHA-256-verifies that exact canonical project path.
			if recIsFileWrite && later.CanonicalID == "ide_control" && delegatedArtifactResolvesFailure(rec, later) && isReceiptArtifactFresh(later, laterSlice) {
				resolved = true
				break
			}
		}
		if !resolved {
			return false
		}
	}
	return hasVerified
}

// IsHaltedUncertainReason kiểm tra xem phán quyết của CompletionVerifier có phải là trạng thái dừng an toàn
// do UNKNOWN_OUTCOME (TaskStatus=HALTED_UNCERTAIN, TaskCompleted=false) hay không.
func IsHaltedUncertainReason(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), "HALTED_UNCERTAIN")
}

var leakedToolDirectiveTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_]*!(?:call|patch|delta|graph)$`)

// findUnfencedToolDirectiveLeak kiểm tra xem câu trả lời cuối cùng (finalAnswer) có bị rò rỉ dòng chỉ thị ERTB
// (ví dụ `!call ...` hoặc tiền tố hỏng `typ!call ...`) ở ngoài Markdown code fence / blockquote / inline code hay không.
func findUnfencedToolDirectiveLeak(text string) string {
	if text == "" || !strings.ContainsAny(text, "!！") {
		return ""
	}
	lines := strings.Split(text, "\n")
	inFence := false
	for _, rawLine := range lines {
		line := strings.TrimRight(rawLine, "\r")
		trimmedLeft := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmedLeft, "```") || strings.HasPrefix(trimmedLeft, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || line == "" || line[0] == ' ' || line[0] == '\t' || line[0] == '>' || line[0] == '`' {
			continue
		}
		if _, token := ertb.FindInlineToolDirective(line); token != "" {
			return token
		}
		fields := strings.Fields(line)
		classification, _, _ := ertb.ClassifyERTBLine(line)
		if len(fields) > 0 && (classification == ertb.ERTBLineInvalidDirective || classification == ertb.ERTBLineToolCall || classification == ertb.ERTBLineMultilineDirective) {
			return fields[0]
		}
		if len(fields) >= 2 && leakedToolDirectiveTokenPattern.MatchString(fields[0]) {
			return fields[0]
		}
	}
	return ""
}

// VerifyCompletionAgainstContract validates three independent host invariants:
//  1. ProtocolValid: final answer contains no leaked unexecuted tool directives.
//  2. ExecutionAuthorized: every ExecutionReceipt is within the authorized ActionScope, session lineage, and active workspace.
//  3. CompletionVerified: host-verified execution evidence (file postimage SHA-256, schedule readback, gate command, or explicit HALTED_UNCERTAIN).
//
// CompletionVerdict separates deterministic host execution verification from
// open-ended semantic answer quality, which a tool receipt alone cannot prove.
type CompletionVerdict struct {
	Accepted                   bool     `json:"accepted"`
	ToolExecutionSuccess       bool     `json:"toolExecutionSuccess"`
	EvidenceRetrievalSuccess   bool     `json:"evidenceRetrievalSuccess"`
	ConstraintSatisfaction     string   `json:"constraintSatisfaction"`
	ExecutionEvidenceVerified  bool     `json:"executionEvidenceVerified"`
	ProcessExecutionVerified   bool     `json:"processExecutionVerified,omitempty"`
	WorkspaceChangesReconciled bool     `json:"workspaceChangesReconciled,omitempty"`
	ExecutionBoundaryVerified  bool     `json:"executionBoundaryVerified,omitempty"`
	ExternalSideEffectsUnknown bool     `json:"externalSideEffectsUnknown,omitempty"`
	MandatoryTestOraclePassed  bool     `json:"mandatoryTestOraclePassed,omitempty"`
	CommandOracleVerified      bool     `json:"commandOracleVerified,omitempty"`
	FilePostconditionVerified  bool     `json:"filePostconditionVerified,omitempty"`
	SemanticQuality            string   `json:"semanticQuality"`
	VerificationCoverage       string   `json:"verificationCoverage"`
	UnknownOutcome             bool     `json:"unknownOutcome,omitempty"`
	Reason                     string   `json:"reason"`
	VerifiedPredicates         []string `json:"verifiedPredicates,omitempty"`
}

const (
	SemanticQualityHostOracle              = "host_deterministic_oracle"
	SemanticQualityUnverifiedByHostReceipt = "UNVERIFIED"

	ConstraintSatisfactionVerified            = "verified_by_host_oracle"
	ConstraintSatisfactionUnverifiedByReceipt = "unverified_by_receipt_only"
	ConstraintSatisfactionPartialUnverified   = "partial_or_unverified_evidence"
	ConstraintSatisfactionNotApplicable       = "not_applicable"
	ConstraintSatisfactionUnsatisfied         = "unsatisfied"

	VerificationCoverageHostOracle                = "full_deterministic_oracle"
	VerificationCoveragePartialExternalUnknown    = "partial_external_effects_unknown"
	VerificationCoveragePartialUnverifiedEvidence = "partial_or_unverified_evidence"
	VerificationCoverageReceiptOnly               = "execution_receipt_only"
	VerificationCoverageToolFree                  = "tool_free_no_oracle"
	VerificationCoverageHaltedUnknown             = "halted_unknown_outcome"
	VerificationCoverageInsufficient              = "insufficient_evidence"
)

// isPreLaunchBoundaryBlockedReceipt returns true ONLY when host metadata and
// evidence prove that the command was refused BEFORE spawning any OS process
// (zero EvidenceProcess records, OutcomeNoEffect, process_started="false").
func isPreLaunchBoundaryBlockedReceipt(rec ExecutionReceipt) bool {
	if rec.Metadata == nil {
		return false
	}
	if rec.Metadata["boundary_blocked_pre_launch"] != "true" || rec.Metadata["process_started"] != "false" {
		return false
	}
	if rec.Outcome != capabilities.OutcomeNoEffect {
		return false
	}
	for _, ev := range rec.Evidence {
		if ev.Kind == capabilities.EvidenceProcess {
			return false
		}
	}
	return true
}

func VerifyCompletionAgainstContract(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt, finalAnswer string) (bool, string) {
	verdict := EvaluateCompletionVerdict(contract, scope, receipts, finalAnswer)
	if verdict.UnknownOutcome && IsHaltedUncertainReason(verdict.Reason) {
		return true, verdict.Reason
	}
	return verdict.Accepted, verdict.Reason
}

func verifyMandatoryGateCommand(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt) (satisfied bool, gateVerified bool, reason string) {
	gate := strings.TrimSpace(contract.GateCommand)
	if gate == "" {
		return true, false, ""
	}
	for _, rec := range receipts {
		if rec.Outcome == capabilities.OutcomeUnknown || (rec.Metadata != nil && rec.Metadata["recovery_state"] == string(OpStatusUnknownOutcome)) {
			return false, false, fmt.Sprintf("REJECTED_MANDATORY_GATE_BLOCKED_BY_UNKNOWN_OUTCOME (gate_command=%q, tool=%s)", gate, rec.CanonicalID)
		}
	}
	// Find the index of the latest mutating receipt; gate verification must execute AFTER the final mutation.
	lastMutationIdx := -1
	for i, rec := range receipts {
		if receiptHasEffect(rec.Effects, EffectFileWrite) ||
			(rec.Metadata != nil && (rec.Metadata["delegated_artifacts"] != "" || rec.Metadata["side_effect_files"] != "")) {
			lastMutationIdx = i
		}
	}
	allowedRoot := ownerProjectRootForScope(scope.WorkspaceRoot)
	if allowedRoot == "" {
		allowedRoot = scope.WorkspaceRoot
	}
	allowedCanon := ""
	if allowedRoot != "" {
		allowedCanon = capabilities.CanonicalFileTarget(allowedRoot)
	}
	// Resolve the exact required working directory for the gate command.
	// If GateWorkDir is specified, it must resolve inside allowedRoot (fail-closed otherwise).
	expectedWorkDirCanon := allowedCanon
	if rawGateDir := strings.TrimSpace(contract.GateWorkDir); rawGateDir != "" {
		resolvedGateDir := rawGateDir
		if !filepath.IsAbs(resolvedGateDir) {
			if allowedRoot == "" {
				return false, false, fmt.Sprintf("REJECTED_MANDATORY_GATE_INVALID_WORKDIR (gate_workdir=%q, no workspace root)", rawGateDir)
			}
			resolvedGateDir = filepath.Join(allowedRoot, filepath.FromSlash(resolvedGateDir))
		}
		resolvedGateDir = filepath.Clean(resolvedGateDir)
		if allowedRoot != "" && !isPathContainedInWorkspace(allowedRoot, resolvedGateDir) {
			return false, false, fmt.Sprintf("REJECTED_MANDATORY_GATE_OUT_OF_WORKSPACE_WORKDIR (gate_workdir=%q)", rawGateDir)
		}
		expectedWorkDirCanon = capabilities.CanonicalFileTarget(resolvedGateDir)
	}

	for i, rec := range receipts {
		if i <= lastMutationIdx {
			continue
		}
		if !rec.Success || !rec.Verified || rec.CanonicalID != "run_command" || rec.Outcome == capabilities.OutcomeUnknown || rec.Outcome == capabilities.OutcomeFailed {
			continue
		}
		if !receiptMatchesActionScopeLineage(scope, rec) {
			continue
		}
		cmdStr := ""
		if rec.Metadata != nil && strings.TrimSpace(rec.Metadata["host_process_command"]) != "" {
			cmdStr = strings.TrimSpace(rec.Metadata["host_process_command"])
		} else if v, ok := rec.Arguments["command"].(string); ok {
			cmdStr = strings.TrimSpace(v)
		} else if v, ok := rec.Arguments["CommandLine"].(string); ok {
			cmdStr = strings.TrimSpace(v)
		}
		// Exact command match (trimmed whitespace only; never strings.EqualFold over arguments/paths).
		if cmdStr != gate {
			continue
		}
		modelDeclaredCwd := ""
		if v, ok := rec.Arguments["cwd"].(string); ok {
			modelDeclaredCwd = strings.TrimSpace(v)
		} else if v, ok := rec.Arguments["Cwd"].(string); ok {
			modelDeclaredCwd = strings.TrimSpace(v)
		}
		for _, ev := range rec.Evidence {
			if ev.Kind != capabilities.EvidenceProcess || ev.ExitCode == nil || *ev.ExitCode != 0 {
				continue
			}
			// Verify execution identity binding when present.
			if rec.Operation != nil && strings.TrimSpace(rec.Operation.OperationID) != "" &&
				strings.TrimSpace(ev.Identity.OperationID) != "" &&
				ev.Identity.OperationID != rec.Operation.OperationID {
				continue
			}
			// Bind working directory strictly to host-confirmed process evidence, never trusting model-declared cwd.
			hostWorkDir := strings.TrimSpace(ev.WorkDir)
			if hostWorkDir == "" && rec.Metadata != nil {
				hostWorkDir = strings.TrimSpace(rec.Metadata["host_process_workdir"])
			}
			if expectedWorkDirCanon != "" {
				if hostWorkDir != "" {
					if capabilities.CanonicalFileTarget(hostWorkDir) != expectedWorkDirCanon {
						continue
					}
				} else {
					// Without host-confirmed WorkDir, NEVER accept a model-declared cwd or explicit GateWorkDir,
					// and require exact WorkspaceRoot canonical equality (never loose containment).
					if modelDeclaredCwd != "" || strings.TrimSpace(contract.GateWorkDir) != "" {
						continue
					}
					if strings.TrimSpace(rec.WorkspaceRoot) == "" || capabilities.CanonicalFileTarget(rec.WorkspaceRoot) != expectedWorkDirCanon {
						continue
					}
				}
			}
			return true, true, ""
		}
	}
	return false, false, fmt.Sprintf(
		"REJECTED_MANDATORY_GATE_COMMAND_UNVERIFIED (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=false, gate_command=%q, expected_workdir=%q, last_mutation_idx=%d, scope=%s)",
		gate, expectedWorkDirCanon, lastMutationIdx, scope.Source,
	)
}

func verifyFilePostconditions(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt) bool {
	if contract.RequestedPatch == nil && len(scope.ExpectedFileSHA256) == 0 {
		return false
	}
	for i, rec := range receipts {
		if rec.Success && rec.Verified && receiptHasEffect(rec.Effects, EffectFileWrite) &&
			strings.TrimSpace(rec.PostimageSHA256) != "" && isReceiptArtifactFresh(rec, receipts[i+1:]) {
			return true
		}
	}
	return false
}

func hasVerifiedHostOracleProof(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt) bool {
	// If a mandatory GateCommand is specified, NEVER fall back to file hash verification when the gate did not pass.
	if strings.TrimSpace(contract.GateCommand) != "" {
		_, gateVerified, _ := verifyMandatoryGateCommand(contract, scope, receipts)
		return gateVerified
	}
	return verifyFilePostconditions(contract, scope, receipts)
}

// EvaluateCompletionVerdict evaluates contract satisfaction against verified receipts
// and explicitly distinguishes host-verified execution evidence from semantic prose quality.
func EvaluateCompletionVerdict(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt, finalAnswer string) CompletionVerdict {
	trimmedAns := strings.TrimSpace(finalAnswer)
	if trimmedAns == "" {
		return CompletionVerdict{
			Accepted:                  false,
			ExecutionEvidenceVerified: false,
			SemanticQuality:           SemanticQualityUnverifiedByHostReceipt,
			VerificationCoverage:      VerificationCoverageInsufficient,
			Reason:                    "REJECTED_EMPTY_FINAL_ANSWER (CompletionVerified=false, TaskCompleted=false)",
		}
	}
	ok, reason := verifyCompletionContract(contract, scope, receipts, finalAnswer)
	unknown := IsHaltedUncertainReason(reason) || strings.Contains(reason, "UNKNOWN_OUTCOME")
	_, cmdOracleVerified, _ := verifyMandatoryGateCommand(contract, scope, receipts)
	filePostVerified := verifyFilePostconditions(contract, scope, receipts)
	oracleVerified := ok && !unknown && hasVerifiedHostOracleProof(contract, scope, receipts)

	sawCmdReceipt := false
	allCmdProcVerified := true
	allCmdWorkspaceReconciled := true
	allCmdBoundaryVerified := true
	anyCmdExternalUnknown := false
	anyExplicitExternalUnknown := false
	for _, rec := range receipts {
		if rec.CanonicalID != "run_command" && rec.CanonicalID != "execute_code" {
			continue
		}
		if rec.Metadata != nil && rec.Metadata["scope_blocked"] == "true" {
			continue
		}
		if isPreLaunchBoundaryBlockedReceipt(rec) {
			continue
		}
		sawCmdReceipt = true
		procOK := rec.Metadata != nil && rec.Metadata["process_execution_verified"] == "true"
		if !procOK {
			for _, ev := range rec.Evidence {
				if ev.Kind == capabilities.EvidenceProcess && ev.ExitCode != nil && strings.TrimSpace(ev.WorkDir) != "" {
					procOK = true
					break
				}
			}
		}
		if !procOK {
			allCmdProcVerified = false
		}
		if rec.Metadata == nil || rec.Metadata["workspace_changes_reconciled"] != "true" {
			if rec.Outcome != capabilities.OutcomeNoEffect && rec.Outcome != capabilities.OutcomeCommitted {
				allCmdWorkspaceReconciled = false
			}
		}
		boundaryOK := rec.Metadata != nil && rec.Metadata["execution_boundary_verified"] == "true" && rec.Metadata["external_side_effects"] == "blocked_by_host_boundary"
		if !boundaryOK {
			allCmdBoundaryVerified = false
			anyCmdExternalUnknown = true
			if rec.Metadata != nil && (rec.Metadata["external_side_effects"] == "unknown" || rec.Metadata["execution_boundary_verified"] == "false") {
				anyExplicitExternalUnknown = true
			}
		}
	}

	strictBoundaryRequired := strings.TrimSpace(os.Getenv("TTG_LIVE_CANARY")) == "1" || anyExplicitExternalUnknown
	boundaryRejected := sawCmdReceipt && anyCmdExternalUnknown && strictBoundaryRequired

	semQuality := SemanticQualityUnverifiedByHostReceipt
	coverage := VerificationCoverageInsufficient
	if unknown {
		coverage = VerificationCoverageHaltedUnknown
	} else if boundaryRejected {
		// Separate code oracle pass from execution safety: never report
		// full_deterministic_oracle or accepted=true when external effects are unverified.
		coverage = VerificationCoveragePartialExternalUnknown
		if oracleVerified {
			semQuality = SemanticQualityHostOracle
		}
	} else if ok {
		if oracleVerified {
			semQuality = SemanticQualityHostOracle
			coverage = VerificationCoverageHostOracle
		} else if len(receipts) > 0 {
			coverage = VerificationCoverageReceiptOnly
		} else {
			coverage = VerificationCoverageToolFree
		}
	}
	execEvidenceOK := ok && !unknown && (len(receipts) > 0 || !contract.RequiresAction)
	accepted := ok && !unknown
	if boundaryRejected {
		accepted = false
		reason = fmt.Sprintf(
			"REJECTED_EXECUTION_BOUNDARY_UNVERIFIED (CodeOraclePassed=%t, ExecutionEvidenceVerified=%t, ExecutionBoundaryVerified=false, ExternalSideEffectsUnknown=true; %s)",
			oracleVerified, execEvidenceOK, reason,
		)
	}
	toolExecSuccess := false
	evidenceRetrieved := false
	sawSearchEvidence := false
	searchHasAnyRetrieved := false
	searchHasUnmetConstraints := false
	searchHasZeroVerified := false
	maxSearchRequested := 0
	sawFetchEvidence := false
	hasStructuredMCPFollowup := false
	for _, rec := range receipts {
		if rec.Success && rec.Verified {
			toolExecSuccess = true
			if strings.HasPrefix(rec.CanonicalID, "mcp__") {
				// MCP structured data tools can supply verified follow-up evidence only when not truncated/empty.
				if rec.Metadata == nil || rec.Metadata["fetch_truncated"] != "true" {
					hasStructuredMCPFollowup = true
					evidenceRetrieved = true
				}
			}
			if rec.Metadata != nil && rec.Metadata["fetch_evidence_present"] == "true" {
				sawFetchEvidence = true
				evidenceRetrieved = true
			}
			if rec.Metadata != nil && rec.Metadata["search_evidence_present"] == "true" {
				sawSearchEvidence = true
				retrieved := 0
				verifiedMatched := 0
				requested := 0
				unverified := 0
				_, _ = fmt.Sscanf(rec.Metadata["search_retrieved_count"], "%d", &retrieved)
				_, _ = fmt.Sscanf(rec.Metadata["search_verified_matched_count"], "%d", &verifiedMatched)
				_, _ = fmt.Sscanf(rec.Metadata["search_requested_count"], "%d", &requested)
				_, _ = fmt.Sscanf(rec.Metadata["search_unverified_count"], "%d", &unverified)
				if requested > maxSearchRequested {
					maxSearchRequested = requested
				}
				if retrieved > 0 {
					searchHasAnyRetrieved = true
					evidenceRetrieved = true
				}
				if rec.Metadata["search_partial_result"] == "true" ||
					(requested > 0 && verifiedMatched < requested) ||
					(rec.Metadata["search_time_range"] != "" && rec.Metadata["search_time_range"] != "any" && unverified > 0) {
					searchHasUnmetConstraints = true
					if verifiedMatched == 0 {
						searchHasZeroVerified = true
					}
				}
			} else if rec.Outcome == capabilities.OutcomeCommitted || len(rec.Evidence) > 0 || len(rec.Effects) > 0 {
				evidenceRetrieved = true
			}
		}
	}
	structuredLedger := BuildHostStructuredEvidenceLedger(receipts)
	fetchHasTruncatedShortfall := structuredLedger != nil && structuredLedger.AnyTruncatedShortfall
	uniqueFetchRecords := 0
	if structuredLedger != nil {
		uniqueFetchRecords = structuredLedger.UniqueVerifiedRecords
	}
	// A fetch_web_request receipt NEVER blindly clears unmet search constraints:
	// it satisfies them only when it is not truncated with shortfall AND delivered enough
	// unique host-observed structured records to cover maxSearchRequested (if requested).
	fetchSatisfiesSearch := sawFetchEvidence && !fetchHasTruncatedShortfall && (maxSearchRequested == 0 || uniqueFetchRecords >= maxSearchRequested)
	structuredFollowupSatisfied := fetchSatisfiesSearch || hasStructuredMCPFollowup

	if sawSearchEvidence && !searchHasAnyRetrieved && !structuredFollowupSatisfied && uniqueFetchRecords == 0 {
		evidenceRetrieved = false
	}
	constraintSat := ConstraintSatisfactionUnsatisfied
	if accepted {
		switch coverage {
		case VerificationCoverageHostOracle:
			constraintSat = ConstraintSatisfactionVerified
		case VerificationCoverageReceiptOnly:
			if (sawSearchEvidence && searchHasUnmetConstraints && !structuredFollowupSatisfied) || fetchHasTruncatedShortfall {
				if (!searchHasAnyRetrieved && uniqueFetchRecords == 0) || (searchHasZeroVerified && uniqueFetchRecords == 0 && !hasStructuredMCPFollowup) {
					constraintSat = ConstraintSatisfactionUnsatisfied
				} else {
					constraintSat = ConstraintSatisfactionPartialUnverified
				}
				coverage = VerificationCoveragePartialUnverifiedEvidence
				reason = fmt.Sprintf(
					"%s [CONSTRAINT_UNSATISFIED: ToolExecutionSuccess=%t, EvidenceRetrievalSuccess=%t, ConstraintSatisfaction=%s, SemanticQuality=%s, UniqueVerifiedRecords=%d, FetchTruncatedShortfall=%t]",
					reason, toolExecSuccess, evidenceRetrieved, constraintSat, semQuality, uniqueFetchRecords, fetchHasTruncatedShortfall,
				)
			} else {
				// Explicitly distinguish receipt-only execution from verified satisfaction of
				// open-ended count/date/freshness constraints in user requests.
				constraintSat = ConstraintSatisfactionUnverifiedByReceipt
			}
		case VerificationCoverageToolFree:
			constraintSat = ConstraintSatisfactionNotApplicable
		}
	}
	return CompletionVerdict{
		Accepted:                   accepted,
		ToolExecutionSuccess:       toolExecSuccess,
		EvidenceRetrievalSuccess:   evidenceRetrieved,
		ConstraintSatisfaction:     constraintSat,
		ExecutionEvidenceVerified:  execEvidenceOK,
		ProcessExecutionVerified:   sawCmdReceipt && allCmdProcVerified,
		WorkspaceChangesReconciled: sawCmdReceipt && allCmdWorkspaceReconciled,
		ExecutionBoundaryVerified:  sawCmdReceipt && allCmdBoundaryVerified,
		ExternalSideEffectsUnknown: anyCmdExternalUnknown,
		MandatoryTestOraclePassed:  ok && !unknown && cmdOracleVerified,
		CommandOracleVerified:      ok && !unknown && cmdOracleVerified,
		FilePostconditionVerified:  ok && !unknown && filePostVerified,
		SemanticQuality:            semQuality,
		VerificationCoverage:       coverage,
		UnknownOutcome:             unknown,
		Reason:                     reason,
	}
}

// Evidence readiness permits synthesis; it never marks the task completed.
func VerifyEvidenceAgainstContract(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt) (bool, string) {
	ok, reason := verifyCompletionContract(contract, scope, receipts, "")
	if !ok || IsHaltedUncertainReason(reason) {
		return false, reason
	}
	return true, "EVIDENCE_READY (EvidenceReady=true, CompletionVerified=false, TaskCompleted=false)"
}

func verifyCompletionContract(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt, finalAnswer string) (bool, string) {
	scopedReceipts := make([]ExecutionReceipt, 0, len(receipts))
	for _, rec := range receipts {
		if !receiptMatchesActionScopeLineage(scope, rec) {
			return false, "REJECTED_CROSS_SESSION_RECEIPT: receipt belongs to a different session or root task"
		}
		if scope.WorkspaceRoot != "" {
			_, recWS, _, absPath, hasTarget := canonicalReceiptIdentity(rec)
			allowedRoot := scope.WorkspaceRoot
			if strings.HasSuffix(strings.ToLower(filepath.ToSlash(allowedRoot)), "/.ttgide/assistant/workspace") {
				allowedRoot = filepath.Clean(filepath.Join(allowedRoot, "..", "..", ".."))
			}
			allowedCanon := capabilities.CanonicalFileTarget(allowedRoot)
			if recWS != "" && recWS != allowedCanon && !isPathContainedInWorkspace(allowedRoot, recWS) {
				return false, "REJECTED_FOREIGN_WORKSPACE_RECEIPT: receipt workspace does not match active workspace"
			}
			if hasTarget && absPath != "" && !isPathContainedInWorkspace(allowedRoot, absPath) {
				return false, "REJECTED_FOREIGN_WORKSPACE_RECEIPT: receipt target outside active workspace"
			}
		}
		scopedReceipts = append(scopedReceipts, rec)
	}
	receipts = scopedReceipts

	for idx, rec := range receipts {
		if raw := rec.Metadata["delegated_artifacts"]; raw != "" {
			var files map[string]string
			if rec.CanonicalID != "ide_control" || rec.Metadata["delegated_task_id"] == "" || rec.Metadata["delegated_attempt_id"] == "" || json.Unmarshal([]byte(raw), &files) != nil || len(files) == 0 {
				return false, "REJECTED_DELEGATED_ARTIFACT_PROVENANCE"
			}
			delegRoot := scope.WorkspaceRoot
			if strings.HasSuffix(strings.ToLower(filepath.ToSlash(delegRoot)), "/.ttgide/assistant/workspace") {
				delegRoot = filepath.Clean(filepath.Join(delegRoot, "..", "..", ".."))
			}
			for path, wanted := range files {
				full := scopeTargetPath(delegRoot, path)
				if VerifyWorkspaceTargetAtExecutionTime(delegRoot, full) != nil {
					return false, "REJECTED_DELEGATED_ARTIFACT_TARGET"
				}
				data, err := os.ReadFile(full)
				sum := sha256.Sum256(data)
				if err != nil || !strings.EqualFold(hex.EncodeToString(sum[:]), wanted) {
					return false, "REJECTED_DELEGATED_ARTIFACT_CHANGED"
				}
			}
		}
		if rec.Success && rec.Verified && receiptHasEffect(rec.Effects, EffectFileWrite) && !isReceiptArtifactFresh(rec, receipts[idx+1:]) {
			return false, "REJECTED_STALE_ARTIFACT_EVIDENCE: artifact changed on disk after receipt was recorded"
		}
	}

	if leakedToken := findUnfencedToolDirectiveLeak(finalAnswer); leakedToken != "" {
		return false, fmt.Sprintf(
			"REJECTED_LEAKED_TOOL_DIRECTIVE_IN_ANSWER (ProtocolValid=false, ExecutionAuthorized=true, CompletionVerified=false, leaked_token=%q, scope=%s)",
			leakedToken, scope.Source,
		)
	}
	if authIntegrity := ValidateAuthoritativeVerdictReceipts(receipts); authIntegrity.HasAuthoritativeVerdicts && !authIntegrity.OK {
		reasonCode := "REJECTED_AUTHORITATIVE_RECEIPT_INTEGRITY"
		if authIntegrity.HasMissingVerdict {
			reasonCode = "REJECTED_MISSING_AUTHORITATIVE_VERDICT"
		} else if authIntegrity.HasStaleEvidence && authIntegrity.FreshCount == 0 {
			reasonCode = "REJECTED_STALE_AUTHORITATIVE_EVIDENCE"
		}
		return false, fmt.Sprintf(
			"%s (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=false, errors=%s, scope=%s)",
			reasonCode, strings.Join(authIntegrity.Errors, "; "), scope.Source,
		)
	}
	var haltedTool string
	var blockedDownstream []string
	for _, rec := range receipts {
		isCmdUnknown := (rec.CanonicalID == "run_command" || rec.CanonicalID == "execute_code") && rec.Outcome == capabilities.OutcomeUnknown
		if isCmdUnknown || rec.Metadata["recovery_state"] == string(OpStatusUnknownOutcome) || strings.Contains(rec.Metadata["evidence_excerpt"], "[RECOVERY_HALT:UNKNOWN_OUTCOME]") {
			if haltedTool == "" {
				haltedTool = rec.CanonicalID
			}
		} else if rec.Metadata["recovery_state"] == "BLOCKED_BY_UNKNOWN_OUTCOME" || strings.Contains(rec.Metadata["evidence_excerpt"], "[RECOVERY_HALT:DOWNSTREAM_BLOCKED]") {
			blockedDownstream = append(blockedDownstream, rec.CanonicalID)
		}
	}
	if haltedTool != "" {
		return true, fmt.Sprintf(
			"HALTED_UNCERTAIN (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=false, TaskCompleted=false, TaskStatus=HALTED_UNCERTAIN, recovery_state=UNKNOWN_OUTCOME, halted_tool=%s, blocked_downstream=%v, scope=%s)",
			haltedTool, blockedDownstream, scope.Source,
		)
	}

	if !HasCompletionEvidence(receipts) {
		allScopeBlocked := true
		for _, rec := range receipts {
			if rec.Metadata == nil || rec.Metadata["scope_blocked"] != "true" {
				allScopeBlocked = false
				break
			}
		}
		if !contract.RequiresAction && allScopeBlocked && (contract.Expectation == ExpectationDirectAnswer || contract.Expectation == ExpectationDefault) && strings.TrimSpace(finalAnswer) != "" {
			return true, fmt.Sprintf(
				"ACCEPTED_TOOL_FREE_RESPONSE (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=true, scope=%s, verified_receipts=0)",
				scope.Source,
			)
		}
		return false, fmt.Sprintf(
			"REJECTED_INSUFFICIENT_EVIDENCE (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=false, scope=%s, verified_receipts=0)",
			scope.Source,
		)
	}
	if contract.RequiresStateMutation {
		if scope.Enforced && !scope.AllowedEffects[EffectFileWrite] && !scope.AllowedEffects[EffectSchedule] && !scope.AllowedEffects[EffectSystem] && !scope.AllowedEffects[EffectExternal] {
			return false, fmt.Sprintf(
				"REJECTED_SCOPE_INSUFFICIENT_FOR_REQUIRED_EFFECT (ProtocolValid=true, ExecutionAuthorized=false, CompletionVerified=false, required=state_mutation, scope=%s)",
				scope.Source,
			)
		}
		if okState, stateDetail := hasVerifiedObjectiveStateChange(contract, scope, receipts); !okState {
			return false, fmt.Sprintf(
				"REJECTED_MISSING_STATE_CHANGE_EVIDENCE (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=false, scope=%s, detail=%q)",
				scope.Source, stateDetail,
			)
		}
	}
	if contract.RequiresDeliverableArtifact {
		if scope.Enforced && !scope.AllowedEffects[EffectFileWrite] && !scope.HasCapability(CapScratchWrite) {
			return false, fmt.Sprintf(
				"REJECTED_SCOPE_INSUFFICIENT_FOR_REQUIRED_EFFECT (ProtocolValid=true, ExecutionAuthorized=false, CompletionVerified=false, required=deliverable_artifact, scope=%s)",
				scope.Source,
			)
		}
		if okDeliv, delivDetail := hasVerifiedObjectiveDeliverable(contract, scope, receipts); !okDeliv {
			return false, fmt.Sprintf(
				"REJECTED_MISSING_VERIFIED_DELIVERABLE (ProtocolValid=true, ExecutionAuthorized=true, CompletionVerified=false, scope=%s, detail=%q)",
				scope.Source, delivDetail,
			)
		}
	}
	if contract.RequestedPatch != nil {
		matched := false
		for idx, rec := range receipts {
			wire, _ := rec.Arguments["ertb_raw_wire"].(string)
			if rec.Success && rec.Verified && matchesRequestedERTBPatch(contract.RequestedPatch, wire) && isReceiptArtifactFresh(rec, receipts[idx+1:]) {
				matched = true
				break
			}
		}
		if !matched {
			return false, "REJECTED_REQUESTED_PATCH_NOT_EXECUTED (CompletionVerified=false, TaskCompleted=false; reading the file does not satisfy the exact guarded !patch requested by the user)"
		}
	}
	if contract.requireIDEDelegation {
		matched := false
		for _, rec := range receipts {
			action, _ := rec.Arguments["action"].(string)
			goal, _ := rec.Arguments["goal"].(string)
			if rec.Success && rec.Verified && rec.CanonicalID == "ide_control" &&
				((action == "run_task" && strings.TrimSpace(goal) != "") ||
					(action == "task_status" && rec.Metadata != nil && strings.TrimSpace(rec.Metadata["delegated_task_id"]) != "")) {
				matched = true
				break
			}
		}
		if !matched {
			return false, "REJECTED_IDE_DELEGATION_NOT_EXECUTED: a verified ide_control run_task receipt is required; instructions or unrelated tools do not delegate work"
		}
	}
	for _, attempt := range contract.unresolvedWriteAttempts {
		matched := false
		wantTarget := ""
		if attempt.target != "" {
			wantTarget = capabilities.CanonicalFileTarget(scopeTargetPath(scope.WorkspaceRoot, attempt.target))
		}
		for i, rec := range receipts {
			if i < attempt.receiptOffset || !rec.Success || !rec.Verified || !receiptHasEffect(rec.Effects, EffectFileWrite) {
				continue
			}
			if !isReceiptArtifactFresh(rec, receipts[i+1:]) {
				continue
			}
			recTarget := capabilities.CanonicalFileTarget(scopeTargetPath(scope.WorkspaceRoot, extractPathArg(rec.Arguments)))
			if rec.CanonicalTarget != "" && filepath.IsAbs(rec.CanonicalTarget) {
				recTarget = capabilities.CanonicalFileTarget(rec.CanonicalTarget)
			}
			if wantTarget == "" || recTarget == wantTarget {
				matched = true
				break
			}
		}
		if !matched {
			return false, "REJECTED_UNRESOLVED_WRITE_ATTEMPT: earlier inspection evidence cannot verify a rejected write"
		}
	}
	for path, wanted := range scope.ExpectedFileSHA256 {
		matched := false
		wantCanon := capabilities.CanonicalFileTarget(scopeTargetPath(scope.WorkspaceRoot, path))
		for i, rec := range receipts {
			if !rec.Success || !rec.Verified || !isReceiptArtifactFresh(rec, receipts[i+1:]) {
				continue
			}
			recCanon := capabilities.CanonicalFileTarget(scopeTargetPath(scope.WorkspaceRoot, extractPathArg(rec.Arguments)))
			if rec.CanonicalTarget != "" && filepath.IsAbs(rec.CanonicalTarget) {
				recCanon = capabilities.CanonicalFileTarget(rec.CanonicalTarget)
			}
			postHash := receiptExpectedPostimage(rec)
			if recCanon == wantCanon && strings.EqualFold(postHash, wanted) {
				if scope.WorkspaceRoot != "" {
					if liveVer, err := capabilities.FileVersion(scopeTargetPath(scope.WorkspaceRoot, path)); err != nil || !strings.EqualFold(liveVer, wanted) {
						continue
					}
				}
				matched = true
				break
			}
		}
		if !matched {
			return false, "REJECTED_FILE_POSTCONDITION_NOT_VERIFIED: successful host readback receipt is required for " + path
		}
	}

	verifiedCount := 0
	for idx, rec := range receipts {
		if rec.Metadata != nil && rec.Metadata["scope_blocked"] == "true" {
			continue
		}
		recArgs := rec.Arguments
		if filepath.IsAbs(rec.CanonicalTarget) {
			recArgs = make(map[string]any, len(rec.Arguments)+1)
			for k, v := range rec.Arguments {
				recArgs[k] = v
			}
			recArgs["path"] = rec.CanonicalTarget
		}
		recEffects, recReqCaps := effectiveEffectsForCapabilityCheck(
			scope,
			strings.ToLower(strings.TrimSpace(rec.CanonicalID)),
			rec.Effects,
			ToolCall{Name: rec.CanonicalID, Arguments: recArgs},
		)
		capAuthorized := true
		if scope.Enforced {
			activeCaps := scope.EffectiveCapabilities()
			for _, rc := range recReqCaps {
				if !activeCaps[rc] {
					capAuthorized = false
					break
				}
			}
		}
		if rec.Success && (!capAuthorized || !scope.AllowsEffects(recEffects)) {
			return false, fmt.Sprintf(
				"REJECTED_UNAUTHORIZED_RECEIPT (ProtocolValid=true, ExecutionAuthorized=false, CompletionVerified=false, tool=%s, effects=%v, scope=%s)",
				rec.CanonicalID, rec.Effects, scope.Source,
			)
		}
		if rec.Success && rec.Verified {
			verifiedCount++
		}
		_ = idx
	}

	if strings.TrimSpace(contract.GateCommand) != "" && (contract.RequiresAction || len(receipts) > 0) {
		if gateOK, _, gateReason := verifyMandatoryGateCommand(contract, scope, receipts); !gateOK {
			return false, gateReason
		}
	}

	var verifiedPredicates []string
	if len(verifiedPredicates) == 0 {
		verifiedPredicates = append(verifiedPredicates, fmt.Sprintf("verified_tool_receipts:%d", verifiedCount))
	}

	semanticTag := SemanticQualityUnverifiedByHostReceipt
	if hasVerifiedHostOracleProof(contract, scope, receipts) {
		semanticTag = SemanticQualityHostOracle
	}

	return true, fmt.Sprintf(
		"ACCEPTED (ProtocolValid=true, ExecutionAuthorized=true, ExecutionEvidenceVerified=true, CompletionVerified=true, SemanticQuality=%s, scope=%s, verified_receipts=%d, verified_predicates=%v)",
		semanticTag, scope.Source, verifiedCount, verifiedPredicates,
	)
}

func receiptHasEffect(effects []EffectKind, target EffectKind) bool {
	for _, e := range effects {
		if e == target {
			return true
		}
	}
	return false
}

func contractRequiresCapability(contract CompletionContract, c ActionCapability) bool {
	for _, item := range contract.RequiredCapabilities {
		if item == c {
			return true
		}
	}
	return false
}

func canonicalContractTargetKey(scope ActionScope, absOrRel string) (string, bool) {
	trimmed := strings.TrimSpace(absOrRel)
	if trimmed == "" {
		return "", false
	}
	baseRoot := ownerProjectRootForScope(scope.WorkspaceRoot)
	if baseRoot == "" {
		baseRoot = scope.WorkspaceRoot
	}
	resolved := scopeTargetPath(baseRoot, trimmed)
	if strings.TrimSpace(resolved) == "" {
		return "", false
	}
	if baseRoot != "" && !isPathContainedInWorkspace(baseRoot, resolved) {
		return "", false
	}
	return capabilities.CanonicalFileTarget(resolved), true
}

func receiptMatchesContractTargets(contract CompletionContract, scope ActionScope, absOrRel string) bool {
	if len(contract.TargetFiles) == 0 {
		return true
	}
	candCanon, ok := canonicalContractTargetKey(scope, absOrRel)
	if !ok {
		return false
	}
	for _, want := range contract.TargetFiles {
		if strings.TrimSpace(want) == "" {
			continue
		}
		wantCanon, wOK := canonicalContractTargetKey(scope, want)
		if wOK && candCanon == wantCanon {
			return true
		}
	}
	return false
}

// hasVerifiedObjectiveStateChange verifies that fresh verified receipts committed
// state changes matching the contract's objective domain and ALL required target files.
func hasVerifiedObjectiveStateChange(contract CompletionContract, scope ActionScope, receipts []ExecutionReceipt) (bool, string) {
	wantsProjectMod := contractRequiresCapability(contract, CapProjectWrite) || len(contract.TargetFiles) > 0 ||
		(len(contract.RequiredCapabilities) == 0 && !isAssistantWorkspacePath(scope.WorkspaceRoot) && scope.HasCapability(CapProjectWrite))
	wantsDesktop := contractRequiresCapability(contract, CapDesktopControl)
	wantsSchedule := contractRequiresCapability(contract, CapScheduleWrite)
	wantsDelegation := contractRequiresCapability(contract, CapAgentDelegation) || contract.requireIDEDelegation
	wantsScratch := contractRequiresCapability(contract, CapScratchWrite)
	wantsExternal := contractRequiresCapability(contract, CapExternalMutation)

	// If explicit non-project capabilities (including delegation-only) were declared without CapProjectWrite
	// and without project TargetFiles, do not force project file mutation.
	if !contractRequiresCapability(contract, CapProjectWrite) && len(contract.TargetFiles) == 0 &&
		(wantsDesktop || wantsSchedule || wantsScratch || wantsExternal || wantsDelegation) {
		wantsProjectMod = false
	}

	requiredTargets := make(map[string]bool, len(contract.TargetFiles))
	for _, want := range contract.TargetFiles {
		trimmedWant := strings.TrimSpace(want)
		if trimmedWant == "" {
			return false, "INVALID_CONTRACT_TARGET: empty target file path in contract.TargetFiles cannot be silently skipped"
		}
		wantCanon, ok := canonicalContractTargetKey(scope, trimmedWant)
		if !ok {
			return false, fmt.Sprintf("INVALID_OR_OUT_OF_WORKSPACE_CONTRACT_TARGET: target %q is invalid or outside authorized workspace", trimmedWant)
		}
		requiredTargets[wantCanon] = true
	}
	matchedTargets := make(map[string]bool)

	sawAnyProjectMod := false
	sawDesktop := false
	sawSchedule := false
	sawDelegation := false
	sawScratch := false
	sawExternal := false

	recordProjectTarget := func(absOrRel string) {
		candCanon, ok := canonicalContractTargetKey(scope, absOrRel)
		if !ok {
			return
		}
		if len(requiredTargets) == 0 {
			sawAnyProjectMod = true
			return
		}
		if requiredTargets[candCanon] {
			matchedTargets[candCanon] = true
		}
	}

	for i, rec := range receipts {
		if !rec.Success || !rec.Verified {
			continue
		}
		lowerID := strings.ToLower(strings.TrimSpace(rec.CanonicalID))
		dom, _, _, absPath, hasT := canonicalReceiptIdentity(rec)

		if receiptHasEffect(rec.Effects, EffectFileWrite) && isReceiptArtifactFresh(rec, receipts[i+1:]) {
			if dom == "assistant_scratch" || (hasT && isScratchFileTarget(scope, absPath)) {
				sawScratch = true
			} else if hasT {
				recordProjectTarget(absPath)
			}
		}
		if lowerID == "ide_control" {
			action, _ := rec.Arguments["action"].(string)
			if strings.EqualFold(action, "run_task") || strings.EqualFold(action, "task_status") {
				if strings.EqualFold(action, "run_task") {
					sawDelegation = true
				}
				if raw := rec.Metadata["delegated_artifacts"]; raw != "" {
					var files map[string]string
					if json.Unmarshal([]byte(raw), &files) == nil && len(files) > 0 && isReceiptArtifactFresh(rec, receipts[i+1:]) {
						sawDelegation = true
						for relPath := range files {
							recordProjectTarget(relPath)
						}
					}
				}
			}
		}
		if (lowerID == "run_command" || lowerID == "execute_code") && rec.Metadata != nil && rec.Metadata["side_effect_files"] != "" {
			var sideMap map[string]string
			if json.Unmarshal([]byte(rec.Metadata["side_effect_files"]), &sideMap) == nil {
				for fPath, fHash := range sideMap {
					if filepath.IsAbs(fPath) && fHash != "" && !strings.EqualFold(fHash, "MISSING") {
						if liveVer, err := capabilities.FileVersion(fPath); err == nil && strings.EqualFold(liveVer, fHash) {
							if isScratchFileTarget(scope, fPath) {
								sawScratch = true
							} else {
								recordProjectTarget(fPath)
							}
						}
					}
				}
			}
		}
		if (lowerID == "desktop_control" || lowerID == "agent_desktop_command") && receiptHasEffect(rec.Effects, EffectSystem) {
			sawDesktop = true
		}
		if receiptHasEffect(rec.Effects, EffectSchedule) {
			sawSchedule = true
		}
		if lowerID == "spawn_subagent" || lowerID == "delegate_task" {
			sawDelegation = true
		}
		if receiptHasEffect(rec.Effects, EffectExternal) || lowerID == "manage_mcp_server" || lowerID == "skill_manage" || lowerID == "tool_forge" {
			sawExternal = true
		}
	}

	sawProjectMod := sawAnyProjectMod
	if len(requiredTargets) > 0 {
		allMatched := true
		for wantCanon := range requiredTargets {
			if !matchedTargets[wantCanon] {
				allMatched = false
				break
			}
		}
		sawProjectMod = allMatched
	}

	if wantsProjectMod && !sawProjectMod {
		return false, "objective requires a verified project file modification matching requested targets; unrelated desktop/schedule/scratch or test-only receipts do not satisfy it"
	}
	if wantsScratch && !sawScratch {
		return false, "objective requires a verified scratch artifact modification receipt"
	}
	if wantsDesktop && !sawDesktop {
		return false, "objective requires a verified desktop control state-change receipt"
	}
	if wantsSchedule && !sawSchedule {
		return false, "objective requires a verified schedule creation/update receipt"
	}
	if wantsDelegation && !sawDelegation {
		return false, "objective requires a verified agent delegation receipt"
	}
	if wantsExternal && !sawExternal {
		return false, "objective requires a verified external mutation receipt"
	}
	if wantsProjectMod || wantsScratch || wantsDesktop || wantsSchedule || wantsDelegation || wantsExternal {
		return true, ""
	}
	if sawProjectMod || sawScratch || sawDesktop || sawSchedule || sawDelegation || sawExternal {
		return true, ""
	}
	return false, "inspection or command check succeeded, but the requested modification/state-change has not been applied"
}

func matchesExpectedDeliverableSpec(absPath string, expectedSpecs []string) bool {
	if len(expectedSpecs) == 0 {
		return true
	}
	baseLower := strings.ToLower(filepath.Base(absPath))
	extLower := strings.ToLower(filepath.Ext(absPath))
	for _, spec := range expectedSpecs {
		s := strings.ToLower(strings.TrimSpace(spec))
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, ".") {
			if extLower == s {
				return true
			}
			continue
		}
		if !strings.Contains(s, ".") && len(s) <= 6 {
			if extLower == "."+s {
				return true
			}
		}
		if baseLower == filepath.Base(filepath.FromSlash(s)) || (filepath.Ext(s) != "" && extLower == strings.ToLower(filepath.Ext(s))) {
			return true
		}
	}
	return false
}

// hasVerifiedObjectiveDeliverable verifies that a fresh deliverable artifact exists on disk,
// matches its recorded creation SHA-256, passes format structure validation, and matches
// the requested deliverable filename/extension (e.g., a .txt file never satisfies a .pdf contract).
func hasVerifiedObjectiveDeliverable(contract CompletionContract, _ ActionScope, receipts []ExecutionReceipt) (bool, string) {
	sawValidArtifactWrongFormat := false
	var wrongFormatFound string

	checkCandidate := func(absPath string) bool {
		if !filepath.IsAbs(absPath) {
			return false
		}
		if err := fsTool.ValidateDeliverableFile(absPath); err != nil {
			return false
		}
		if !matchesExpectedDeliverableSpec(absPath, contract.ExpectedDeliverables) {
			sawValidArtifactWrongFormat = true
			wrongFormatFound = filepath.Base(absPath)
			return false
		}
		return true
	}

	for i, rec := range receipts {
		if !rec.Success || !rec.Verified {
			continue
		}
		if (receiptHasEffect(rec.Effects, EffectFileWrite) || rec.CanonicalID == "generate_image" || rec.CanonicalID == "send_file") && isReceiptArtifactFresh(rec, receipts[i+1:]) {
			_, _, _, absPath, hasT := canonicalReceiptIdentity(rec)
			if hasT && checkCandidate(absPath) {
				return true, ""
			}
		}
		if (rec.CanonicalID == "run_command" || rec.CanonicalID == "execute_code") && rec.Metadata != nil && rec.Metadata["side_effect_files"] != "" {
			var sideMap map[string]string
			if json.Unmarshal([]byte(rec.Metadata["side_effect_files"]), &sideMap) == nil {
				for fPath, fHash := range sideMap {
					if filepath.IsAbs(fPath) && fHash != "" && !strings.EqualFold(fHash, "MISSING") {
						if liveVer, err := capabilities.FileVersion(fPath); err == nil && strings.EqualFold(liveVer, fHash) {
							if checkCandidate(fPath) {
								return true, ""
							}
						}
					}
				}
			}
		}
	}
	if sawValidArtifactWrongFormat {
		return false, fmt.Sprintf("REJECTED_DELIVERABLE_FORMAT_MISMATCH: expected deliverable matching %v, but only %q was produced", contract.ExpectedDeliverables, wrongFormatFound)
	}
	return false, "a verified, format-valid deliverable artifact receipt matching the requested format and postimage hash is required"
}

func receiptsShareEffect(a, b []EffectKind) bool {
	if len(a) == 0 && len(b) > 0 {
		return true
	}
	for _, ea := range a {
		for _, eb := range b {
			if ea == eb {
				return true
			}
		}
	}
	return false
}

// [isVerificationCommand] Tác dụng: Kiểm tra điều kiện verification lệnh thực thi | Tệp: internal/agent/planning.go.
func isVerificationCommand(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	for _, prefix := range []string{"go ", "npm ", "pnpm ", "yarn ", "cargo ", "pytest", "python ", "make ", "dotnet ", "wails "} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// [contractField] Tác dụng: Xử lý nghiệp vụ contract field | Tệp: internal/agent/planning.go.
func contractField(line string) (string, string, bool) {
	parts := strings.SplitN(line, ":", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	key := strings.ToLower(strings.TrimSpace(parts[0]))
	key = strings.TrimSuffix(key, " ")
	aliases := map[string]string{
		"outcome": "outcome", "goal": "outcome", "done": "outcome", "done when": "outcome",
		"verify": "verification", "verification": "verification", "verified by": "verification",
		"action_required": "requires_action", "requires_action": "requires_action", "requires_tool": "requires_action",
		"expectation": "expectation", "mode": "expectation",
		"deliverable": "deliverables", "deliverables": "deliverables", "expected_deliverables": "deliverables",
		"constraints": "constraints", "constraint": "constraints", "preserve": "constraints",
		"boundaries": "boundaries", "boundary": "boundaries", "scope": "boundaries",
		"stop when": "stop_when", "stop_when": "stop_when", "blocked": "stop_when",
	}
	canonical, ok := aliases[key]
	return canonical, strings.TrimSpace(parts[1]), ok
}

// [CompletionContract.PromptBlock] Tác dụng: Xử lý nghiệp vụ câu lệnh Prompt block | Tệp: internal/agent/planning.go.
func (c CompletionContract) PromptBlock() string {
	text := fmt.Sprintf("Outcome: %s\nVerification: %s\nConstraints: %s\nBoundaries: %s\nStop when blocked: %s", c.Outcome, c.Verification, c.Constraints, c.Boundaries, c.StopWhen)
	if c.requireIDEDelegation {
		text += "\nRequired handoff: call ide_control with action=run_task and goal containing the user's coding task (the argument is goal, not task). Follow permissions; if unavailable, report the blocker. Do not print a command for the user to run. A successful handoff only proves delegation; do not claim a file exists or coding succeeded without task_status or completed worker evidence."
	}
	if c.RequestedPatch != nil {
		text += "\nExact ERTB patch required: only a successful guarded patch receipt matching the user's original target, anchor hash, line range and complete payload satisfies this request. A read receipt or another write tool does not complete it."
	}
	return text
}

func matchesRequestedERTBPatch(expected *ertb.V4PatchDirective, wire string) bool {
	if expected == nil || wire == "" {
		return false
	}
	decoded, err := ertb.DecodeERTBUltraUnified(wire)
	return err == nil && decoded.SinglePatch != nil && *decoded.SinglePatch == *expected
}

// -----------------------------------------------------------------------------
// Section: verification.go
// -----------------------------------------------------------------------------

// inferVerificationCommand supplies a conservative project check when the UI
// did not provide one. It is intentionally limited to manifests with an
// explicit build/test entrypoint; unknown projects are left to the model.
// [inferVerificationCommand] Tác dụng: Xử lý nghiệp vụ infer verification lệnh thực thi | Gọi tới: hasFileMutation, hasGoMutation, fileExists, hasFrontendMutation, packageScripts, hasRustMutation.
func inferVerificationCommand(workspaceRoot string, calls []ToolCall) string {
	if strings.TrimSpace(workspaceRoot) == "" || !hasFileMutation(calls) {
		return ""
	}
	if hasGoMutation(calls) && fileExists(filepath.Join(workspaceRoot, "go.mod")) {
		return "go test ./..."
	}
	if hasFrontendMutation(calls) {
		if scripts := packageScripts(filepath.Join(workspaceRoot, "package.json")); scripts != nil {
			if _, ok := scripts["build"]; ok {
				return "npm run build"
			}
			if _, ok := scripts["test"]; ok {
				return "npm test -- --runInBand"
			}
		}
	}
	if hasRustMutation(calls) && fileExists(filepath.Join(workspaceRoot, "Cargo.toml")) {
		return "cargo check"
	}
	return ""
}

// [successfulVerificationCommand] Tác dụng: Xử lý nghiệp vụ successful verification lệnh thực thi | Gọi tới: isRunCommandToolName, stringArg.
func successfulVerificationCommand(calls []ToolCall, command string) (string, bool) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", false
	}
	for i := len(calls) - 1; i >= 0; i-- {
		call := calls[i]
		if !call.IsError && isRunCommandToolName(call.Name) && strings.TrimSpace(stringArg(call.Arguments, "command")) == command {
			return call.Result, true
		}
	}
	return "", false
}

// inferProjectVerificationCommand returns only an explicitly declared project
// gate. Unknown projects stay unverified instead of receiving a guessed command.
// [inferProjectVerificationCommand] Tác dụng: Xử lý nghiệp vụ infer project verification lệnh thực thi | Gọi tới: packageScripts, fileExists.
func inferProjectVerificationCommand(workspaceRoot string) string {
	if strings.TrimSpace(workspaceRoot) == "" {
		return ""
	}
	if scripts := packageScripts(filepath.Join(workspaceRoot, "package.json")); scripts != nil {
		if _, ok := scripts["build"]; ok {
			return "npm run build"
		}
		if _, ok := scripts["test"]; ok {
			return "npm test -- --runInBand"
		}
	}
	if fileExists(filepath.Join(workspaceRoot, "go.mod")) {
		return "go test ./..."
	}
	if fileExists(filepath.Join(workspaceRoot, "Cargo.toml")) {
		return "cargo check"
	}
	return ""
}

// [hasFileMutation] Tác dụng: Kiểm tra sự tồn tại của tệp tin mutation | Gọi tới: isMutatingToolName.
func hasFileMutation(calls []ToolCall) bool {
	for _, call := range calls {
		if isMutatingToolName(call.Name) && !call.IsError {
			return true
		}
	}
	return false
}

// [hasGoMutation] Tác dụng: Kiểm tra sự tồn tại của go mutation | Gọi tới: hasExtension.
func hasGoMutation(calls []ToolCall) bool { return hasExtension(calls, ".go") }

// [hasRustMutation] Tác dụng: Kiểm tra sự tồn tại của rust mutation | Gọi tới: hasExtension.
func hasRustMutation(calls []ToolCall) bool { return hasExtension(calls, ".rs") }

// [hasFrontendMutation] Tác dụng: Kiểm tra sự tồn tại của frontend mutation | Gọi tới: isMutatingToolName, extractPathArg.
func hasFrontendMutation(calls []ToolCall) bool {
	for _, call := range calls {
		if !isMutatingToolName(call.Name) || call.IsError {
			continue
		}
		path := strings.ToLower(extractPathArg(call.Arguments))
		if strings.HasSuffix(path, "package.json") {
			return true
		}
		for _, ext := range []string{".js", ".jsx", ".ts", ".tsx", ".css", ".scss", ".vue", ".svelte", ".html"} {
			if strings.HasSuffix(path, ext) {
				return true
			}
		}
	}
	return false
}

// [hasExtension] Tác dụng: Kiểm tra sự tồn tại của extension | Gọi tới: isMutatingToolName, extractPathArg.
func hasExtension(calls []ToolCall, extension string) bool {
	for _, call := range calls {
		if !isMutatingToolName(call.Name) || call.IsError {
			continue
		}
		if strings.HasSuffix(strings.ToLower(extractPathArg(call.Arguments)), extension) {
			return true
		}
	}
	return false
}

// [fileExists] Tác dụng: Xử lý nghiệp vụ tệp tin exists | Gọi tới: os.Stat, info.IsDir.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// [packageScripts] Tác dụng: Xử lý nghiệp vụ package scripts | Gọi tới: os.ReadFile, json.Unmarshal.
func packageScripts(path string) map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var packageJSON struct {
		Scripts map[string]any `json:"scripts"`
	}
	if json.Unmarshal(data, &packageJSON) != nil {
		return nil
	}
	return packageJSON.Scripts
}

// -----------------------------------------------------------------------------
// Section: verifier.go
// -----------------------------------------------------------------------------

// Verifier executes verification commands (build/test) to validate code changes
// [Verifier] Cấu trúc dữ liệu (struct) biểu diễn verifier (internal/agent/planning.go).
type Verifier struct{}

// NewVerifier creates a new Verifier instance
// [NewVerifier] Tác dụng: Khởi tạo đối tượng mới cho verifier | Tệp: internal/agent/planning.go.
func NewVerifier() *Verifier {
	return &Verifier{}
}

// VerificationResult holds the status and output of a verification check
// [VerificationResult] Cấu trúc dữ liệu (struct) biểu diễn verification result (internal/agent/planning.go).
type VerificationResult struct {
	Passed  bool   `json:"passed"`
	Pending bool   `json:"pending,omitempty"`
	Output  string `json:"output"`
	Error   string `json:"error,omitempty"`
}

type verificationToolRunner func(context.Context, string, map[string]any) (output string, executed bool, err error)

// Verify runs a verification command in the project
// [Verifier.VerifyWithToolRunner] Tác dụng: Kiểm chứng kết quả with công cụ (Tool Call) runner | Gọi tới: runTool, err.Error, verificationTaskID.FindStringSubmatch, v.waitForBackgroundTask.
func (v *Verifier) VerifyWithToolRunner(ctx context.Context, checkCommand, sessionID string, runTool verificationToolRunner) (VerificationResult, error) {
	if checkCommand == "" {
		return VerificationResult{Passed: true, Output: "No check command specified."}, nil
	}
	if runTool == nil {
		return VerificationResult{Error: "Verification is unavailable because no tool runner is configured."}, nil
	}

	ctx, sink := capabilities.WithToolEvidenceSink(ctx)
	out, executed, err := runTool(ctx, "run_command", map[string]any{
		"command": checkCommand,
		"wait_ms": float64(120000),
	})
	if !executed {
		if err == nil {
			err = fmt.Errorf("verification command was not executed: %s", out)
		}
		return VerificationResult{Output: out, Error: err.Error()}, err
	}

	if err != nil {
		return VerificationResult{
			Passed: false,
			Output: out,
			Error:  err.Error(),
		}, nil
	}

	process := sink.Snapshot().Process
	if process == nil {
		return VerificationResult{Output: out, Error: "Verification lacks a host-managed process receipt; tool output is not proof."}, nil
	}
	if !process.Done {
		return v.waitForBackgroundTask(ctx, process.TaskID, out, sessionID, runTool, sink)
	}
	if ctx.Err() != nil || process.Canceled || process.ExitCode == nil || *process.ExitCode != 0 {
		return VerificationResult{Output: out, Error: "Verification process exit was not successful."}, nil
	}
	return VerificationResult{Passed: true, Output: out}, nil
}

// [Verifier.waitForBackgroundTask] Tác dụng: Xử lý nghiệp vụ wait for background task | Gọi tới: deadline.Stop, ticker.Stop, runTool, err.Error, logsErr.Error, verificationExitCode.FindStringSubmatch, Error.
func (v *Verifier) waitForBackgroundTask(ctx context.Context, taskID, initialOutput, sessionID string, runTool verificationToolRunner, sink *capabilities.ToolEvidenceSink) (VerificationResult, error) {
	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		status, executed, err := runTool(ctx, "manage_task", map[string]any{"action": "status", "task_id": taskID})
		if !executed {
			if err == nil {
				err = fmt.Errorf("verification task status was not read: %s", status)
			}
			return VerificationResult{Output: initialOutput, Error: err.Error()}, err
		}
		if err != nil {
			return VerificationResult{Output: initialOutput, Error: err.Error()}, nil
		}
		process := sink.Snapshot().Process
		if process == nil || process.TaskID != taskID {
			return VerificationResult{Output: initialOutput, Error: "Missing host process observation"}, nil
		}
		if process.Done {
			logs, executed, logsErr := runTool(ctx, "manage_task", map[string]any{"action": "logs", "task_id": taskID})
			if !executed {
				if logsErr == nil {
					logsErr = fmt.Errorf("verification task logs were not read: %s", logs)
				}
				return VerificationResult{Output: initialOutput, Error: logsErr.Error()}, logsErr
			}
			output := strings.TrimSpace(initialOutput + "\n" + logs)
			if logsErr == nil && ctx.Err() == nil && !process.Canceled && process.ExitCode != nil && *process.ExitCode == 0 {
				return VerificationResult{Passed: true, Output: output}, nil
			}
			return VerificationResult{Output: output, Error: "Verification task lacks a successful host process exit"}, nil
		}

		select {
		case <-ctx.Done():
			return VerificationResult{Pending: true, Output: initialOutput, Error: ctx.Err().Error()}, nil
		case <-deadline.C:
			return VerificationResult{Pending: true, Output: initialOutput, Error: "Verification task is still running: " + taskID}, nil
		case <-ticker.C:
		}
	}
}

// -----------------------------------------------------------------------------
// Section: background_review.go
// -----------------------------------------------------------------------------

// SkillReview is a structured, evidence-backed procedural skill proposal emitted by the
// post-task background reviewer. It reuses the single background_review pass and feeds
// skills.Curator directly without creating a separate reflection framework.
// [SkillReview] Cấu trúc dữ liệu (struct) biểu diễn kỹ năng chuyên môn (Skill) review (internal/agent/planning.go).
type SkillReview struct {
	Action      string   `json:"action,omitempty"` // create | update | none
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Rule        string   `json:"rule,omitempty"`        // legacy concise rule (backward-compatible)
	Procedure   []string `json:"procedure,omitempty"`   // verified repeatable steps that succeeded
	Pitfalls    []string `json:"pitfalls,omitempty"`    // concrete errors encountered & how to avoid them
	Evidence    string   `json:"evidence,omitempty"`    // tool/oracle outcome proving the procedure worked
	Reusability string   `json:"reusability,omitempty"` // why this generalizes to future tasks
}

// TaskOutcomeProvenance carries host-verified task completion evidence into post-task
// learning and skill curation. Model reflection can never forge these fields.
// TaskOutcomeProvenance captures host-verified execution provenance for a completed task,
// cryptographically sealed by the host (HMAC-SHA256) and bound to original task identity,
// workspace identity, host execution receipts, artifact hashes, and reflection digest so
// external JSON booleans or cross-task replays can never forge provenance.
type TaskOutcomeProvenance struct {
	TaskID                    string            `json:"task_id"`
	SessionID                 string            `json:"session_id,omitempty"`
	WorkspaceRoot             string            `json:"workspace_root,omitempty"`
	CompletionAccepted        bool              `json:"completion_accepted"`
	ExecutionEvidenceVerified bool              `json:"execution_evidence_verified"`
	CommandOracleVerified     bool              `json:"command_oracle_verified,omitempty"`
	UnknownOutcome            bool              `json:"unknown_outcome,omitempty"`
	EvidenceRefs              []string          `json:"evidence_refs,omitempty"`
	ArtifactHashes            map[string]string `json:"artifact_hashes,omitempty"`
	ReflectionDigest          string            `json:"reflection_digest,omitempty"`
	HostSeal                  string            `json:"host_seal,omitempty"`
}

const provenanceSealKeyFile = ".provenance_seal.key"

// HostProvenanceSecurityDir returns a trusted host-only directory OUTSIDE workspaceRoot
// where HMAC sealing keys and anti-replay ledgers are stored so workspace-sandboxed tools
// or model calls can never read or modify host security state.
func HostProvenanceSecurityDir(workspaceRoot string) (string, error) {
	ws := filepath.Clean(strings.TrimSpace(workspaceRoot))
	if ws == "" || ws == "." {
		return "", fmt.Errorf("PROVENANCE_WORKSPACE_REQUIRED")
	}
	base := strings.TrimSpace(os.Getenv("TTG_HOST_SECURITY_STATE_ROOT"))
	if base == "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil || strings.TrimSpace(cfgDir) == "" {
			cfgDir = os.TempDir()
		}
		base = filepath.Join(cfgDir, "ttgide", "host_security_state")
	}
	canonWS := strings.ToLower(filepath.ToSlash(ws))
	if evalWS, err := filepath.EvalSymlinks(ws); err == nil && strings.TrimSpace(evalWS) != "" {
		canonWS = strings.ToLower(filepath.ToSlash(filepath.Clean(evalWS)))
	}
	sum := sha256.Sum256([]byte(canonWS))
	dir := filepath.Join(filepath.Clean(base), "ws_"+hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("create host security state dir: %w", err)
	}
	return dir, nil
}

// LoadOrCreateProvenanceSealKey loads or generates a 32-byte workspace-scoped HMAC-SHA256
// host key inside the trusted host-only boundary (outside the workspace) used to seal and
// verify TaskOutcomeProvenance records.
func LoadOrCreateProvenanceSealKey(workspaceRoot string) ([]byte, error) {
	dir, err := HostProvenanceSecurityDir(workspaceRoot)
	if err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dir, provenanceSealKeyFile)
	if raw, err := os.ReadFile(keyPath); err == nil {
		if decoded, dErr := hex.DecodeString(strings.TrimSpace(string(raw))); dErr == nil && len(decoded) == 32 {
			return decoded, nil
		}
		return nil, fmt.Errorf("PROVENANCE_SEAL_KEY_CORRUPT: %s", keyPath)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate provenance seal key: %w", err)
	}
	// Create exclusively so concurrent callers racing on first initialization never overwrite each other.
	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			raw, rErr := os.ReadFile(keyPath)
			if rErr != nil {
				return nil, fmt.Errorf("read existing provenance seal key: %w", rErr)
			}
			decoded, dErr := hex.DecodeString(strings.TrimSpace(string(raw)))
			if dErr != nil || len(decoded) != 32 {
				return nil, fmt.Errorf("PROVENANCE_SEAL_KEY_CORRUPT")
			}
			return decoded, nil
		}
		return nil, fmt.Errorf("persist provenance seal key: %w", err)
	}
	_, wErr := f.WriteString(hex.EncodeToString(key))
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil || sErr != nil || cErr != nil {
		_ = os.Remove(keyPath)
		return nil, fmt.Errorf("write provenance seal key: write=%v sync=%v close=%v", wErr, sErr, cErr)
	}
	return key, nil
}

// CanonicalReflectionDigest hashes the reflection payload (preferences, lessons, skills)
// independently of Provenance so a host-sealed provenance is cryptographically bound to
// the exact reflection response it authorized.
func CanonicalReflectionDigest(review SessionReview) string {
	payload := struct {
		Preferences []string      `json:"preferences"`
		Lessons     []string      `json:"lessons"`
		Skills      []SkillReview `json:"skills"`
	}{
		Preferences: review.Preferences,
		Lessons:     review.Lessons,
		Skills:      review.Skills,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func computeProvenanceHostSeal(prov *TaskOutcomeProvenance, sealKey []byte) string {
	if prov == nil || len(sealKey) == 0 {
		return ""
	}
	wsNorm := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(prov.WorkspaceRoot))))
	refs := append([]string(nil), prov.EvidenceRefs...)
	sort.Strings(refs)
	artKeys := make([]string, 0, len(prov.ArtifactHashes))
	for k := range prov.ArtifactHashes {
		artKeys = append(artKeys, k)
	}
	sort.Strings(artKeys)
	var artPairs []string
	for _, k := range artKeys {
		artPairs = append(artPairs, k+"="+prov.ArtifactHashes[k])
	}
	parts := []string{
		"ttg_task_provenance_seal_v1",
		strings.TrimSpace(prov.TaskID),
		strings.TrimSpace(prov.SessionID),
		wsNorm,
		fmt.Sprintf("%t|%t|%t|%t", prov.CompletionAccepted, prov.ExecutionEvidenceVerified, prov.CommandOracleVerified, prov.UnknownOutcome),
		strings.Join(refs, ","),
		strings.Join(artPairs, ","),
		strings.TrimSpace(prov.ReflectionDigest),
	}
	mac := hmac.New(sha256.New, sealKey)
	mac.Write([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(mac.Sum(nil))
}

// SealTaskOutcomeProvenance binds reflectionDigest and computes the host HMAC-SHA256 HostSeal.
func SealTaskOutcomeProvenance(prov *TaskOutcomeProvenance, sealKey []byte, reflectionDigest string) error {
	if prov == nil {
		return fmt.Errorf("PROVENANCE_REQUIRED")
	}
	if len(sealKey) == 0 {
		return fmt.Errorf("PROVENANCE_SEAL_KEY_REQUIRED")
	}
	if strings.TrimSpace(prov.TaskID) == "" || strings.TrimSpace(prov.WorkspaceRoot) == "" || len(prov.EvidenceRefs) == 0 {
		return fmt.Errorf("PROVENANCE_INCOMPLETE: task_id, workspace_root, and evidence_refs are required")
	}
	if strings.TrimSpace(reflectionDigest) != "" {
		prov.ReflectionDigest = strings.TrimSpace(reflectionDigest)
	}
	prov.HostSeal = computeProvenanceHostSeal(prov, sealKey)
	return nil
}

// VerifyTaskOutcomeProvenance cryptographically verifies a host-sealed TaskOutcomeProvenance
// against task identity, workspace identity, receipts, artifact hashes, and reflection digest.
// Never trusts raw JSON booleans without a valid host HMAC-SHA256 seal.
func VerifyTaskOutcomeProvenance(prov *TaskOutcomeProvenance, sealKey []byte, expectedTaskID, expectedWorkspace, actualReflectionDigest string) error {
	if prov == nil {
		return fmt.Errorf("MISSING_TASK_OUTCOME_PROVENANCE")
	}
	if !prov.CompletionAccepted || !prov.ExecutionEvidenceVerified || prov.UnknownOutcome {
		return fmt.Errorf("TASK_OUTCOME_NOT_VERIFIED: accepted=%v evidence=%v unknown=%v", prov.CompletionAccepted, prov.ExecutionEvidenceVerified, prov.UnknownOutcome)
	}
	if strings.TrimSpace(prov.TaskID) == "" || len(prov.EvidenceRefs) == 0 {
		return fmt.Errorf("MISSING_TASK_OUTCOME_PROVENANCE: task_id and verified evidence_refs are required")
	}
	if strings.TrimSpace(expectedTaskID) != "" && strings.TrimSpace(prov.TaskID) != strings.TrimSpace(expectedTaskID) {
		return fmt.Errorf("PROVENANCE_TASK_REPLAY_REJECTED: provenance bound to task %q, requested task %q", prov.TaskID, expectedTaskID)
	}
	if strings.TrimSpace(expectedWorkspace) != "" {
		wantWS := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(expectedWorkspace))))
		gotWS := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.TrimSpace(prov.WorkspaceRoot))))
		if gotWS == "" || gotWS != wantWS {
			return fmt.Errorf("PROVENANCE_WORKSPACE_MISMATCH: provenance bound to %q, active workspace is %q", prov.WorkspaceRoot, expectedWorkspace)
		}
	}
	if strings.TrimSpace(actualReflectionDigest) != "" {
		if strings.TrimSpace(prov.ReflectionDigest) == "" || prov.ReflectionDigest != strings.TrimSpace(actualReflectionDigest) {
			return fmt.Errorf("PROVENANCE_REFLECTION_BINDING_MISMATCH: provenance bound to reflection %q, actual %q", prov.ReflectionDigest, actualReflectionDigest)
		}
	}
	if strings.TrimSpace(prov.HostSeal) == "" || len(sealKey) == 0 {
		return fmt.Errorf("PROVENANCE_HOST_SEAL_INVALID: missing host HMAC seal (unsigned JSON booleans are never trusted)")
	}
	expectedSeal := computeProvenanceHostSeal(prov, sealKey)
	if !hmac.Equal([]byte(prov.HostSeal), []byte(expectedSeal)) {
		return fmt.Errorf("PROVENANCE_HOST_SEAL_INVALID: host HMAC seal verification failed")
	}
	return nil
}

// BuildTaskOutcomeProvenance constructs host-verified provenance from CompletionVerdict and receipts.
func BuildTaskOutcomeProvenance(taskID, workspaceRoot string, verdict CompletionVerdict, receipts []ExecutionReceipt) *TaskOutcomeProvenance {
	var refs []string
	seen := map[string]bool{}
	artHashes := map[string]string{}
	for _, rec := range receipts {
		if !rec.Success || !rec.Verified {
			continue
		}
		ref := rec.OperationID
		if ref == "" {
			ref = rec.CanonicalID + ":" + rec.CallID
		}
		if rec.PostimageSHA256 != "" {
			ref += "@sha256:" + rec.PostimageSHA256
			artKey := strings.TrimSpace(rec.OperationID)
			if rec.Metadata != nil && strings.TrimSpace(rec.Metadata["path"]) != "" {
				artKey = filepath.ToSlash(filepath.Clean(rec.Metadata["path"]))
			}
			if artKey == "" {
				artKey = ref
			}
			artHashes[artKey] = rec.PostimageSHA256
		}
		if ref != "" && !seen[ref] && len(refs) < 24 {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return &TaskOutcomeProvenance{
		TaskID:                    strings.TrimSpace(taskID),
		WorkspaceRoot:             strings.TrimSpace(workspaceRoot),
		CompletionAccepted:        verdict.Accepted,
		ExecutionEvidenceVerified: verdict.ExecutionEvidenceVerified,
		CommandOracleVerified:     verdict.CommandOracleVerified,
		UnknownOutcome:            verdict.UnknownOutcome,
		EvidenceRefs:              refs,
		ArtifactHashes:            artHashes,
	}
}

// SessionReview contains only durable facts worth carrying into a later run.
// [SessionReview] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) review (internal/agent/planning.go).
type SessionReview struct {
	Preferences []string               `json:"preferences"`
	Lessons     []string               `json:"lessons"`
	Skills      []SkillReview          `json:"skills"`
	Provenance  *TaskOutcomeProvenance `json:"provenance,omitempty"`
}

// SessionReviewHandler persists an accepted review in the host's memory/skill
// stores. The handler runs outside the active session.
type SessionReviewHandler func(context.Context, string, SessionReview) error

// [AgentRuntime.SetSessionReviewHandler] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) review handler | Tệp: internal/agent/planning.go.
func (h *AgentRuntime) SetSessionReviewHandler(handler SessionReviewHandler) {
	h.reviewMu.Lock()
	h.reviewHandler = handler
	h.reviewMu.Unlock()
}

// [AgentRuntime.sessionReviewHandler] Tác dụng: Xử lý nghiệp vụ phiên hội thoại (Session) review handler | Tệp: internal/agent/planning.go.
func (h *AgentRuntime) sessionReviewHandler() SessionReviewHandler {
	h.reviewMu.RLock()
	defer h.reviewMu.RUnlock()
	return h.reviewHandler
}

// [reviewWorkspaceContextKey] Cấu trúc dữ liệu (struct) biểu diễn review không gian làm việc (Workspace) ngữ cảnh hội thoại key (internal/agent/planning.go).
type reviewWorkspaceContextKey struct{}

// [BackgroundReviewWorkspace] Tác dụng: Xử lý nghiệp vụ background review không gian làm việc (Workspace) | Gọi tới: ctx.Value.
func BackgroundReviewWorkspace(ctx context.Context) string {
	workspace, _ := ctx.Value(reviewWorkspaceContextKey{}).(string)
	return workspace
}

// [AgentRuntime.StopBackgroundReview] Tác dụng: Dừng tiến trình background review | Gọi tới: h.reviewCancel.
func (h *AgentRuntime) StopBackgroundReview() {
	h.reviewMu.Lock()
	defer h.reviewMu.Unlock()
	h.reviewStopped = true
	if h.reviewCancel != nil {
		h.reviewCancel()
	}
}

// LastSealedProvenance returns a copy of the most recent host-sealed TaskOutcomeProvenance
// emitted by scheduleBackgroundReview (for host audit and verification).
func (h *AgentRuntime) LastSealedProvenance() *TaskOutcomeProvenance {
	h.reviewMu.RLock()
	defer h.reviewMu.RUnlock()
	if h.lastSealedProvenance == nil {
		return nil
	}
	cp := *h.lastSealedProvenance
	cp.EvidenceRefs = append([]string(nil), h.lastSealedProvenance.EvidenceRefs...)
	if len(h.lastSealedProvenance.ArtifactHashes) > 0 {
		cp.ArtifactHashes = make(map[string]string, len(h.lastSealedProvenance.ArtifactHashes))
		for k, v := range h.lastSealedProvenance.ArtifactHashes {
			cp.ArtifactHashes[k] = v
		}
	}
	return &cp
}

// WaitForBackgroundReview blocks until any in-flight post-task background review finishes or ctx expires.
func (h *AgentRuntime) WaitForBackgroundReview(ctx context.Context) error {
	h.reviewMu.RLock()
	done := h.reviewDone
	running := h.reviewRunning
	h.reviewMu.RUnlock()
	if !running || done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// [AgentRuntime.scheduleBackgroundReview] Tác dụng: Xử lý nghiệp vụ lịch trình hẹn giờ background review | Gọi tới: isSimpleGreeting, h.emit, h.sessionReviewHandler, GetMemoryManager, memory.ScheduleSyncTurn, compactReviewTranscript, context.WithTimeout, context.WithValue, cloneRuntimeConfig.
func (h *AgentRuntime) scheduleBackgroundReview(sessionID, rootTaskID, userGoal, assistantAnswer string, toolCount int, messages []map[string]any, cfg AgentRuntimeConfig, provenance *TaskOutcomeProvenance) {
	if cfg.ShadowReplayMode {
		h.emit("background_review_skipped", sessionID, map[string]any{"reason": "shadow_replay_offline"})
		return
	}
	if strings.Contains(sessionID, "_sub_") {
		h.emit("background_review_skipped", sessionID, map[string]any{"reason": "trivial_or_subagent"})
		return
	}
	if toolCount == 0 && (provenance == nil || len(provenance.EvidenceRefs) == 0) {
		h.emit("background_review_skipped", sessionID, map[string]any{"reason": "no_tool_execution"})
		return
	}
	handler := h.sessionReviewHandler()
	var memory *tfContext.MemoryManager
	if h.contextEngine != nil {
		memory = h.contextEngine.GetMemoryManager()
	}
	if memory != nil {
		memory.ScheduleSyncTurn(userGoal, assistantAnswer, sessionID, h.contextEngine.GetWorkspaceRoot())
	}
	if handler == nil || len(messages) == 0 {
		return
	}
	transcript := compactReviewTranscript(messages)
	if transcript == "" {
		return
	}
	h.reviewMu.Lock()
	if h.reviewRunning || h.reviewStopped {
		h.reviewMu.Unlock()
		h.emit("background_review_skipped", sessionID, map[string]any{"reason": "review_busy"})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	if h.contextEngine != nil {
		ctx = context.WithValue(ctx, reviewWorkspaceContextKey{}, h.contextEngine.GetWorkspaceRoot())
	}
	if strings.TrimSpace(rootTaskID) == "" {
		rootTaskID = sessionID
	}
	ctx = WithUsageAttribution(ctx, rootTaskID, sessionID, "", "background_review")
	doneCh := make(chan struct{})
	h.reviewRunning, h.reviewCancel, h.reviewDone = true, cancel, doneCh
	h.reviewMu.Unlock()
	cfg = cloneRuntimeConfig(cfg)
	if !usesERTBTextTransport(cfg) {
		cfg.ERTBCanaryEnabled = false
		cfg.ERTBShadowEnabled = false
		cfg.ERTBToolTransport = "native"
	}
	if cfg.MaxOutputTokens <= 0 || cfg.MaxOutputTokens > 2048 {
		cfg.MaxOutputTokens = 2048
	}
	go func() {
		defer func() {
			cancel()
			h.reviewMu.Lock()
			h.reviewRunning = false
			h.reviewCancel = nil
			h.reviewMu.Unlock()
			close(doneCh)
		}()
		h.emit("background_review_started", sessionID, map[string]any{"sessionId": sessionID})
		review, err := h.extractSessionReview(ctx, sessionID, userGoal, transcript, toolCount, cfg)
		if err != nil {
			h.emit("background_review_failed", sessionID, err.Error())
			return
		}
		// Attach strictly host-verified & cryptographically host-sealed TaskOutcomeProvenance
		// bound to task identity, workspace, receipts, artifact hashes, and reflection digest.
		if provenance != nil {
			provenance.SessionID = sessionID
		}
		if toolCount == 0 || provenance == nil || !provenance.CompletionAccepted || provenance.UnknownOutcome || !provenance.ExecutionEvidenceVerified || len(provenance.EvidenceRefs) == 0 {
			// Without verified tool execution evidence and host provenance, never synthesize procedural skills.
			review.Skills = nil
		}
		if provenance != nil && provenance.CompletionAccepted && provenance.ExecutionEvidenceVerified && !provenance.UnknownOutcome && len(provenance.EvidenceRefs) > 0 && strings.TrimSpace(provenance.WorkspaceRoot) != "" {
			reflDigest := CanonicalReflectionDigest(review)
			if sealKey, kErr := LoadOrCreateProvenanceSealKey(provenance.WorkspaceRoot); kErr == nil {
				_ = SealTaskOutcomeProvenance(provenance, sealKey, reflDigest)
				cp := *provenance
				cp.EvidenceRefs = append([]string(nil), provenance.EvidenceRefs...)
				if len(provenance.ArtifactHashes) > 0 {
					cp.ArtifactHashes = make(map[string]string, len(provenance.ArtifactHashes))
					for k, v := range provenance.ArtifactHashes {
						cp.ArtifactHashes[k] = v
					}
				}
				h.reviewMu.Lock()
				h.lastSealedProvenance = &cp
				h.reviewMu.Unlock()
			}
		}
		review.Provenance = provenance
		if review.empty() {
			if err := handler(ctx, sessionID, review); err != nil {
				h.emit("background_review_failed", sessionID, err.Error())
				return
			}
			h.emit("background_review_completed", sessionID, map[string]any{"saved": false})
			return
		}
		if err := handler(ctx, sessionID, review); err != nil {
			h.emit("background_review_failed", sessionID, err.Error())
			return
		}
		h.emit("background_review_completed", sessionID, map[string]any{
			"saved":       true,
			"trust":       "POST_TASK_REFLECTION",
			"preferences": len(review.Preferences),
			"lessons":     len(review.Lessons),
			"skills":      len(review.Skills),
		})
	}()
}

// [AgentRuntime.extractSessionReview] Tác dụng: Trích xuất thông tin phiên hội thoại (Session) review | Gọi tới: compactText, GetMemoryManager, json.Marshal, memory.GetPreferences, memory.GetMemory, h.callModelOrFallbackWithConfig, parseSessionReview.
func (h *AgentRuntime) extractSessionReview(ctx context.Context, sessionID, goal, transcript string, toolCount int, cfg AgentRuntimeConfig) (SessionReview, error) {
	system := `You are TTG IDE's post-task reflection & procedural learning reviewer. Review the completed session and return JSON only.
Save only durable, evidence-backed information that will help future sessions. Never save secrets, API keys, tokens, passwords, private data, one-off filenames/IDs, model reasoning, or claims unsupported by actual tool results in the transcript.
Use preferences for explicit user workflow preferences; use lessons for durable project rules or verified pitfalls.
Never save the current workspace/session directory as a preference or lesson.

Procedural Skill Reflection Criteria (decide independently based on evidence — do NOT create skills for trivial Q&A, greetings, or one-off answers):
1. Reusability: Did this task execute a repeatable multi-step workflow (e.g., dev debugging/code-review/testing workflow, CSV/Excel/JSON data normalization & reporting pipeline, or recurring file-processing procedure) that will save time/tokens or prevent errors on future similar tasks?
2. Deduplication: Check the list of already-installed skills below. If an equivalent skill exists, either skip ("skills": []) or set "action": "update" using that exact existing name ONLY if you learned new verified steps or pitfalls. Otherwise set "action": "create" with a clean generic kebab-case name (e.g., "csv-data-normalization-report", "go-test-debug-workflow", "batch-file-audit").
3. Evidence & Pitfalls: Only include concrete procedural steps ("procedure") that ACTUALLY succeeded in tool results, plus specific errors/pitfalls ("pitfalls") encountered or edge cases handled (e.g., date parsing, rounding rules, UTF-8/BOM, scratch script execution, test verification), and a brief "evidence" summary of the verified outcome.
4. Keep skills concise, actionable, and domain-general (no hardcoded one-off dataset values or specific temp paths).

Schema:
{"preferences":["..."],"lessons":["..."],"skills":[{"action":"create|update","name":"kebab-case-name","description":"1-sentence summary of when to use this skill","procedure":["step 1","step 2"],"pitfalls":["pitfall 1"],"evidence":"verified tool/test outcome","reusability":"why reusable"}]}
Return empty arrays when nothing durable or reusable should be saved.`
	var extra strings.Builder
	if h.contextEngine != nil {
		if memory := h.contextEngine.GetMemoryManager(); memory != nil {
			known, _ := json.Marshal(map[string]any{"preferences": memory.GetPreferences(), "lessons": memory.GetMemory().Lessons})
			extra.WriteString("\nAlready stored memory (do not duplicate):\n" + compactText(string(known), 4000))
		}
		if roots := h.contextEngine.SkillRoots(); len(roots) > 0 {
			if catalog := skills.Catalog(roots...); len(catalog) > 0 {
				var skillLines []string
				for _, sk := range catalog {
					skillLines = append(skillLines, fmt.Sprintf("- %s: %s", sk.Name, compactText(sk.Description, 140)))
				}
				extra.WriteString("\nAlready installed skills (prefer action='update' if equivalent, or skip if already covered):\n" + compactText(strings.Join(skillLines, "\n"), 3000))
			}
		}
	}
	messages := []map[string]any{
		{"role": "system", "content": system + extra.String()},
		{"role": "user", "content": fmt.Sprintf("User goal: %s\nTool executions in session: %d\n\nCompleted session transcript:\n%s", compactText(goal, 1200), toolCount, transcript)},
	}
	parsed, err := h.callModelOrFallbackWithConfig(ctx, sessionID+"_background_review", cfg, messages, nil)
	if err != nil {
		return SessionReview{}, err
	}
	if len(parsed.ToolCalls) > 0 {
		return SessionReview{}, fmt.Errorf("background reviewer returned a tool call")
	}
	return parseSessionReview(parsed.ContentText)
}

// [parseSessionReview] Tác dụng: Phân tích cú pháp (parse) dữ liệu phiên hội thoại (Session) review | Gọi tới: json.Unmarshal, cleanReviewStrings, tfContext.IsProjectSpecificPreference, containsSensitiveText.
func parseSessionReview(content string) (SessionReview, error) {
	trimmed := strings.TrimSpace(content)
	if len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "```json") {
		trimmed = trimmed[7:]
	} else if strings.HasPrefix(trimmed, "```") {
		trimmed = trimmed[3:]
	}
	content = strings.TrimSpace(trimmed)
	content = strings.TrimSpace(strings.TrimSuffix(content, "```"))
	start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return SessionReview{}, fmt.Errorf("background reviewer did not return a JSON object")
	}
	var review SessionReview
	if err := json.Unmarshal([]byte(content[start:end+1]), &review); err != nil {
		return SessionReview{}, fmt.Errorf("invalid background review JSON: %w", err)
	}
	// Strip any model-supplied provenance field; only the host may populate TaskOutcomeProvenance.
	review.Provenance = nil
	if len(review.Preferences) > 8 || len(review.Lessons) > 8 || len(review.Skills) > 4 {
		return SessionReview{}, fmt.Errorf("background review returned too many items")
	}
	review.Preferences = cleanReviewStrings(review.Preferences, 300)
	filteredPreferences := review.Preferences[:0]
	for _, preference := range review.Preferences {
		if !tfContext.IsProjectSpecificPreference(preference) {
			filteredPreferences = append(filteredPreferences, preference)
		}
	}
	review.Preferences = filteredPreferences
	review.Lessons = cleanReviewStrings(review.Lessons, 400)
	cleanSkills := make([]SkillReview, 0, len(review.Skills))
	for _, skill := range review.Skills {
		action := strings.ToLower(strings.TrimSpace(skill.Action))
		if action == "none" || action == "skip" {
			continue
		}
		if action != "create" && action != "update" {
			action = "create"
		}
		name := strings.TrimSpace(skill.Name)
		desc := strings.TrimSpace(skill.Description)
		rule := strings.TrimSpace(skill.Rule)
		evidence := strings.TrimSpace(skill.Evidence)
		reusability := strings.TrimSpace(skill.Reusability)
		proc := cleanReviewStrings(skill.Procedure, 400)
		pitfalls := cleanReviewStrings(skill.Pitfalls, 400)
		if name == "" || len(name) > 64 {
			continue
		}
		if rule == "" && len(proc) == 0 && len(pitfalls) == 0 {
			continue
		}
		if len([]rune(rule)) > 500 {
			rule = string([]rune(rule)[:500])
		}
		if len([]rune(desc)) > 240 {
			desc = string([]rune(desc)[:240])
		}
		if len([]rune(evidence)) > 400 {
			evidence = string([]rune(evidence)[:400])
		}
		if len([]rune(reusability)) > 300 {
			reusability = string([]rune(reusability)[:300])
		}
		combined := strings.Join(append(append([]string{name, desc, rule, evidence, reusability}, proc...), pitfalls...), "\n")
		if containsSensitiveText(combined) || skills.ValidateSkillContent(combined) != nil {
			continue
		}
		cleanSkills = append(cleanSkills, SkillReview{
			Action:      action,
			Name:        name,
			Description: desc,
			Rule:        rule,
			Procedure:   proc,
			Pitfalls:    pitfalls,
			Evidence:    evidence,
			Reusability: reusability,
		})
	}
	review.Skills = cleanSkills
	return review, nil
}

// [cleanReviewStrings] Tác dụng: Xử lý nghiệp vụ clean review strings | Gọi tới: containsSensitiveText, tfContext.IsUnreliableLesson.
func cleanReviewStrings(values []string, max int) []string {
	clean := make([]string, 0, len(values))
	seen := make(map[string]bool)
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || len([]rune(value)) > max || containsSensitiveText(value) || tfContext.IsUnreliableLesson(value) {
			continue
		}
		key := strings.ToLower(value)
		if !seen[key] {
			seen[key] = true
			clean = append(clean, value)
		}
	}
	return clean
}

// [containsSensitiveText] Tác dụng: Xử lý nghiệp vụ contains sensitive text | Tệp: internal/agent/planning.go.
func containsSensitiveText(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range []string{"api_key", "apikey", "bearer ", "password", "secret", "token=", "sk-", "ghp_", "xoxb-"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// [SessionReview.empty] Tác dụng: Xử lý nghiệp vụ empty | Tệp: internal/agent/planning.go.
func (r SessionReview) empty() bool {
	return len(r.Preferences) == 0 && len(r.Lessons) == 0 && len(r.Skills) == 0
}

// [compactReviewTranscript] Tác dụng: Nén gọn ngữ cảnh / dữ liệu review transcript | Gọi tới: redactReviewText, compactText, sb.WriteString, sb.String.
func compactReviewTranscript(messages []map[string]any) string {
	var entries []string
	used := 0
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		role, _ := message["role"].(string)
		content, _ := message["content"].(string)
		content = strings.TrimSpace(content)
		if content == "" || role == "system" {
			continue
		}
		entry := role + ": " + redactReviewText(compactText(content, 1200)) + "\n"
		if used+len(entry) > 12000 {
			break
		}
		entries = append(entries, entry)
		used += len(entry)
	}
	var sb strings.Builder
	for i := len(entries) - 1; i >= 0; i-- {
		sb.WriteString(entries[i])
	}
	return strings.TrimSpace(sb.String())
}

var redactSecretPattern = regexp.MustCompile(`(?i)\b(api_key|apikey|password|secret|token)\s*[:=]\s*[^\s,;}"']+`)

// [redactReviewText] Tác dụng: Xử lý nghiệp vụ redact review text | Gọi tới: redactSecretPattern.ReplaceAllString.
func redactReviewText(value string) string {
	return redactSecretPattern.ReplaceAllString(value, "$1=[REDACTED]")
}
