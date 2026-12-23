// ============================================================================
// TỆP: internal/storage/sqlite/operations.go
// MỤC ĐÍCH: Các thao tác SQLite chính: phiên, tin nhắn, tìm kiếm phiên, thống kê dùng model, lịch cron, automation, Multi-AI.
// LIÊN KẾT: Phương thức của *DB, được app.go, agent và terminal cron dùng; làm việc với termTool.CronSchedule và bảng trong schema.go.
// ============================================================================

package sqlite

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	termTool "ttgide/internal/capabilities/tools/terminal"
)

// SessionRecord đại diện cho phiên hội thoại lưu trong SQLite
// [SessionRecord] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) record (internal/storage/sqlite/operations.go).
type SessionRecord struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	WorkspacePath string    `json:"workspacePath"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// MessageRecord đại diện cho một tin nhắn
// [MessageRecord] Cấu trúc dữ liệu (struct) biểu diễn tin nhắn hội thoại record (internal/storage/sqlite/operations.go).
type MessageRecord struct {
	ID            string    `json:"id"`
	SessionID     string    `json:"sessionId"`
	Sender        string    `json:"sender"`
	Content       string    `json:"content"`
	ToolCallsJSON string    `json:"toolCallsJson"`
	Timestamp     time.Time `json:"timestamp"`
}

// AutomationRecord đại diện cho luồng tự động hóa
// [AutomationRecord] Cấu trúc dữ liệu (struct) biểu diễn automation record (internal/storage/sqlite/operations.go).
type AutomationRecord struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	TriggerType string    `json:"triggerType"`
	ActionType  string    `json:"actionType"`
	ConfigJSON  string    `json:"configJson"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"createdAt"`
}

// MultiAIRunRecord đại diện cho phiên chạy Multi-AI
// [MultiAIRunRecord] Cấu trúc dữ liệu (struct) biểu diễn multi ai run record (internal/storage/sqlite/operations.go).
type MultiAIRunRecord struct {
	ID          string    `json:"id"`
	Prompt      string    `json:"prompt"`
	Strategy    string    `json:"strategy"`
	NodesJSON   string    `json:"nodesJson"`
	ResultsJSON string    `json:"resultsJson"`
	Synthesis   string    `json:"synthesis"`
	CreatedAt   time.Time `json:"createdAt"`
}

// [ModelUsageSummary] Cấu trúc dữ liệu (struct) biểu diễn Model AI thống kê mức sử dụng summary (internal/storage/sqlite/operations.go).
type ModelUsageSummary struct {
	Provider         string `json:"provider"`
	Model            string `json:"model"`
	Requests         int    `json:"requests"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	TotalTokens      int64  `json:"totalTokens"`
	RateLimitsJSON   string `json:"rateLimitsJson,omitempty"`
}

// [SessionSearchRecord] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) search record (internal/storage/sqlite/operations.go).
type SessionSearchRecord struct {
	SessionID string `json:"sessionId"`
	MessageID string `json:"messageId"`
	Title     string `json:"title"`
	Sender    string `json:"sender"`
	Snippet   string `json:"snippet"`
	Timestamp string `json:"timestamp"`
}

// [RecentSessionRecord] Cấu trúc dữ liệu (struct) biểu diễn recent phiên hội thoại (Session) record (internal/storage/sqlite/operations.go).
type RecentSessionRecord struct {
	SessionID string `json:"sessionId"`
	Title     string `json:"title"`
	Snippet   string `json:"snippet"`
	Timestamp string `json:"timestamp"`
}

// [DB.SearchSessions] Tác dụng: Tìm kiếm và truy vấn danh sách phiên hội thoại | Gọi tới: d.SearchSessionsFiltered.
func (d *DB) SearchSessions(workspace, query string, limit int) ([]SessionSearchRecord, error) {
	return d.SearchSessionsFiltered(workspace, query, limit, "")
}

// [DB.SearchSessionsFiltered] Tác dụng: Tìm kiếm và truy vấn danh sách phiên hội thoại filtered | Gọi tới: d.SearchSessionsWithFilters.
func (d *DB) SearchSessionsFiltered(workspace, query string, limit int, roleFilter string, excludeSessionIDs ...string) ([]SessionSearchRecord, error) {
	return d.SearchSessionsWithFilters(workspace, query, limit, SessionSearchFilters{RoleFilter: roleFilter, ExcludeSessionIDs: excludeSessionIDs})
}

// [SessionSearchFilters] Cấu trúc dữ liệu (struct) biểu diễn phiên hội thoại (Session) search filters (internal/storage/sqlite/operations.go).
type SessionSearchFilters struct {
	RoleFilter        string
	Sort              string
	After             *time.Time
	Before            *time.Time
	CurrentSessionID  string
	ExcludeSessionIDs []string
}

// [DB.SearchSessionsWithFilters] Tác dụng: Tìm kiếm và truy vấn danh sách phiên hội thoại with filters | Gọi tới: placeholders, Format, UTC, normalizedSessionRoles, Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) SearchSessionsWithFilters(workspace, query string, limit int, filters SessionSearchFilters) ([]SessionSearchRecord, error) {
	match := strings.TrimSpace(query)
	if match == "" {
		return nil, fmt.Errorf("search query is empty")
	}
	if len(match) > 1024 {
		return nil, fmt.Errorf("search query exceeds the 1 KiB limit")
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	querySQL := ""
	args := make([]any, 0, 4+len(filters.ExcludeSessionIDs))
	lineageIDs := append([]string(nil), filters.ExcludeSessionIDs...)
	if filters.CurrentSessionID != "" {
		lineageIDs = append(lineageIDs, filters.CurrentSessionID)
	}
	if len(lineageIDs) > 21 {
		lineageIDs = lineageIDs[:21]
	}
	if len(lineageIDs) > 0 {
		querySQL = `WITH RECURSIVE ancestors(session_id) AS (
			SELECT id FROM sessions WHERE id IN (` + placeholders(len(lineageIDs)) + `)
			UNION
			SELECT s.parent_session_id FROM sessions s JOIN ancestors a ON s.id=a.session_id WHERE s.parent_session_id<>''
		), excluded(session_id) AS (
			SELECT session_id FROM ancestors
			UNION
			SELECT s.id FROM sessions s JOIN excluded e ON s.parent_session_id=e.session_id
		), ranked AS (`
		for _, id := range lineageIDs {
			args = append(args, id)
		}
	} else {
		querySQL = `WITH ranked AS (`
	}
	querySQL += `
		SELECT s.id AS session_id, m.id AS message_id, m.rowid AS message_rowid, s.title, s.created_at, m.sender, m.timestamp,
			rank AS score, ROW_NUMBER() OVER (PARTITION BY s.id ORDER BY rank, m.rowid) AS session_rank
		FROM messages_fts JOIN messages m ON m.rowid=messages_fts.rowid
		JOIN sessions s ON s.id=m.session_id
		WHERE messages_fts MATCH ? AND s.workspace_path=?`
	args = append(args, match, workspace)
	if len(lineageIDs) > 0 {
		querySQL += " AND s.id NOT IN (SELECT session_id FROM excluded)"
	}
	if filters.After != nil {
		querySQL += " AND julianday(s.created_at)>=julianday(?)"
		args = append(args, filters.After.UTC().Format("2006-01-02 15:04:05"))
	}
	if filters.Before != nil {
		querySQL += " AND julianday(s.created_at)<julianday(?)"
		args = append(args, filters.Before.UTC().Format("2006-01-02 15:04:05"))
	}
	if strings.TrimSpace(filters.RoleFilter) == "" {
		filters.RoleFilter = "user,assistant"
	}
	roles := normalizedSessionRoles(filters.RoleFilter)
	if len(roles) > 0 {
		querySQL += " AND lower(m.sender) IN (" + placeholders(len(roles)) + ")"
		for _, role := range roles {
			args = append(args, role)
		}
	} else {
		querySQL += " AND 0"
	}
	if len(filters.ExcludeSessionIDs) > 20 {
		filters.ExcludeSessionIDs = filters.ExcludeSessionIDs[:20]
	}
	if len(filters.ExcludeSessionIDs) > 0 {
		querySQL += " AND s.id NOT IN (" + placeholders(len(filters.ExcludeSessionIDs)) + ")"
		for _, id := range filters.ExcludeSessionIDs {
			args = append(args, id)
		}
	}
	querySQL += `)
		SELECT ranked.session_id, ranked.message_id, ranked.title, ranked.sender,
			snippet(messages_fts, 2, '[', ']', '…', 16), ranked.timestamp
		FROM ranked JOIN messages_fts ON messages_fts.rowid=ranked.message_rowid
		WHERE ranked.session_rank=1 ORDER BY `
	switch strings.ToLower(strings.TrimSpace(filters.Sort)) {
	case "newest":
		querySQL += "julianday(ranked.created_at) DESC, ranked.score, ranked.session_id"
	case "oldest":
		querySQL += "julianday(ranked.created_at) ASC, ranked.score, ranked.session_id"
	default:
		querySQL += "ranked.score, ranked.session_id"
	}
	querySQL += " LIMIT ?"
	args = append(args, limit)
	rows, err := d.conn.Query(querySQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []SessionSearchRecord
	for rows.Next() {
		var row SessionSearchRecord
		if err := rows.Scan(&row.SessionID, &row.MessageID, &row.Title, &row.Sender, &row.Snippet, &row.Timestamp); err != nil {
			return nil, err
		}
		records = append(records, row)
	}
	return records, rows.Err()
}

// [DB.BrowseRecentSessions] Tác dụng: Xử lý nghiệp vụ browse recent danh sách phiên hội thoại | Gọi tới: placeholders, Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) BrowseRecentSessions(workspace string, limit int, excludeSessionIDs ...string) ([]RecentSessionRecord, error) {
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	query := `SELECT s.id, s.title,
		COALESCE(CASE WHEN instr(m.content, '[IMAGE_BASE64:')>0
			THEN substr(m.content, 1, min(4000, instr(m.content, '[IMAGE_BASE64:')-1)) || '[image attachment omitted]'
			ELSE substr(m.content, 1, 4000) END, ''), COALESCE(m.timestamp, s.updated_at)
		FROM sessions s LEFT JOIN messages m ON m.rowid=(SELECT rowid FROM messages WHERE session_id=s.id ORDER BY rowid DESC LIMIT 1)
		WHERE s.workspace_path=?`
	args := []any{workspace}
	if len(excludeSessionIDs) > 20 {
		excludeSessionIDs = excludeSessionIDs[:20]
	}
	if len(excludeSessionIDs) > 0 {
		query += " AND s.id NOT IN (" + placeholders(len(excludeSessionIDs)) + ")"
		for _, id := range excludeSessionIDs {
			args = append(args, id)
		}
	}
	query += ` ORDER BY s.updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RecentSessionRecord
	for rows.Next() {
		var item RecentSessionRecord
		if err := rows.Scan(&item.SessionID, &item.Title, &item.Snippet, &item.Timestamp); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ReadSessionMessages returns a bounded page from a session owned by workspace.
// An anchor centers the page; without one it returns the latest messages.
// [DB.ReadSessionMessages] Tác dụng: Đọc dữ liệu phiên hội thoại (Session) danh sách tin nhắn | Gọi tới: Scan, QueryRow, maxInt, Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) ReadSessionMessages(workspace, sessionID, anchorID string, window int) ([]MessageRecord, int, error) {
	if window < 1 || window > 20 {
		window = 5
	}
	var exists int
	if err := d.conn.QueryRow(`SELECT COUNT(*) FROM sessions WHERE id=? AND workspace_path=?`, sessionID, workspace).Scan(&exists); err != nil {
		return nil, 0, err
	}
	if exists == 0 {
		return nil, 0, fmt.Errorf("session %q was not found in this workspace", sessionID)
	}
	var total int
	if err := d.conn.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_id=?`, sessionID).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := window*2+1, maxInt(0, total-(window*2+1))
	if anchorID != "" {
		var anchorRow int64
		if err := d.conn.QueryRow(`SELECT rowid FROM messages WHERE session_id=? AND id=?`, sessionID, anchorID).Scan(&anchorRow); err != nil {
			return nil, total, fmt.Errorf("message %q was not found in session %q", anchorID, sessionID)
		}
		if err := d.conn.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_id=? AND rowid<?`, sessionID, anchorRow).Scan(&offset); err != nil {
			return nil, total, err
		}
		offset = maxInt(0, offset-window)
	}
	rows, err := d.conn.Query(`SELECT m.id, m.session_id, m.sender,
		CASE WHEN instr(m.content, '[IMAGE_BASE64:')>0
			THEN substr(m.content, 1, min(4000, instr(m.content, '[IMAGE_BASE64:')-1)) || '[image attachment omitted]'
			ELSE substr(m.content, 1, 4000) END, m.tool_calls_json, m.timestamp
		FROM messages m JOIN sessions s ON s.id=m.session_id
		WHERE s.workspace_path=? AND m.session_id=? ORDER BY m.rowid LIMIT ? OFFSET ?`, workspace, sessionID, limit, offset)
	if err != nil {
		return nil, total, err
	}
	defer rows.Close()
	var messages []MessageRecord
	for rows.Next() {
		var message MessageRecord
		var toolJSON sql.NullString
		if err := rows.Scan(&message.ID, &message.SessionID, &message.Sender, &message.Content, &toolJSON, &message.Timestamp); err != nil {
			return nil, total, err
		}
		if toolJSON.Valid {
			message.ToolCallsJSON = toolJSON.String
		}
		messages = append(messages, message)
	}
	return messages, total, rows.Err()
}

// [normalizedSessionRoles] Tác dụng: Xử lý nghiệp vụ normalized phiên hội thoại (Session) roles | Tệp: internal/storage/sqlite/operations.go.
func normalizedSessionRoles(raw string) []string {
	var roles []string
	for _, value := range strings.Split(raw, ",") {
		role := strings.ToLower(strings.TrimSpace(value))
		switch role {
		case "assistant":
			roles = append(roles, "assistant", "agent")
		case "user", "tool", "system":
			roles = append(roles, role)
		}
	}
	return roles
}

// [placeholders] Tác dụng: Xử lý nghiệp vụ placeholders | Tệp: internal/storage/sqlite/operations.go.
func placeholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

// [maxInt] Tác dụng: Xử lý nghiệp vụ max int | Tệp: internal/storage/sqlite/operations.go.
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// [DB.RecordModelUsage] Tác dụng: Ghi nhận lịch sử / số liệu Model AI thống kê mức sử dụng | Gọi tới: Exec.
func (d *DB) RecordModelUsage(sessionID, provider, model string, promptTokens, completionTokens, totalTokens int) error {
	return d.RecordModelUsageDetailed(sessionID, "", "", "", "", provider, model, promptTokens, completionTokens, totalTokens)
}

// RecordModelUsageDetailed persists a single model HTTP usage row with full wire correlation
// metadata (root_task_id, caller_role, correlation_id, provider_response_id) so SQLite totals
// reconcile 1-to-1 with ai_traffic.log across assistant, subagent, and background_review calls.
func (d *DB) RecordModelUsageDetailed(sessionID, rootTaskID, callerRole, correlationID, providerResponseID, provider, model string, promptTokens, completionTokens, totalTokens int) error {
	_, err := d.conn.Exec(`INSERT INTO model_usage (session_id, root_task_id, caller_role, correlation_id, provider_response_id, provider, model, prompt_tokens, completion_tokens, total_tokens)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sessionID, rootTaskID, callerRole, correlationID, providerResponseID, provider, model, promptTokens, completionTokens, totalTokens)
	return err
}

// [DB.RecordModelRateLimits] Tác dụng: Ghi nhận lịch sử / số liệu Model AI hạn mức (Rate Limit) limits | Gọi tới: Exec, capturedAt.UTC.
func (d *DB) RecordModelRateLimits(provider, model, stateJSON string, capturedAt time.Time) error {
	_, err := d.conn.Exec(`INSERT INTO model_rate_limits(provider, model, state_json, captured_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(provider, model) DO UPDATE SET state_json=excluded.state_json, captured_at=excluded.captured_at
		WHERE excluded.captured_at >= model_rate_limits.captured_at`, provider, model, stateJSON, capturedAt.UTC())
	return err
}

// [DB.GetDailyModelUsage] Tác dụng: Lấy thông tin / trạng thái của daily Model AI thống kê mức sử dụng | Gọi tới: Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) GetDailyModelUsage() ([]ModelUsageSummary, error) {
	rows, err := d.conn.Query(`SELECT usage.provider, usage.model, COUNT(*), SUM(usage.prompt_tokens), SUM(usage.completion_tokens), SUM(usage.total_tokens), COALESCE(limits.state_json, '')
		FROM model_usage AS usage LEFT JOIN model_rate_limits AS limits ON limits.provider=usage.provider AND limits.model=usage.model
		WHERE date(usage.created_at, 'localtime') = date('now', 'localtime')
		GROUP BY usage.provider, usage.model ORDER BY SUM(usage.total_tokens) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var usage []ModelUsageSummary
	for rows.Next() {
		var item ModelUsageSummary
		if err := rows.Scan(&item.Provider, &item.Model, &item.Requests, &item.PromptTokens, &item.CompletionTokens, &item.TotalTokens, &item.RateLimitsJSON); err != nil {
			return nil, err
		}
		usage = append(usage, item)
	}
	return usage, rows.Err()
}

// [DB.GetAllTimeModelUsage] Tác dụng: Lấy thông tin / trạng thái của all time Model AI thống kê mức sử dụng | Gọi tới: Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) GetAllTimeModelUsage() ([]ModelUsageSummary, error) {
	rows, err := d.conn.Query(`SELECT usage.provider, usage.model, COUNT(*), SUM(usage.prompt_tokens), SUM(usage.completion_tokens), SUM(usage.total_tokens), ''
		FROM model_usage AS usage
		GROUP BY usage.provider, usage.model ORDER BY SUM(usage.total_tokens) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var usage []ModelUsageSummary
	for rows.Next() {
		var item ModelUsageSummary
		if err := rows.Scan(&item.Provider, &item.Model, &item.Requests, &item.PromptTokens, &item.CompletionTokens, &item.TotalTokens, &item.RateLimitsJSON); err != nil {
			return nil, err
		}
		usage = append(usage, item)
	}
	return usage, rows.Err()
}

// SessionRoleUsageSummary captures read-only per-role token and model telemetry for one session.
type SessionRoleUsageSummary struct {
	CallerRole       string
	Provider         string
	Model            string
	Requests         int
	PromptTokens     int64
	CompletionTokens int64
	TotalTokens      int64
}

// GetSessionModelUsageByRole returns read-only aggregated model usage strictly scoped to sessionID.
func (d *DB) GetSessionModelUsageByRole(sessionID string) ([]SessionRoleUsageSummary, error) {
	rows, err := d.conn.Query(`SELECT COALESCE(NULLIF(caller_role, ''), 'assistant'), provider, model, COUNT(*), COALESCE(SUM(prompt_tokens), 0), COALESCE(SUM(completion_tokens), 0), COALESCE(SUM(total_tokens), 0)
		FROM model_usage
		WHERE session_id = ? OR root_task_id = ?
		GROUP BY COALESCE(NULLIF(caller_role, ''), 'assistant'), provider, model
		ORDER BY SUM(total_tokens) DESC`, sessionID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRoleUsageSummary
	for rows.Next() {
		var item SessionRoleUsageSummary
		if err := rows.Scan(&item.CallerRole, &item.Provider, &item.Model, &item.Requests, &item.PromptTokens, &item.CompletionTokens, &item.TotalTokens); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
func (d *DB) SaveCronSchedule(job termTool.CronSchedule) error {
	if job.Timezone == "" {
		job.Timezone = "Local"
	}
	if job.DeliveryTarget == "" {
		job.DeliveryTarget = "session"
	}
	skillNames, err := json.Marshal(job.SkillNames)
	if err != nil {
		return err
	}
	contextFrom, err := json.Marshal(job.ContextFrom)
	if err != nil {
		return err
	}
	instructionFiles, err := json.Marshal(job.InstructionFiles)
	if err != nil {
		return err
	}
	_, err = d.conn.Exec(`INSERT INTO cron_schedules (id, name, expression, timezone, delivery_target, delivery_path, prompt, script_path, no_agent, model_config_id, skill_names_json, context_from_json, working_directory, instruction_files_json, webhook_token, session_id, workspace_path, next_run, claimed_run, repeat_count, repeat_completed, one_shot, enabled)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, expression=excluded.expression, timezone=excluded.timezone,
		delivery_target=excluded.delivery_target, delivery_path=excluded.delivery_path, prompt=excluded.prompt,
		script_path=excluded.script_path, no_agent=excluded.no_agent, model_config_id=excluded.model_config_id, skill_names_json=excluded.skill_names_json, context_from_json=excluded.context_from_json, working_directory=excluded.working_directory, instruction_files_json=excluded.instruction_files_json, webhook_token=excluded.webhook_token, session_id=excluded.session_id, workspace_path=excluded.workspace_path, next_run=excluded.next_run, claimed_run=0,
		repeat_count=excluded.repeat_count, repeat_completed=excluded.repeat_completed, one_shot=excluded.one_shot, enabled=excluded.enabled`,
		job.ID, job.Name, job.Expression, job.Timezone, job.DeliveryTarget, job.DeliveryPath, job.Prompt, job.ScriptPath, job.NoAgent, job.ModelConfigID, string(skillNames), string(contextFrom), job.WorkingDirectory, string(instructionFiles), job.WebhookToken, job.SessionID, job.WorkspacePath, job.NextRun.UnixNano(), job.RepeatCount, job.RepeatCompleted, job.OneShot, job.Enabled)
	return err
}

// [DB.ClaimDueCronSchedules] Tác dụng: Xử lý nghiệp vụ claim due lịch hẹn tự động (Cron) danh sách lịch hẹn | Gọi tới: d.ClaimDueCronSchedulesForWorkspace.
func (d *DB) ClaimDueCronSchedules(now time.Time) ([]termTool.CronSchedule, error) {
	return d.ClaimDueCronSchedulesForWorkspace(now, "")
}

// [DB.ClaimDueCronSchedulesForWorkspace] Tác dụng: Xử lý nghiệp vụ claim due lịch hẹn tự động (Cron) danh sách lịch hẹn for không gian làm việc (Workspace) | Gọi tới: Begin, tx.Rollback, now.UnixNano, tx.Query, rows.Next, rows.Scan, rows.Close, json.Unmarshal, termTool.CronLocation, In, rows.Err, IsZero, After, tx.Exec, termTool.NextCronTimeInLocation, rand.Read, hex.EncodeToString, restore.IsZero, restore.UnixNano, UnixNano, nextRun.UnixNano, result.RowsAffected, tx.Commit.
func (d *DB) ClaimDueCronSchedulesForWorkspace(now time.Time, workspace string) ([]termTool.CronSchedule, error) {
	tx, err := d.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	query := `SELECT id, name, expression, timezone, delivery_target, delivery_path, prompt, script_path, no_agent, model_config_id, skill_names_json, context_from_json, working_directory, instruction_files_json, webhook_token, fire_slot, session_id, workspace_path, next_run, claimed_run, retry_at, lease_until, last_run, last_error, failure_count, repeat_count, repeat_completed, one_shot, enabled
		FROM cron_schedules WHERE enabled=1 AND (repeat_count=0 OR repeat_completed<repeat_count OR claimed_run>0) AND ((lease_until=0 AND (next_run<=? OR (retry_at>0 AND retry_at<=?))) OR (lease_until>0 AND lease_until<=?))`
	args := []any{now.UnixNano(), now.UnixNano(), now.UnixNano()}
	if workspace != "" {
		query += ` AND workspace_path=?`
		args = append(args, workspace)
	}
	query += ` ORDER BY next_run`
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	var due []termTool.CronSchedule
	for rows.Next() {
		var job termTool.CronSchedule
		var next, claimedRun, retryAt, leaseUntil, lastRun int64
		var fireSlot int64
		var skillNamesJSON, contextFromJSON, instructionFilesJSON string
		if err := rows.Scan(&job.ID, &job.Name, &job.Expression, &job.Timezone, &job.DeliveryTarget, &job.DeliveryPath, &job.Prompt, &job.ScriptPath, &job.NoAgent, &job.ModelConfigID, &skillNamesJSON, &contextFromJSON, &job.WorkingDirectory, &instructionFilesJSON, &job.WebhookToken, &fireSlot, &job.SessionID, &job.WorkspacePath, &next, &claimedRun, &retryAt, &leaseUntil, &lastRun, &job.LastError, &job.FailureCount, &job.RepeatCount, &job.RepeatCompleted, &job.OneShot, &job.Enabled); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(skillNamesJSON), &job.SkillNames); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode cron skill names: %w", err)
		}
		if err := json.Unmarshal([]byte(contextFromJSON), &job.ContextFrom); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode cron context sources: %w", err)
		}
		if err := json.Unmarshal([]byte(instructionFilesJSON), &job.InstructionFiles); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode cron instruction files: %w", err)
		}
		location, err := termTool.CronLocation(job.Timezone)
		if err != nil {
			rows.Close()
			return nil, err
		}
		job.NextRun = time.Unix(0, next).In(location)
		if fireSlot > 0 {
			// A pending extra fire: the scheduled slot it must restore.
			job.FireSlot = time.Unix(0, fireSlot).In(location)
		}
		if claimedRun > 0 {
			job.OccurrenceAt = time.Unix(0, claimedRun).In(location)
		}
		if retryAt > 0 {
			job.RetryAt = time.Unix(0, retryAt).In(location)
		}
		if leaseUntil > 0 {
			job.LeaseUntil = time.Unix(0, leaseUntil).In(location)
		}
		if lastRun > 0 {
			job.LastRun = time.Unix(0, lastRun).In(location)
		}
		due = append(due, job)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range due {
		if !due[i].LeaseUntil.IsZero() && !due[i].LeaseUntil.After(now) {
			due[i].FailureCount++
			due[i].LastError = "[RECOVERY_HALT:UNKNOWN_OUTCOME] previous cron lease expired without a durable outcome; manual reconciliation required"
			// Claiming a lease is not proof of no effect. Never reclaim an
			// occurrence whose previous owner may already have mutated the world.
			if _, err := tx.Exec(`UPDATE cron_schedules SET enabled=0, lease_until=0, lease_token='', failure_count=?, last_error=? WHERE id=? AND enabled=1`, due[i].FailureCount, due[i].LastError, due[i].ID); err != nil {
				return nil, err
			}
			due[i].ID = ""
			continue
		}
		location, err := termTool.CronLocation(due[i].Timezone)
		if err != nil {
			return nil, err
		}
		nextRun := due[i].NextRun
		if !due[i].OneShot {
			nextRun, err = termTool.NextCronTimeInLocation(due[i].Expression, now, location)
			if err != nil {
				return nil, err
			}
		}
		// Extra fire (a run-now or a webhook trigger): the pending scheduled
		// occurrence in fire_slot must survive, and repeat_completed must not
		// move, or a one-shot / repeat:N job would lose a real run.
		extraFire := !due[i].FireSlot.IsZero()
		var tokenBytes [16]byte
		if _, err := rand.Read(tokenBytes[:]); err != nil {
			return nil, fmt.Errorf("create cron lease token: %w", err)
		}
		due[i].LeaseToken = hex.EncodeToString(tokenBytes[:])
		newOccurrence := due[i].OccurrenceAt.IsZero()
		if newOccurrence {
			due[i].OccurrenceAt = due[i].NextRun
		}
		var updateSQL string
		var updateArgs []any
		if extraFire {
			// Put next_run back on the saved scheduled slot in the same write
			// that claims, so a crash cannot leave the job due forever. The
			// repeat budget was never touched.
			restore := due[i].FireSlot
			if restore.IsZero() {
				restore = nextRun
			}
			updateSQL = `UPDATE cron_schedules SET next_run=?, claimed_run=?, retry_at=0, lease_until=?, lease_token=?, failure_count=?, last_error=? WHERE id=? AND enabled=1 AND ((lease_until=0 AND (next_run<=? OR (retry_at>0 AND retry_at<=?))) OR (lease_until>0 AND lease_until<=?))`
			updateArgs = []any{restore.UnixNano(), due[i].OccurrenceAt.UnixNano(), now.Add(time.Minute).UnixNano(), due[i].LeaseToken, due[i].FailureCount, due[i].LastError, due[i].ID, now.UnixNano(), now.UnixNano(), now.UnixNano()}
		} else {
			updateSQL = `UPDATE cron_schedules SET next_run=?, claimed_run=?, repeat_completed=repeat_completed+CASE WHEN claimed_run=0 AND repeat_count>0 THEN 1 ELSE 0 END, retry_at=0, lease_until=?, lease_token=?, failure_count=?, last_error=? WHERE id=? AND enabled=1 AND ((lease_until=0 AND (next_run<=? OR (retry_at>0 AND retry_at<=?))) OR (lease_until>0 AND lease_until<=?))`
			updateArgs = []any{nextRun.UnixNano(), due[i].OccurrenceAt.UnixNano(), now.Add(time.Minute).UnixNano(), due[i].LeaseToken, due[i].FailureCount, due[i].LastError, due[i].ID, now.UnixNano(), now.UnixNano(), now.UnixNano()}
		}
		result, err := tx.Exec(updateSQL, updateArgs...)
		if err != nil {
			return nil, err
		}
		changed, _ := result.RowsAffected()
		if changed == 0 {
			due[i].ID = ""
		} else {
			due[i].LeaseUntil = now.Add(time.Minute).In(location)
			if newOccurrence && !extraFire && due[i].RepeatCount > 0 {
				due[i].RepeatCompleted++
			}
			due[i].ExtraFire = extraFire
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	claimed := due[:0]
	for _, job := range due {
		if job.ID != "" {
			claimed = append(claimed, job)
		}
	}
	return claimed, nil
}

// [DB.ListCronSchedules] Tác dụng: Liệt kê danh sách lịch hẹn tự động (Cron) danh sách lịch hẹn | Gọi tới: Query, rows.Close, rows.Next, rows.Scan, json.Unmarshal, termTool.CronLocation, In, rows.Err.
func (d *DB) ListCronSchedules() ([]termTool.CronSchedule, error) {
	rows, err := d.conn.Query(`SELECT id, name, expression, timezone, delivery_target, delivery_path, prompt, script_path, no_agent, model_config_id, skill_names_json, context_from_json, working_directory, instruction_files_json, webhook_token, fire_slot, session_id, workspace_path, next_run, claimed_run, retry_at, lease_until, last_run, last_error, failure_count, repeat_count, repeat_completed, one_shot, enabled FROM cron_schedules ORDER BY next_run`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []termTool.CronSchedule
	for rows.Next() {
		var job termTool.CronSchedule
		var next, claimedRun, retryAt, leaseUntil, lastRun int64
		var fireSlot int64
		var skillNamesJSON, contextFromJSON, instructionFilesJSON string
		if err := rows.Scan(&job.ID, &job.Name, &job.Expression, &job.Timezone, &job.DeliveryTarget, &job.DeliveryPath, &job.Prompt, &job.ScriptPath, &job.NoAgent, &job.ModelConfigID, &skillNamesJSON, &contextFromJSON, &job.WorkingDirectory, &instructionFilesJSON, &job.WebhookToken, &fireSlot, &job.SessionID, &job.WorkspacePath, &next, &claimedRun, &retryAt, &leaseUntil, &lastRun, &job.LastError, &job.FailureCount, &job.RepeatCount, &job.RepeatCompleted, &job.OneShot, &job.Enabled); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(skillNamesJSON), &job.SkillNames); err != nil {
			return nil, fmt.Errorf("decode cron skill names: %w", err)
		}
		if err := json.Unmarshal([]byte(contextFromJSON), &job.ContextFrom); err != nil {
			return nil, fmt.Errorf("decode cron context sources: %w", err)
		}
		if err := json.Unmarshal([]byte(instructionFilesJSON), &job.InstructionFiles); err != nil {
			return nil, fmt.Errorf("decode cron instruction files: %w", err)
		}
		location, err := termTool.CronLocation(job.Timezone)
		if err != nil {
			return nil, err
		}
		job.NextRun = time.Unix(0, next).In(location)
		if fireSlot > 0 {
			// A pending extra fire: the scheduled slot it must restore.
			job.FireSlot = time.Unix(0, fireSlot).In(location)
		}
		if claimedRun > 0 {
			job.OccurrenceAt = time.Unix(0, claimedRun).In(location)
		}
		if retryAt > 0 {
			job.RetryAt = time.Unix(0, retryAt).In(location)
		}
		if leaseUntil > 0 {
			job.LeaseUntil = time.Unix(0, leaseUntil).In(location)
		}
		if lastRun > 0 {
			job.LastRun = time.Unix(0, lastRun).In(location)
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// [DB.DeleteCronSchedule] Tác dụng: Xóa dữ liệu lịch hẹn tự động (Cron) lịch trình hẹn giờ | Gọi tới: Exec.
func (d *DB) DeleteCronSchedule(id string) error {
	_, err := d.conn.Exec(`DELETE FROM cron_schedules WHERE id=?`, id)
	return err
}

// [DB.SetCronScheduleEnabled] Tác dụng: Thiết lập cấu hình / giá trị cho lịch hẹn tự động (Cron) lịch trình hẹn giờ enabled | Gọi tới: Exec, result.RowsAffected.
func (d *DB) SetCronScheduleEnabled(id string, enabled bool) error {
	result, err := d.conn.Exec(`UPDATE cron_schedules SET enabled=?, failure_count=CASE WHEN ?=1 THEN 0 ELSE failure_count END, last_error=CASE WHEN ?=1 THEN '' ELSE last_error END, retry_at=CASE WHEN ?=1 THEN 0 ELSE retry_at END WHERE id=?`, enabled, enabled, enabled, enabled, id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return fmt.Errorf("schedule %q not found", id)
	}
	return err
}

// [DB.UpdateCronSchedule] Tác dụng: Cập nhật lịch hẹn tự động (Cron) lịch trình hẹn giờ | Gọi tới: json.Marshal, Exec, UnixNano, result.RowsAffected.
func (d *DB) UpdateCronSchedule(job termTool.CronSchedule) error {
	if job.Timezone == "" {
		job.Timezone = "Local"
	}
	if job.DeliveryTarget == "" {
		job.DeliveryTarget = "session"
	}
	skillNames, err := json.Marshal(job.SkillNames)
	if err != nil {
		return err
	}
	contextFrom, err := json.Marshal(job.ContextFrom)
	if err != nil {
		return err
	}
	instructionFiles, err := json.Marshal(job.InstructionFiles)
	if err != nil {
		return err
	}
	result, err := d.conn.Exec(`UPDATE cron_schedules SET name=?, expression=?, timezone=?, delivery_target=?, delivery_path=?, prompt=?, script_path=?, no_agent=?, model_config_id=?, skill_names_json=?, context_from_json=?, working_directory=?, instruction_files_json=?, next_run=?, claimed_run=0, repeat_count=?, repeat_completed=?, failure_count=0, last_error='', retry_at=0, enabled=CASE WHEN ?>0 AND ?>=? THEN 0 ELSE enabled END WHERE id=?`,
		job.Name, job.Expression, job.Timezone, job.DeliveryTarget, job.DeliveryPath, job.Prompt, job.ScriptPath, job.NoAgent, job.ModelConfigID, string(skillNames), string(contextFrom), job.WorkingDirectory, string(instructionFiles), job.NextRun.UnixNano(), job.RepeatCount, job.RepeatCompleted, job.RepeatCount, job.RepeatCompleted, job.RepeatCount, job.ID)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return fmt.Errorf("schedule %q not found", job.ID)
	}
	return err
}

// [DB.RecordCronScheduleFailure] Tác dụng: Ghi nhận lịch sử / số liệu lịch hẹn tự động (Cron) lịch trình hẹn giờ failure | Gọi tới: retryAt.IsZero, retryAt.UnixNano, Exec, at.UnixNano, result.RowsAffected.
func (d *DB) RecordCronScheduleFailure(id, leaseToken string, at time.Time, message string, retryAt time.Time) error {
	if leaseToken == "" {
		return fmt.Errorf("schedule %q has no lease token", id)
	}
	if len([]rune(message)) > 4000 {
		message = string([]rune(message)[:4000]) + "..."
	}
	retryValue := int64(0)
	if !retryAt.IsZero() {
		retryValue = retryAt.UnixNano()
	}
	result, err := d.conn.Exec(`UPDATE cron_schedules SET last_run=?, last_error=?, failure_count=failure_count+1, retry_at=?, lease_until=0, lease_token='', fire_slot=0, enabled=CASE WHEN ?=0 THEN 0 ELSE enabled END WHERE id=? AND lease_token=?`,
		at.UnixNano(), message, retryValue, retryValue, id, leaseToken)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return fmt.Errorf("schedule %q lease is no longer owned by this run", id)
	}
	return err
}

// [DB.RecordCronScheduleSuccess] Tác dụng: Ghi nhận lịch sử / số liệu lịch hẹn tự động (Cron) lịch trình hẹn giờ success | Gọi tới: Scan, QueryRow, at.UnixNano, Exec, result.RowsAffected.
func (d *DB) RecordCronScheduleSuccess(id, leaseToken string, at time.Time) error {
	if leaseToken == "" {
		return fmt.Errorf("schedule %q has no lease token", id)
	}
	var oneShot bool
	var fireSlot int64
	if err := d.conn.QueryRow(`SELECT one_shot, fire_slot FROM cron_schedules WHERE id=? AND lease_token=?`, id, leaseToken).Scan(&oneShot, &fireSlot); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("schedule %q lease is no longer owned by this run", id)
		}
		return err
	}
	// An extra fire never consumes the schedule: a one-shot stays queued for
	// its real time, and repeat_completed was not advanced by the claim.
	query := `UPDATE cron_schedules SET last_run=?, claimed_run=0, last_error='', failure_count=0, retry_at=0, lease_until=0, lease_token='', fire_slot=0, enabled=CASE WHEN repeat_count>0 AND repeat_completed>=repeat_count THEN 0 ELSE enabled END WHERE id=? AND lease_token=?`
	args := []any{at.UnixNano(), id, leaseToken}
	if oneShot && fireSlot == 0 {
		query, args = `DELETE FROM cron_schedules WHERE id=? AND lease_token=?`, []any{id, leaseToken}
	}
	result, err := d.conn.Exec(query, args...)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return fmt.Errorf("schedule %q lease is no longer owned by this run", id)
	}
	return err
}

// MarkCronScheduleDue queues an extra run (run-now or webhook trigger) for the
// next scheduler tick. The pending scheduled slot is saved in fire_slot so the
// claim can leave it untouched: an extra fire never spends a repeat run and
// never moves a one-shot's real time. The job is not claimed here; the normal
// claim path keeps the lease, retry and completion rules.
// [DB.MarkCronScheduleDue] Tác dụng: Xử lý nghiệp vụ mark lịch hẹn tự động (Cron) lịch trình hẹn giờ due | Gọi tới: Exec, at.UnixNano, pendingSlot.UnixNano, result.RowsAffected.
func (d *DB) MarkCronScheduleDue(id string, pendingSlot, at time.Time) error {
	result, err := d.conn.Exec(`UPDATE cron_schedules SET next_run=?, fire_slot=CASE WHEN ?=0 THEN fire_slot ELSE ? END, claimed_run=0, retry_at=0 WHERE id=? AND enabled=1 AND lease_until=0`, at.UnixNano(), pendingSlot.UnixNano(), pendingSlot.UnixNano(), id)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return fmt.Errorf("schedule %q is not idle and enabled", id)
	}
	return err
}

// [DB.RenewCronScheduleLease] Tác dụng: Xử lý nghiệp vụ renew lịch hẹn tự động (Cron) lịch trình hẹn giờ lease | Gọi tới: Exec, leaseUntil.UnixNano, result.RowsAffected.
func (d *DB) RenewCronScheduleLease(id, leaseToken string, leaseUntil time.Time) error {
	if leaseToken == "" {
		return fmt.Errorf("schedule %q has no lease token", id)
	}
	result, err := d.conn.Exec(`UPDATE cron_schedules SET lease_until=? WHERE id=? AND enabled=1 AND lease_until>0 AND lease_token=?`, leaseUntil.UnixNano(), id, leaseToken)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed == 0 {
		return fmt.Errorf("schedule %q lease is no longer owned by this run", id)
	}
	return err
}

// SaveSession tạo hoặc cập nhật session
// [DB.SaveSession] Tác dụng: Lưu trữ dữ liệu phiên hội thoại (Session) | Gọi tới: d.SaveSessionWithParent.
func (d *DB) SaveSession(id, title, wsPath string) error {
	return d.SaveSessionWithParent(id, title, wsPath, "")
}

// [DB.GetSessionWorkspacePath] Tác dụng: Lấy thông tin / trạng thái của phiên hội thoại (Session) không gian làm việc (Workspace) đường dẫn tệp | Gọi tới: Scan, QueryRow.
func (d *DB) GetSessionWorkspacePath(id string) (string, error) {
	var workspace string
	err := d.conn.QueryRow(`SELECT workspace_path FROM sessions WHERE id=?`, id).Scan(&workspace)
	return workspace, err
}

// [DB.GetSessionTitle] Tác dụng: Lấy thông tin / trạng thái của phiên hội thoại (Session) title | Gọi tới: Scan, QueryRow.
func (d *DB) GetSessionTitle(id string) (string, error) {
	var title string
	err := d.conn.QueryRow(`SELECT title FROM sessions WHERE id=?`, id).Scan(&title)
	return title, err
}

// ErrCompactionRevisionConflict is returned when a stale CompactionState snapshot attempts
// to overwrite a newer revision in SQLite.
var ErrCompactionRevisionConflict = fmt.Errorf("COMPACTION_REVISION_CONFLICT")

// ErrSessionWorkspaceMismatch is returned when an operation attempts to access or hijack
// a session owned by a different workspace.
var ErrSessionWorkspaceMismatch = fmt.Errorf("SESSION_WORKSPACE_OWNERSHIP_MISMATCH")

// GetSessionCompactionState loads the persisted structured compaction summary JSON
// for a session scoped strictly to its workspace_path.
func (d *DB) GetSessionCompactionState(id, wsPath string) (string, error) {
	raw, _, err := d.GetSessionCompactionStateWithRevision(id, wsPath)
	return raw, err
}

// GetSessionCompactionStateWithRevision loads both the compaction JSON and its monotonic CAS revision.
func (d *DB) GetSessionCompactionStateWithRevision(id, wsPath string) (string, int64, error) {
	var raw string
	var rev int64
	err := d.conn.QueryRow(`SELECT compaction_state_json, compaction_revision FROM sessions WHERE id=? AND workspace_path=?`, id, wsPath).Scan(&raw, &rev)
	if err != nil {
		return "", 0, err
	}
	return raw, rev, nil
}

// SaveSessionCompactionState persists the structured compaction summary JSON atomically
// for a session belonging to wsPath, rejecting workspace ownership mismatches and 0-row updates.
func (d *DB) SaveSessionCompactionState(id, wsPath, stateJSON string) error {
	_, err := d.SaveSessionCompactionStateCAS(id, wsPath, stateJSON, -1)
	return err
}

// SaveSessionCompactionStateCAS persists compaction_state_json using strict workspace ownership
// verification and optimistic compare-and-swap on compaction_revision (when expectedRev >= 0).
func (d *DB) SaveSessionCompactionStateCAS(id, wsPath, stateJSON string, expectedRev int64) (int64, error) {
	if id == "" || wsPath == "" {
		return 0, fmt.Errorf("session id and workspace path are required")
	}
	tx, err := d.conn.Begin()
	if err != nil {
		return 0, err
	}
	var existingWS string
	var existingRev int64
	err = tx.QueryRow(`SELECT workspace_path, compaction_revision FROM sessions WHERE id=?`, id).Scan(&existingWS, &existingRev)
	if err == sql.ErrNoRows {
		if expectedRev > 0 {
			_ = tx.Rollback()
			return 0, fmt.Errorf("%w: session %q does not exist at revision %d", ErrCompactionRevisionConflict, id, expectedRev)
		}
		if _, insErr := tx.Exec(`INSERT INTO sessions (id, title, workspace_path, compaction_state_json, compaction_revision, updated_at)
			VALUES (?, ?, ?, ?, 1, CURRENT_TIMESTAMP)`, id, id, wsPath, stateJSON); insErr != nil {
			_ = tx.Rollback()
			return 0, insErr
		}
		if cErr := tx.Commit(); cErr != nil {
			return 0, cErr
		}
		return 1, nil
	}
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if existingWS != wsPath {
		_ = tx.Rollback()
		return 0, fmt.Errorf("%w: session %q belongs to another workspace", ErrSessionWorkspaceMismatch, id)
	}
	if expectedRev >= 0 && existingRev != expectedRev {
		_ = tx.Rollback()
		return existingRev, fmt.Errorf("%w: expected revision %d, actual %d", ErrCompactionRevisionConflict, expectedRev, existingRev)
	}
	nextRev := existingRev + 1
	res, err := tx.Exec(`UPDATE sessions SET compaction_state_json=?, compaction_revision=?, updated_at=CURRENT_TIMESTAMP
		WHERE id=? AND workspace_path=? AND compaction_revision=?`, stateJSON, nextRev, id, wsPath, existingRev)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	affected, aErr := res.RowsAffected()
	if aErr != nil || affected != 1 {
		_ = tx.Rollback()
		return existingRev, fmt.Errorf("%w: zero rows updated for session %q", ErrCompactionRevisionConflict, id)
	}
	if cErr := tx.Commit(); cErr != nil {
		return 0, cErr
	}
	return nextRev, nil
}

// [DB.SaveSessionWithParent] Tác dụng: Lưu trữ dữ liệu phiên hội thoại (Session) with parent | Gọi tới: Exec.
func (d *DB) SaveSessionWithParent(id, title, wsPath, parentSessionID string) error {
	if id == "" || wsPath == "" {
		return fmt.Errorf("session id and workspace path are required")
	}
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	var existingWS string
	err = tx.QueryRow(`SELECT workspace_path FROM sessions WHERE id=?`, id).Scan(&existingWS)
	if err == nil && existingWS != "" && existingWS != wsPath {
		_ = tx.Rollback()
		return fmt.Errorf("%w: cannot reassign session %q across workspaces", ErrSessionWorkspaceMismatch, id)
	}
	if err != nil && err != sql.ErrNoRows {
		_ = tx.Rollback()
		return err
	}
	if err == sql.ErrNoRows {
		if _, insErr := tx.Exec(`INSERT INTO sessions (id, title, workspace_path, parent_session_id, updated_at)
			VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)`, id, title, wsPath, parentSessionID); insErr != nil {
			_ = tx.Rollback()
			return insErr
		}
	} else {
		res, updErr := tx.Exec(`UPDATE sessions SET title=?,
			parent_session_id = CASE WHEN ?='' THEN parent_session_id ELSE ? END,
			updated_at = CURRENT_TIMESTAMP
			WHERE id=? AND workspace_path=?`, title, parentSessionID, parentSessionID, id, wsPath)
		if updErr != nil {
			_ = tx.Rollback()
			return updErr
		}
		if n, _ := res.RowsAffected(); n != 1 {
			_ = tx.Rollback()
			return fmt.Errorf("%w: session %q update affected 0 rows", ErrSessionWorkspaceMismatch, id)
		}
	}
	return tx.Commit()
}

// ListSessions lấy danh sách session theo workspace
// [DB.ListSessions] Tác dụng: Liệt kê danh sách danh sách phiên hội thoại | Gọi tới: Query, rows.Close, rows.Next, rows.Scan.
func (d *DB) ListSessions(wsPath string) ([]SessionRecord, error) {
	return d.listWorkspaceSessions(wsPath, `s.id NOT GLOB 'tg_chat_*' AND s.id NOT GLOB 'tg_msg_*'`)
}

// ListAssistantSessions includes real Telegram sessions in the current workspace.
func (d *DB) ListAssistantSessions(wsPath string) ([]SessionRecord, error) {
	return d.listWorkspaceSessions(wsPath, `(s.id GLOB 'asst_*' OR s.id GLOB 'cron_asst_*' OR (s.id GLOB 'tg_*' AND s.id NOT GLOB 'tg_msg_*'))`)
}

func (d *DB) listWorkspaceSessions(wsPath, sessionFilter string) ([]SessionRecord, error) {
	query := `SELECT s.id, s.title, s.workspace_path, s.created_at, s.updated_at
		FROM sessions s
		WHERE s.workspace_path = ? AND ` + sessionFilter + `
		AND (s.parent_session_id='' OR EXISTS (
			SELECT 1 FROM ide_delegations d
			WHERE d.child=s.id AND d.workspace=s.workspace_path AND d.parent=s.parent_session_id
		))
		ORDER BY s.updated_at DESC`
	rows, err := d.conn.Query(query, wsPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []SessionRecord
	for rows.Next() {
		var s SessionRecord
		if err := rows.Scan(&s.ID, &s.Title, &s.WorkspacePath, &s.CreatedAt, &s.UpdatedAt); err == nil {
			list = append(list, s)
		}
	}
	return list, nil
}

// ListTelegramSessions lấy danh sách tất cả các phiên chat Telegram
// [DB.ListTelegramSessions] Tác dụng: Liệt kê danh sách cổng kết nối Telegram Bot danh sách phiên hội thoại | Gọi tới: Query, rows.Close, rows.Next, rows.Scan.
func (d *DB) ListTelegramSessions() ([]SessionRecord, error) {
	query := `SELECT id, title, workspace_path, created_at, updated_at
		FROM sessions WHERE id LIKE 'tg_chat_%'
		UNION
		SELECT DISTINCT session_id, '📱 Telegram: ' || session_id, '', MIN(timestamp), MAX(timestamp)
		FROM messages WHERE session_id LIKE 'tg_chat_%' AND session_id NOT IN (SELECT id FROM sessions WHERE id LIKE 'tg_chat_%')
		GROUP BY session_id
		UNION
		SELECT 'tg_chat_' || substr(id, 8, instr(substr(id, 8), '_') - 1), 'Telegram Chat ' || substr(id, 8, instr(substr(id, 8), '_') - 1), '', MIN(created_at), MAX(updated_at)
		FROM sessions WHERE id GLOB 'tg_msg_*' AND ('tg_chat_' || substr(id, 8, instr(substr(id, 8), '_') - 1)) NOT IN (SELECT id FROM sessions WHERE id GLOB 'tg_chat_*') GROUP BY substr(id, 8, instr(substr(id, 8), '_') - 1)
        UNION
        SELECT 'tg_chat_' || substr(id,8,instr(substr(id,8),'_')-1), 'Telegram Chat ' || substr(id,8,instr(substr(id,8),'_')-1), '', MIN(timestamp), MAX(timestamp)
        FROM messages WHERE id GLOB 'tg_msg_*' GROUP BY substr(id,8,instr(substr(id,8),'_')-1)
		ORDER BY updated_at DESC`
	rows, err := d.conn.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []SessionRecord
	seen := map[string]bool{}
	for rows.Next() {
		var s SessionRecord
		if err := rows.Scan(&s.ID, &s.Title, &s.WorkspacePath, &s.CreatedAt, &s.UpdatedAt); err == nil {
			id := strings.SplitN(strings.TrimPrefix(s.ID, "tg_chat_"), "_", 2)[0]
			if seen[id] {
				continue
			}
			seen[id] = true
			s.ID = "tg_chat_" + id
			list = append(list, s)
		}
	}
	return list, nil
}

// DeleteSession xóa session và các tin nhắn liên quan
// [DB.DeleteSession] Tác dụng: Xóa dữ liệu phiên hội thoại (Session) | Gọi tới: Begin, Scan, tx.QueryRow, tx.Rollback, tx.Exec, tx.Commit.
func (d *DB) DeleteSession(id string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	var parentID string
	err = tx.QueryRow(`SELECT parent_session_id FROM sessions WHERE id=?`, id).Scan(&parentID)
	if err != nil && err != sql.ErrNoRows {
		tx.Rollback()
		return err
	}
	if err == nil {
		if _, err := tx.Exec(`UPDATE sessions SET parent_session_id=? WHERE parent_session_id=?`, parentID, id); err != nil {
			tx.Rollback()
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM messages WHERE session_id=?`, id); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`DELETE FROM telegram_reply_sessions WHERE session_id=?`, id); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE id=?`, id); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// SaveMessage lưu tin nhắn
// [DB.SaveMessage] Tác dụng: Lưu trữ dữ liệu tin nhắn hội thoại | Gọi tới: Exec.
func (d *DB) SaveMessage(id, sessionID, sender, content, toolCallsJSON string) error {
	query := `INSERT INTO messages (id, session_id, sender, content, tool_calls_json, timestamp)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET
			session_id = excluded.session_id,
			sender = excluded.sender,
			content = excluded.content,
			tool_calls_json = excluded.tool_calls_json`
	if _, err := d.conn.Exec(query, id, sessionID, sender, content, toolCallsJSON); err != nil {
		return err
	}
	_, err := d.conn.Exec(`UPDATE sessions SET updated_at=CURRENT_TIMESTAMP WHERE id=?`, sessionID)
	return err
}

// ChangeToken covers writes on this single-connection DB and writes by other processes.
// Unrelated writes may invalidate it too; it must never conceal a transcript edit.
// [DB.ChangeToken] Tác dụng: Xử lý nghiệp vụ change Token | Gọi tới: Scan, QueryRow.
func (d *DB) ChangeToken() (string, error) {
	var local, external int64
	err := d.conn.QueryRow(`SELECT total_changes(), data_version FROM pragma_data_version`).Scan(&local, &external)
	return fmt.Sprintf("%d:%d", local, external), err
}

// GetMessages lấy toàn bộ tin nhắn của một session
// [DB.GetMessages] Tác dụng: Lấy thông tin / trạng thái của danh sách tin nhắn | Gọi tới: Query, rows.Close, rows.Next, rows.Scan.
func (d *DB) GetMessages(sessionID string) ([]MessageRecord, error) {
	query := `SELECT id, session_id, sender, content, tool_calls_json, timestamp 
		FROM messages WHERE session_id = ? ORDER BY timestamp ASC, rowid ASC`
	rows, err := d.conn.Query(query, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []MessageRecord
	for rows.Next() {
		var m MessageRecord
		var toolJSON sql.NullString
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Sender, &m.Content, &toolJSON, &m.Timestamp); err == nil {
			if toolJSON.Valid {
				m.ToolCallsJSON = toolJSON.String
			}
			list = append(list, m)
		}
	}
	return list, nil
}

// GetTelegramChatMessages merges message-scoped bot sessions for the live chat view.
// [DB.GetTelegramChatMessages] Tác dụng: Lấy thông tin / trạng thái của cổng kết nối Telegram Bot chat danh sách tin nhắn | Gọi tới: Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) GetTelegramChatMessages(chatID int64) ([]MessageRecord, error) {
	id := fmt.Sprintf("%d", chatID)
	query := `SELECT id, session_id, sender, content, tool_calls_json, timestamp
		FROM messages WHERE session_id=? OR session_id GLOB ? OR session_id GLOB ? OR id GLOB ? OR id GLOB ? OR id GLOB ? OR id GLOB ? ORDER BY timestamp ASC, rowid ASC`
	rows, err := d.conn.Query(query, "tg_chat_"+id, "tg_chat_"+id+"_*", "tg_msg_"+id+"_*", "tg_msg_"+id+"_*", "tg_resp_"+id+"_*", "tg_direct_"+id+"_*", "tg_screen_"+id+"_*")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []MessageRecord
	for rows.Next() {
		var message MessageRecord
		var toolJSON sql.NullString
		if err := rows.Scan(&message.ID, &message.SessionID, &message.Sender, &message.Content, &toolJSON, &message.Timestamp); err != nil {
			return nil, err
		}
		if toolJSON.Valid {
			message.ToolCallsJSON = toolJSON.String
		}
		list = append(list, message)
	}
	return list, rows.Err()
}

// DeleteMessagesFromId xóa tin nhắn từ messageID này trở về sau trong session (cho tính năng Undo / Thu hồi)
// [DB.DeleteMessagesFromId] Tác dụng: Xóa dữ liệu danh sách tin nhắn from id | Gọi tới: Scan, QueryRow, Exec.
func (d *DB) DeleteMessagesFromId(sessionID, messageID string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`DELETE FROM messages WHERE session_id=? AND rowid >=
		(SELECT rowid FROM messages WHERE session_id=? AND id=?)`, sessionID, sessionID, messageID)
	if err != nil {
		return err
	}
	deleted, err := result.RowsAffected()
	if err != nil || deleted == 0 {
		return err
	}
	var last string
	err = tx.QueryRow(`SELECT kind FROM next_harness_events WHERE session=? ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&last)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if last != "" && last != "final" && last != "interrupted" {
		return fmt.Errorf("cannot undo while the current turn is active or requires reconciliation")
	}
	// The next native turn imports the remaining completed transcript.
	if _, err := tx.Exec(`DELETE FROM next_harness_events WHERE session=?`, sessionID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteSessionMessages clears a transcript while keeping its session record.
// [DB.DeleteSessionMessages] Tác dụng: Xóa dữ liệu phiên hội thoại (Session) danh sách tin nhắn | Gọi tới: Exec.
func (d *DB) DeleteSessionMessages(sessionID string) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM next_harness_events WHERE session=?", sessionID); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM messages WHERE session_id=?", sessionID); err != nil {
		return err
	}
	return tx.Commit()
}

// [DB.DeleteTelegramChatMessages] Tác dụng: Xóa dữ liệu cổng kết nối Telegram Bot chat danh sách tin nhắn | Gọi tới: Begin, tx.Rollback, tx.Exec, tx.Commit.
func (d *DB) DeleteTelegramChatMessages(chatID int64) error {
	id := fmt.Sprintf("%d", chatID)
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE session_id=? OR session_id GLOB ? OR session_id GLOB ? OR id GLOB ? OR id GLOB ? OR id GLOB ? OR id GLOB ?`, "tg_chat_"+id, "tg_chat_"+id+"_*", "tg_msg_"+id+"_*", "tg_msg_"+id+"_*", "tg_resp_"+id+"_*", "tg_direct_"+id+"_*", "tg_screen_"+id+"_*"); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM telegram_reply_sessions WHERE chat_id=?`, chatID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetSetting lưu cấu hình
// [DB.SetSetting] Tác dụng: Thiết lập cấu hình / giá trị cho cài đặt người dùng | Gọi tới: Exec.
func (d *DB) SetSetting(key, value string) error {
	query := `INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`
	_, err := d.conn.Exec(query, key, value)
	return err
}

// GetSetting lấy giá trị cấu hình
// [DB.GetSetting] Tác dụng: Lấy thông tin / trạng thái của cài đặt người dùng | Gọi tới: Scan, QueryRow.
func (d *DB) GetSetting(key string) (string, error) {
	var val string
	err := d.conn.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

// SaveMultiAIRun lưu phiên chạy Multi-AI
// [DB.SaveMultiAIRun] Tác dụng: Lưu trữ dữ liệu multi ai run | Gọi tới: Exec.
func (d *DB) SaveMultiAIRun(id, prompt, strategy, nodesJSON, resultsJSON, synthesis string) error {
	query := `INSERT INTO multi_ai_runs (id, prompt, strategy, nodes_json, results_json, synthesis, created_at)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`
	_, err := d.conn.Exec(query, id, prompt, strategy, nodesJSON, resultsJSON, synthesis)
	return err
}

// ListMultiAIRuns lấy danh sách lịch sử chạy Multi-AI
// [DB.ListMultiAIRuns] Tác dụng: Liệt kê danh sách multi ai runs | Gọi tới: Query, rows.Close, rows.Next, rows.Scan.
func (d *DB) ListMultiAIRuns() ([]MultiAIRunRecord, error) {
	query := `SELECT id, prompt, strategy, nodes_json, results_json, synthesis, created_at 
		FROM multi_ai_runs ORDER BY created_at DESC LIMIT 50`
	rows, err := d.conn.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []MultiAIRunRecord
	for rows.Next() {
		var r MultiAIRunRecord
		if err := rows.Scan(&r.ID, &r.Prompt, &r.Strategy, &r.NodesJSON, &r.ResultsJSON, &r.Synthesis, &r.CreatedAt); err == nil {
			list = append(list, r)
		}
	}
	return list, nil
}
