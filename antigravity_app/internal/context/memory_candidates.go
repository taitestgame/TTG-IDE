package context

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type MemoryCandidate struct {
	ID         string `json:"id"`
	Namespace  string `json:"namespace"`
	Kind       string `json:"kind"`
	Content    string `json:"content"`
	Source     string `json:"source"`
	SourceHash string `json:"sourceHash"`
	CreatedAt  string `json:"createdAt"`
	Status     string `json:"status"`
}

func candidateDigest(namespace, kind, content, source, sourceHash string) string {
	h := sha256.Sum256([]byte(strings.Join([]string{namespace, kind, content, source, sourceHash}, "\x00")))
	return hex.EncodeToString(h[:])
}
func (m *MemoryManager) candidateNamespace() (string, error) {
	m.mu.RLock()
	root := m.workspacePath
	m.mu.RUnlock()
	if root == "" {
		return "", fmt.Errorf("candidate namespace unavailable")
	}
	return filepath.Abs(root)
}
func (m *MemoryManager) ProposeMemory(kind, content, source, sourceHash string) (MemoryCandidate, error) {
	root, err := m.candidateNamespace()
	if err != nil {
		return MemoryCandidate{}, err
	}
	content = strings.TrimSpace(RedactRecallText(content))
	if content == "" || len(content) > 32*1024 || len(source) > 1024 || len(sourceHash) > 128 {
		return MemoryCandidate{}, fmt.Errorf("invalid bounded memory candidate")
	}
	switch kind {
	case "lesson", "preference", "skill", "operations":
	default:
		return MemoryCandidate{}, fmt.Errorf("unsupported candidate kind")
	}
	c := MemoryCandidate{Namespace: root, Kind: kind, Content: content, Source: source, SourceHash: sourceHash, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Status: "UNVERIFIED"}
	c.ID = candidateDigest(root, kind, content, source, sourceHash)
	dir := filepath.Join(root, ".ttgide", "memory_candidates")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return c, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return c, err
	}
	if len(entries) > 4096 {
		return c, fmt.Errorf("candidate capacity reached; review/delete candidates explicitly")
	}
	data, _ := json.Marshal(c)
	path := filepath.Join(dir, c.ID+".json")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		return m.readCandidate(root, c.ID)
	}
	if err != nil {
		return c, err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	return c, err
}
func validCandidateID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 32
}
func (m *MemoryManager) readCandidate(root, id string) (MemoryCandidate, error) {
	return m.readCandidateWithDeleted(root, id, false)
}

func (m *MemoryManager) readCandidateWithDeleted(root, id string, includeDeleted bool) (MemoryCandidate, error) {
	if !validCandidateID(id) {
		return MemoryCandidate{}, fmt.Errorf("invalid candidate identity")
	}
	raw, err := os.ReadFile(filepath.Join(root, ".ttgide", "memory_candidates", id+".json"))
	if err != nil {
		return MemoryCandidate{}, err
	}
	var c MemoryCandidate
	if json.Unmarshal(raw, &c) != nil || c.Namespace != root || c.ID != id || candidateDigest(c.Namespace, c.Kind, c.Content, c.Source, c.SourceHash) != id {
		return c, fmt.Errorf("candidate provenance/hash mismatch")
	}
	c.Status = "UNVERIFIED"
	base := filepath.Join(root, ".ttgide", "memory_candidates", id)
	for _, decision := range []string{"approve", "revoke", "delete"} {
		raw, err := os.ReadFile(base + "." + decision)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return c, err
		}
		var review map[string]string
		if json.Unmarshal(raw, &review) != nil || review["candidate"] != id || review["namespace"] != root || review["reviewer"] != "local_user" || review["decision"] != decision {
			return c, fmt.Errorf("invalid review provenance")
		}
		switch decision {
		case "approve":
			c.Status = "LEGACY_REVIEW_UNVERIFIED"
		case "revoke":
			if c.Status != "DELETED" {
				c.Status = "REVOKED"
			}
		case "delete":
			c.Status = "DELETED"
		}
	}
	for _, decision := range []string{"approve", "revoke", "delete"} {
		review, exists, err := m.readSignedReview(root, id, decision)
		if err != nil {
			return c, err
		}
		if !exists {
			continue
		}
		_ = review
		switch decision {
		case "approve":
			if c.Status != "REVOKED" && c.Status != "DELETED" {
				c.Status = "USER_REVIEWED"
			}
		case "revoke":
			if c.Status != "DELETED" {
				c.Status = "REVOKED"
			}
		case "delete":
			c.Status = "DELETED"
		}
	}
	if c.Status == "DELETED" && !includeDeleted {
		c.Content = ""
	}
	return c, nil
}

func (m *MemoryManager) MemoryCandidates() ([]MemoryCandidate, error) {
	return m.candidatesForReview(false)
}

// MemoryProjectionCandidates includes deleted content solely for excluding it from model history.
func (m *MemoryManager) MemoryProjectionCandidates() ([]MemoryCandidate, error) {
	return m.candidatesForReview(true)
}

func (m *MemoryManager) candidatesForReview(includeDeleted bool) ([]MemoryCandidate, error) {
	root, err := m.candidateNamespace()
	if err != nil {
		return nil, err
	}
	paths, err := filepath.Glob(filepath.Join(root, ".ttgide", "memory_candidates", "*.json"))
	if err != nil {
		return nil, err
	}
	if !includeDeleted && len(paths) > 1024 {
		paths = paths[len(paths)-1024:]
	}
	rows := []MemoryCandidate{}
	for _, p := range paths {
		c, err := m.readCandidateWithDeleted(root, strings.TrimSuffix(filepath.Base(p), ".json"), includeDeleted)
		if err != nil {
			return nil, err
		}
		if includeDeleted || c.Status != "DELETED" {
			rows = append(rows, c)
		}
	}
	return rows, nil
}

// This API is for an explicit local user review. It is deliberately absent from
// model tools. Reviewed guidance is labeled USER_REVIEWED, never a verified fact
// or a receipt. Revocation/delete dominate an earlier approval; reapproval needs
// a new corrected candidate. Existing historical memory is never modified.
func (m *MemoryManager) ReviewMemoryCandidate(id, expectedID, decision string, grants ...*MemoryReviewGrant) (MemoryCandidate, error) {
	root, err := m.candidateNamespace()
	if err != nil {
		return MemoryCandidate{}, err
	}
	c, err := m.readCandidate(root, id)
	if err != nil {
		return c, err
	}
	if id != expectedID {
		return c, fmt.Errorf("stale candidate hash")
	}
	if err := m.consumeMemoryReviewGrant(id, decision, grants); err != nil {
		return c, err
	}
	switch decision {
	case "approve", "revoke", "delete":
	default:
		return c, fmt.Errorf("invalid review decision")
	}
	if decision == "approve" && (c.Status == "REVOKED" || c.Status == "DELETED") {
		return c, fmt.Errorf("corrected candidate required")
	}
	if err := m.writeSignedReview(root, id, decision); err != nil {
		return c, err
	}
	return m.readCandidate(root, id)
}

func (m *MemoryManager) CorrectMemoryCandidate(id, expectedID, content string, grants ...*MemoryReviewGrant) (MemoryCandidate, error) {
	root, err := m.candidateNamespace()
	if err != nil {
		return MemoryCandidate{}, err
	}
	old, err := m.readCandidate(root, id)
	if err != nil {
		return old, err
	}
	if expectedID != id {
		return old, fmt.Errorf("stale candidate hash")
	}
	if err := m.consumeMemoryReviewGrant(id, "correct", grants); err != nil {
		return old, err
	}
	next, err := m.ProposeMemory(old.Kind, content, "user-correction:"+id, id)
	if err != nil {
		return next, err
	}
	if err = m.writeSignedReview(root, id, "revoke"); err != nil {
		return next, err
	}
	return next, nil
}
