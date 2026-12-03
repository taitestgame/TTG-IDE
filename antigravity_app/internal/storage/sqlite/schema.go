// ============================================================================
// TỆP: internal/storage/sqlite/schema.go
// MỤC ĐÍCH: Chứa SchemaSQL: định nghĩa các bảng và chỉ mục SQLite của ứng dụng.
// LIÊN KẾT: Open trong db.go thực thi SchemaSQL khi khởi tạo cơ sở dữ liệu.
// ============================================================================

package sqlite

const SchemaSQL = `
CREATE TABLE IF NOT EXISTS harness_activity (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    success INTEGER NOT NULL,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    item_count INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    workspace_path TEXT NOT NULL,
    parent_session_id TEXT NOT NULL DEFAULT '',
    compaction_state_json TEXT NOT NULL DEFAULT '',
    compaction_revision INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS next_harness_events (
    session TEXT NOT NULL,
    seq INTEGER NOT NULL,
    kind TEXT NOT NULL,
    payload BLOB NOT NULL,
    PRIMARY KEY(session,seq)
);
CREATE TRIGGER IF NOT EXISTS next_harness_delete_session AFTER DELETE ON sessions
BEGIN DELETE FROM next_harness_events WHERE session=OLD.id; END;

CREATE TABLE IF NOT EXISTS messages (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    sender TEXT NOT NULL,
    content TEXT NOT NULL,
    tool_calls_json TEXT,
    timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS telegram_reply_sessions (
    chat_id INTEGER NOT NULL,
    message_id INTEGER NOT NULL,
    session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    PRIMARY KEY(chat_id,message_id)
);

CREATE TABLE IF NOT EXISTS checkpoints (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL,
    description TEXT NOT NULL,
    files_json TEXT NOT NULL,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS project_memory (
    workspace_path TEXT PRIMARY KEY,
    project_name TEXT,
    tech_stack TEXT,
    architecture TEXT,
    rules_json TEXT,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS automations (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    trigger_type TEXT NOT NULL,
    action_type TEXT NOT NULL,
    config_json TEXT NOT NULL DEFAULT '{}',
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS multi_ai_runs (
    id TEXT PRIMARY KEY,
    prompt TEXT NOT NULL,
    strategy TEXT NOT NULL,
    nodes_json TEXT NOT NULL DEFAULT '[]',
    results_json TEXT NOT NULL DEFAULT '[]',
    synthesis TEXT NOT NULL DEFAULT '',
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS model_usage (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id TEXT NOT NULL,
    root_task_id TEXT NOT NULL DEFAULT '',
    caller_role TEXT NOT NULL DEFAULT '',
    correlation_id TEXT NOT NULL DEFAULT '',
    provider_response_id TEXT NOT NULL DEFAULT '',
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    prompt_tokens INTEGER NOT NULL DEFAULT 0,
    completion_tokens INTEGER NOT NULL DEFAULT 0,
    total_tokens INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_model_usage_created_at ON model_usage(created_at);

CREATE TABLE IF NOT EXISTS model_rate_limits (
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    state_json TEXT NOT NULL,
    captured_at DATETIME NOT NULL,
    PRIMARY KEY(provider, model)
);

CREATE TABLE IF NOT EXISTS cron_schedules (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    expression TEXT NOT NULL,
    timezone TEXT NOT NULL DEFAULT 'Local',
    delivery_target TEXT NOT NULL DEFAULT 'session',
    delivery_path TEXT NOT NULL DEFAULT '',
    prompt TEXT NOT NULL,
    script_path TEXT NOT NULL DEFAULT '',
    working_directory TEXT NOT NULL DEFAULT '',
    instruction_files_json TEXT NOT NULL DEFAULT '[]',
    webhook_token TEXT NOT NULL DEFAULT '',
    fire_slot INTEGER NOT NULL DEFAULT 0,
    no_agent INTEGER NOT NULL DEFAULT 0,
    model_config_id TEXT NOT NULL DEFAULT '',
    skill_names_json TEXT NOT NULL DEFAULT '[]',
    context_from_json TEXT NOT NULL DEFAULT '[]',
    session_id TEXT NOT NULL,
    workspace_path TEXT NOT NULL,
    next_run INTEGER NOT NULL,
    claimed_run INTEGER NOT NULL DEFAULT 0,
    retry_at INTEGER NOT NULL DEFAULT 0,
    lease_until INTEGER NOT NULL DEFAULT 0,
    lease_token TEXT NOT NULL DEFAULT '',
    last_run INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    failure_count INTEGER NOT NULL DEFAULT 0,
    repeat_count INTEGER NOT NULL DEFAULT 0,
    repeat_completed INTEGER NOT NULL DEFAULT 0,
    one_shot INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(session_id, sender, content, content='messages', content_rowid='rowid');
CREATE TRIGGER IF NOT EXISTS messages_fts_insert AFTER INSERT ON messages BEGIN
    INSERT INTO messages_fts(rowid, session_id, sender, content) VALUES (new.rowid, new.session_id, new.sender, new.content);
END;
CREATE TRIGGER IF NOT EXISTS messages_fts_delete AFTER DELETE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, session_id, sender, content) VALUES ('delete', old.rowid, old.session_id, old.sender, old.content);
END;
CREATE TRIGGER IF NOT EXISTS messages_fts_update AFTER UPDATE ON messages BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, session_id, sender, content) VALUES ('delete', old.rowid, old.session_id, old.sender, old.content);
    INSERT INTO messages_fts(rowid, session_id, sender, content) VALUES (new.rowid, new.session_id, new.sender, new.content);
END;
`
