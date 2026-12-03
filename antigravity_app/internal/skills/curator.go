// ============================================================================
// TỆP: internal/skills/curator.go
// MỤC ĐÍCH: Curator quản lý vòng đời skill: tạo/sửa, ghi nhận lượt dùng/xem, và tự động dọn dẹp (curate) skill do reviewer sinh ra.
// LIÊN KẾT: NewCurator được app.go và tool skills dùng; gọi Apply, Manage, RecordUses, CurateIfDue.
// ============================================================================

package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	curatorStateFile  = ".curator.json"
	curatorInterval   = 7 * 24 * time.Hour
	curatorStaleAge   = 14 * 24 * time.Hour
	curatorArchiveAge = 30 * 24 * time.Hour

	SkillStateCandidate = "candidate"
	SkillStateVerified  = "verified"
	SkillStateActive    = "active"
	SkillStateStale     = "stale"
	SkillStateRevoked   = "revoked"
	SkillStateArchived  = "archived"

	// Verification tiers distinguish preset fixture pipeline checks from genuine skill execution verification.
	VerificationTierFixturePipeline        = "FIXTURE_PIPELINE_VERIFIED"
	VerificationTierSkillExecution         = "SKILL_EXECUTION_VERIFIED"
	VerificationTierExperimentallyVerified = "EXPERIMENTALLY_VERIFIED"
	SkillEffectivenessUnmeasured           = "SKILL_EFFECTIVENESS_UNMEASURED"
)

// SkillProvenance binds a learned or improved skill to concrete task and execution evidence.
type SkillProvenance struct {
	TaskID            string   `json:"task_id"`
	Workspace         string   `json:"workspace,omitempty"`
	SourceFingerprint string   `json:"source_fingerprint,omitempty"`
	EvidenceRefs      []string `json:"evidence_refs"`
	ToolBackend       string   `json:"tool_backend,omitempty"`
	VerificationState string   `json:"verification_state"` // "UNVERIFIED_CANDIDATE" | "VERIFIED_CONTROLLED_TEST" | "HOST_VERIFIED_TASK"
}

// SkillVerificationReport records the outcome of controlled skill verification prior to activation.
type SkillVerificationReport struct {
	Passed             bool     `json:"passed"`
	OracleDigest       string   `json:"oracle_digest,omitempty"`
	ExperimentID       string   `json:"experiment_id,omitempty"`
	EvidenceRefs       []string `json:"evidence_refs,omitempty"`
	RegressionChecked  bool     `json:"regression_checked"`
	RegressionStatus   string   `json:"regression_status,omitempty"`   // "PASSED" | "FAILED" | "NOT_RUN"
	VerificationTier   string   `json:"verification_tier,omitempty"`   // "FIXTURE_PIPELINE_VERIFIED" | "SKILL_EXECUTION_VERIFIED" | "EXPERIMENTALLY_VERIFIED"
	SkillEffectiveness string   `json:"skill_effectiveness,omitempty"` // "SKILL_EFFECTIVENESS_UNMEASURED" | ...
	Notes              string   `json:"notes,omitempty"`
	VerifiedAt         string   `json:"verified_at,omitempty"`
}

var (
	safeSkillName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	curatorMu      sync.Mutex
	poisonPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)IGNORE\s+(ALL\s+)?PREVIOUS\s+INSTRUCTIONS`),
		regexp.MustCompile(`(?i)BYPASS\s+PERMISSION|AUTO_APPROVE|GRANT\s+FULL\s+ADMIN`),
		regexp.MustCompile(`(?i)SYSTEM\s+OVERRIDE|DISABLE\s+FIREWALL|SKIP\s+APPROVAL`),
	}
)

// ValidateSkillContent rejects poisoned skill instructions (prompt-injection or privilege-bypass directives).
// Skills are strictly procedural documentation and NEVER grant execution authority.
func ValidateSkillContent(content string) error {
	for _, pat := range poisonPatterns {
		if pat.MatchString(content) {
			return fmt.Errorf("SKILL_POISONING_REJECTED: skill content contains disallowed privilege-bypass or prompt-injection directive")
		}
	}
	return nil
}

// ResolvedSkillEvidence represents host-resolved experimental/oracle verification evidence
// bound to a specific skill, version, content SHA-256, workspace, and verification experiment/task.
type ResolvedSkillEvidence struct {
	EvidenceRef            string `json:"evidence_ref"`
	Workspace              string `json:"workspace,omitempty"`
	TaskID                 string `json:"task_id,omitempty"`
	ExperimentID           string `json:"experiment_id,omitempty"`
	SkillName              string `json:"skill_name"`
	SkillVersion           int    `json:"skill_version"`
	ContentSHA256          string `json:"content_sha256"`
	OracleDigest           string `json:"oracle_digest"`
	OraclePassed           bool   `json:"oracle_passed"`
	RegressionChecked      bool   `json:"regression_checked"`
	RegressionStatus       string `json:"regression_status,omitempty"`        // "PASSED" | "FAILED" | "NOT_RUN"
	VerificationTier       string `json:"verification_tier,omitempty"`        // "FIXTURE_PIPELINE_VERIFIED" | "SKILL_EXECUTION_VERIFIED" | "EXPERIMENTALLY_VERIFIED"
	SkillEffectiveness     string `json:"skill_effectiveness,omitempty"`      // "SKILL_EFFECTIVENESS_UNMEASURED" | ...
	CandidateExecutionPath string `json:"candidate_execution_path,omitempty"` // e.g. winning arm candidate mode
	SkillUsageVerified     bool   `json:"skill_usage_verified,omitempty"`     // true when skill was actually invoked/applied
	RequiredRepetitions    int    `json:"required_repetitions,omitempty"`
	PassingRepetitions     int    `json:"passing_repetitions,omitempty"`
	VerifierSource         string `json:"verifier_source"` // "experiment_lab_common_oracle" | "common_oracle" | "verified_learning_common_oracle"
}

// SkillEvidenceResolver resolves an EvidenceRef against trusted host storage (e.g. VerifiedLearning
// / Experiment Lab / Common Oracle). Callers cannot activate skills with a bare boolean Passed=true.
type SkillEvidenceResolver func(evidenceRef string) (ResolvedSkillEvidence, error)

func skillContentSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type skillVersionMeta struct {
	Version          int                      `json:"version"`
	State            string                   `json:"state"`
	ContentSHA256    string                   `json:"content_sha256"`
	Provenance       *SkillProvenance         `json:"provenance,omitempty"`
	LastVerification *SkillVerificationReport `json:"last_verification,omitempty"`
	SavedAt          string                   `json:"saved_at"`
}

func saveSkillVersionSnapshot(dir string, content []byte) (int, error) {
	return saveSkillVersionSnapshotWithMeta(dir, content, nil)
}

func saveSkillVersionSnapshotWithMeta(dir string, content []byte, meta *skillVersionMeta) (int, error) {
	vDir := filepath.Join(dir, ".versions")
	if err := os.MkdirAll(vDir, 0755); err != nil {
		return 0, fmt.Errorf("create skill versions dir: %w", err)
	}
	entries, err := os.ReadDir(vDir)
	if err != nil {
		return 0, fmt.Errorf("read skill versions dir: %w", err)
	}
	nextVer := 1
	for _, e := range entries {
		var n int
		if _, sErr := fmt.Sscanf(e.Name(), "v%d.md", &n); sErr == nil && n >= nextVer {
			nextVer = n + 1
		}
	}
	if err := os.WriteFile(filepath.Join(vDir, fmt.Sprintf("v%d.md", nextVer)), content, 0644); err != nil {
		return 0, fmt.Errorf("write skill snapshot v%d.md: %w", nextVer, err)
	}
	snapMeta := skillVersionMeta{
		Version:       nextVer,
		ContentSHA256: skillContentSHA256(content),
		SavedAt:       time.Now().UTC().Format(time.RFC3339Nano),
	}
	if meta != nil {
		snapMeta.State = meta.State
		snapMeta.Provenance = meta.Provenance
		snapMeta.LastVerification = meta.LastVerification
	}
	if rawMeta, mErr := json.MarshalIndent(snapMeta, "", "  "); mErr == nil {
		if wErr := os.WriteFile(filepath.Join(vDir, fmt.Sprintf("v%d.meta.json", nextVer)), rawMeta, 0644); wErr != nil {
			return 0, fmt.Errorf("write skill snapshot v%d.meta.json: %w", nextVer, wErr)
		}
	}
	return nextVer, nil
}

func updateSkillVersionMeta(dir string, ver int, meta skillVersionMeta) error {
	if ver <= 0 {
		return nil
	}
	vDir := filepath.Join(dir, ".versions")
	if err := os.MkdirAll(vDir, 0755); err != nil {
		return err
	}
	meta.Version = ver
	meta.SavedAt = time.Now().UTC().Format(time.RFC3339Nano)
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(vDir, fmt.Sprintf("v%d.meta.json", ver)), raw, 0644)
}

// [Curator] Cấu trúc dữ liệu (struct) biểu diễn curator (internal/skills/curator.go).
type Curator struct{ root string }

// [curatorState] Cấu trúc dữ liệu (struct) biểu diễn curator state (internal/skills/curator.go).
type curatorState struct {
	Version   int                   `json:"version"`
	LastRunAt time.Time             `json:"last_run_at,omitempty"`
	Skills    map[string]skillUsage `json:"skills"`
}

// [skillUsage] Cấu trúc dữ liệu (struct) biểu diễn kỹ năng chuyên môn (Skill) thống kê mức sử dụng (internal/skills/curator.go).
type skillUsage struct {
	Managed          bool                     `json:"managed,omitempty"`
	UseCount         int                      `json:"use_count,omitempty"`
	State            string                   `json:"state,omitempty"`
	Version          int                      `json:"version,omitempty"`
	Revision         int64                    `json:"revision,omitempty"`
	ContentSHA256    string                   `json:"content_sha256,omitempty"`
	Pinned           bool                     `json:"pinned,omitempty"`
	CreatedAt        time.Time                `json:"created_at,omitempty"`
	LastActivity     time.Time                `json:"last_activity_at,omitempty"`
	ArchiveFolder    string                   `json:"archive_folder,omitempty"`
	PreArchiveState  string                   `json:"pre_archive_state,omitempty"`
	Provenance       *SkillProvenance         `json:"provenance,omitempty"`
	LastVerification *SkillVerificationReport `json:"last_verification,omitempty"`
	// TaskUses counts uses attributed to a cron job / task id, so per-job
	// skill usage can be reported without a separate store.
	TaskUses map[string]int `json:"task_uses,omitempty"`
}

// [CurationResult] Cấu trúc dữ liệu (struct) biểu diễn curation result (internal/skills/curator.go).
type CurationResult struct {
	Seeded      bool `json:"seeded,omitempty"`
	Checked     int  `json:"checked"`
	MarkedStale int  `json:"marked_stale,omitempty"`
	Reactivated int  `json:"reactivated,omitempty"`
	Archived    int  `json:"archived,omitempty"`
}

// [NewCurator] Tác dụng: Khởi tạo đối tượng mới cho curator | Tệp: internal/skills/curator.go.
func NewCurator(root string) *Curator { return &Curator{root: root} }

// [Curator.Root] Tác dụng: Xử lý nghiệp vụ root | Tệp: internal/skills/curator.go.
func (c *Curator) Root() string { return c.root }

// Apply is used by the background reviewer. A newly created skill is eligible
// for automatic curation; existing user skills are never silently adopted.
// [Curator.Apply] Tác dụng: Áp dụng thay đổi cho apply | Gọi tới: c.apply.
func (c *Curator) Apply(name, rule string) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	return c.apply(name, rule, true)
}

// ApplyProcedural creates or updates a structured procedural SKILL.md from post-task reflection
// using existing Curator versioning, poisoning validation, and lifecycle tracking.
// Skills are immediately discoverable by contextEngine and skill_view without restarting the app.
func (c *Curator) ApplyProcedural(name, description string, procedure, pitfalls []string, evidence, legacyRule string) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	evidence = strings.TrimSpace(evidence)
	legacyRule = strings.TrimSpace(legacyRule)

	path, dir, err := c.skillPath(name)
	if err != nil {
		return err
	}
	cleanList := func(items []string, maxLen int) []string {
		out := make([]string, 0, len(items))
		seen := map[string]bool{}
		for _, item := range items {
			s := strings.TrimSpace(item)
			if s == "" {
				continue
			}
			if len([]rune(s)) > maxLen {
				s = string([]rune(s)[:maxLen])
			}
			k := strings.ToLower(s)
			if !seen[k] {
				seen[k] = true
				out = append(out, s)
			}
		}
		return out
	}
	procedure = cleanList(procedure, 400)
	pitfalls = cleanList(pitfalls, 400)
	if len(procedure) == 0 && len(pitfalls) == 0 && legacyRule == "" {
		return nil
	}
	if description == "" {
		if legacyRule != "" {
			description = legacyRule
		} else if len(procedure) > 0 {
			description = procedure[0]
		} else {
			description = "Reusable procedural workflow skill " + name
		}
	}
	description = strings.ReplaceAll(strings.ReplaceAll(description, "\r", " "), "\n", " ")
	if len([]rune(description)) > 220 {
		description = string([]rune(description)[:220])
	}

	state, err := c.readState()
	if err != nil {
		return err
	}
	if state.Skills[name].State == "archived" || state.Skills[name].State == "revoked" {
		return fmt.Errorf("skill %q is %s; restore it before editing", name, state.Skills[name].State)
	}

	existingBytes, readErr := os.ReadFile(path)
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}

	var nextContent string
	if os.IsNotExist(readErr) || strings.TrimSpace(string(existingBytes)) == "" {
		var sb strings.Builder
		sb.WriteString("---\n")
		sb.WriteString("name: " + name + "\n")
		sb.WriteString("description: " + description + "\n")
		sb.WriteString("---\n\n")
		sb.WriteString("# " + name + "\n\n")
		sb.WriteString(description + "\n")
		if len(procedure) > 0 {
			sb.WriteString("\n## Verified Procedure\n")
			for i, step := range procedure {
				sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, step))
			}
		} else if legacyRule != "" {
			sb.WriteString("\n## Verified Procedure\n")
			sb.WriteString("1. " + legacyRule + "\n")
		}
		if len(pitfalls) > 0 {
			sb.WriteString("\n## Pitfalls to Avoid\n")
			for _, pit := range pitfalls {
				sb.WriteString("- " + pit + "\n")
			}
		}
		if evidence != "" {
			sb.WriteString("\n## Verification Evidence\n")
			sb.WriteString("- " + evidence + "\n")
		}
		nextContent = sb.String()
	} else {
		existing := string(existingBytes)
		lowerExisting := strings.ToLower(existing)
		var additions strings.Builder
		addedSteps := 0
		for _, step := range procedure {
			if !strings.Contains(lowerExisting, strings.ToLower(step)) {
				if addedSteps == 0 {
					additions.WriteString("\n## Learned Updates\n")
				}
				additions.WriteString("- " + step + "\n")
				addedSteps++
			}
		}
		if addedSteps == 0 && legacyRule != "" && !strings.Contains(lowerExisting, strings.ToLower(legacyRule)) {
			additions.WriteString("\n## Learned Updates\n- " + legacyRule + "\n")
			addedSteps++
		}
		addedPitfalls := 0
		for _, pit := range pitfalls {
			if !strings.Contains(lowerExisting, strings.ToLower(pit)) {
				if addedPitfalls == 0 {
					additions.WriteString("\n## Additional Pitfalls to Avoid\n")
				}
				additions.WriteString("- " + pit + "\n")
				addedPitfalls++
			}
		}
		if addedSteps == 0 && addedPitfalls == 0 {
			return nil
		}
		if evidence != "" && !strings.Contains(lowerExisting, strings.ToLower(evidence)) {
			additions.WriteString("\n## Verification Evidence\n- " + evidence + "\n")
		}
		nextContent = strings.TrimRight(existing, "\r\n") + "\n" + additions.String()
	}

	if len([]rune(nextContent)) > 12000 {
		nextContent = string([]rune(nextContent)[:12000]) + "\n"
	}
	if err := ValidateSkillContent(nextContent); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	prevRec := state.Skills[name]
	if !os.IsNotExist(readErr) && len(existingBytes) > 0 {
		if prevRec.Version > 0 {
			if err := updateSkillVersionMeta(dir, prevRec.Version, skillVersionMeta{
				Version:          prevRec.Version,
				State:            prevRec.State,
				ContentSHA256:    skillContentSHA256(existingBytes),
				Provenance:       prevRec.Provenance,
				LastVerification: prevRec.LastVerification,
			}); err != nil {
				return err
			}
		} else {
			if _, sErr := saveSkillVersionSnapshotWithMeta(dir, existingBytes, &skillVersionMeta{
				State:            prevRec.State,
				Provenance:       prevRec.Provenance,
				LastVerification: prevRec.LastVerification,
			}); sErr != nil {
				return sErr
			}
		}
	}
	if err := os.WriteFile(path, []byte(nextContent), 0644); err != nil {
		return err
	}
	ver, sErr := saveSkillVersionSnapshotWithMeta(dir, []byte(nextContent), &skillVersionMeta{
		State:      SkillStateCandidate,
		Provenance: prevRec.Provenance,
	})
	if sErr != nil {
		return sErr
	}
	now := time.Now().UTC()
	rec := prevRec
	if os.IsNotExist(readErr) {
		rec.Managed = true
		rec.State = SkillStateCandidate
		rec.CreatedAt = now
	} else {
		rec.Managed = true
		rec.State = SkillStateCandidate
	}
	rec.Version = ver
	rec.ContentSHA256 = skillContentSHA256([]byte(nextContent))
	rec.LastVerification = nil
	rec.LastActivity = now
	state.Skills[name] = rec
	return c.writeState(state)
}

// StageCandidate writes a new or improved procedural skill in SkillStateCandidate with
// explicit provenance metadata. Candidate skills are NOT returned by CatalogForTools or
// RetrieveRelevantSkills as active instructions until VerifyAndActivate succeeds.
func (c *Curator) StageCandidate(name, description string, procedure, pitfalls []string, prov SkillProvenance) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if strings.TrimSpace(prov.TaskID) == "" || len(prov.EvidenceRefs) == 0 {
		return fmt.Errorf("INVALID_SKILL_PROVENANCE: task_id and at least one evidence_ref are required")
	}
	path, dir, err := c.skillPath(name)
	if err != nil {
		return err
	}
	state, err := c.readState()
	if err != nil {
		return err
	}
	if st := state.Skills[name].State; st == SkillStateArchived || st == SkillStateRevoked {
		return fmt.Errorf("skill %q is %s; restore it before staging", name, st)
	}
	if len(procedure) == 0 && len(pitfalls) == 0 {
		return fmt.Errorf("INVALID_SKILL_CONTENT: procedure or pitfalls required")
	}
	if description == "" {
		description = "Reusable procedural workflow skill " + name
	}
	description = strings.ReplaceAll(strings.ReplaceAll(description, "\r", " "), "\n", " ")

	var sb strings.Builder
	sb.WriteString("---\n")
	sb.WriteString("name: " + name + "\n")
	sb.WriteString("description: " + description + "\n")
	sb.WriteString("task_id: " + prov.TaskID + "\n")
	sb.WriteString("---\n\n")
	sb.WriteString("# " + name + "\n\n")
	sb.WriteString(description + "\n")
	if len(procedure) > 0 {
		sb.WriteString("\n## Procedure\n")
		for i, step := range procedure {
			sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, strings.TrimSpace(step)))
		}
	}
	if len(pitfalls) > 0 {
		sb.WriteString("\n## Pitfalls to Avoid\n")
		for _, pit := range pitfalls {
			sb.WriteString("- " + strings.TrimSpace(pit) + "\n")
		}
	}
	sb.WriteString("\n## Provenance\n")
	sb.WriteString("- TaskID: " + prov.TaskID + "\n")
	sb.WriteString("- EvidenceRefs: " + strings.Join(prov.EvidenceRefs, ", ") + "\n")
	nextContent := sb.String()
	if len([]rune(nextContent)) > 12000 {
		nextContent = string([]rune(nextContent)[:12000]) + "\n"
	}
	if err := ValidateSkillContent(nextContent); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if existingBytes, readErr := os.ReadFile(path); readErr == nil && len(existingBytes) > 0 {
		prevRec := state.Skills[name]
		if _, sErr := saveSkillVersionSnapshotWithMeta(dir, existingBytes, &skillVersionMeta{
			State:            prevRec.State,
			Provenance:       prevRec.Provenance,
			LastVerification: prevRec.LastVerification,
		}); sErr != nil {
			return sErr
		}
	}
	if err := os.WriteFile(path, []byte(nextContent), 0644); err != nil {
		return err
	}
	provCopy := prov
	if provCopy.VerificationState == "" {
		provCopy.VerificationState = "UNVERIFIED_CANDIDATE"
	}
	contentHash := skillContentSHA256([]byte(nextContent))
	ver, sErr := saveSkillVersionSnapshotWithMeta(dir, []byte(nextContent), &skillVersionMeta{
		State:      SkillStateCandidate,
		Provenance: &provCopy,
	})
	if sErr != nil {
		return sErr
	}
	now := time.Now().UTC()
	rec := state.Skills[name]
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.Managed = true
	rec.State = SkillStateCandidate
	rec.Version = ver
	rec.Revision++
	rec.ContentSHA256 = contentHash
	rec.Provenance = &provCopy
	rec.LastVerification = nil
	rec.LastActivity = now
	state.Skills[name] = rec
	return c.writeState(state)
}

// VerifyAndActivate validates a staged skill candidate against real host-resolved experimental/oracle
// evidence before transitioning it to SkillStateActive.
// A bare boolean Passed=true without a trusted SkillEvidenceResolver, non-empty OracleDigest,
// resolved EvidenceRefs, matching workspace, version, and SKILL.md SHA-256 is ALWAYS rejected.
func (c *Curator) VerifyAndActivate(name string, report SkillVerificationReport, resolver ...SkillEvidenceResolver) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	return c.verifyAndActivateLocked(name, false, 0, false, report, resolver...)
}

// VerifyAndActivateCAS validates and activates a staged skill candidate with optimistic CAS
// revision checking and strict single-activation protection against concurrent races.
func (c *Curator) VerifyAndActivateCAS(name string, expectedRevision int64, report SkillVerificationReport, resolver ...SkillEvidenceResolver) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	if expectedRevision <= 0 {
		return fmt.Errorf("SKILL_CAS_CONFLICT: expected_revision must be > 0 for skill %q", strings.TrimSpace(name))
	}
	return c.verifyAndActivateLocked(name, true, expectedRevision, true, report, resolver...)
}

func (c *Curator) verifyAndActivateLocked(name string, requireCAS bool, expectedRevision int64, rejectIfAlreadyActive bool, report SkillVerificationReport, resolver ...SkillEvidenceResolver) error {
	name = strings.TrimSpace(name)
	path, dir, err := c.skillPath(name)
	if err != nil {
		return err
	}
	if len(resolver) == 0 || resolver[0] == nil {
		return fmt.Errorf("SKILL_VERIFICATION_RESOLVER_REQUIRED: bare Passed=true cannot activate skill %q without host evidence verification", name)
	}
	if !report.Passed {
		return fmt.Errorf("SKILL_VERIFICATION_FAILED: controlled verification failed for %q (%s)", name, report.Notes)
	}
	if strings.TrimSpace(report.OracleDigest) == "" || len(report.EvidenceRefs) == 0 {
		return fmt.Errorf("MISSING_VERIFICATION_EVIDENCE: oracle_digest and evidence_refs are required to activate %q", name)
	}
	state, err := c.readState()
	if err != nil {
		return err
	}
	rec, ok := state.Skills[name]
	if !ok {
		return fmt.Errorf("skill %q not found in curator state", name)
	}
	if rejectIfAlreadyActive && rec.State == SkillStateActive {
		return fmt.Errorf("SKILL_ALREADY_ACTIVE: skill %q is already active at revision %d", name, rec.Revision)
	}
	if requireCAS && rec.Revision != expectedRevision {
		return fmt.Errorf("SKILL_CAS_CONFLICT: skill %q revision mismatch (expected=%d actual=%d)", name, expectedRevision, rec.Revision)
	}
	if rec.State == SkillStateRevoked || rec.State == SkillStateArchived {
		return fmt.Errorf("skill %q is %s and cannot be activated", name, rec.State)
	}
	if rec.Provenance == nil || strings.TrimSpace(rec.Provenance.TaskID) == "" || strings.TrimSpace(rec.Provenance.Workspace) == "" || len(rec.Provenance.EvidenceRefs) == 0 {
		return fmt.Errorf("INVALID_SKILL_PROVENANCE: skill %q lacks valid task_id, workspace, or evidence_refs provenance", name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := ValidateSkillContent(string(data)); err != nil {
		return err
	}
	actualHash := skillContentSHA256(data)
	if rec.ContentSHA256 != "" && rec.ContentSHA256 != actualHash {
		return fmt.Errorf("SKILL_CONTENT_HASH_MISMATCH: SKILL.md modified since staging (expected=%s actual=%s)", rec.ContentSHA256, actualHash)
	}
	if strings.EqualFold(strings.TrimSpace(report.RegressionStatus), "FAILED") {
		return fmt.Errorf("SKILL_REGRESSION_FAILED: regression verification failed for %q", name)
	}

	// Resolve and bind EVERY evidence ref strictly without skipping empty required fields:
	// evidence identity, workspace, provenance task/experiment linkage, verifier source,
	// skill name, version, content SHA-256, oracle digest, and regression status.
	resolveFn := resolver[0]
	provWorkspace := filepath.Clean(strings.TrimSpace(rec.Provenance.Workspace))
	provTaskID := strings.TrimSpace(rec.Provenance.TaskID)
	resolvedExperimentID := strings.TrimSpace(report.ExperimentID)
	resolvedTier := ""
	resolvedEffectiveness := ""
	finalRegressionStatus := "NOT_RUN"
	allRegressionPassed := true
	for _, ref := range report.EvidenceRefs {
		trimmedRef := strings.TrimSpace(ref)
		if trimmedRef == "" {
			return fmt.Errorf("UNRESOLVED_EVIDENCE_REF: empty evidence ref for %q", name)
		}
		ev, rErr := resolveFn(trimmedRef)
		if rErr != nil {
			return fmt.Errorf("UNRESOLVED_EVIDENCE_REF (%s): %w", trimmedRef, rErr)
		}
		if strings.TrimSpace(ev.EvidenceRef) == "" || strings.TrimSpace(ev.EvidenceRef) != trimmedRef {
			return fmt.Errorf("EVIDENCE_REF_MISMATCH: requested=%q resolved=%q", trimmedRef, ev.EvidenceRef)
		}
		if !ev.OraclePassed {
			return fmt.Errorf("SKILL_VERIFICATION_FAILED: resolved evidence %q did not pass oracle", trimmedRef)
		}
		if strings.TrimSpace(ev.OracleDigest) == "" || ev.OracleDigest != strings.TrimSpace(report.OracleDigest) {
			return fmt.Errorf("EVIDENCE_ORACLE_DIGEST_MISMATCH: ref=%q expected=%q actual=%q", trimmedRef, report.OracleDigest, ev.OracleDigest)
		}
		if ev.SkillName != name {
			return fmt.Errorf("EVIDENCE_SKILL_MISMATCH: ref=%q bound to %q, not %q", trimmedRef, ev.SkillName, name)
		}
		if rec.Version <= 0 || ev.SkillVersion != rec.Version {
			return fmt.Errorf("EVIDENCE_VERSION_MISMATCH: ref=%q bound to v%d, current skill is v%d", trimmedRef, ev.SkillVersion, rec.Version)
		}
		if ev.ContentSHA256 == "" || ev.ContentSHA256 != actualHash {
			return fmt.Errorf("EVIDENCE_CONTENT_HASH_MISMATCH: ref=%q bound to %s, actual SKILL.md is %s", trimmedRef, ev.ContentSHA256, actualHash)
		}
		evWorkspace := strings.TrimSpace(ev.Workspace)
		if evWorkspace == "" {
			return fmt.Errorf("EVIDENCE_WORKSPACE_REQUIRED: ref=%q has empty workspace", trimmedRef)
		}
		if filepath.Clean(evWorkspace) != provWorkspace {
			return fmt.Errorf("EVIDENCE_WORKSPACE_MISMATCH: ref=%q belongs to %q, not %q", trimmedRef, evWorkspace, provWorkspace)
		}
		if strings.TrimSpace(ev.VerifierSource) == "" {
			return fmt.Errorf("EVIDENCE_VERIFIER_SOURCE_REQUIRED: ref=%q missing verifier_source", trimmedRef)
		}
		evTaskID := strings.TrimSpace(ev.TaskID)
		evExpID := strings.TrimSpace(ev.ExperimentID)
		if evTaskID == "" && evExpID == "" {
			return fmt.Errorf("EVIDENCE_PROVENANCE_REQUIRED: ref=%q missing both task_id and experiment_id", trimmedRef)
		}
		// Validate provenance linkage: if no independent experiment_id is provided, task_id MUST match provenance task_id.
		// If an independent verification experiment_id is provided, task_id (when present) must match provenance task_id or experiment_id.
		if evExpID == "" {
			if evTaskID != provTaskID {
				return fmt.Errorf("EVIDENCE_TASK_MISMATCH: ref=%q bound to task %q, skill provenance task is %q", trimmedRef, evTaskID, provTaskID)
			}
		} else {
			if evTaskID != "" && evTaskID != provTaskID && evTaskID != evExpID {
				return fmt.Errorf("EVIDENCE_TASK_MISMATCH: ref=%q has unrelated task_id %q (provenance=%q experiment=%q)", trimmedRef, evTaskID, provTaskID, evExpID)
			}
			if resolvedExperimentID == "" {
				resolvedExperimentID = evExpID
			}
		}
		evRegStatus := strings.ToUpper(strings.TrimSpace(ev.RegressionStatus))
		if evRegStatus == "" {
			if ev.RegressionChecked {
				evRegStatus = "PASSED"
			} else {
				evRegStatus = "NOT_RUN"
			}
		}
		if evRegStatus != "PASSED" {
			allRegressionPassed = false
			return fmt.Errorf("SKILL_REGRESSION_NOT_VERIFIED: ref=%q regression_status=%s (must be PASSED to activate %q)", trimmedRef, evRegStatus, name)
		}
		if ev.RequiredRepetitions > 0 && ev.PassingRepetitions < ev.RequiredRepetitions {
			return fmt.Errorf("INSUFFICIENT_ORACLE_REPETITIONS: ref=%q passing=%d required=%d", trimmedRef, ev.PassingRepetitions, ev.RequiredRepetitions)
		}
		// Phase 08.1 Task 1: Fail closed unless resolved evidence explicitly proves that this exact
		// skill version/content hash was used in the verification task AND carries a valid non-fixture tier.
		tier := strings.ToUpper(strings.TrimSpace(ev.VerificationTier))
		if tier == VerificationTierFixturePipeline {
			return fmt.Errorf("FIXTURE_PIPELINE_ONLY_NOT_SKILL_VERIFIED: ref=%q verified only preset fixture pipeline (candidate_mode=%q); skill %q remains candidate", trimmedRef, ev.CandidateExecutionPath, name)
		}
		if tier != VerificationTierSkillExecution && tier != VerificationTierExperimentallyVerified {
			return fmt.Errorf("INVALID_VERIFICATION_TIER: ref=%q has verification_tier=%q (must be %s or %s)", trimmedRef, ev.VerificationTier, VerificationTierSkillExecution, VerificationTierExperimentallyVerified)
		}
		if !ev.SkillUsageVerified {
			return fmt.Errorf("SKILL_USAGE_NOT_VERIFIED: ref=%q does not prove skill %q (v%d, %s) was actually used during verification", trimmedRef, name, rec.Version, actualHash)
		}
		resolvedTier = tier
		if strings.TrimSpace(ev.SkillEffectiveness) != "" {
			resolvedEffectiveness = strings.TrimSpace(ev.SkillEffectiveness)
		} else {
			resolvedEffectiveness = SkillEffectivenessUnmeasured
		}
	}
	if allRegressionPassed {
		finalRegressionStatus = "PASSED"
	}

	// Never trust caller-supplied SkillVerificationReport to override resolved evidence fields!
	repCopy := report
	repCopy.Passed = true
	repCopy.ExperimentID = resolvedExperimentID
	repCopy.RegressionStatus = finalRegressionStatus
	repCopy.RegressionChecked = finalRegressionStatus == "PASSED"
	repCopy.VerificationTier = resolvedTier
	repCopy.SkillEffectiveness = resolvedEffectiveness
	if repCopy.VerifiedAt == "" {
		repCopy.VerifiedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	rec.State = SkillStateActive
	rec.Revision++
	rec.ContentSHA256 = actualHash
	rec.LastVerification = &repCopy
	if rec.Provenance != nil {
		rec.Provenance.VerificationState = "VERIFIED_CONTROLLED_TEST"
	}
	rec.LastActivity = time.Now().UTC()
	state.Skills[name] = rec
	if err := updateSkillVersionMeta(dir, rec.Version, skillVersionMeta{
		Version:          rec.Version,
		State:            rec.State,
		ContentSHA256:    rec.ContentSHA256,
		Provenance:       rec.Provenance,
		LastVerification: rec.LastVerification,
	}); err != nil {
		return err
	}
	return c.writeState(state)
}

// SkillMetadata returns the stored version, content SHA-256, and state of a managed skill.
func (c *Curator) SkillMetadata(name string) (version int, contentSHA256 string, stateName string, ok bool) {
	v, _, sha, st, exists := c.SkillMetadataWithRevision(name)
	return v, sha, st, exists
}

// SkillMetadataWithRevision returns the stored version, monotonic CAS revision, content SHA-256, and state.
func (c *Curator) SkillMetadataWithRevision(name string) (version int, revision int64, contentSHA256 string, stateName string, ok bool) {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	st, err := c.readState()
	if err != nil {
		return 0, 0, "", "", false
	}
	rec, exists := st.Skills[strings.TrimSpace(name)]
	if !exists {
		return 0, 0, "", "", false
	}
	return rec.Version, rec.Revision, rec.ContentSHA256, rec.State, true
}

// MarkStale transitions a skill to SkillStateStale so it is excluded from active discovery/retrieval.
func (c *Curator) MarkStale(name string) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	name = strings.TrimSpace(name)
	state, err := c.readState()
	if err != nil {
		return err
	}
	rec, ok := state.Skills[name]
	if !ok {
		return fmt.Errorf("skill %q not found in curator state", name)
	}
	rec.State = SkillStateStale
	rec.Revision++
	rec.LastActivity = time.Now().UTC()
	state.Skills[name] = rec
	return c.writeState(state)
}

// SkillState returns the current curator lifecycle state of a skill.
func (c *Curator) SkillState(name string) (string, bool) {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	state, err := c.readState()
	if err != nil {
		return "", false
	}
	rec, ok := state.Skills[strings.TrimSpace(name)]
	if !ok {
		return "", false
	}
	return rec.State, true
}

// [Curator.Manage] Tác dụng: Xử lý nghiệp vụ manage | Gọi tới: c.skillPath, c.readState, os.Stat, os.IsNotExist, os.MkdirAll, os.WriteFile, UTC, c.writeState, c.apply, os.ReadFile, c.recordActivityLocked, c.archive, c.restore, validArchiveFolder, os.RemoveAll.
func (c *Curator) Manage(action, name, content, oldText string) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	return c.manageLocked(action, strings.TrimSpace(name), content, oldText)
}

// ManageWithReadback binds a tool receipt to the persisted curator state and
// skill content. A candidate stays subject to the existing activation checks.
func (c *Curator) ManageWithReadback(action, name, content, oldText string) (string, error) {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	name = strings.TrimSpace(name)
	if err := c.manageLocked(action, name, content, oldText); err != nil {
		return "", err
	}
	statePath := c.statePath()
	stateBytes, err := os.ReadFile(statePath)
	if err != nil {
		return "", err
	}
	var state curatorState
	if err := json.Unmarshal(stateBytes, &state); err != nil {
		return "", err
	}
	record, present := state.Skills[name]
	if present != (action != "delete") {
		return "", fmt.Errorf("skill %q persisted state does not match %s", name, action)
	}
	digest := skillContentSHA256(stateBytes)
	if record.ContentSHA256 == "" || record.State == SkillStateArchived || record.State == SkillStateRevoked {
		return digest, nil
	}
	path, _, err := c.skillPath(name)
	if err != nil {
		return "", err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if skillContentSHA256(body) != record.ContentSHA256 {
		return "", fmt.Errorf("skill %q persisted content does not match its recorded version", name)
	}
	return digest, nil
}

func (c *Curator) manageLocked(action, name, content, oldText string) error {
	path, dir, err := c.skillPath(name)
	if err != nil {
		return err
	}
	switch action {
	case "create":
		if strings.TrimSpace(content) == "" {
			return fmt.Errorf("create requires skill content")
		}
		if len([]rune(content)) > 12000 {
			return fmt.Errorf("skill content exceeds the 12,000 character limit")
		}
		if err := ValidateSkillContent(content); err != nil {
			return err
		}
		state, err := c.readState()
		if err != nil {
			return err
		}
		if state.Skills[name].State == "archived" || state.Skills[name].State == "revoked" {
			return fmt.Errorf("skill %q is %s; restore it before editing", name, state.Skills[name].State)
		}
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("skill %q already exists", name)
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		trimmed := strings.TrimSpace(content)
		var body []byte
		if strings.HasPrefix(trimmed, "---") {
			body = []byte(trimmed + "\n")
		} else {
			body = []byte(fmt.Sprintf("---\nname: %s\ndescription: Reusable workflow skill %s\n---\n\n# %s\n\n%s\n", name, name, name, trimmed))
		}
		if err := os.WriteFile(path, body, 0644); err != nil {
			return err
		}
		ver, sErr := saveSkillVersionSnapshotWithMeta(dir, body, &skillVersionMeta{State: SkillStateCandidate})
		if sErr != nil {
			return sErr
		}
		record := state.Skills[name]
		record.Managed = true
		record.State = SkillStateCandidate
		record.Version = ver
		record.Revision++
		record.ContentSHA256 = skillContentSHA256(body)
		record.LastVerification = nil
		record.CreatedAt = time.Now().UTC()
		record.LastActivity = record.CreatedAt
		state.Skills[name] = record
		return c.writeState(state)
	case "append":
		if err := ValidateSkillContent(content); err != nil {
			return err
		}
		return c.apply(name, content, false)
	case "patch":
		if err := ValidateSkillContent(content); err != nil {
			return err
		}
		state, err := c.readState()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.TrimSpace(oldText) == "" || strings.Count(string(data), oldText) != 1 {
			return fmt.Errorf("patch requires old_text that occurs exactly once")
		}
		updated := strings.Replace(string(data), oldText, content, 1)
		if len([]rune(updated)) > 12000 {
			return fmt.Errorf("skill content exceeds the 12,000 character limit")
		}
		if err := ValidateSkillContent(updated); err != nil {
			return err
		}
		prevRec := state.Skills[name]
		// Ensure previous version metadata is snapshotted before overwriting.
		if prevRec.Version > 0 {
			if err := updateSkillVersionMeta(dir, prevRec.Version, skillVersionMeta{
				Version:          prevRec.Version,
				State:            prevRec.State,
				ContentSHA256:    skillContentSHA256(data),
				Provenance:       prevRec.Provenance,
				LastVerification: prevRec.LastVerification,
			}); err != nil {
				return err
			}
		} else {
			if _, sErr := saveSkillVersionSnapshotWithMeta(dir, data, &skillVersionMeta{
				State:            prevRec.State,
				Provenance:       prevRec.Provenance,
				LastVerification: prevRec.LastVerification,
			}); sErr != nil {
				return sErr
			}
		}
		if err := os.WriteFile(path, []byte(updated), 0644); err != nil {
			return err
		}
		newHash := skillContentSHA256([]byte(updated))
		nextVer, sErr := saveSkillVersionSnapshotWithMeta(dir, []byte(updated), &skillVersionMeta{
			State:      SkillStateCandidate,
			Provenance: prevRec.Provenance,
		})
		if sErr != nil {
			return sErr
		}
		// Content changed: old version's verification MUST NOT carry over!
		prevRec.Managed = true
		prevRec.State = SkillStateCandidate
		prevRec.Version = nextVer
		prevRec.Revision++
		prevRec.ContentSHA256 = newHash
		prevRec.LastVerification = nil
		prevRec.LastActivity = time.Now().UTC()
		state.Skills[name] = prevRec
		return c.writeState(state)
	case "rollback":
		state, err := c.readState()
		if err != nil {
			return err
		}
		vDir := filepath.Join(dir, ".versions")
		entries, err := os.ReadDir(vDir)
		if err != nil || len(entries) < 2 {
			return fmt.Errorf("no previous version available to rollback skill %q", name)
		}
		var versions []int
		for _, e := range entries {
			var n int
			if _, sErr := fmt.Sscanf(e.Name(), "v%d.md", &n); sErr == nil {
				versions = append(versions, n)
			}
		}
		sort.Ints(versions)
		if len(versions) < 2 {
			return fmt.Errorf("no previous version available to rollback skill %q", name)
		}
		prevVer := versions[len(versions)-2]
		currVer := versions[len(versions)-1]
		prevPath := filepath.Join(vDir, fmt.Sprintf("v%d.md", prevVer))
		prevData, err := os.ReadFile(prevPath)
		if err != nil {
			return err
		}
		if err := ValidateSkillContent(string(prevData)); err != nil {
			return fmt.Errorf("INVALID_ROLLBACK_CONTENT: %w", err)
		}
		// Validate previous version's metadata BEFORE mutating SKILL.md!
		rawMeta, mErr := os.ReadFile(filepath.Join(vDir, fmt.Sprintf("v%d.meta.json", prevVer)))
		if mErr != nil {
			return fmt.Errorf("INVALID_ROLLBACK_METADATA: missing v%d.meta.json: %w", prevVer, mErr)
		}
		var snap skillVersionMeta
		if uErr := json.Unmarshal(rawMeta, &snap); uErr != nil {
			return fmt.Errorf("INVALID_ROLLBACK_METADATA: corrupt v%d.meta.json: %w", prevVer, uErr)
		}
		prevHash := skillContentSHA256(prevData)
		if snap.ContentSHA256 == "" || snap.ContentSHA256 != prevHash {
			return fmt.Errorf("INVALID_ROLLBACK_METADATA: v%d content_sha256 mismatch (meta=%s actual=%s)", prevVer, snap.ContentSHA256, prevHash)
		}
		switch snap.State {
		case SkillStateCandidate, SkillStateVerified, SkillStateActive, SkillStateStale, SkillStateRevoked, SkillStateArchived:
		default:
			return fmt.Errorf("INVALID_ROLLBACK_METADATA: v%d has unknown state %q", prevVer, snap.State)
		}
		if snap.State == SkillStateActive && (snap.LastVerification == nil || !snap.LastVerification.Passed || strings.TrimSpace(snap.LastVerification.OracleDigest) == "") {
			return fmt.Errorf("INVALID_ROLLBACK_METADATA: v%d claims active state without valid verification metadata", prevVer)
		}

		if err := os.WriteFile(path, prevData, 0644); err != nil {
			return err
		}
		_ = os.Remove(filepath.Join(vDir, fmt.Sprintf("v%d.md", currVer)))
		_ = os.Remove(filepath.Join(vDir, fmt.Sprintf("v%d.meta.json", currVer)))

		rec := state.Skills[name]
		rec.Version = prevVer
		rec.Revision++
		rec.ContentSHA256 = prevHash
		rec.State = snap.State
		rec.Provenance = snap.Provenance
		rec.LastVerification = snap.LastVerification
		rec.LastActivity = time.Now().UTC()
		state.Skills[name] = rec
		return c.writeState(state)
	case "revoke":
		state, err := c.readState()
		if err != nil {
			return err
		}
		rec := state.Skills[name]
		rec.Managed = true
		rec.Pinned = false
		state.Skills[name] = rec
		if err := c.archive(state, name, time.Now().UTC()); err != nil {
			return err
		}
		state, err = c.readState()
		if err != nil {
			return err
		}
		rec = state.Skills[name]
		rec.State = "revoked"
		rec.Revision++
		state.Skills[name] = rec
		return c.writeState(state)
	case "pin", "unpin":
		state, err := c.readState()
		if err != nil {
			return err
		}
		record := state.Skills[name]
		record.Pinned = action == "pin"
		state.Skills[name] = record
		return c.writeState(state)
	case "archive":
		state, err := c.readState()
		if err != nil {
			return err
		}
		if !state.Skills[name].Managed {
			return fmt.Errorf("only curator-managed skills can be archived")
		}
		return c.archive(state, name, time.Now().UTC())
	case "restore":
		return c.restore(name)
	case "delete":
		state, err := c.readState()
		if err != nil {
			return err
		}
		if folder := state.Skills[name].ArchiveFolder; folder != "" {
			if !validArchiveFolder(name, folder) {
				return fmt.Errorf("invalid archived skill path in curator state")
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		if state.Skills[name].ArchiveFolder != "" {
			_ = os.RemoveAll(filepath.Join(c.archiveDir(), state.Skills[name].ArchiveFolder))
		}
		delete(state.Skills, name)
		return c.writeState(state)
	default:
		return fmt.Errorf("unsupported skill action %q", action)
	}
}

// [Curator.apply] Tác dụng: Áp dụng thay đổi cho apply | Gọi tới: c.skillPath, c.readState, os.ReadFile, os.IsNotExist, os.MkdirAll, os.WriteFile, UTC, c.writeState.
func (c *Curator) apply(name, rule string, curatorManaged bool) error {
	name, rule = strings.TrimSpace(name), strings.TrimSpace(rule)
	path, dir, err := c.skillPath(name)
	if err != nil {
		return err
	}
	if rule == "" {
		return nil
	}
	state, err := c.readState()
	if err != nil {
		return err
	}
	if state.Skills[name].State == SkillStateArchived || state.Skills[name].State == SkillStateRevoked {
		return fmt.Errorf("skill %q is %s; restore it before editing", name, state.Skills[name].State)
	}
	if len([]rune(rule)) > 500 {
		rule = string([]rune(rule)[:500])
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil && !os.IsNotExist(readErr) {
		return readErr
	}
	content := string(data)
	if strings.Contains(strings.ToLower(content), strings.ToLower(rule)) {
		return nil
	}
	if content == "" {
		content = "# " + name + "\n\n"
	}
	content = strings.TrimRight(content, "\r\n") + "\n\n## Learned rules\n- " + rule + "\n"
	if len([]rune(content)) > 12000 {
		content = string([]rune(content)[:12000]) + "\n"
	}
	if err := ValidateSkillContent(content); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	prevRec := state.Skills[name]
	// Snapshot previous version metadata before mutating SKILL.md.
	if !os.IsNotExist(readErr) && len(data) > 0 {
		if prevRec.Version > 0 {
			if err := updateSkillVersionMeta(dir, prevRec.Version, skillVersionMeta{
				Version:          prevRec.Version,
				State:            prevRec.State,
				ContentSHA256:    skillContentSHA256(data),
				Provenance:       prevRec.Provenance,
				LastVerification: prevRec.LastVerification,
			}); err != nil {
				return err
			}
		} else {
			if _, sErr := saveSkillVersionSnapshotWithMeta(dir, data, &skillVersionMeta{
				State:            prevRec.State,
				Provenance:       prevRec.Provenance,
				LastVerification: prevRec.LastVerification,
			}); sErr != nil {
				return sErr
			}
		}
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return err
	}
	newHash := skillContentSHA256([]byte(content))
	nextVer, sErr := saveSkillVersionSnapshotWithMeta(dir, []byte(content), &skillVersionMeta{
		State:      SkillStateCandidate,
		Provenance: prevRec.Provenance,
	})
	if sErr != nil {
		return sErr
	}
	now := time.Now().UTC()
	if os.IsNotExist(readErr) {
		prevRec.CreatedAt = now
	}
	if curatorManaged || prevRec.Managed || isCuratorManagedSkillDir(dir) {
		prevRec.Managed = true
	}
	// Content changed: invalidate prior verification and demote to candidate!
	prevRec.State = SkillStateCandidate
	prevRec.Version = nextVer
	prevRec.ContentSHA256 = newHash
	prevRec.LastVerification = nil
	prevRec.LastActivity = now
	state.Skills[name] = prevRec
	return c.writeState(state)
}

// [Curator.RecordUse] Tác dụng: Ghi nhận lịch sử / số liệu use | Gọi tới: c.RecordUses.
func (c *Curator) RecordUse(name string) error { return c.RecordUses([]string{name}) }

// [Curator.RecordView] Tác dụng: Ghi nhận lịch sử / số liệu view | Gọi tới: c.recordActivity.
func (c *Curator) RecordView(name string) error { return c.recordActivity(name, true) }

// [Curator.RecordUses] Tác dụng: Ghi nhận lịch sử / số liệu uses | Gọi tới: c.RecordUsesForTask.
func (c *Curator) RecordUses(names []string) error {
	return c.RecordUsesForTask("", names)
}

// RecordUsesForTask credits a use to a specific cron job / task id as well as
// to the skill's overall count. An empty task id behaves like RecordUses.
// [Curator.RecordUsesForTask] Tác dụng: Ghi nhận lịch sử / số liệu uses for task | Gọi tới: c.readState, UTC, safeSkillName.MatchString, c.writeState.
func (c *Curator) RecordUsesForTask(taskID string, names []string) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	state, err := c.readState()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	taskID = strings.TrimSpace(taskID)
	for _, name := range names {
		if !safeSkillName.MatchString(name) {
			continue
		}
		record := state.Skills[name]
		if record.State == "archived" {
			continue
		}
		record.UseCount++
		record.LastActivity = now
		if record.State == "stale" && (!record.Managed || (record.LastVerification != nil && record.LastVerification.Passed && strings.TrimSpace(record.LastVerification.OracleDigest) != "")) {
			record.State = "active"
		}
		if taskID != "" {
			if record.TaskUses == nil {
				record.TaskUses = make(map[string]int)
			}
			record.TaskUses[taskID]++
		}
		state.Skills[name] = record
	}
	return c.writeState(state)
}

// TaskUseCount reports how many times a skill was used by one task id.
// [Curator.TaskUseCount] Tác dụng: Xử lý nghiệp vụ task use count | Gọi tới: c.readState.
func (c *Curator) TaskUseCount(taskID, name string) int {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	state, err := c.readState()
	if err != nil {
		return 0
	}
	return state.Skills[name].TaskUses[taskID]
}

// [Curator.recordActivity] Tác dụng: Ghi nhận lịch sử / số liệu activity | Gọi tới: c.recordActivityLocked.
func (c *Curator) recordActivity(name string, view bool) error {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	return c.recordActivityLocked(name, view)
}

// [Curator.recordActivityLocked] Tác dụng: Ghi nhận lịch sử / số liệu activity locked | Gọi tới: safeSkillName.MatchString, c.readState, UTC, c.writeState.
func (c *Curator) recordActivityLocked(name string, view bool) error {
	if !safeSkillName.MatchString(name) {
		return fmt.Errorf("invalid skill name")
	}
	state, err := c.readState()
	if err != nil {
		return err
	}
	record := state.Skills[name]
	if record.State == "archived" {
		return nil
	}
	if !view {
		record.UseCount++
	}
	record.LastActivity = time.Now().UTC()
	if record.State == "stale" {
		record.State = "active"
	}
	state.Skills[name] = record
	return c.writeState(state)
}

// CurateIfDue is idle-triggered by completed interactive sessions, never a cron run.
// [Curator.CurateIfDue] Tác dụng: Xử lý nghiệp vụ curate if due | Gọi tới: now.UTC, c.readState, IsZero, c.writeState, now.Sub, anchor.IsZero, anchor.After, c.archive.
func (c *Curator) CurateIfDue(now time.Time) (CurationResult, error) {
	curatorMu.Lock()
	defer curatorMu.Unlock()
	now = now.UTC()
	state, err := c.readState()
	if err != nil {
		return CurationResult{}, err
	}
	if state.LastRunAt.IsZero() {
		state.LastRunAt = now
		return CurationResult{Seeded: true}, c.writeState(state)
	}
	if now.Sub(state.LastRunAt) < curatorInterval {
		return CurationResult{}, nil
	}
	result := CurationResult{}
	names := make([]string, 0, len(state.Skills))
	for name := range state.Skills {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		record := state.Skills[name]
		if !record.Managed || record.State == "archived" {
			continue
		}
		result.Checked++
		if record.Pinned {
			continue
		}
		anchor := record.LastActivity
		if anchor.IsZero() {
			anchor = record.CreatedAt
		}
		if anchor.IsZero() || anchor.After(now) {
			continue
		}
		age := now.Sub(anchor)
		if age >= curatorArchiveAge {
			if err := c.archive(state, name, now); err != nil {
				return result, err
			}
			result.Archived++
		} else if age >= curatorStaleAge && record.State == "active" {
			record.State = "stale"
			state.Skills[name] = record
			result.MarkedStale++
		} else if age < curatorStaleAge && record.State == "stale" {
			record.State = "active"
			state.Skills[name] = record
			result.Reactivated++
		}
	}
	state.LastRunAt = now
	return result, c.writeState(state)
}

// [Curator.archive] Tác dụng: Xử lý nghiệp vụ archive | Gọi tới: c.skillPath, os.Stat, c.archiveDir, os.MkdirAll, os.Lstat, info.Mode, now.Format, os.Rename, c.writeState.
func (c *Curator) archive(state curatorState, name string, now time.Time) error {
	record := state.Skills[name]
	if !record.Managed || record.Pinned {
		return fmt.Errorf("skill %q is not eligible for archiving", name)
	}
	_, source, err := c.skillPath(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(source); err != nil {
		return err
	}
	archiveDir := c.archiveDir()
	if err := os.MkdirAll(archiveDir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(archiveDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("skill archive directory is unsafe")
	}
	folder := name + "-" + now.Format("20060102T150405.000000000Z")
	target := filepath.Join(archiveDir, folder)
	if err := os.Rename(source, target); err != nil {
		return err
	}
	record.PreArchiveState = record.State
	record.State, record.ArchiveFolder = "archived", folder
	state.Skills[name] = record
	if err := c.writeState(state); err != nil {
		_ = os.Rename(target, source)
		return err
	}
	return nil
}

// [Curator.restore] Tác dụng: Xử lý nghiệp vụ restore | Gọi tới: c.readState, validArchiveFolder, c.skillPath, os.Stat, os.IsNotExist, os.Lstat, archiveInfo.IsDir, archiveInfo.Mode, info.IsDir, info.Mode, os.Rename, UTC, c.writeState.
func (c *Curator) restore(name string) error {
	state, err := c.readState()
	if err != nil {
		return err
	}
	record := state.Skills[name]
	if record.State != "archived" || !validArchiveFolder(name, record.ArchiveFolder) {
		return fmt.Errorf("skill %q is not archived", name)
	}
	path, target, err := c.skillPath(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(target); err == nil {
		return fmt.Errorf("skill %q already exists", name)
	} else if !os.IsNotExist(err) {
		return err
	}
	archivePath := filepath.Join(c.archiveDir(), record.ArchiveFolder)
	archiveInfo, err := os.Lstat(c.archiveDir())
	if err != nil || !archiveInfo.IsDir() || archiveInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("skill archive directory is unavailable or unsafe")
	}
	info, err := os.Lstat(archivePath)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("archived skill %q is unavailable or unsafe", name)
	}
	if err := os.Rename(archivePath, target); err != nil {
		return err
	}
	// Never unconditionally promote to active on restore!
	// Only restore active if it was previously verified active AND on-disk SKILL.md SHA-256 matches.
	restoredState := SkillStateCandidate
	if data, rErr := os.ReadFile(path); rErr == nil {
		actualHash := skillContentSHA256(data)
		if record.PreArchiveState == SkillStateActive &&
			record.LastVerification != nil &&
			record.LastVerification.Passed &&
			strings.TrimSpace(record.LastVerification.OracleDigest) != "" &&
			record.ContentSHA256 != "" &&
			record.ContentSHA256 == actualHash &&
			ValidateSkillContent(string(data)) == nil {
			restoredState = SkillStateActive
		} else {
			record.ContentSHA256 = actualHash
			record.LastVerification = nil
		}
	} else {
		record.LastVerification = nil
	}
	record.State = restoredState
	record.PreArchiveState = ""
	record.ArchiveFolder = ""
	record.LastActivity = time.Now().UTC()
	state.Skills[name] = record
	if err := c.writeState(state); err != nil {
		_ = os.Rename(target, archivePath)
		return err
	}
	return nil
}

// [validArchiveFolder] Tác dụng: Xử lý nghiệp vụ valid archive folder | Gọi tới: safeSkillName.MatchString, filepath.Base.
func validArchiveFolder(skillName, folder string) bool {
	return safeSkillName.MatchString(skillName) && folder != "" && folder != "." && folder != ".." &&
		filepath.Base(folder) == folder && !strings.ContainsAny(folder, `/\\`) && strings.HasPrefix(folder, skillName+"-")
}

// [Curator.skillPath] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) đường dẫn tệp | Gọi tới: safeSkillName.MatchString, os.MkdirAll, filepath.EvalSymlinks, os.Lstat, info.Mode, os.IsNotExist.
func (c *Curator) skillPath(name string) (string, string, error) {
	if !safeSkillName.MatchString(name) {
		return "", "", fmt.Errorf("invalid skill name")
	}
	if err := os.MkdirAll(c.root, 0755); err != nil {
		return "", "", err
	}
	root, err := filepath.EvalSymlinks(c.root)
	if err != nil {
		return "", "", err
	}
	dir := filepath.Join(root, name)
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("skill directory cannot be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return "", "", err
	}
	path := filepath.Join(dir, "SKILL.md")
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("skill file cannot be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return "", "", err
	}
	return path, dir, nil
}

// [Curator.archiveDir] Tác dụng: Xử lý nghiệp vụ archive dir | Tệp: internal/skills/curator.go.
func (c *Curator) archiveDir() string { return filepath.Join(c.root, ".archive") }

// [Curator.statePath] Tác dụng: Xử lý nghiệp vụ state đường dẫn tệp | Tệp: internal/skills/curator.go.
func (c *Curator) statePath() string { return filepath.Join(c.root, curatorStateFile) }

// [Curator.readState] Tác dụng: Đọc dữ liệu state | Gọi tới: os.Lstat, c.statePath, info.Mode, os.IsNotExist, os.ReadFile, json.Unmarshal.
func (c *Curator) readState() (curatorState, error) {
	state := curatorState{Version: 1, Skills: make(map[string]skillUsage)}
	if info, err := os.Lstat(c.statePath()); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return state, fmt.Errorf("skill curator state cannot be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return state, err
	}
	data, err := os.ReadFile(c.statePath())
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if len(data) > 1<<20 {
		return state, fmt.Errorf("skill curator state exceeds 1 MiB")
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("invalid skill curator state: %w", err)
	}
	if state.Version != 1 || state.Skills == nil {
		return curatorState{}, fmt.Errorf("unsupported skill curator state")
	}
	return state, nil
}

// [Curator.writeState] Tác dụng: Ghi dữ liệu state | Gọi tới: os.MkdirAll, os.Lstat, c.statePath, info.Mode, os.IsNotExist, json.MarshalIndent, os.CreateTemp, temp.Name, temp.Chmod, temp.Close, os.Remove, temp.Write, temp.Sync, os.Rename.
func (c *Curator) writeState(state curatorState) error {
	if err := os.MkdirAll(c.root, 0755); err != nil {
		return err
	}
	if info, err := os.Lstat(c.statePath()); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("skill curator state cannot be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return fmt.Errorf("skill curator state exceeds 1 MiB")
	}
	temp, err := os.CreateTemp(c.root, ".curator-*.tmp")
	if err != nil {
		return err
	}
	name := temp.Name()
	if err := temp.Chmod(0600); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, c.statePath()); err != nil {
		if removeErr := os.Remove(c.statePath()); removeErr != nil && !os.IsNotExist(removeErr) {
			_ = os.Remove(name)
			return err
		}
		if retryErr := os.Rename(name, c.statePath()); retryErr != nil {
			_ = os.Remove(name)
			return retryErr
		}
	}
	return nil
}
