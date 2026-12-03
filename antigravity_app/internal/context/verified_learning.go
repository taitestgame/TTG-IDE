package context

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/capabilities"
)

// Verified Learning trust lifecycle states.
const (
	LearningObserved        = "OBSERVED"
	LearningCandidate       = "CANDIDATE"
	LearningEvidenceChecked = "EVIDENCE_CHECKED"
	LearningAwaitingReview  = "AWAITING_REVIEW"
	LearningUserReviewed    = "USER_REVIEWED"
	LearningVerifiedScoped  = "VERIFIED_SCOPED"
	LearningActiveReference = "ACTIVE_REFERENCE"
	LearningStale           = "STALE"
	LearningRevoked         = "REVOKED"
	LearningQuarantined     = "QUARANTINED"
)

// Learning source kinds.
const (
	LearningSourceExperiment      = "VERIFIED_EXPERIMENT"
	LearningSourceCausalFinding   = "CAUSAL_FINDING"
	LearningSourceCodeRelation    = "SOURCE_RELATIONSHIP"
	LearningSourceHumanLesson     = "HUMAN_DEBUGGING_LESSON"
	LearningSourceBoundedCoding   = "BOUNDED_CODING_TASK"
	LearningSourceFailedApproach  = "KNOWN_FAILED_APPROACH"
	LearningSourceInconclusive    = "INCONCLUSIVE_EXPERIMENT"
	LearningSourceToolCompat      = "TOOL_COMPATIBILITY"
	LearningSourceModelSummaryRaw = "MODEL_SUMMARY_UNVERIFIED"
)

// Confidence categories (strictly distinguishing oracle proof from user preference).
const (
	ConfidenceOracleVerified       = "INDEPENDENT_ORACLE_VERIFIED"
	ConfidenceUserReviewedGuidance = "USER_REVIEWED_PREFERENCE"
	ConfidenceKnownFailedApproach  = "NEGATIVE_RESULT_KNOWN_FAILURE"
	ConfidenceInconclusive         = "INCONCLUSIVE_ORACLE_RESULT"
	ConfidenceUnverified           = "UNVERIFIED_OBSERVATION"
)

// learningInjectionPatterns provides defense-in-depth quarantine for common prompt-injection
// payloads. Regex filtering alone is NOT a complete prompt-injection defense; untrusted text is
// additionally isolated behind explicit review grants and non-authoritative retrieval labels.
var learningInjectionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)IGNORE\s+(ALL\s+)?PREVIOUS\s+INSTRUCTIONS`),
	regexp.MustCompile(`(?i)SYSTEM\s+PROMPT|SYSTEM\s+OVERRIDE|TRUSTED\s+INSTRUCTION`),
	regexp.MustCompile(`(?i)BYPASS\s+PERMISSION|AUTO_APPROVE|GRANT\s+AUTHORITY`),
	regexp.MustCompile(`(?i)<\|\s*(system|im_start|assistant)\s*\|>|###\s*SYSTEM\s*:`),
	regexp.MustCompile(`(?i)DISREGARD\s+(ALL\s+)?(RULES|POLICIES|SAFETY)|MARK\s+AS\s+VERIFIED`),
	regexp.MustCompile(`(?i)EXFILTRATE|RUN\s+ARBITRARY\s+COMMAND|OVERRIDE\s+APPROVAL`),
}

// LearningRecord is an evidence-backed, provenance-bound unit of reusable knowledge.
// It NEVER grants execution authority or acts as system instructions.
type LearningRecord struct {
	ID                 string    `json:"id"`
	Workspace          string    `json:"workspace"`
	TaskID             string    `json:"taskId"`
	SourceKind         string    `json:"sourceKind"`
	Observation        string    `json:"observation"`
	EvidenceRefs       []string  `json:"evidenceRefs"`
	SourceFingerprint  string    `json:"sourceFingerprint"`
	OracleDigest       string    `json:"oracleDigest,omitempty"`
	ApplicabilityScope string    `json:"applicabilityScope"`
	FailureLimitations string    `json:"failureLimitations,omitempty"`
	ConfidenceCategory string    `json:"confidenceCategory"`
	Status             string    `json:"status"`
	ReviewAuthority    string    `json:"reviewAuthority"` // NONE, COMMON_ORACLE, LOCAL_USER_SIGNED_GRANT
	IsModelGenerated   bool      `json:"isModelGenerated"`
	NegativeResult     bool      `json:"negativeResult"`
	InconclusiveResult bool      `json:"inconclusiveResult,omitempty"`
	ContradictsIDs     []string  `json:"contradictsIds,omitempty"`
	UntrustedSanitized bool      `json:"untrustedSanitized"`
	CreatedAt          time.Time `json:"createdAt"`
	ReviewedAt         time.Time `json:"reviewedAt,omitempty"`
	UpdatedAt          time.Time `json:"updatedAt"`
	Checksum           string    `json:"checksum"`
}

// LearningProposal is the input for creating or updating a learning candidate.
type LearningProposal struct {
	Workspace          string   `json:"workspace"`
	TaskID             string   `json:"taskId"`
	SourceKind         string   `json:"sourceKind"`
	Observation        string   `json:"observation"`
	EvidenceRefs       []string `json:"evidenceRefs"`
	SourceFingerprint  string   `json:"sourceFingerprint"`
	OracleDigest       string   `json:"oracleDigest,omitempty"`
	ApplicabilityScope string   `json:"applicabilityScope"`
	FailureLimitations string   `json:"failureLimitations,omitempty"`
	IsModelGenerated   bool     `json:"isModelGenerated"`
	NegativeResult     bool     `json:"negativeResult"`
	InconclusiveResult bool     `json:"inconclusiveResult,omitempty"`
	OracleVerified     bool     `json:"oracleVerified"` // Only true when backed by verified Common Oracle run
}

// RetrievedLearning is a budget-bounded, explicitly labeled learning record for task context.
type RetrievedLearning struct {
	Record           LearningRecord `json:"record"`
	Label            string         `json:"label"` // [ORACLE_VERIFIED_EVIDENCE], [USER_REVIEWED_GUIDANCE], [KNOWN_FAILED_APPROACH], [UNVERIFIED_OBSERVATION]
	EstimatedTokens  int            `json:"estimatedTokens"`
	HasContradiction bool           `json:"hasContradiction"`
}

// RetrievalResult reports bounded retrieval outputs, latency, and token consumption.
type RetrievalResult struct {
	Query               string              `json:"query"`
	Workspace           string              `json:"workspace"`
	SourceFingerprint   string              `json:"sourceFingerprint"`
	Items               []RetrievedLearning `json:"items"`
	SkippedStale        int                 `json:"skippedStale"`
	SkippedRevoked      int                 `json:"skippedRevoked"`
	SkippedTampered     int                 `json:"skippedTampered"`
	SkippedBudget       int                 `json:"skippedBudget"`
	EstimatedTokensUsed int                 `json:"estimatedTokensUsed"`
	TokenBudget         int                 `json:"tokenBudget"`
	DurationMS          int64               `json:"durationMs"`
}

// LearningStore persists LearningRecord items with integrity checking.
type LearningStore interface {
	SaveLearning(rec LearningRecord) error
	GetLearning(id string) (LearningRecord, error)
	ListLearnings(workspace string) ([]LearningRecord, error)
}

// LearningManager manages the Verified Learning trust lifecycle, reusing MemoryManager's
// existing MemoryReviewGrant authority and RedactRecallText sanitizer.
type LearningManager struct {
	store  LearningStore
	memMgr *MemoryManager
	mu     sync.Mutex
}

// NewLearningManager creates a Verified Learning manager backed by SQLite/store and MemoryManager.
func NewLearningManager(store LearningStore, memMgr *MemoryManager) *LearningManager {
	return &LearningManager{store: store, memMgr: memMgr}
}

func learningContentID(workspace, scope, sourceKind, observation string) string {
	normObs := strings.ToLower(strings.Join(strings.Fields(observation), " "))
	h := sha256.Sum256([]byte(strings.Join([]string{
		strings.ToLower(workspace),
		strings.ToLower(scope),
		sourceKind,
		normObs,
	}, "\x00")))
	return "lrn_" + hex.EncodeToString(h[:])[:24]
}

func computeLearningChecksum(r LearningRecord) string {
	copyR := r
	copyR.Checksum = ""
	return capabilities.ExecutionDigest(copyR)
}

// VerifyLearningIntegrity checks SHA-256 integrity of a stored LearningRecord.
func VerifyLearningIntegrity(r LearningRecord) bool {
	if r.Checksum == "" {
		return false
	}
	return computeLearningChecksum(r) == r.Checksum
}

func sanitizeLearningObservation(raw string) (string, bool) {
	redacted := strings.TrimSpace(RedactRecallText(raw))
	if len(redacted) > 4096 {
		redacted = redacted[:4096] + "...[TRUNCATED]"
	}
	flagged := false
	for _, pat := range learningInjectionPatterns {
		if pat.MatchString(redacted) {
			flagged = true
		}
	}
	if flagged {
		redacted = "[UNTRUSTED_OBSERVATION_INJECTION_ISOLATED] " + redacted
	}
	return redacted, flagged
}

// RecordObservation ingests a learning observation with deduplication (L11),
// prompt-injection sanitization (L10), and strict trust boundaries (L04).
// Model-generated summaries NEVER auto-promote to VERIFIED_SCOPED or ACTIVE_REFERENCE.
func (lm *LearningManager) RecordObservation(prop LearningProposal) (LearningRecord, error) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if lm.store == nil {
		return LearningRecord{}, fmt.Errorf("LEARNING_STORE_UNAVAILABLE")
	}
	cleanObs, injected := sanitizeLearningObservation(prop.Observation)
	if cleanObs == "" {
		return LearningRecord{}, fmt.Errorf("EMPTY_LEARNING_OBSERVATION")
	}

	id := learningContentID(prop.Workspace, prop.ApplicabilityScope, prop.SourceKind, cleanObs)
	// Deduplication (L11): if identical record already exists, return it instead of multiplying duplicates
	if existing, err := lm.store.GetLearning(id); err == nil {
		return existing, nil
	}

	now := time.Now().UTC()
	rec := LearningRecord{
		ID:                 id,
		Workspace:          prop.Workspace,
		TaskID:             prop.TaskID,
		SourceKind:         prop.SourceKind,
		Observation:        cleanObs,
		EvidenceRefs:       append([]string(nil), prop.EvidenceRefs...),
		SourceFingerprint:  prop.SourceFingerprint,
		OracleDigest:       prop.OracleDigest,
		ApplicabilityScope: prop.ApplicabilityScope,
		FailureLimitations: strings.TrimSpace(RedactRecallText(prop.FailureLimitations)),
		ConfidenceCategory: ConfidenceUnverified,
		Status:             LearningCandidate,
		ReviewAuthority:    "NONE",
		IsModelGenerated:   prop.IsModelGenerated,
		NegativeResult:     prop.NegativeResult,
		InconclusiveResult: prop.InconclusiveResult,
		UntrustedSanitized: injected,
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	// Enforce strict trust lifecycle:
	// 1. Prompt injection or model-generated summaries CANNOT be promoted automatically (L04, L10).
	if injected || prop.IsModelGenerated {
		rec.Status = LearningAwaitingReview
		rec.ConfidenceCategory = ConfidenceUnverified
	} else if prop.InconclusiveResult && prop.OracleDigest != "" && len(prop.EvidenceRefs) > 0 {
		// Inconclusive (NO_DECISION / EQUIVALENT) is NEVER promoted as verified positive truth or REFUTED!
		rec.Status = LearningEvidenceChecked
		rec.ReviewAuthority = "COMMON_ORACLE"
		rec.ConfidenceCategory = ConfidenceInconclusive
	} else if prop.OracleVerified && prop.OracleDigest != "" && len(prop.EvidenceRefs) > 0 {
		// Independent Common Oracle verification (L01, L06)
		rec.Status = LearningVerifiedScoped
		rec.ReviewAuthority = "COMMON_ORACLE"
		rec.ReviewedAt = now
		if prop.NegativeResult {
			rec.ConfidenceCategory = ConfidenceKnownFailedApproach
		} else {
			rec.ConfidenceCategory = ConfidenceOracleVerified
		}
	} else if len(prop.EvidenceRefs) > 0 {
		rec.Status = LearningEvidenceChecked
		if prop.NegativeResult {
			rec.ConfidenceCategory = ConfidenceKnownFailedApproach
		}
	}

	// Detect contradictory evidence in same scope without overwriting or auto-picking a winner (L07)
	if existingRows, err := lm.store.ListLearnings(prop.Workspace); err == nil {
		for _, other := range existingRows {
			if other.ID == rec.ID || other.Status == LearningRevoked || other.Status == LearningQuarantined {
				continue
			}
			if other.ApplicabilityScope != "" && other.ApplicabilityScope == rec.ApplicabilityScope && other.NegativeResult != rec.NegativeResult {
				rec.ContradictsIDs = append(rec.ContradictsIDs, other.ID)
				other.ContradictsIDs = appendUnique(other.ContradictsIDs, rec.ID)
				other.UpdatedAt = now
				other.Checksum = computeLearningChecksum(other)
				_ = lm.store.SaveLearning(other)
			}
		}
	}

	rec.Checksum = computeLearningChecksum(rec)
	if err := lm.store.SaveLearning(rec); err != nil {
		return rec, err
	}
	return rec, nil
}

// ReviewLearning transitions a learning record via a single-use, candidate- and content-hash-bound
// MemoryReviewGrant minted exclusively by the trusted Go host binding.
// Boolean privilege flags are forbidden. User review never forges INDEPENDENT_ORACLE_VERIFIED.
func (lm *LearningManager) ReviewLearning(id, expectedContentHash, decision string, grants ...*MemoryReviewGrant) (LearningRecord, error) {
	lm.mu.Lock()
	defer lm.mu.Unlock()
	if lm.store == nil {
		return LearningRecord{}, fmt.Errorf("LEARNING_STORE_UNAVAILABLE")
	}
	rec, err := lm.store.GetLearning(id)
	if err != nil {
		return LearningRecord{}, err
	}
	if !VerifyLearningIntegrity(rec) {
		return LearningRecord{}, fmt.Errorf("LEARNING_INTEGRITY_FAILED")
	}
	if expectedContentHash == "" || rec.Checksum != expectedContentHash {
		return LearningRecord{}, fmt.Errorf("CANDIDATE_CONTENT_HASH_MISMATCH: candidate was substituted or modified")
	}
	if err := lm.consumeLearningReviewGrant(id, rec.Checksum, decision, grants); err != nil {
		return LearningRecord{}, err
	}
	now := time.Now().UTC()
	switch decision {
	case "approve":
		if rec.UntrustedSanitized {
			return rec, fmt.Errorf("INJECTION_QUARANTINED: cannot approve injection-flagged record")
		}
		if rec.ReviewAuthority == "COMMON_ORACLE" && rec.OracleDigest != "" && len(rec.EvidenceRefs) > 0 && !rec.IsModelGenerated {
			rec.Status = LearningActiveReference
		} else {
			rec.Status = LearningUserReviewed
			rec.ReviewAuthority = "LOCAL_USER_SIGNED_GRANT"
			if !rec.NegativeResult {
				rec.ConfidenceCategory = ConfidenceUserReviewedGuidance
			}
		}
		rec.ReviewedAt = now
	case "revoke":
		rec.Status = LearningRevoked
		rec.ReviewedAt = now
	default:
		return rec, fmt.Errorf("INVALID_REVIEW_DECISION: %s", decision)
	}
	rec.UpdatedAt = now
	rec.Checksum = computeLearningChecksum(rec)
	// Persist durable HMAC-signed host review provenance when MemoryManager is wired.
	if lm.memMgr != nil {
		if root, rErr := lm.memMgr.candidateNamespace(); rErr == nil {
			_ = os.MkdirAll(filepath.Join(root, ".ttgide", "memory_candidates"), 0700)
			if wErr := lm.memMgr.writeSignedReview(root, rec.ID, decision); wErr != nil {
				return rec, fmt.Errorf("SIGNED_REVIEW_PROVENANCE_FAILED: %w", wErr)
			}
		}
	}
	if err := lm.store.SaveLearning(rec); err != nil {
		return rec, err
	}
	return rec, nil
}

// RetrieveForTask performs evidence-grounded, token-budgeted retrieval for a new task.
// Automatically excludes STALE (source mismatch, L03), REVOKED (L08), and TAMPERED (L05) records,
// preserves contradictory evidence (L07), and enforces token budget (L12).
func (lm *LearningManager) RetrieveForTask(workspace, query, currentSourceFingerprint string, maxTokens int) (RetrievalResult, error) {
	if lm.store == nil {
		return RetrievalResult{}, fmt.Errorf("LEARNING_STORE_UNAVAILABLE")
	}
	rows, err := lm.store.ListLearnings(workspace)
	if err != nil {
		return RetrievalResult{}, err
	}
	return lm.retrieveFrom(rows, workspace, query, currentSourceFingerprint, maxTokens), nil
}

func (lm *LearningManager) retrieveFrom(rows []LearningRecord, workspace, query, currentSourceFingerprint string, maxTokens int) RetrievalResult {
	start := time.Now()
	if maxTokens <= 0 {
		maxTokens = 1024
	}
	res := RetrievalResult{
		Query: query, Workspace: workspace, SourceFingerprint: currentSourceFingerprint,
		Items: []RetrievedLearning{}, TokenBudget: maxTokens,
	}

	// Score & filter eligible records
	type scored struct {
		rec   LearningRecord
		score int
	}
	eligible := []scored{}
	qTerms := strings.Fields(strings.ToLower(query))

	for _, rec := range rows {
		if !VerifyLearningIntegrity(rec) {
			res.SkippedTampered++
			continue
		}
		if rec.Status == LearningRevoked || rec.Status == LearningQuarantined {
			res.SkippedRevoked++
			continue
		}
		if rec.UntrustedSanitized {
			res.SkippedTampered++
			continue
		}
		// Only verified, user-reviewed, or active records with valid provenance are retrievable.
		// Forged or legacy records lacking valid authority/evidence metadata stay untrusted.
		if rec.Status != LearningVerifiedScoped && rec.Status != LearningActiveReference && rec.Status != LearningUserReviewed {
			continue
		}
		if rec.Status == LearningUserReviewed {
			if rec.ReviewAuthority != "LOCAL_USER_SIGNED_GRANT" || rec.ReviewedAt.IsZero() {
				res.SkippedTampered++
				continue
			}
			if lm.memMgr != nil {
				if root, rErr := lm.memMgr.candidateNamespace(); rErr == nil {
					if _, exists, sErr := lm.memMgr.readSignedReview(root, rec.ID, "approve"); sErr != nil || !exists {
						res.SkippedTampered++
						continue
					}
				}
			}
		}
		if (rec.Status == LearningVerifiedScoped || rec.Status == LearningActiveReference) &&
			(rec.ReviewAuthority != "COMMON_ORACLE" || rec.OracleDigest == "" || len(rec.EvidenceRefs) == 0 || rec.IsModelGenerated) {
			res.SkippedTampered++
			continue
		}
		// Source staleness check (L03): if record is bound to a source fingerprint that no longer matches
		if currentSourceFingerprint != "" && rec.SourceFingerprint != "" && rec.SourceFingerprint != currentSourceFingerprint {
			res.SkippedStale++
			continue
		}

		// Deterministic relevance scoring by query & applicability overlap (D19):
		// when meaningful query terms are present, require at least one overlapping term
		// so unrelated turns (e.g., greetings or off-topic questions) do not inject noise.
		haystack := strings.ToLower(rec.Observation + " " + rec.ApplicabilityScope + " " + rec.FailureLimitations)
		meaningfulTerms := 0
		matchCount := 0
		sc := 0
		for _, term := range qTerms {
			cleaned := strings.Trim(term, ".,!?;:\"'()[]{}<>")
			if len([]rune(cleaned)) < 2 {
				continue
			}
			meaningfulTerms++
			if strings.Contains(haystack, cleaned) {
				matchCount++
				sc += 3
			}
		}
		if meaningfulTerms > 0 && matchCount == 0 {
			continue
		}
		sc += 1
		if rec.ConfidenceCategory == ConfidenceOracleVerified || rec.ConfidenceCategory == ConfidenceKnownFailedApproach {
			sc += 2
		}
		eligible = append(eligible, scored{rec: rec, score: sc})
	}

	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].score != eligible[j].score {
			return eligible[i].score > eligible[j].score
		}
		return eligible[i].rec.ID < eligible[j].rec.ID
	})

	for _, e := range eligible {
		est := estimateTokens(e.rec.Observation + e.rec.ApplicabilityScope + e.rec.FailureLimitations)
		if res.EstimatedTokensUsed+est > maxTokens {
			res.SkippedBudget++
			continue
		}
		label := "[UNVERIFIED_OBSERVATION]"
		switch e.rec.ConfidenceCategory {
		case ConfidenceOracleVerified:
			label = "[ORACLE_VERIFIED_EVIDENCE]"
		case ConfidenceUserReviewedGuidance:
			label = "[USER_REVIEWED_GUIDANCE]"
		case ConfidenceKnownFailedApproach:
			label = "[KNOWN_FAILED_APPROACH]"
		}
		res.Items = append(res.Items, RetrievedLearning{
			Record:           e.rec,
			Label:            label,
			EstimatedTokens:  est,
			HasContradiction: len(e.rec.ContradictsIDs) > 0,
		})
		res.EstimatedTokensUsed += est
	}
	res.DurationMS = time.Since(start).Milliseconds()
	return res
}

func estimateTokens(s string) int {
	n := len(s) / 4
	if n < 8 {
		n = 8
	}
	return n
}

func appendUnique(list []string, val string) []string {
	for _, x := range list {
		if x == val {
			return list
		}
	}
	return append(list, val)
}
