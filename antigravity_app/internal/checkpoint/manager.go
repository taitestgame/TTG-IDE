// ============================================================================
// TỆP: internal/checkpoint/manager.go
// MỤC ĐÍCH: Quản lý checkpoint: chụp tệp, mở rộng, lưu đĩa và khôi phục (rollback) thay đổi của agent.
// LIÊN KẾT: Manager dùng agent.Checkpoint; CreateCheckpoint/ExtendCheckpoint/Rollback/ListCheckpoints được agent và UI gọi.
// ============================================================================

package checkpoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/logger"
)

// [SnapshotRecord] Cấu trúc dữ liệu (struct) biểu diễn snapshot record (internal/checkpoint/manager.go).
type SnapshotRecord struct {
	Version    int               `json:"version,omitempty"`
	Checksum   string            `json:"checksum,omitempty"`
	Committed  map[string]string `json:"committed,omitempty"`
	Checkpoint agent.Checkpoint
	Snapshots  map[string][]byte
}

// [Manager] Cấu trúc dữ liệu (struct) biểu diễn manager (internal/checkpoint/manager.go).
type Manager struct {
	mu          sync.Mutex
	workspace   string
	checkpoints map[string]*SnapshotRecord
	history     []string
	loadErrors  []string
}

// [NewManager] Tác dụng: Khởi tạo đối tượng mới cho manager | Gọi tới: m.load.
func NewManager(workspace string) *Manager {
	m := &Manager{workspace: workspace, checkpoints: make(map[string]*SnapshotRecord)}
	m.load()
	if len(m.loadErrors) > 0 {
		logger.Log("WARN", "Checkpoint", fmt.Sprintf("%d checkpoint records/directories failed integrity checks; inspect LoadErrors before recovery", len(m.loadErrors)))
	}
	return m
}

// [Manager.CreateCheckpoint] Tác dụng: Tạo mới điểm sao lưu (Checkpoint) | Gọi tới: UnixNano, m.resolveFile, os.ReadFile, errors.Is, m.persist.
func (m *Manager) CreateCheckpoint(sessionID, desc string, filePaths []string) (*agent.Checkpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	id := fmt.Sprintf("cp_%d", time.Now().UnixNano())
	snapshots := make(map[string][]byte, len(filePaths))
	var modifiedFiles, createdFiles []string
	for _, p := range filePaths {
		fullPath, relPath, err := m.resolveFile(p)
		if err != nil {
			return nil, err
		}
		if existingKey, exists := findCheckpointKey(snapshots, relPath); exists {
			relPath = existingKey
			continue
		}
		data, err := os.ReadFile(fullPath)
		switch {
		case err == nil:
			snapshots[relPath] = data
			modifiedFiles = append(modifiedFiles, relPath)
		case errors.Is(err, os.ErrNotExist):
			snapshots[relPath] = nil
			createdFiles = append(createdFiles, relPath)
		default:
			return nil, fmt.Errorf("cannot snapshot %s: %w", relPath, err)
		}
	}
	cp := agent.Checkpoint{
		ID: id, SessionID: sessionID, Description: desc,
		Files: append([]string(nil), filePaths...), ModifiedFiles: modifiedFiles,
		CreatedFiles: createdFiles, CreatedAt: time.Now(),
	}
	record := &SnapshotRecord{Checkpoint: cp, Snapshots: snapshots}
	if err := m.persist(record); err != nil {
		return nil, err
	}
	m.checkpoints[id] = record
	m.history = append(m.history, id)
	return &cp, nil
}

// ExtendCheckpoint captures each new path only once so a turn checkpoint always
// retains the state from before that turn's first edit.
// [Manager.ExtendCheckpoint] Tác dụng: Xử lý nghiệp vụ extend điểm sao lưu (Checkpoint) | Gọi tới: m.resolveFile, os.ReadFile, errors.Is, m.persist.
func (m *Manager) ExtendCheckpoint(checkpointID string, filePaths []string) (*agent.Checkpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	record, exists := m.checkpoints[checkpointID]
	if !exists {
		return nil, fmt.Errorf("checkpoint %s not found", checkpointID)
	}
	next := &SnapshotRecord{
		Checkpoint: record.Checkpoint,
		Snapshots:  make(map[string][]byte, len(record.Snapshots)+len(filePaths)),
		Committed:  make(map[string]string, len(record.Committed)),
	}
	for p, h := range record.Committed {
		next.Committed[p] = h
	}
	next.Checkpoint.Files = append([]string(nil), record.Checkpoint.Files...)
	next.Checkpoint.ModifiedFiles = append([]string(nil), record.Checkpoint.ModifiedFiles...)
	next.Checkpoint.CreatedFiles = append([]string(nil), record.Checkpoint.CreatedFiles...)
	for path, content := range record.Snapshots {
		if content != nil {
			content = append([]byte(nil), content...)
		}
		next.Snapshots[path] = content
	}

	for _, path := range filePaths {
		fullPath, relPath, err := m.resolveFile(path)
		if err != nil {
			return nil, err
		}
		if _, captured := findCheckpointKey(next.Snapshots, relPath); captured {
			continue
		}
		content, err := os.ReadFile(fullPath)
		switch {
		case err == nil:
			next.Snapshots[relPath] = content
			next.Checkpoint.ModifiedFiles = append(next.Checkpoint.ModifiedFiles, relPath)
		case errors.Is(err, os.ErrNotExist):
			next.Snapshots[relPath] = nil
			next.Checkpoint.CreatedFiles = append(next.Checkpoint.CreatedFiles, relPath)
		default:
			return nil, fmt.Errorf("cannot snapshot %s: %w", relPath, err)
		}
		next.Checkpoint.Files = append(next.Checkpoint.Files, relPath)
	}

	if err := m.persist(next); err != nil {
		return nil, err
	}
	m.checkpoints[checkpointID] = next
	checkpoint := next.Checkpoint
	return &checkpoint, nil
}

// [Manager.Rollback] Tác dụng: Xử lý nghiệp vụ rollback | Gọi tới: m.resolveFile, os.Remove, errors.Is, os.MkdirAll, filepath.Dir, os.WriteFile.
func (m *Manager) Rollback(checkpointID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, exists := m.checkpoints[checkpointID]
	if !exists {
		return fmt.Errorf("checkpoint %s not found", checkpointID)
	}
	paths := make([]string, 0, len(record.Snapshots))
	fullPaths := []string{}
	for p := range record.Snapshots {
		full, _, err := m.resolveFile(p)
		if err != nil {
			return err
		}
		paths = append(paths, p)
		fullPaths = append(fullPaths, full)
	}
	sort.Strings(paths)
	unlock, err := agent.LockCheckpointTargets(m.workspace, fullPaths)
	if err != nil {
		return err
	}
	defer unlock()
	// Validate every postimage before any restore. Unknown historical postimages
	// cannot safely overwrite current bytes; unchanged files are harmless no-ops.
	versions := map[string]string{}
	for _, p := range paths {
		full, _, err := m.resolveFile(p)
		if err != nil {
			return err
		}
		actual, err := capabilities.FileVersion(full)
		if err != nil {
			return err
		}
		original := "MISSING"
		if record.Snapshots[p] != nil {
			original = hashBytes(record.Snapshots[p])
		}
		committedHash := lookupCheckpointCommitted(record.Committed, p)
		if actual != original && (committedHash == "" || actual != committedHash) {
			return fmt.Errorf("ROLLBACK_CONFLICT: %s has external or untracked changes; no files restored", p)
		}
		versions[full] = actual
	}
	restored := 0
	for _, p := range paths {
		content := record.Snapshots[p]
		fullPath, _, err := m.resolveFile(p)
		if err != nil {
			return fmt.Errorf("ROLLBACK_INCOMPLETE: restored %d files: %w", restored, err)
		}
		check := func() error {
			actual, e := capabilities.FileVersion(fullPath)
			if e != nil {
				return e
			}
			if actual != versions[fullPath] {
				return fmt.Errorf("external edit detected")
			}
			return nil
		}
		if err := check(); err != nil {
			return fmt.Errorf("ROLLBACK_INCOMPLETE: restored %d files: %w", restored, err)
		}
		original := "MISSING"
		if content != nil {
			original = hashBytes(content)
		}
		if versions[fullPath] == original {
			continue
		}
		if content == nil {
			if err := os.Remove(fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("ROLLBACK_INCOMPLETE: restored %d files; cannot remove %s: %w", restored, p, err)
			}
			restored++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
			return fmt.Errorf("cannot create parent directory for %s: %w", p, err)
		}
		if err := fsTool.RestoreCheckpointBytes(context.Background(), fullPath, content, versions[fullPath]); err != nil {
			return fmt.Errorf("ROLLBACK_INCOMPLETE: restored %d files; cannot restore %s: %w", restored, p, err)
		}
		restored++
	}
	return nil
}

// [Manager.ListCheckpoints] Tác dụng: Liệt kê danh sách danh sách Checkpoint | Tệp: internal/checkpoint/manager.go.
func (m *Manager) ListCheckpoints() []agent.Checkpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]agent.Checkpoint, 0, len(m.history))
	for i := len(m.history) - 1; i >= 0; i-- {
		if rec, ok := m.checkpoints[m.history[i]]; ok {
			result = append(result, rec.Checkpoint)
		}
	}
	return result
}

func normalizeCheckpointRelKey(rel string) string {
	clean := filepath.ToSlash(filepath.Clean(rel))
	clean = strings.TrimPrefix(clean, "./")
	return clean
}

func sameCheckpointRelKey(a, b string) bool {
	na := normalizeCheckpointRelKey(a)
	nb := normalizeCheckpointRelKey(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(na, nb)
	}
	return na == nb
}

func findCheckpointKey(snapshots map[string][]byte, rel string) (string, bool) {
	if _, ok := snapshots[rel]; ok {
		return rel, true
	}
	for k := range snapshots {
		if sameCheckpointRelKey(k, rel) {
			return k, true
		}
	}
	return "", false
}

func lookupCheckpointCommitted(committed map[string]string, rel string) string {
	if committed == nil {
		return ""
	}
	if h, ok := committed[rel]; ok && h != "" {
		return h
	}
	for k, h := range committed {
		if h != "" && sameCheckpointRelKey(k, rel) {
			return h
		}
	}
	return ""
}

// [Manager.resolveFile] Tác dụng: Phân giải và đối chiếu tệp tin | Gọi tới: filepath.Abs, filepath.EvalSymlinks, fsTool.ResolvePath, filepath.Rel.
func (m *Manager) resolveFile(path string) (string, string, error) {
	root, err := filepath.Abs(m.workspace)
	if err != nil {
		return "", "", err
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	full, err := fsTool.ResolvePath(root, path)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("checkpoint path %q is outside workspace", path)
	}
	return full, normalizeCheckpointRelKey(rel), nil
}

// [Manager.checkpointDir] Tác dụng: Xử lý nghiệp vụ điểm sao lưu (Checkpoint) dir | Tệp: internal/checkpoint/manager.go.
func (m *Manager) checkpointDir() string {
	return filepath.Join(m.workspace, ".ttgide", "checkpoints")
}

// [Manager.persist] Tác dụng: Xử lý nghiệp vụ persist | Gọi tới: os.MkdirAll, m.checkpointDir, json.Marshal, os.WriteFile.
func (m *Manager) persist(record *SnapshotRecord) error {
	if err := os.MkdirAll(m.checkpointDir(), 0755); err != nil {
		return fmt.Errorf("cannot create checkpoint directory: %w", err)
	}
	record.Version = 1
	record.Checksum = ""
	record.Checksum = capabilities.ExecutionDigest(record)
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if !validCheckpointID(record.Checkpoint.ID) {
		return fmt.Errorf("invalid checkpoint identity")
	}
	if err := atomicCheckpointWrite(filepath.Join(m.checkpointDir(), record.Checkpoint.ID+".json"), data, 0600, nil); err != nil {
		return fmt.Errorf("cannot persist checkpoint: %w", err)
	}
	return nil
}

// [Manager.load] Tác dụng: Nạp dữ liệu load | Gọi tới: os.ReadDir, m.checkpointDir, entry.IsDir, filepath.Ext, entry.Name, os.ReadFile, json.Unmarshal.
func (m *Manager) load() {
	entries, err := os.ReadDir(m.checkpointDir())
	if err != nil {
		if !os.IsNotExist(err) {
			m.loadErrors = append(m.loadErrors, "checkpoint directory unreadable")
		}
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(m.checkpointDir(), entry.Name()))
		if err != nil {
			m.loadErrors = append(m.loadErrors, entry.Name()+": unreadable checkpoint")
			continue
		}
		var record SnapshotRecord
		if json.Unmarshal(data, &record) != nil || !validCheckpointID(record.Checkpoint.ID) || record.Checkpoint.ID+".json" != entry.Name() || record.Snapshots == nil {
			m.loadErrors = append(m.loadErrors, entry.Name()+": corrupt/truncated checkpoint")
			continue
		}
		if record.Version != 0 && record.Version != 1 {
			m.loadErrors = append(m.loadErrors, entry.Name()+": unsupported checkpoint version")
			continue
		}
		if record.Version == 1 {
			checksum := record.Checksum
			record.Checksum = ""
			actual := capabilities.ExecutionDigest(&record)
			record.Checksum = checksum
			if checksum == "" || checksum != actual {
				m.loadErrors = append(m.loadErrors, entry.Name()+": checkpoint checksum mismatch")
				continue
			}
		}
		m.checkpoints[record.Checkpoint.ID] = &record
		m.history = append(m.history, record.Checkpoint.ID)
	}
	sort.Slice(m.history, func(i, j int) bool {
		return m.checkpoints[m.history[i]].Checkpoint.CreatedAt.Before(m.checkpoints[m.history[j]].Checkpoint.CreatedAt)
	})
}

// LoadErrors reports corruption without exposing checkpoint file contents.
func (m *Manager) LoadErrors() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.loadErrors...)
}

func (m *Manager) RecordCommittedFiles(id string, hashes map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	record := m.checkpoints[id]
	if record == nil {
		return fmt.Errorf("checkpoint not found")
	}
	next := *record
	next.Committed = map[string]string{}
	for p, h := range record.Committed {
		next.Committed[p] = h
	}
	for path, hash := range hashes {
		full, rel, err := m.resolveFile(path)
		if err != nil {
			return err
		}
		snapKey, ok := findCheckpointKey(record.Snapshots, rel)
		if !ok {
			continue
		}
		actual, err := capabilities.FileVersion(full)
		if err != nil {
			return err
		}
		if actual != hash {
			return fmt.Errorf("checkpoint postimage changed before persistence")
		}
		next.Committed[snapKey] = hash
	}
	if err := m.persist(&next); err != nil {
		return err
	}
	m.checkpoints[id] = &next
	return nil
}

// File rollback is not compensation for external/system effects.
var _ agent.CheckpointCommitRecorder = (*Manager)(nil)
