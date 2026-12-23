package sqlite

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
)

func sameSupervisionWorkspace(a, b string) bool {
	ca := filepath.Clean(strings.TrimSpace(a))
	cb := filepath.Clean(strings.TrimSpace(b))
	if ca == "" || cb == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

type IDEDelegation struct {
	Workspace   string `json:"workspace"`
	Parent      string `json:"parent"`
	Request     string `json:"request"`
	Operation   string `json:"operation"`
	Child       string `json:"task_id"`
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	Result      string `json:"result"`
}

func (d *DB) ensureIDEDelegations() error {
	_, err := d.conn.Exec(`CREATE TABLE IF NOT EXISTS ide_delegations (
 workspace TEXT NOT NULL,parent TEXT NOT NULL,request TEXT NOT NULL,operation TEXT NOT NULL,
 child TEXT NOT NULL UNIQUE,fingerprint TEXT NOT NULL,state TEXT NOT NULL,result TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(workspace,parent,request,operation))`)
	return err
}

// Claim and child-session creation precede dispatch in one durable transaction.
// A stale DISPATCHING claim remains uncertain and must never be dispatched again.
func (d *DB) ClaimIDEDelegation(workspace, parent, request, operation string, args map[string]any, goal string) (IDEDelegation, bool, error) {
	var rec IDEDelegation
	if workspace == "" || parent == "" || request == "" || operation == "" {
		return rec, false, fmt.Errorf("missing delegation identity")
	}
	if err := d.ensureIDEDelegations(); err != nil {
		return rec, false, err
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return rec, false, err
	}
	fp := sha256.Sum256(raw)
	identity, _ := json.Marshal([]string{workspace, parent, request, operation})
	hash := sha256.Sum256(identity)
	child := "sess_assistant_" + hex.EncodeToString(hash[:16])
	tx, err := d.conn.Begin()
	if err != nil {
		return rec, false, err
	}
	defer tx.Rollback()
	var parentRoot string
	if err = tx.QueryRow(`SELECT workspace_path FROM sessions WHERE id=?`, parent).Scan(&parentRoot); err != nil || !sameSupervisionWorkspace(parentRoot, workspace) {
		return rec, false, fmt.Errorf("delegation parent/workspace mismatch")
	}
	result, err := tx.Exec(`INSERT OR IGNORE INTO ide_delegations(workspace,parent,request,operation,child,fingerprint,state) VALUES(?,?,?,?,?,?,'DISPATCHING')`, workspace, parent, request, operation, child, hex.EncodeToString(fp[:]))
	if err != nil {
		return rec, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return rec, false, err
	}
	err = tx.QueryRow(`SELECT workspace,parent,request,operation,child,fingerprint,state,result FROM ide_delegations WHERE workspace=? AND parent=? AND request=? AND operation=?`, workspace, parent, request, operation).Scan(&rec.Workspace, &rec.Parent, &rec.Request, &rec.Operation, &rec.Child, &rec.Fingerprint, &rec.State, &rec.Result)
	if err != nil {
		return rec, false, err
	}
	if rec.Fingerprint != hex.EncodeToString(fp[:]) {
		return rec, false, fmt.Errorf("delegation arguments changed for operation")
	}
	if n == 1 {
		_, err = tx.Exec(`INSERT INTO sessions(id,title,workspace_path,parent_session_id) VALUES(?,?,?,?)`, child, goal, workspace, parent)
		if err != nil {
			return rec, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return rec, false, err
	}
	return rec, n == 1, nil
}

func (d *DB) GetIDEDelegation(workspace, parent, request, operation string) (IDEDelegation, error) {
	var r IDEDelegation
	if err := d.ensureIDEDelegations(); err != nil {
		return r, err
	}
	err := d.conn.QueryRow(`SELECT workspace,parent,request,operation,child,fingerprint,state,result FROM ide_delegations WHERE workspace=? AND parent=? AND request=? AND operation=?`, workspace, parent, request, operation).Scan(&r.Workspace, &r.Parent, &r.Request, &r.Operation, &r.Child, &r.Fingerprint, &r.State, &r.Result)
	return r, err
}

func (d *DB) GetIDEDelegationByChild(workspace, child string) (IDEDelegation, error) {
	var r IDEDelegation
	if err := d.ensureIDEDelegations(); err != nil {
		return r, err
	}
	err := d.conn.QueryRow(`SELECT workspace,parent,request,operation,child,fingerprint,state,result FROM ide_delegations WHERE workspace=? AND child=?`, workspace, child).Scan(&r.Workspace, &r.Parent, &r.Request, &r.Operation, &r.Child, &r.Fingerprint, &r.State, &r.Result)
	return r, err
}

func (d *DB) SetIDEDelegationRunning(child string) error {
	r, err := d.conn.Exec(`UPDATE ide_delegations SET state='RUNNING' WHERE child=? AND state='DISPATCHING'`, child)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("delegation dispatch claim is not fresh")
	}
	return nil
}

// Terminal state and one parent notification commit atomically. Duplicate completion
// delivery is harmless; contradictory terminal updates are rejected.
func (d *DB) FinishIDEDelegation(child, state, result string) error {
	_, err := d.FinishIDEDelegationObserved(child, state, result)
	return err
}

// FinishIDEDelegationObserved reports whether the existing transaction committed
// a new completion. No new table/state or change to legacy errors is introduced.
func (d *DB) FinishIDEDelegationObserved(child, state, result string) (bool, error) {
	if state != "SUCCEEDED" && state != "FAILED" && state != "CANCELLED" && state != "UNVERIFIED" {
		return false, fmt.Errorf("invalid terminal delegation state")
	}
	tx, err := d.conn.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var parent, old, oldResult string
	if err = tx.QueryRow(`SELECT parent,state,result FROM ide_delegations WHERE child=?`, child).Scan(&parent, &old, &oldResult); err != nil {
		return false, err
	}
	if old != "RUNNING" {
		if old == state && oldResult == result {
			return false, nil
		}
		return false, fmt.Errorf("invalid delegation transition %s -> %s", old, state)
	}
	if _, err = tx.Exec(`UPDATE ide_delegations SET state=?,result=? WHERE child=? AND state='RUNNING'`, state, result, child); err != nil {
		return false, err
	}
	label := map[string]string{"SUCCEEDED": "Đã hoàn tất theo kết quả runtime", "FAILED": "Gặp lỗi", "CANCELLED": "Đã hủy", "UNVERIFIED": "Chưa xác minh hoàn tất"}[state]
	text := "Kết quả từ Vibe · " + label
	var report struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal([]byte(result), &report) != nil {
		report.Summary = result
	}
	if summary := strings.TrimSpace(report.Summary); summary != "" {
		text += "\n\n" + summary
	}
	meta, _ := json.Marshal(map[string]any{"delegation": true, "task_id": child, "state": state})
	if _, err = tx.Exec(`INSERT INTO messages(id,session_id,sender,content,tool_calls_json) VALUES(?,?,'assistant',?,?)`, "delegation_result_"+child, parent, text, string(meta)); err != nil {
		return false, err
	}
	if _, err = tx.Exec(`UPDATE sessions SET updated_at=CURRENT_TIMESTAMP WHERE id=?`, parent); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (d *DB) ListIDEDelegations(workspace, parent string) ([]IDEDelegation, error) {
	if err := d.ensureIDEDelegations(); err != nil {
		return nil, err
	}
	rows, err := d.conn.Query(`SELECT workspace,parent,request,operation,child,fingerprint,state,result FROM ide_delegations WHERE workspace=? AND parent=? ORDER BY rowid DESC LIMIT 30`, workspace, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IDEDelegation{}
	for rows.Next() {
		var r IDEDelegation
		if err = rows.Scan(&r.Workspace, &r.Parent, &r.Request, &r.Operation, &r.Child, &r.Fingerprint, &r.State, &r.Result); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) ListRunningIDEDelegations(workspace, parent string) ([]IDEDelegation, error) {
	if err := d.ensureIDEDelegations(); err != nil {
		return nil, err
	}
	rows, err := d.conn.Query(`SELECT workspace,parent,request,operation,child,fingerprint,state,result FROM ide_delegations WHERE workspace=? AND parent=? AND state='RUNNING'`, workspace, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IDEDelegation{}
	for rows.Next() {
		var r IDEDelegation
		if err = rows.Scan(&r.Workspace, &r.Parent, &r.Request, &r.Operation, &r.Child, &r.Fingerprint, &r.State, &r.Result); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
