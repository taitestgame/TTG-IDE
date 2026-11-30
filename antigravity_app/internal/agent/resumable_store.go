package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"ttgide/internal/storage/sqlite"
)

// resumableDBMutexes serializes explicit SQLite transactions (BEGIN IMMEDIATE .. COMMIT/ROLLBACK)
// across all ephemeral SQLiteResumableStore wrappers that share the same underlying *sql.DB pool,
// preventing "cannot start a transaction within a transaction" under concurrent sessions.
// Entries are deterministically evicted via sqlite.RegisterCloseHook when (*sqlite.DB).Close runs.
var resumableDBMutexes sync.Map // map[*sql.DB]*sync.Mutex

func init() {
	sqlite.RegisterCloseHook(ReleaseResumableDBMutex)
}

// ReleaseResumableDBMutex removes a closed *sql.DB handle from resumableDBMutexes so closed
// databases are never retained in memory across App restarts or workspace switches.
func ReleaseResumableDBMutex(conn *sql.DB) {
	if conn != nil {
		resumableDBMutexes.Delete(conn)
	}
}

// ResumableDBMutexCount returns the number of active *sql.DB handles tracked in resumableDBMutexes.
func ResumableDBMutexCount() int {
	n := 0
	resumableDBMutexes.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}

func resumableDBMutex(conn *sql.DB) *sync.Mutex {
	if v, ok := resumableDBMutexes.Load(conn); ok {
		return v.(*sync.Mutex)
	}
	m := &sync.Mutex{}
	actual, _ := resumableDBMutexes.LoadOrStore(conn, m)
	return actual.(*sync.Mutex)
}

// SQLiteResumableStore persists ResumableTask checkpoints inside TTG's existing SQLite database.
type SQLiteResumableStore struct {
	conn *sql.DB
	mu   *sync.Mutex
}

// NewSQLiteResumableStore initializes the resumable_tasks table in the existing SQLite DB
// and enables busy_timeout + WAL mode for safe cross-process atomic CAS fencing.
// If conn is already closed or unreachable, it fails closed without recreating an entry
// in resumableDBMutexes.
func NewSQLiteResumableStore(conn *sql.DB) (*SQLiteResumableStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("nil sqlite connection")
	}
	if err := conn.Ping(); err != nil {
		ReleaseResumableDBMutex(conn)
		return nil, fmt.Errorf("sqlite connection unavailable: %w", err)
	}
	mu := resumableDBMutex(conn)
	mu.Lock()
	defer mu.Unlock()
	_, _ = conn.Exec(`PRAGMA busy_timeout = 5000`)
	_, _ = conn.Exec(`PRAGMA journal_mode = WAL`)
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS resumable_tasks (
		task_id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		workspace_path TEXT NOT NULL,
		status TEXT NOT NULL,
		fencing_token INTEGER NOT NULL DEFAULT 0,
		payload_json TEXT NOT NULL,
		checksum TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	if err != nil {
		ReleaseResumableDBMutex(conn)
		return nil, err
	}
	return &SQLiteResumableStore{conn: conn, mu: mu}, nil
}

func (s *SQLiteResumableStore) SaveTask(task ResumableTask) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task.Checksum == "" {
		task.Checksum = computeTaskChecksum(task)
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return err
	}
	res, err := s.conn.Exec(
		`INSERT INTO resumable_tasks (task_id, session_id, workspace_path, status, fencing_token, payload_json, checksum, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(task_id) DO UPDATE SET
		   status=excluded.status,
		   fencing_token=excluded.fencing_token,
		   payload_json=excluded.payload_json,
		   checksum=excluded.checksum,
		   updated_at=excluded.updated_at
		 WHERE excluded.fencing_token >= resumable_tasks.fencing_token`,
		task.TaskID, task.SessionID, task.Workspace, task.Status, task.FencingToken, string(raw), task.Checksum, task.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z"),
	)
	if err != nil {
		return err
	}
	if n, rErr := res.RowsAffected(); rErr == nil && n == 0 {
		return fmt.Errorf("STALE_FENCING_TOKEN_REJECTED: task %s token %d", task.TaskID, task.FencingToken)
	}
	return nil
}

// SaveTaskCAS enforces cross-process atomic compare-and-swap on fencing_token via SQLite BEGIN IMMEDIATE.
// Two OS processes or concurrent goroutines racing to update the same task cannot both succeed.
func (s *SQLiteResumableStore) SaveTaskCAS(task ResumableTask, expectedFencingToken uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task.Checksum == "" {
		task.Checksum = computeTaskChecksum(task)
	}
	raw, err := json.Marshal(task)
	if err != nil {
		return err
	}
	ctx := context.Background()
	dbConn, err := s.conn.Conn(ctx)
	if err != nil {
		return fmt.Errorf("SQLITE_CAS_CONN_FAILED: %w", err)
	}
	defer dbConn.Close()

	if _, err := dbConn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return fmt.Errorf("SQLITE_CAS_LOCK_FAILED: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = dbConn.ExecContext(ctx, `ROLLBACK`)
		}
	}()

	var currentToken uint64
	err = dbConn.QueryRowContext(ctx, `SELECT fencing_token FROM resumable_tasks WHERE task_id = ?`, task.TaskID).Scan(&currentToken)
	ts := task.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z")
	if err == sql.ErrNoRows {
		if expectedFencingToken != 0 {
			return fmt.Errorf("FENCING_TOKEN_CONFLICT: task %s missing (expected token %d)", task.TaskID, expectedFencingToken)
		}
		if _, err := dbConn.ExecContext(
			ctx,
			`INSERT INTO resumable_tasks (task_id, session_id, workspace_path, status, fencing_token, payload_json, checksum, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			task.TaskID, task.SessionID, task.Workspace, task.Status, task.FencingToken, string(raw), task.Checksum, ts,
		); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		if currentToken != expectedFencingToken || task.FencingToken <= currentToken {
			return fmt.Errorf("FENCING_TOKEN_CONFLICT: task %s current=%d expected=%d next=%d", task.TaskID, currentToken, expectedFencingToken, task.FencingToken)
		}
		res, err := dbConn.ExecContext(
			ctx,
			`UPDATE resumable_tasks SET status=?, fencing_token=?, payload_json=?, checksum=?, updated_at=?
			 WHERE task_id=? AND fencing_token=?`,
			task.Status, task.FencingToken, string(raw), task.Checksum, ts, task.TaskID, expectedFencingToken,
		)
		if err != nil {
			return err
		}
		if n, rErr := res.RowsAffected(); rErr != nil || n != 1 {
			return fmt.Errorf("FENCING_TOKEN_CONFLICT: concurrent writer modified task %s", task.TaskID)
		}
	}

	if _, err := dbConn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

// VerifyLeaseOwner checks authoritative SQLite state before executing a step effect to ensure
// this process still holds the active RESUMING lease at the exact expected fencing token, PID,
// and cryptographic LeaseInstanceID (defending against OS PID reuse).
func (s *SQLiteResumableStore) VerifyLeaseOwner(taskID string, expectedFencingToken uint64, expectedPID int, expectedInstanceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var status, payload string
	var token uint64
	err := s.conn.QueryRow(`SELECT status, fencing_token, payload_json FROM resumable_tasks WHERE task_id = ?`, taskID).Scan(&status, &token, &payload)
	if err != nil {
		return fmt.Errorf("LEASE_LOOKUP_FAILED: %w", err)
	}
	if status != TaskStateResuming {
		return fmt.Errorf("LEASE_LOST_STATUS_%s", status)
	}
	if token != expectedFencingToken {
		return fmt.Errorf("LEASE_GENERATION_SUPERSEDED: current=%d expected=%d", token, expectedFencingToken)
	}
	var task ResumableTask
	if err := json.Unmarshal([]byte(payload), &task); err != nil {
		return fmt.Errorf("LEASE_PAYLOAD_CORRUPT: %w", err)
	}
	if expectedPID != 0 && task.LeaseOwnerPID != expectedPID {
		return fmt.Errorf("LEASE_OWNER_PID_MISMATCH: current=%d expected=%d", task.LeaseOwnerPID, expectedPID)
	}
	if expectedInstanceID != "" && task.LeaseInstanceID != expectedInstanceID {
		return fmt.Errorf("LEASE_INSTANCE_MISMATCH: pid reuse or foreign lease detected")
	}
	return nil
}

func (s *SQLiteResumableStore) GetTask(taskID string) (ResumableTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var payload, checksum string
	err := s.conn.QueryRow(`SELECT payload_json, checksum FROM resumable_tasks WHERE task_id = ?`, taskID).Scan(&payload, &checksum)
	if err != nil {
		return ResumableTask{}, err
	}
	var task ResumableTask
	if err := json.Unmarshal([]byte(payload), &task); err != nil {
		return ResumableTask{}, fmt.Errorf("CORRUPT_RESUMABLE_TASK_JSON: %w", err)
	}
	if task.Checksum != checksum || !VerifyTaskIntegrity(task) {
		return ResumableTask{}, fmt.Errorf("RESUMABLE_TASK_CHECKSUM_MISMATCH: %s", taskID)
	}
	return task, nil
}

func (s *SQLiteResumableStore) ListTasks() ([]ResumableTask, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.conn.Query(`SELECT payload_json, checksum FROM resumable_tasks ORDER BY updated_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ResumableTask{}
	for rows.Next() {
		var payload, checksum string
		if err := rows.Scan(&payload, &checksum); err != nil {
			return nil, err
		}
		var task ResumableTask
		if err := json.Unmarshal([]byte(payload), &task); err != nil {
			continue
		}
		if task.Checksum != checksum || !VerifyTaskIntegrity(task) {
			continue
		}
		out = append(out, task)
	}
	return out, rows.Err()
}
