package context

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// MemoryReviewGrant is minted only by the trusted Go host review binding. It is
// not a model tool and cannot be constructed from JSON or reused across stores.
// This OS-local trust boundary does not defend against arbitrary same-user code.
type MemoryReviewGrant struct {
	owner               *MemoryManager
	learningOwner       *LearningManager
	candidate, decision string
	contentHash         string
	expires             time.Time
	used                atomic.Bool
	revoked             atomic.Bool
}

// Revoke invalidates a minted MemoryReviewGrant so it cannot be consumed.
func (g *MemoryReviewGrant) Revoke() {
	if g != nil {
		g.revoked.Store(true)
	}
}

// AuthorizeLocalLearningReview mints a single-use, content-hash-bound, expiring MemoryReviewGrant
// exclusively for the trusted Go desktop host binding. Reuses MemoryReviewGrant without creating
// a second trust authority.
func (lm *LearningManager) AuthorizeLocalLearningReview(id, expectedContentHash, decision string) (*MemoryReviewGrant, error) {
	if lm == nil || lm.store == nil {
		return nil, fmt.Errorf("LEARNING_STORE_UNAVAILABLE")
	}
	rec, err := lm.store.GetLearning(id)
	if err != nil {
		return nil, err
	}
	if !VerifyLearningIntegrity(rec) {
		return nil, fmt.Errorf("LEARNING_INTEGRITY_FAILED")
	}
	if expectedContentHash == "" || rec.Checksum != expectedContentHash {
		return nil, fmt.Errorf("CANDIDATE_CONTENT_HASH_MISMATCH: stale or substituted learning candidate")
	}
	switch decision {
	case "approve", "revoke":
	default:
		return nil, fmt.Errorf("INVALID_HOST_LEARNING_DECISION: %s", decision)
	}
	if decision == "approve" && rec.UntrustedSanitized {
		return nil, fmt.Errorf("INJECTION_QUARANTINED: cannot mint approval grant for injection-flagged record")
	}
	return &MemoryReviewGrant{
		learningOwner: lm,
		candidate:     id,
		contentHash:   expectedContentHash,
		decision:      decision,
		expires:       time.Now().Add(2 * time.Minute),
	}, nil
}

func (lm *LearningManager) consumeLearningReviewGrant(id, contentHash, decision string, grants []*MemoryReviewGrant) error {
	if len(grants) != 1 || grants[0] == nil {
		return fmt.Errorf("HOST_MEMORY_REVIEW_REQUIRED: model or caller cannot self-approve learning")
	}
	g := grants[0]
	if g.learningOwner != lm || g.candidate != id || g.contentHash == "" || g.contentHash != contentHash || g.decision != decision || g.revoked.Load() || !time.Now().Before(g.expires) || !g.used.CompareAndSwap(false, true) {
		return fmt.Errorf("INVALID_HOST_MEMORY_REVIEW_GRANT")
	}
	return nil
}

func (m *MemoryManager) AuthorizeLocalMemoryReview(id, expected, decision string) (*MemoryReviewGrant, error) {
	root, err := m.candidateNamespace()
	if err != nil {
		return nil, err
	}
	if _, err = m.readCandidate(root, id); err != nil {
		return nil, err
	}
	if id != expected {
		return nil, fmt.Errorf("stale candidate identity")
	}
	switch decision {
	case "approve", "revoke", "delete", "correct":
	default:
		return nil, fmt.Errorf("invalid host review decision")
	}
	return &MemoryReviewGrant{owner: m, candidate: id, decision: decision, expires: time.Now().Add(2 * time.Minute)}, nil
}
func (m *MemoryManager) consumeMemoryReviewGrant(id, decision string, grants []*MemoryReviewGrant) error {
	if len(grants) != 1 || grants[0] == nil {
		return fmt.Errorf("HOST_MEMORY_REVIEW_REQUIRED")
	}
	g := grants[0]
	if g.owner != m || g.candidate != id || g.decision != decision || !time.Now().Before(g.expires) || !g.used.CompareAndSwap(false, true) {
		return fmt.Errorf("INVALID_HOST_MEMORY_REVIEW_GRANT")
	}
	return nil
}

// AuthorizeLocalSkillActivation mints a single-use, content-hash-bound, expiring MemoryReviewGrant
// for activating a staged skill candidate via the trusted Go host binding.
func (m *MemoryManager) AuthorizeLocalSkillActivation(skillName, expectedContentSHA256 string) (*MemoryReviewGrant, error) {
	if m == nil {
		return nil, fmt.Errorf("MEMORY_MANAGER_UNAVAILABLE")
	}
	if skillName == "" || expectedContentSHA256 == "" {
		return nil, fmt.Errorf("INVALID_SKILL_ACTIVATION_BINDING: skill_name and expected_content_sha256 are required")
	}
	return &MemoryReviewGrant{
		owner:       m,
		candidate:   "skill:" + skillName,
		contentHash: expectedContentSHA256,
		decision:    "approve",
		expires:     time.Now().Add(2 * time.Minute),
	}, nil
}

// ConsumeSkillActivationGrant verifies, consumes (single-use CAS), and writes durable HMAC-signed
// host review provenance for a skill activation grant.
func (m *MemoryManager) ConsumeSkillActivationGrant(skillName, actualContentSHA256 string, grant *MemoryReviewGrant) error {
	if m == nil {
		return fmt.Errorf("MEMORY_MANAGER_UNAVAILABLE")
	}
	if grant == nil {
		return fmt.Errorf("HOST_SKILL_APPROVAL_REQUIRED: model or caller cannot self-approve skill activation")
	}
	expectedCandidate := "skill:" + skillName
	if grant.owner != m || grant.candidate != expectedCandidate || grant.contentHash == "" || grant.contentHash != actualContentSHA256 || grant.decision != "approve" || grant.revoked.Load() || !time.Now().Before(grant.expires) || !grant.used.CompareAndSwap(false, true) {
		return fmt.Errorf("INVALID_HOST_SKILL_ACTIVATION_GRANT")
	}
	if root, err := m.candidateNamespace(); err == nil {
		_ = os.MkdirAll(filepath.Join(root, ".ttgide", "memory_candidates"), 0700)
		safeReviewID := "skill_" + skillName + "_" + actualContentSHA256
		if wErr := m.writeSignedReview(root, safeReviewID, "approve"); wErr != nil {
			return fmt.Errorf("SIGNED_SKILL_REVIEW_PROVENANCE_FAILED: %w", wErr)
		}
	}
	return nil
}

type signedMemoryReview struct {
	Version   int    `json:"version"`
	Candidate string `json:"candidate"`
	Namespace string `json:"namespace"`
	Decision  string `json:"decision"`
	Reviewer  string `json:"reviewer"`
	At        string `json:"at"`
	MAC       string `json:"mac"`
}

func (m *MemoryManager) memoryReviewKey(root string, create bool) ([]byte, error) {
	path := filepath.Join(root, ".ttgide", "memory_candidates", ".review-key-v2")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) && create {
		b = make([]byte, 32)
		if _, err = rand.Read(b); err != nil {
			return nil, err
		}
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if os.IsExist(e) {
			return m.memoryReviewKey(root, false)
		}
		if e != nil {
			return nil, e
		}
		_, e = f.Write(b)
		if e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e != nil {
			return nil, e
		}
		if closeErr != nil {
			return nil, closeErr
		}
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("invalid host review key")
	}
	return b, nil
}
func reviewMAC(key []byte, v signedMemoryReview) string {
	v.MAC = ""
	b, _ := json.Marshal(v)
	h := hmac.New(sha256.New, key)
	_, _ = h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
func (m *MemoryManager) readSignedReview(root, id, decision string) (signedMemoryReview, bool, error) {
	var v signedMemoryReview
	b, err := os.ReadFile(filepath.Join(root, ".ttgide", "memory_candidates", id+"."+decision+".v2"))
	if os.IsNotExist(err) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	key, err := m.memoryReviewKey(root, false)
	if err != nil {
		return v, true, err
	}
	if json.Unmarshal(b, &v) != nil || v.Version != 2 || v.Candidate != id || v.Namespace != root || v.Decision != decision || v.Reviewer != "local_user" || !hmac.Equal([]byte(v.MAC), []byte(reviewMAC(key, v))) {
		return v, true, fmt.Errorf("invalid signed host review provenance")
	}
	return v, true, nil
}
func (m *MemoryManager) writeSignedReview(root, id, decision string) error {
	key, err := m.memoryReviewKey(root, true)
	if err != nil {
		return err
	}
	v := signedMemoryReview{Version: 2, Candidate: id, Namespace: root, Decision: decision, Reviewer: "local_user", At: time.Now().UTC().Format(time.RFC3339Nano)}
	v.MAC = reviewMAC(key, v)
	b, _ := json.Marshal(v)
	path := filepath.Join(root, ".ttgide", "memory_candidates", id+"."+decision+".v2")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		_, _, err = m.readSignedReview(root, id, decision)
		return err
	}
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
