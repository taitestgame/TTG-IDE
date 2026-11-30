package causal

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"ttgide/internal/capabilities"
)

// SQLiteStore persists Causal Debugger investigations into TTG's existing SQLite database.
type SQLiteStore struct {
	conn *sql.DB
	mu   sync.Mutex
}

// NewSQLiteStore binds causal persistence to an existing *sql.DB connection.
func NewSQLiteStore(conn *sql.DB) (*SQLiteStore, error) {
	if conn == nil {
		return nil, fmt.Errorf("nil sqlite connection")
	}
	_, err := conn.Exec(`CREATE TABLE IF NOT EXISTS causal_investigations (
		id TEXT PRIMARY KEY,
		workspace_path TEXT NOT NULL,
		source_snapshot_id TEXT NOT NULL,
		status TEXT NOT NULL,
		payload_json TEXT NOT NULL,
		checksum TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	if err != nil {
		return nil, err
	}
	return &SQLiteStore{conn: conn}, nil
}

func (s *SQLiteStore) Save(inv Investigation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if inv.Checksum == "" {
		inv.Checksum = computeInvestigationChecksum(inv)
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	_, err = s.conn.Exec(
		`INSERT INTO causal_investigations (id, workspace_path, source_snapshot_id, status, payload_json, checksum, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   source_snapshot_id=excluded.source_snapshot_id,
		   status=excluded.status,
		   payload_json=excluded.payload_json,
		   checksum=excluded.checksum,
		   updated_at=excluded.updated_at`,
		inv.ID, inv.Workspace, inv.SourceSnapshotID, inv.Status, string(raw), inv.Checksum, inv.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z"),
	)
	return err
}

func (s *SQLiteStore) Get(id string) (Investigation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var payload, checksum string
	err := s.conn.QueryRow(`SELECT payload_json, checksum FROM causal_investigations WHERE id = ?`, id).Scan(&payload, &checksum)
	if err != nil {
		return Investigation{}, err
	}
	var inv Investigation
	if err := json.Unmarshal([]byte(payload), &inv); err != nil {
		return Investigation{}, fmt.Errorf("CORRUPT_INVESTIGATION_JSON: %w", err)
	}
	if inv.Checksum != checksum || !VerifyInvestigationIntegrity(inv) {
		return Investigation{}, fmt.Errorf("INVESTIGATION_CHECKSUM_MISMATCH: %s", id)
	}
	return inv, nil
}

func (s *SQLiteStore) List() ([]Investigation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.conn.Query(`SELECT payload_json, checksum FROM causal_investigations ORDER BY updated_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Investigation{}
	for rows.Next() {
		var payload, checksum string
		if err := rows.Scan(&payload, &checksum); err != nil {
			return nil, err
		}
		var inv Investigation
		if err := json.Unmarshal([]byte(payload), &inv); err != nil {
			continue
		}
		if inv.Checksum != checksum || !VerifyInvestigationIntegrity(inv) {
			continue
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// FileStore persists investigations atomically as JSON files under a validated local directory.
type FileStore struct {
	root string
	mu   sync.Mutex
}

// NewFileStore creates a validated file-backed store for Causal Debugger investigations.
func NewFileStore(root string) (*FileStore, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := capabilities.ValidateLocalStoragePath(abs); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0700); err != nil {
		return nil, err
	}
	return &FileStore{root: abs}, nil
}

func (s *FileStore) Save(inv Investigation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if inv.Checksum == "" {
		inv.Checksum = computeInvestigationChecksum(inv)
	}
	raw, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(s.root, inv.ID+".json")
	tmp, err := os.CreateTemp(s.root, ".causal-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, target)
}

func (s *FileStore) Get(id string) (Investigation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(s.root, id+".json"))
	if err != nil {
		return Investigation{}, err
	}
	var inv Investigation
	if err := json.Unmarshal(raw, &inv); err != nil {
		return Investigation{}, err
	}
	if !VerifyInvestigationIntegrity(inv) {
		return Investigation{}, fmt.Errorf("INVESTIGATION_CHECKSUM_MISMATCH: %s", id)
	}
	return inv, nil
}

func (s *FileStore) List() ([]Investigation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	out := []Investigation{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.root, entry.Name()))
		if err != nil {
			continue
		}
		var inv Investigation
		if err := json.Unmarshal(raw, &inv); err != nil || !VerifyInvestigationIntegrity(inv) {
			continue
		}
		out = append(out, inv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}
