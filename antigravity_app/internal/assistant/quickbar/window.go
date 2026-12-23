// ============================================================================
// TỆP: internal/assistant/quickbar/window.go
// MỤC ĐÍCH: Quản lý trạng thái và sự kiện thời gian thực của cửa sổ nổi
//           Dynamic Island (QuickBar) cho Trợ lý TTG OmniCore.
// ============================================================================

package quickbar

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/assistant/notch"
)

// [Window] Cấu trúc dữ liệu (struct) biểu diễn cửa sổ giao diện (internal/assistant/quickbar/window.go).
type Window struct {
	Mu            sync.Mutex
	Hwnd          uintptr
	Thread        uint32
	Session       string
	Workspace     string
	Text          string
	Quit          chan struct{}
	Once          sync.Once
	Settings      notch.Settings
	Tasks         map[string]notch.Task
	Pending       *notch.Prompt
	PromptKey     string
	Dismissed     map[string]bool
	Suppressed    bool
	Target        string
	Prompts       map[string]*notch.Prompt
	Notified      bool
	Sessions      map[string]string
	Views         map[string]string
	Revision      uint64
	Completion    *notch.Completion
	WebReplies    []string
	IDEChatHidden bool
	Assets        fs.FS
	BrowserPath   string
	OnWebCall     func(method string, data json.RawMessage) (any, error)
	// Tests use a distinct native window class so Start never closes a user's bar.
	windowClass string
}

// [NewWindow] Tác dụng: Khởi tạo đối tượng mới cho cửa sổ giao diện | Tệp: internal/assistant/quickbar/window.go.
func NewWindow(settings notch.Settings, assets fs.FS, onWebCall func(string, json.RawMessage) (any, error)) *Window {
	return &Window{
		Quit:      make(chan struct{}),
		Settings:  settings,
		Tasks:     map[string]notch.Task{},
		Dismissed: map[string]bool{},
		Prompts:   map[string]*notch.Prompt{},
		Assets:    assets,
		OnWebCall: onWebCall,
	}
}

// [Window.ViewState] Tác dụng: Xử lý nghiệp vụ view state | Gọi tới: notch.Title.
func (q *Window) ViewState() notch.ViewState {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	target := q.Target
	if target == "" {
		target = "assistant"
	}
	s := notch.ViewState{Target: target, Session: q.Session, Text: q.Text, Title: notch.Title(q.Tasks), Revision: q.Revision}
	s.Running = q.Tasks[q.Session].Running
	for _, t := range q.Tasks {
		if t.Running {
			s.Count++
		}
	}
	if q.Pending != nil && q.Pending.Session == q.Session {
		p := *q.Pending
		p.Options = append([]string{}, p.Options...)
		s.Pending = &p
	}
	if q.Completion != nil {
		c := *q.Completion
		s.Completion = &c
	}
	return s
}

// [Window.QueueWeb] Tác dụng: Xử lý nghiệp vụ queue web | Gọi tới: json.Marshal, q.Notify.
func (q *Window) QueueWeb(value any) {
	raw, _ := json.Marshal(value)
	q.Mu.Lock()
	q.WebReplies = append(q.WebReplies, string(raw))
	q.Mu.Unlock()
	q.Notify()
}

// [Window.TrimViewsLocked] Tác dụng: Xử lý nghiệp vụ trim views locked | Tệp: internal/assistant/quickbar/window.go.
func (q *Window) TrimViewsLocked() {
	if len(q.Views) <= 80 {
		return
	}
	for id := range q.Views {
		if id != q.Session && id != q.Sessions["code"] && id != q.Sessions["assistant"] && !q.Tasks[id].Running {
			delete(q.Views, id)
			if len(q.Views) <= 60 {
				return
			}
		}
	}
}

// [Window.SelectTarget] Tác dụng: Lựa chọn cấu hình target | Gọi tới: q.SelectTargetLocked, q.Notify.
func (q *Window) SelectTarget(target string) {
	q.Mu.Lock()
	q.SelectTargetLocked(target)
	q.Mu.Unlock()
	q.Notify()
}

// [Window.SelectTargetLocked] Tác dụng: Lựa chọn cấu hình target locked | Tệp: internal/assistant/quickbar/window.go.
func (q *Window) SelectTargetLocked(target string) {
	if target != "code" {
		target = "assistant"
	}
	q.Target = target
	if id := q.Sessions[target]; id != "" {
		q.Session = id
		q.Text = q.Views[id]
		if task := q.Tasks[id]; task.Running {
			q.Text = task.Status
			if q.Text == "" {
				q.Text = "Đang thực hiện công việc"
			}
		}
	} else {
		q.Session = ""
		q.Text = ""
	}
	q.Suppressed = false
	q.focusPromptLocked()
}

// Keep the renderer and the response handler bound to the same request.
func (q *Window) focusPromptLocked() {
	if q.Pending != nil && q.Pending.Session == q.Session {
		return
	}
	for k, p := range q.Prompts {
		if p.Session == q.Session {
			q.Pending = p
			q.PromptKey = k
			return
		}
	}
}

// [Window.KeepOpen] Tác dụng: Xử lý nghiệp vụ keep open | Tệp: internal/assistant/quickbar/window.go.
func (q *Window) KeepOpen() bool {
	q.Mu.Lock()
	defer q.Mu.Unlock()
	return q.Pending != nil || q.Text != "" || q.Tasks[q.Session].Running
}

// [Window.AcknowledgeCompletion] Tác dụng: Xử lý nghiệp vụ acknowledge completion | Gọi tới: q.Notify.
func (q *Window) AcknowledgeCompletion() {
	q.Mu.Lock()
	if q.Completion != nil && q.Completion.Session == q.Session {
		q.Completion = nil
	}
	q.Mu.Unlock()
	q.Notify()
}

// [Window.Publish] Tác dụng: Xử lý nghiệp vụ publish | Gọi tới: q.PublishFor.
func (q *Window) Publish(value string) {
	q.Mu.Lock()
	id := q.Session
	q.Mu.Unlock()
	q.PublishFor(id, value)
}

// [Window.PublishFor] Tác dụng: Xử lý nghiệp vụ publish for | Gọi tới: notch.Snippet, q.TrimViewsLocked, q.Notify.
func (q *Window) PublishFor(id, value string) {
	value = notch.Snippet(value)
	q.Mu.Lock()
	if value == "Đang thực hiện công việc" && !q.Tasks[id].Running {
		q.Mu.Unlock()
		return
	}
	if q.Views == nil {
		q.Views = map[string]string{}
	}
	q.Views[id] = value
	if !q.Tasks[id].Running {
		q.Revision++
	}
	q.TrimViewsLocked()
	if !q.Suppressed && id == q.Session {
		q.Text = value
	}
	q.Mu.Unlock()
	q.Notify()
}

// [Window.Observe] Tác dụng: Xử lý nghiệp vụ observe | Gọi tới: json.Marshal, json.Unmarshal, notch.Target, UnixNano, notch.Snippet, json.MarshalIndent, q.TrimViewsLocked, q.Notify.
func (q *Window) Observe(e agent.AgentEvent) {
	q.Mu.Lock()
	if q.Sessions == nil {
		q.Sessions = map[string]string{}
	}
	if q.Views == nil {
		q.Views = map[string]string{}
	}
	task := q.Tasks[e.SessionID]
	changed := true
	switch e.Type {
	case "run_started":
		q.Revision++
		task.Running = true
		task.Title = "Đang xử lý công việc"
		raw, _ := json.Marshal(e.Payload)
		var start struct {
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(raw, &start)
		if prompt := strings.Join(strings.Fields(start.Prompt), " "); prompt != "" {
			r := []rune(prompt)
			if len(r) > 28 {
				r = append(r[:28], '…')
			}
			task.Title = string(r)
		}
		task.Status = "Đang thực hiện công việc"
		target := notch.Target(e.SessionID)
		q.Sessions[target] = e.SessionID
		if q.Target == target || (q.Target == "" && target == "assistant") {
			q.Session = e.SessionID
			if !q.Suppressed {
				q.Text = task.Status
			}
		}
		q.Tasks[e.SessionID] = task
	case "run_finished":
		q.Revision++
		rawResult, _ := json.Marshal(e.Payload)
		var ended struct {
			Success bool `json:"success"`
		}
		_ = json.Unmarshal(rawResult, &ended)
		if q.Views[e.SessionID] == "" || q.Views[e.SessionID] == "Đang thực hiện công việc" || q.Views[e.SessionID] == task.Status {
			value := "Tác vụ đã dừng. Mở phiên để xem chi tiết."
			if ended.Success {
				value = "Đã hoàn tất tác vụ."
			}
			q.Views[e.SessionID] = value
		}
		if q.Session == e.SessionID && !q.Suppressed {
			q.Text = q.Views[e.SessionID]
		}
		q.Completion = &notch.Completion{Session: e.SessionID, Success: ended.Success, Text: q.Views[e.SessionID], ID: fmt.Sprintf("%s:%d", e.SessionID, time.Now().UnixNano())}
		delete(q.Tasks, e.SessionID)
		for key, p := range q.Prompts {
			if p.Session == e.SessionID {
				delete(q.Prompts, key)
			}
		}
		if q.Pending != nil && q.Pending.Session == e.SessionID {
			q.Pending = nil
			q.PromptKey = ""
			for key, p := range q.Prompts {
				q.Pending = p
				q.PromptKey = key
				break
			}
		}
	case "tool_start":
		if !task.Running {
			changed = false
			break
		}
		task.Status = "Đang thực hiện công việc"
		q.Tasks[e.SessionID] = task
	case "status", "tool_end":
		if !task.Running {
			changed = false
			break
		}
		task.Status = "Đang thực hiện công việc"
		if e.Type == "status" {
			value := strings.ToLower(fmt.Sprint(e.Payload))
			if strings.Contains(value, "approval") {
				task.Status = "Chờ bạn cấp quyền"
			} else if strings.Contains(value, "question") {
				task.Status = "Chờ bạn trả lời"
			}
			if value == "success" || value == "failed" || value == "cancelled" {
				task.Status = ""
			}
		}
		q.Tasks[e.SessionID] = task
	case "answer":
		q.Revision++
		raw, _ := json.Marshal(e.Payload)
		var answer struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &answer)
		if answer.Text != "" {
			q.Views[e.SessionID] = notch.Snippet(answer.Text)
			if q.Session == e.SessionID && !q.Suppressed {
				q.Text = q.Views[e.SessionID]
			}
		}
	case "ask_question", "approval_required":
		raw, _ := json.Marshal(e.Payload)
		var in struct {
			RequestID  string   `json:"requestId"`
			QuestionID string   `json:"questionId"`
			Question   string   `json:"question"`
			Options    []string `json:"options"`
			Reason     string   `json:"reason"`
			Tool       string   `json:"toolName"`
			Args       any      `json:"arguments"`
		}
		_ = json.Unmarshal(raw, &in)
		text := in.Question
		if e.Type == "approval_required" {
			text = in.Reason
			if text == "" {
				text = "Cho phép sử dụng " + in.Tool + "?"
			}
		}
		kind := "question"
		if e.Type == "approval_required" {
			kind = "approval"
		} else {
			in.RequestID = in.QuestionID
		}
		args := ""
		if in.Args != nil {
			data, _ := json.MarshalIndent(in.Args, "", "  ")
			args = string(data)
			if len(args) > 2200 {
				args = args[:2200] + "…"
			}
		}
		key := e.SessionID + ":" + kind + ":" + in.RequestID + ":" + text
		q.Prompts[key] = &notch.Prompt{Session: e.SessionID, ID: in.RequestID, Kind: kind, Text: text, Tool: in.Tool, Options: in.Options, Args: args}
		q.Suppressed = false
		if q.Pending == nil {
			q.Pending = q.Prompts[key]
			q.PromptKey = key
		}
	case "question_resolved", "approval_resolved":
		raw, _ := json.Marshal(e.Payload)
		var resolved struct {
			ID         string `json:"requestId"`
			QuestionID string `json:"questionId"`
		}
		_ = json.Unmarshal(raw, &resolved)
		for key, p := range q.Prompts {
			if p.Session == e.SessionID && ((e.Type == "question_resolved" && p.Kind == "question" && (resolved.QuestionID == "" || p.ID == resolved.QuestionID)) || (e.Type == "approval_resolved" && p.Kind == "approval" && (resolved.ID == "" || resolved.ID == p.ID))) {
				delete(q.Prompts, key)
				delete(q.Dismissed, key)
			}
		}
		q.Pending = nil
		q.PromptKey = ""
		for key, p := range q.Prompts {
			q.Pending = p
			q.PromptKey = key
			break
		}
	default:
		changed = false
	}
	if task, ok := q.Tasks[e.SessionID]; ok && task.Running && task.Status != "" && q.Session == e.SessionID && !q.Suppressed && e.Type != "answer" {
		q.Text = task.Status
	}
	if len(q.Tasks) > 64 {
		for id, t := range q.Tasks {
			if !t.Running {
				delete(q.Tasks, id)
			}
		}
	}
	q.focusPromptLocked()
	q.TrimViewsLocked()
	q.Mu.Unlock()
	if changed {
		q.Notify()
	}
}
