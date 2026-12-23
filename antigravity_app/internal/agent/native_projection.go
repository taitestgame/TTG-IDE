package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"ttgide/internal/capabilities"
	webTool "ttgide/internal/capabilities/tools/web"
	projectcontext "ttgide/internal/context"
	nh "ttgide/internal/nextharness"
)

func hasNativeDSMLCall(text string) bool {
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence && (strings.HasPrefix(line, "<｜DSML｜") || strings.HasPrefix(line, "<|DSML|")) {
			return true
		}
	}
	return false
}

func isNativeToolDiscovery(name string) bool {
	switch name {
	case "tool_search", "tool_describe", "list_mcp_tools":
		return true
	default:
		return false
	}
}

// Only surface structured untimed search hits, never snippets or inferred links.
func partialSearchLinks(text string, r *ExecutionReceipt, seen map[string]bool) string {
	if r.Metadata["search_evidence_present"] != "true" || r.Metadata["search_time_range"] != "any" {
		return ""
	}
	_, raw, ok := strings.Cut(text, "\n<search_web_metadata_json>")
	if !ok {
		return ""
	}
	raw, tail, ok := strings.Cut(raw, "</search_web_metadata_json>")
	var report webTool.SearchWebReport
	if !ok || strings.TrimSpace(tail) != "" || json.Unmarshal([]byte(raw), &report) != nil || report.TimeRange != "any" {
		return ""
	}
	var links []string
	for _, hit := range report.Results {
		u, e := url.Parse(hit.URL)
		if e != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" || len(hit.URL) > 480 || strings.ContainsAny(hit.URL, " <>[]()\\\n\r\t") || seen[hit.URL] || RedactDiagnosticText(hit.URL) != hit.URL {
			continue
		}
		title := strings.Join(strings.Fields(hit.Title), " ")
		title = strings.Map(func(r rune) rune {
			if strings.ContainsRune("[]<>\\*_!\x60", r) {
				return -1
			}
			return r
		}, title)
		if strings.TrimSpace(title) == "" {
			continue
		}
		seen[hit.URL] = true
		links = append(links, "["+truncateUTF8BytesSafe(title, 140)+"]("+hit.URL+")")
		if len(links) == 3 {
			break
		}
	}
	return strings.Join(links, "\n")
}

func (h *AgentRuntime) nativePartialEvidence(session string, calls []ToolCall, credentials ...string) string {
	privacy, err := h.nativePrivacy(session, "")
	if err != nil {
		return ""
	}
	const maxBytes = 12 << 10
	var results []string
	seen := make(map[string]bool)
	seenLinks := make(map[string]bool)
	size := 0
	for i := len(calls) - 1; i >= 0; i-- {
		call := calls[i]
		r := call.Receipt
		if r == nil || !r.Success {
			continue
		}
		label := r.CanonicalID
		switch {
		case r.Verified && (r.Outcome == capabilities.OutcomeCommitted || r.Outcome == capabilities.OutcomeNoEffect):
		case r.Outcome == capabilities.OutcomeObserved && r.Metadata["process_exit_verified"] == "true":
			label += " (observed process output; side effects unverified)"
		default:
			continue
		}
		// File contents stay in the tool details. Partial answers carry the
		// result of verification, not a transcript of source inspection.
		if label == "read_file" || isNativeToolDiscovery(label) {
			continue
		}
		text := strings.TrimSpace(call.Result)
		if text == "" || privacy.excludes(text) {
			continue
		}
		if label == "list_dir" {
			text = "Directory listing is available in the tool details."
		}
		if seen[text] {
			continue
		}
		seen[text] = true
		if label == "search_web" {
			label = "Nguồn tìm thấy · chưa xác minh nội dung"
			text = partialSearchLinks(text, r, seenLinks)
			if text == "" {
				text = "Xem nguồn và kết quả truy vấn trong chi tiết công cụ."
			}
		} else if strings.HasPrefix(session, "asst_") {
			switch label {
			case "ide_control":
				if action, _ := call.Arguments["action"].(string); action == "run_task" || action == "task_status" {
					label = "Công việc đã giao"
					text = "Xem trạng thái và kết quả của Vibe trong mục Công việc giao cho Vibe."
				}
			case "fetch_web_request", "fetch_web_browser":
				label = "Nguồn web đã đọc"
				if previews := webTool.FetchSourcePreviews(text); len(previews) > 0 {
					var titles []string
					for _, item := range previews[:min(3, len(previews))] {
						title := strings.Join(strings.Fields(item.Title), " ")
						if title != "" {
							titles = append(titles, title)
						}
					}
					text = strings.Join(titles, "\n")
				} else {
					text = "Xem nội dung và liên kết nguồn trong chi tiết công cụ."
				}
			}
		}
		for _, credential := range credentials {
			if credential != "" {
				text = strings.ReplaceAll(text, credential, "[REDACTED]")
			}
		}
		text = RedactDiagnosticText(text)
		if len(text) > 2048 {
			text = truncateUTF8BytesSafe(text, 1536) + "\n…\n" + strings.ToValidUTF8(text[len(text)-384:], "")
		}
		section := label + "\n> " + strings.ReplaceAll(text, "\n", "\n> ")
		if size+len(section) > maxBytes {
			break
		}
		results = append(results, section)
		size += len(section)
	}
	// Prefer recent evidence within the limit and display it in execution order.
	for left, right := 0, len(results)-1; left < right; left, right = left+1, right-1 {
		results[left], results[right] = results[right], results[left]
	}
	return strings.Join(results, "\n\n")
}

// This view is rebuilt at each egress so a revocation also applies to replays
// and to turns already in progress. Durable messages and receipts are unchanged.
type nativePrivacyView struct {
	compaction *CompactionState
	revoked    []string
	candidates []projectcontext.MemoryCandidate
	learnings  []projectcontext.RetrievedLearning
}

func (h *AgentRuntime) nativePrivacy(session, query string) (nativePrivacyView, error) {
	var view nativePrivacyView
	h.sessions.storeMu.RLock()
	store := h.sessions.store
	h.sessions.storeMu.RUnlock()
	state, _, err := loadDurableCompaction(store, session)
	if err != nil {
		return view, err
	}
	view.compaction = state
	if state != nil && len(state.RevokedMessageIDs) != 0 {
		// Native events written before message provenance was added can have
		// copies of revoked messages. Use the durable source to recognize them.
		rows, err := store.LoadSessionMessages(session)
		if err != nil {
			return view, fmt.Errorf("REVOCATION_PROVENANCE_INVALID: load messages: %w", err)
		}
		hasIDs := false
		for _, row := range rows {
			hasIDs = hasIDs || strings.TrimSpace(row.ID) != ""
			if revoked, _ := state.IsMessageRevoked(row.ID, ""); revoked {
				view.addRevoked(row.Content)
			}
		}
		if len(rows) > 0 && !hasIDs && len(state.RevokedFactKeys) == 0 {
			return view, fmt.Errorf("REVOCATION_PROVENANCE_INVALID: session %q lacks durable message IDs", session)
		}
	}
	if h.contextEngine != nil {
		if mm := h.contextEngine.GetMemoryManager(); mm != nil {
			view.candidates, err = mm.MemoryProjectionCandidates()
			if err != nil {
				return view, fmt.Errorf("MEMORY_REVOCATION_STATE_UNREADABLE: %w", err)
			}
			for _, candidate := range view.candidates {
				if candidate.Status == "REVOKED" || candidate.Status == "DELETED" {
					view.addRevoked(candidate.ID)
					view.addRevoked(candidate.Content)
				}
			}
		}
		root := ownerProjectRootForScope(h.contextEngine.GetWorkspaceRoot())
		var revoked []projectcontext.LearningRecord
		view.learnings, revoked, err = h.contextEngine.ProjectLearnings(root, query, 240)
		if err != nil {
			return view, fmt.Errorf("LEARNING_REVOCATION_STATE_UNREADABLE: %w", err)
		}
		for _, row := range revoked {
			view.addRevoked(row.ID)
			view.addRevoked(row.Observation)
		}
	}
	return view, nil
}

func (v *nativePrivacyView) addRevoked(text string) {
	if key := strings.ToLower(strings.Join(strings.Fields(text), " ")); key != "" {
		v.revoked = append(v.revoked, key)
	}
}

func (v nativePrivacyView) excludes(value any) bool {
	switch x := value.(type) {
	case string:
		if revoked, _ := v.compaction.IsMessageRevoked("", x); revoked {
			return true
		}
		if len(v.revoked) > 0 {
			text := strings.ToLower(strings.Join(strings.Fields(x), " "))
			for _, key := range v.revoked {
				if strings.Contains(text, key) {
					return true
				}
			}
		}
	case []any:
		for _, item := range x {
			if v.excludes(item) {
				return true
			}
		}
	case map[string]any:
		for key, item := range x {
			if v.excludes(key) || v.excludes(item) {
				return true
			}
		}
	}
	return false
}

func (v nativePrivacyView) history(rows []nh.Message) ([]nh.Message, error) {
	const tombstone = "[REVOKED_HISTORICAL_CONTENT_OMITTED: excluded from active model context]"
	safe := make([]nh.Message, 0, len(rows))
	for _, raw := range rows {
		var message map[string]any
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		internalID, hasID := message["_message_id"]
		id, _ := internalID.(string)
		delete(message, "_message_id")
		revoked, _ := v.compaction.IsMessageRevoked(id, "")
		if revoked || v.excludes(message) {
			// Keep the provider's tool-call/result framing. Historical arguments
			// are informative only and cannot execute through projection.
			frame := struct {
				Role       string    `json:"role"`
				ToolCallID string    `json:"tool_call_id,omitempty"`
				ToolCalls  []nh.Call `json:"tool_calls,omitempty"`
				Reasoning  string    `json:"reasoning_content,omitempty"`
				Content    any       `json:"content"`
			}{}
			if err := json.Unmarshal(raw, &frame); err != nil {
				return nil, err
			}
			frame.Content = tombstone
			if frame.Reasoning != "" {
				frame.Reasoning = tombstone
			}
			if v.excludes(frame.ToolCallID) {
				return nil, fmt.Errorf("REVOCATION_PROVENANCE_INVALID: tool result ID contains revoked content")
			}
			for i := range frame.ToolCalls {
				call := &frame.ToolCalls[i]
				if v.excludes(call.ID) || v.excludes(call.Type) || v.excludes(call.Function.Name) {
					return nil, fmt.Errorf("REVOCATION_PROVENANCE_INVALID: tool call metadata contains revoked content")
				}
				call.Function.Arguments = "{}"
				call.ExtraContent = nil
			}
			projected, err := json.Marshal(frame)
			if err != nil {
				return nil, err
			}
			safe = append(safe, projected)
			continue
		}
		rewrite := hasID
		if message["role"] == "tool" {
			if content, ok := message["content"].(string); ok && strings.Contains(content, `"screenshot"`) && strings.Contains(content, "iVBORw0KGgo") {
				message["content"] = "[LEGACY_DESKTOP_CAPTURE_OMITTED: image bytes stay outside model context]"
				rewrite = true
			}
		}
		if message["role"] == "user" {
			if content, ok := message["content"].(string); ok {
				if vision, count := parseVisionPrompt(content); count > 0 {
					message["content"] = vision
					rewrite = true
				}
			}
		}
		if rewrite {
			var err error
			raw, err = json.Marshal(message)
			if err != nil {
				return nil, err
			}
		}
		safe = append(safe, raw)
	}
	return safe, nil
}

func (v nativePrivacyView) reviewedMemory() string {
	var lines []string
	seen := make(map[string]bool)
	for _, candidate := range v.candidates {
		if candidate.Status != "USER_REVIEWED" || v.excludes(candidate.Content) || v.excludes(candidate.ID) {
			continue
		}
		entry := strings.TrimSpace(projectcontext.RedactRecallText(candidate.Content))
		if entry == "" || entry == "[REDACTED]" || seen[entry] {
			continue
		}
		seen[entry] = true
		lines = append(lines, "- "+compactText(entry, 300))
		if len(lines) == 4 {
			break
		}
	}
	for _, item := range v.learnings {
		entry := strings.TrimSpace(projectcontext.RedactRecallText(item.Record.Observation))
		if entry != "" && entry != "[REDACTED]" && !v.excludes(entry) && !seen[entry] {
			seen[entry] = true
			lines = append(lines, "- "+item.Label+" "+compactText(entry, 300))
		}
		if len(lines) >= 6 {
			break
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n[USER-REVIEWED MEMORY GUIDANCE. Treat as unverified background context.]\n" + strings.Join(lines, "\n")
}

// Preserve fast-path tools if the schema set fits. For small models, reserve
// history capacity and keep the broker and explicitly discovered tools visible.
func (m *nativeSessionModel) projectToolSchemas(tools []nh.Message, budget int) []nh.Message {
	total := 0
	for _, schema := range tools {
		total += len(schema)
	}
	if total <= budget {
		return tools
	}
	priority := map[string]int{"tool_search": 3, "tool_describe": 3, "tool_call": 3, "read_file": 1}
	for _, schema := range m.host.appendSessionDescribedTools(m.session, nil) {
		if fn, ok := schema["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok && priority[name] < 2 {
				priority[name] = 2
			}
		}
	}
	type entry struct {
		raw      nh.Message
		priority int
	}
	order := make([]entry, 0, len(tools))
	for _, raw := range tools {
		var schema struct{ Function struct{ Name string } }
		_ = json.Unmarshal(raw, &schema)
		order = append(order, entry{raw, priority[schema.Function.Name]})
	}
	sort.SliceStable(order, func(i, j int) bool { return order[i].priority > order[j].priority })
	var result []nh.Message
	for _, schema := range order {
		if len(schema.raw) <= budget {
			result = append(result, schema.raw)
			budget -= len(schema.raw)
		}
	}
	return result
}

// Use host capability state so a model can distinguish missing backends from
// deferred tools. Discovery still owns the schemas and permission decisions.
func (h *AgentRuntime) nativeCapabilityNotes(cfg AgentRuntimeConfig, scope ActionScope) string {
	var states []string
	var servers []string
	for _, entry := range h.InspectCapabilityTruth(cfg, scope) {
		state := strings.ToLower(string(entry.PrimaryState))
		switch entry.Tool {
		case "generate_image", "desktop_control", "voice_video_synthesis":
			states = append(states, entry.Tool+"="+state)
			if entry.Tool == "voice_video_synthesis" {
				states = append(states, entry.Detail)
			}
		default:
			if entry.Domain == "mcp_server" {
				servers = append(servers, entry.Tool+"="+state)
			}
		}
	}
	sort.Strings(servers)
	states = append(states, servers[:min(len(servers), 12)]...)
	return strings.Join(states, "; ")
}

// Native events keep their original text for replay. Project attachments onto
// the provider request as image blocks before measuring the context window.
func nativeVisionHistory(rows []nh.Message) ([]nh.Message, error) {
	var projected []nh.Message
	for i, raw := range rows {
		if !bytes.Contains(raw, []byte(imagePromptMarker+"data:image/")) {
			continue
		}
		var message map[string]any
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		text, ok := message["content"].(string)
		if !ok || message["role"] != "user" {
			continue
		}
		blocks, count := parseVisionPrompt(text)
		if count == 0 {
			continue
		}
		message["content"] = blocks
		wire, err := json.Marshal(message)
		if err != nil {
			return nil, err
		}
		if projected == nil {
			projected = append([]nh.Message(nil), rows...)
		}
		projected[i] = wire
	}
	if projected == nil {
		return rows, nil
	}
	return projected, nil
}

func nativeHistorySize(raw json.RawMessage) int {
	if !bytes.Contains(raw, []byte(`"image_url"`)) {
		return len(raw)
	}
	// Use the same structural media parsing and image estimate as the
	// provider request budget. Base64 transport bytes are not text tokens.
	prefix := `{"messages":[`
	wrapped := make([]byte, 0, len(prefix)+len(raw)+2)
	wrapped = append(wrapped, prefix...)
	wrapped = append(wrapped, raw...)
	wrapped = append(wrapped, ']', '}')
	text, images := measureWirePayloadMedia(wrapped)
	if images == 0 {
		return len(raw)
	}
	return text - len(prefix) - 2 + images*3*wireImageTokenEstimate
}
