package context

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
)

// SQLiteLearningStore persists Verified Learning records inside TTG's existing SQLite database.
type SQLiteLearningStore struct {
	conn *sql.DB
	mu   sync.Mutex
}

// NewSQLiteLearningStore initializes the verified_learning table in the existing SQLite DB.
func NewSQLiteLearningStore(conn *sql.DB) (*SQLiteLearningStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("nil sqlite connection")
	}
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS verified_learning (
		id TEXT PRIMARY KEY,
		workspace_path TEXT NOT NULL,
		source_fingerprint TEXT NOT NULL,
		status TEXT NOT NULL,
		payload_json TEXT NOT NULL,
		checksum TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	if err != nil {
		return nil, err
	}
	return &SQLiteLearningStore{conn: conn}, nil
}

func (s *SQLiteLearningStore) SaveLearning(rec LearningRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.Checksum == "" {
		rec.Checksum = computeLearningChecksum(rec)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = s.conn.Exec(
		`INSERT INTO verified_learning (id, workspace_path, source_fingerprint, status, payload_json, checksum, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   source_fingerprint=excluded.source_fingerprint,
		   status=excluded.status,
		   payload_json=excluded.payload_json,
		   checksum=excluded.checksum,
		   updated_at=excluded.updated_at`,
		rec.ID, rec.Workspace, rec.SourceFingerprint, rec.Status, string(raw), rec.Checksum, rec.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z"),
	)
	return err
}

func (s *SQLiteLearningStore) GetLearning(id string) (LearningRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var payload, checksum string
	err := s.conn.QueryRow(`SELECT payload_json, checksum FROM verified_learning WHERE id = ?`, id).Scan(&payload, &checksum)
	if err != nil {
		return LearningRecord{}, err
	}
	var rec LearningRecord
	if err := json.Unmarshal([]byte(payload), &rec); err != nil {
		return LearningRecord{}, fmt.Errorf("CORRUPT_LEARNING_JSON: %w", err)
	}
	if rec.Checksum != checksum || !VerifyLearningIntegrity(rec) {
		return LearningRecord{}, fmt.Errorf("LEARNING_CHECKSUM_MISMATCH: %s", id)
	}
	return rec, nil
}

func (s *SQLiteLearningStore) ListLearnings(workspace string) ([]LearningRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows *sql.Rows
	var err error
	if workspace != "" {
		rows, err = s.conn.Query(`SELECT payload_json, checksum FROM verified_learning WHERE workspace_path = ? ORDER BY updated_at DESC LIMIT 200`, workspace)
	} else {
		rows, err = s.conn.Query(`SELECT payload_json, checksum FROM verified_learning ORDER BY updated_at DESC LIMIT 200`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LearningRecord{}
	for rows.Next() {
		var payload, checksum string
		if err := rows.Scan(&payload, &checksum); err != nil {
			return nil, err
		}
		var rec LearningRecord
		if err := json.Unmarshal([]byte(payload), &rec); err != nil {
			// Return corrupted placeholder so caller can count SkippedTampered
			out = append(out, LearningRecord{Status: LearningQuarantined, Checksum: "corrupt"})
			continue
		}
		if rec.Checksum != checksum {
			rec.Checksum = "mismatch"
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
