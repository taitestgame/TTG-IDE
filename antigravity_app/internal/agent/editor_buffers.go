package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"ttgide/internal/capabilities"
)

type FileConflict struct {
	Code     string `json:"code"`
	Path     string `json:"path"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
}

func (c *FileConflict) Error() string { b, _ := json.Marshal(c); return string(b) }

type EditorBuffer struct {
	Token     string `json:"token"`
	Path      string `json:"path"`
	Version   string `json:"version"`
	Content   string `json:"content"`
	Dirty     bool   `json:"dirty"`
	Namespace string `json:"namespace"`
	unlock    func()
}

// Editor reservations use the existing native/raw target fence. They are not a
// task owner. A reservation is acquired before the UI enables editing; dirty
// snapshots survive reopen, while an old process token never authorizes Save.
type EditorBuffers struct {
	mu      sync.Mutex
	entries map[string]*EditorBuffer
}

func NewEditorBuffers() *EditorBuffers { return &EditorBuffers{entries: map[string]*EditorBuffer{}} }

// DirtyForAnalysis only observes acknowledged draft state. Analysis neither
// reserves/releases an editor token nor saves or changes its contents.
func (s *EditorBuffers) DirtyForAnalysis(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.entries {
		if canonicalTarget(b.Path) == canonicalTarget(path) && b.Dirty {
			return true
		}
	}
	return false
}
func diskVersion(path string) (string, []byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), b, nil
}
func editorDraftPath(root, path string) string {
	h := sha256.Sum256([]byte(path))
	return filepath.Join(root, ".ttgide", "editor_drafts", hex.EncodeToString(h[:])+".json")
}
func persistEditorDraft(b *EditorBuffer) error {
	path := editorDraftPath(b.Namespace, b.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".buffer-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func persistEditorMarker(b *EditorBuffer) error {
	data, _ := json.Marshal(struct{ Token, Namespace, Path string }{b.Token, b.Namespace, b.Path})
	return os.WriteFile(editorMarkerPath(b.Path), data, 0600)
}
func removeEditorMarker(b *EditorBuffer) error {
	raw, err := os.ReadFile(editorMarkerPath(b.Path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var owner struct{ Token string }
	if json.Unmarshal(raw, &owner) != nil || owner.Token != b.Token {
		return &FileConflict{Code: "STALE_BUFFER_TOKEN", Path: b.Path}
	}
	return os.Remove(editorMarkerPath(b.Path))
}
func (s *EditorBuffers) Open(root, path string) (EditorBuffer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := filepath.Abs(root)
	if err != nil {
		return EditorBuffer{}, err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path = filepath.Clean(path)
	if err := VerifyWorkspaceTargetAtExecutionTime(root, path); err != nil {
		return EditorBuffer{}, err
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return EditorBuffer{}, &FileConflict{Code: "BUFFER_IS_DIRECTORY", Path: path}
	}
	for _, b := range s.entries {
		if b.Path == path && b.Namespace == root {
			return *b, nil
		}
	}
	unlock, err := lockWorkspaceTargetsCore(root, []string{path})
	if err != nil {
		return EditorBuffer{}, &FileConflict{Code: "TARGET_BUSY", Path: path}
	}
	if raw, err := os.ReadFile(editorMarkerPath(path)); err == nil {
		var owner struct{ Namespace, Path string }
		if json.Unmarshal(raw, &owner) != nil || owner.Namespace != root || owner.Path != path {
			unlock()
			return EditorBuffer{}, &FileConflict{Code: "BUFFER_NAMESPACE_CONFLICT", Path: path}
		}
	} else if !os.IsNotExist(err) {
		unlock()
		return EditorBuffer{}, err
	}
	version, data, err := diskVersion(path)
	if err != nil {
		unlock()
		return EditorBuffer{}, err
	}
	b := &EditorBuffer{Path: path, Namespace: root, Version: version, Content: string(data), unlock: unlock}
	if raw, err := os.ReadFile(editorDraftPath(root, path)); err == nil {
		var draft EditorBuffer
		if json.Unmarshal(raw, &draft) != nil || draft.Namespace != root || draft.Path != path {
			unlock()
			return EditorBuffer{}, &FileConflict{Code: "INVALID_BUFFER_CHECKPOINT", Path: path}
		}
		if draft.Dirty {
			b.Version, b.Content, b.Dirty = draft.Version, draft.Content, true
		}
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		unlock()
		return EditorBuffer{}, err
	}
	b.Token = hex.EncodeToString(nonce[:])
	if err := persistEditorDraft(b); err != nil {
		unlock()
		return EditorBuffer{}, err
	}
	if err := persistEditorMarker(b); err != nil {
		unlock()
		return EditorBuffer{}, err
	}
	s.entries[b.Token] = b
	return *b, nil
}
func (s *EditorBuffers) Update(token, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.entries[token]
	if b == nil {
		return &FileConflict{Code: "STALE_BUFFER_TOKEN"}
	}
	b.Content, b.Dirty = content, true
	return persistEditorDraft(b)
}
func (s *EditorBuffers) Save(ctx context.Context, token, version, content string, write func(context.Context, string, string) error) (EditorBuffer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.entries[token]
	if b == nil {
		return EditorBuffer{}, &FileConflict{Code: "STALE_BUFFER_TOKEN"}
	}
	if err := ctx.Err(); err != nil {
		return *b, err
	}
	actual, _, err := diskVersion(b.Path)
	if err != nil {
		return *b, err
	}
	if version != b.Version || actual != b.Version {
		return *b, &FileConflict{Code: "FILE_VERSION_CONFLICT", Path: b.Path, Expected: b.Version, Actual: actual}
	}
	if b.Dirty && b.Content != content {
		return *b, &FileConflict{Code: "BUFFER_REVISION_CONFLICT", Path: b.Path}
	}
	if err := write(capabilities.WithFilePreconditions(ctx, map[string]string{b.Path: b.Version}), b.Path, content); err != nil {
		return *b, err
	}
	actual, data, err := diskVersion(b.Path)
	if err != nil {
		return *b, err
	}
	if string(data) != content {
		return *b, &FileConflict{Code: "SAVE_READBACK_CONFLICT", Path: b.Path}
	}
	b.Content, b.Version, b.Dirty = content, actual, false
	if err := persistEditorDraft(b); err != nil {
		return *b, err
	}
	return *b, nil
}
func (s *EditorBuffers) Close(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.entries[token]
	if b == nil {
		return nil
	}
	if b.Dirty {
		return &FileConflict{Code: "DIRTY_BUFFER", Path: b.Path}
	}
	if err := removeEditorMarker(b); err != nil {
		return err
	}
	b.unlock()
	delete(s.entries, token)
	return nil
}

// Explicit conflict resolution preserves the draft in history. "rebase" only
// changes the next Save precondition; it never applies or merges the draft.
func (s *EditorBuffers) Resolve(token, version, decision string) (EditorBuffer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.entries[token]
	if b == nil {
		return EditorBuffer{}, &FileConflict{Code: "STALE_BUFFER_TOKEN"}
	}
	if b.Version != version {
		return *b, &FileConflict{Code: "BUFFER_REVISION_CONFLICT", Path: b.Path}
	}
	if decision != "reload" && decision != "rebase" {
		return *b, fmt.Errorf("explicit reload or rebase required")
	}
	actual, data, err := diskVersion(b.Path)
	if err != nil {
		return *b, err
	}
	if b.Dirty {
		history := filepath.Join(b.Namespace, ".ttgide", "editor_drafts", "history")
		if err := os.MkdirAll(history, 0700); err != nil {
			return *b, err
		}
		raw, _ := json.Marshal(b)
		h := sha256.Sum256(raw)
		f, err := os.OpenFile(filepath.Join(history, hex.EncodeToString(h[:])+".json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil && !os.IsExist(err) {
			return *b, err
		}
		if err == nil {
			_, err = f.Write(raw)
			if err == nil {
				err = f.Sync()
			}
			if e := f.Close(); err == nil {
				err = e
			}
			if err != nil {
				return *b, err
			}
		}
	}
	b.Version = actual
	if decision == "reload" {
		b.Content, b.Dirty = string(data), false
	}
	if err := persistEditorDraft(b); err != nil {
		return *b, err
	}
	return *b, nil
}
func (s *EditorBuffers) CloseClean() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.entries {
		if b.Dirty {
			return &FileConflict{Code: "DIRTY_BUFFER", Path: b.Path}
		}
	}
	for token, b := range s.entries {
		if err := removeEditorMarker(b); err != nil {
			return err
		}
		b.unlock()
		delete(s.entries, token)
	}
	return nil
}

// Shutdown preserves dirty checkpoints and releases OS handles only when this
// application is leaving. It never applies drafts to disk.
func (s *EditorBuffers) Shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, b := range s.entries {
		if !b.Dirty {
			_ = removeEditorMarker(b)
		}
		b.unlock()
		delete(s.entries, token)
	}
}
func CheckEditorDrafts(root string) error {
	files, err := filepath.Glob(filepath.Join(root, ".ttgide", "editor_drafts", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var b EditorBuffer
		if json.Unmarshal(raw, &b) != nil {
			return fmt.Errorf("invalid editor checkpoint: %s", path)
		}
		if b.Dirty {
			return &FileConflict{Code: "DIRTY_BUFFER", Path: b.Path}
		}
	}
	return nil
}
