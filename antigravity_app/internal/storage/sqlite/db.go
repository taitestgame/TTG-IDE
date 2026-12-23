// ============================================================================
// TỆP: internal/storage/sqlite/db.go
// MỤC ĐÍCH: Bao bọc kết nối SQLite cục bộ: mở DB, chạy schema, đảm bảo cột và đóng kết nối.
// LIÊN KẾT: app.go gọi Open; dùng SchemaSQL trong schema.go; các file operations/recall/knowledge... mở rộng *DB.
// ============================================================================

package sqlite

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"ttgide/internal/capabilities"

	_ "modernc.org/sqlite" // SQLite thuần Go (không cần CGO, chạy mượt mà trên Windows)
)

var (
	dbCloseHooksMu sync.RWMutex
	dbCloseHooks   []func(*sql.DB)
)

// RegisterCloseHook registers a lifecycle callback invoked whenever (*DB).Close releases a *sql.DB.
// Used by downstream stores (e.g. SQLiteResumableStore) to evict per-DB state without retaining closed handles.
func RegisterCloseHook(fn func(*sql.DB)) {
	if fn == nil {
		return
	}
	dbCloseHooksMu.Lock()
	dbCloseHooks = append(dbCloseHooks, fn)
	dbCloseHooksMu.Unlock()
}

func runDBCloseHooks(conn *sql.DB) {
	if conn == nil {
		return
	}
	dbCloseHooksMu.RLock()
	hooks := make([]func(*sql.DB), len(dbCloseHooks))
	copy(hooks, dbCloseHooks)
	dbCloseHooksMu.RUnlock()
	for _, fn := range hooks {
		fn(conn)
	}
}

// DB bao bọc kết nối cơ sở dữ liệu SQLite cục bộ
// [DB] Cấu trúc dữ liệu (struct) biểu diễn cơ sở dữ liệu SQLite (internal/storage/sqlite/db.go).
type DB struct {
	conn *sql.DB
}

// Open khởi tạo kết nối SQLite tại đường dẫn dbPath và tự động chạy khởi tạo schema bảng
// [Open] Tác dụng: Mở phiên / tài nguyên open | Gọi tới: os.MkdirAll, filepath.Dir, sql.Open, conn.SetMaxOpenConns, conn.SetMaxIdleConns, conn.Exec, conn.Close, ensureColumn, Scan.
func Open(dbPath string) (*DB, error) {
	for _, path := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		if err := capabilities.ValidateLocalStoragePath(path); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		return nil, fmt.Errorf("không thể tạo thư mục chứa cơ sở dữ liệu: %w", err)
	}

	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("không thể mở cơ sở dữ liệu SQLite: %w", err)
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	if _, err := conn.Exec("PRAGMA busy_timeout = 5000"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("không thể cấu hình thời gian chờ SQLite: %w", err)
	}
	_, _ = conn.Exec("PRAGMA journal_mode = WAL")

	// Thực thi DDL Schema khởi tạo các bảng
	if _, err := conn.Exec(SchemaSQL); err != nil {
		conn.Close()
		return nil, fmt.Errorf("khởi tạo schema thất bại: %w", err)
	}
	if err := ensureColumn(conn, "cron_schedules", "enabled", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate recurring schedules: %w", err)
	}
	if err := ensureColumn(conn, "cron_schedules", "timezone", "TEXT NOT NULL DEFAULT 'Local'"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate cron timezone: %w", err)
	}
	if err := ensureColumn(conn, "sessions", "parent_session_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate session lineage: %w", err)
	}
	if err := ensureColumn(conn, "sessions", "compaction_state_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate session compaction state: %w", err)
	}
	if err := ensureColumn(conn, "sessions", "compaction_revision", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("migrate session compaction revision: %w", err)
	}
	for column, definition := range map[string]string{
		"retry_at":               "INTEGER NOT NULL DEFAULT 0",
		"claimed_run":            "INTEGER NOT NULL DEFAULT 0",
		"lease_until":            "INTEGER NOT NULL DEFAULT 0",
		"lease_token":            "TEXT NOT NULL DEFAULT ''",
		"last_run":               "INTEGER NOT NULL DEFAULT 0",
		"last_error":             "TEXT NOT NULL DEFAULT ''",
		"failure_count":          "INTEGER NOT NULL DEFAULT 0",
		"repeat_count":           "INTEGER NOT NULL DEFAULT 0",
		"repeat_completed":       "INTEGER NOT NULL DEFAULT 0",
		"one_shot":               "INTEGER NOT NULL DEFAULT 0",
		"delivery_target":        "TEXT NOT NULL DEFAULT 'session'",
		"delivery_path":          "TEXT NOT NULL DEFAULT ''",
		"model_config_id":        "TEXT NOT NULL DEFAULT ''",
		"skill_names_json":       "TEXT NOT NULL DEFAULT '[]'",
		"context_from_json":      "TEXT NOT NULL DEFAULT '[]'",
		"script_path":            "TEXT NOT NULL DEFAULT ''",
		"working_directory":      "TEXT NOT NULL DEFAULT ''",
		"instruction_files_json": "TEXT NOT NULL DEFAULT '[]'",
		"webhook_token":          "TEXT NOT NULL DEFAULT ''",
		"no_agent":               "INTEGER NOT NULL DEFAULT 0",
		"fire_slot":              "INTEGER NOT NULL DEFAULT 0",
	} {
		if err := ensureColumn(conn, "cron_schedules", column, definition); err != nil {
			conn.Close()
			return nil, fmt.Errorf("migrate cron status field %s: %w", column, err)
		}
	}
	for column, definition := range map[string]string{
		"root_task_id":         "TEXT NOT NULL DEFAULT ''",
		"caller_role":          "TEXT NOT NULL DEFAULT ''",
		"correlation_id":       "TEXT NOT NULL DEFAULT ''",
		"provider_response_id": "TEXT NOT NULL DEFAULT ''",
	} {
		if err := ensureColumn(conn, "model_usage", column, definition); err != nil {
			conn.Close()
			return nil, fmt.Errorf("migrate model_usage field %s: %w", column, err)
		}
	}
	var messages, indexed int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM messages`).Scan(&messages); err == nil && messages > 0 {
		if err := conn.QueryRow(`SELECT COUNT(*) FROM messages_fts`).Scan(&indexed); err == nil && indexed == 0 {
			if _, err := conn.Exec(`INSERT INTO messages_fts(messages_fts) VALUES ('rebuild')`); err != nil {
				conn.Close()
				return nil, fmt.Errorf("khởi tạo chỉ mục tìm session thất bại: %w", err)
			}
		}
	}

	db := &DB{conn: conn}
	if err := db.ensureIDEDelegations(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("initialize IDE delegation history: %w", err)
	}
	return db, nil
}

// [ensureColumn] Tác dụng: Đảm bảo khởi tạo sẵn sàng cho column | Gọi tới: conn.Query, rows.Next, rows.Scan, rows.Close, rows.Err, conn.Exec.
func ensureColumn(conn *sql.DB, table, column, definition string) error {
	rows, err := conn.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if found {
		return nil
	}
	_, err = conn.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + definition)
	return err
}

// Close đóng kết nối cơ sở dữ liệu khi ứng dụng tắt
// [DB.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Close.
func (d *DB) Close() error {
	if d == nil || d.conn == nil {
		return nil
	}
	err := d.conn.Close()
	runDBCloseHooks(d.conn)
	return err
}

// Conn trả về con trỏ kết nối sql.DB bên dưới
// [DB.Conn] Tác dụng: Xử lý nghiệp vụ conn | Tệp: internal/storage/sqlite/db.go.
func (d *DB) Conn() *sql.DB {
	return d.conn
}
