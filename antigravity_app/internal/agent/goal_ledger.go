// File: internal/agent/goal_ledger.go
// Purpose: Option B M3 GoalLedger & Adaptive Planning — single source of truth
//          for active goals, structured constraints (target_count, time_window,
//          timezone, resource_type, target_files, deliverables), verified
//          resource evidence, execution obligations, compaction preservation,
//          resumable checkpoint persistence, and parent->child contract propagation.
//
// Design invariants:
//   - Zero natural-language keyword classifiers or hardcoded domain/site logic.
//   - Model-driven goal extraction via optional <turn_contract> fields with
//     deterministic host validation; zero extra LLM routing calls on casual chat.
//   - Strict separation between URLs, filesystem paths, opaque resource identities,
//     and tool/receipt evidence.
//   - Tool defaults (e.g., search_web num_results=5) NEVER overwrite user/goal TargetCount.
//   - Greetings/casual turns NEVER overwrite OriginalObjective or ActiveGoal.
//   - GoalLedger NEVER grants execution authority; permissions come exclusively
//     from host-governed ActionScope / TaskAuthorization.

package agent

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const goalLedgerSchemaVersion = 1

// GoalCategory classifies the structured execution class of a goal.
type GoalCategory string

const (
	GoalCategoryConversational   GoalCategory = "conversational"
	GoalCategoryExternalResearch GoalCategory = "external_research"
	GoalCategoryDiagnostic       GoalCategory = "diagnostic"
	GoalCategoryCoding           GoalCategory = "coding"
	GoalCategoryMutation         GoalCategory = "mutation"
)

func isValidGoalCategory(c GoalCategory) bool {
	switch c {
	case GoalCategoryConversational,
		GoalCategoryExternalResearch,
		GoalCategoryDiagnostic,
		GoalCategoryCoding,
		GoalCategoryMutation:
		return true
	default:
		return false
	}
}

// GoalAction expresses how a turn updates the session GoalLedger.
type GoalAction string

const (
	GoalActionNew      GoalAction = "new"
	GoalActionContinue GoalAction = "continue"
	GoalActionRevise   GoalAction = "revise"
	GoalActionSwitch   GoalAction = "switch"
	GoalActionCancel   GoalAction = "cancel"
)

func isValidGoalAction(a GoalAction) bool {
	switch a {
	case GoalActionNew, GoalActionContinue, GoalActionRevise, GoalActionSwitch, GoalActionCancel:
		return true
	default:
		return false
	}
}

// GoalStatus tracks lifecycle state of a GoalRecord.
type GoalStatus string

const (
	GoalStatusActive     GoalStatus = "active"
	GoalStatusPartial    GoalStatus = "partial"
	GoalStatusCompleted  GoalStatus = "completed"
	GoalStatusSuperseded GoalStatus = "superseded"
	GoalStatusCancelled  GoalStatus = "cancelled"
	GoalStatusBlocked    GoalStatus = "blocked"
)

// GoalResourceKind strictly separates URLs, filesystem paths, opaque resource identities,
// and tool/receipt evidence so none are conflated during verification or compaction.
type GoalResourceKind string

const (
	ResourceKindURL              GoalResourceKind = "url"
	ResourceKindFilesystemPath   GoalResourceKind = "filesystem_path"
	ResourceKindResourceIdentity GoalResourceKind = "resource_identity"
	ResourceKindToolEvidence     GoalResourceKind = "tool_evidence"
)

// GoalResourceRef represents one classified, host-recorded reference or verified evidence item.
type GoalResourceRef struct {
	Kind          GoalResourceKind `json:"kind"`
	Value         string           `json:"value"`
	Display       string           `json:"display,omitempty"`
	Timestamp     string           `json:"timestamp,omitempty"`
	SourceTool    string           `json:"source_tool,omitempty"`
	ReceiptCallID string           `json:"receipt_call_id,omitempty"`
	Verified      bool             `json:"verified"`
}

// GoalConstraints preserves structured user/task requirements across turns, follow-ups,
// compactions, and checkpoints. Tool defaults NEVER mutate TargetCount.
type GoalConstraints struct {
	TargetCount   int      `json:"target_count,omitempty"`
	TimeWindow    string   `json:"time_window,omitempty"`
	Timezone      string   `json:"timezone,omitempty"`
	ResourceType  string   `json:"resource_type,omitempty"`
	TargetFiles   []string `json:"target_files,omitempty"`
	Deliverables  []string `json:"deliverables,omitempty"`
	VerifyCommand string   `json:"verify_command,omitempty"`
}

// GoalObligation represents one structured execution obligation tied to the active goal.
type GoalObligation struct {
	ID                    string                `json:"id"`
	Description           string                `json:"description"`
	Category              GoalCategory          `json:"category"`
	Expectation           CompletionExpectation `json:"expectation,omitempty"`
	Status                string                `json:"status"` // "open" | "in_progress" | "satisfied" | "cancelled" | "blocked"
	RequiresToolEvidence  bool                  `json:"requires_tool_evidence,omitempty"`
	RequiresStateMutation bool                  `json:"requires_state_mutation,omitempty"`
	TargetCount           int                   `json:"target_count,omitempty"`
	VerifiedCount         int                   `json:"verified_count,omitempty"`
}

// GoalRevisionRecord records one audited state transition of the GoalLedger.
type GoalRevisionRecord struct {
	Revision    int64           `json:"revision"`
	Action      GoalAction      `json:"action"`
	GoalID      string          `json:"goal_id,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Objective   string          `json:"objective,omitempty"`
	Constraints GoalConstraints `json:"constraints,omitempty"`
	RecordedAt  string          `json:"recorded_at"`
}

// GoalRecord is the durable, single-source representation of one task/goal.
type GoalRecord struct {
	ID                          string                `json:"id"`
	Category                    GoalCategory          `json:"category"`
	Status                      GoalStatus            `json:"status"`
	Objective                   string                `json:"objective"`
	Expectation                 CompletionExpectation `json:"expectation,omitempty"`
	Constraints                 GoalConstraints       `json:"constraints,omitempty"`
	Obligations                 []GoalObligation      `json:"obligations,omitempty"`
	VerifiedResources           []GoalResourceRef     `json:"verified_resources,omitempty"`
	VerifiedCount               int                   `json:"verified_count,omitempty"`
	RequiresToolEvidence        bool                  `json:"requires_tool_evidence,omitempty"`
	RequiresStateMutation       bool                  `json:"requires_state_mutation,omitempty"`
	RequiresDeliverableArtifact bool                  `json:"requires_deliverable_artifact,omitempty"`
	CreatedAt                   string                `json:"created_at"`
	UpdatedAt                   string                `json:"updated_at"`
	Revision                    int64                 `json:"revision"`
}

// IsConversational reports whether this goal record is casual conversation only.
func (g *GoalRecord) IsConversational() bool {
	return g == nil || g.Category == "" || g.Category == GoalCategoryConversational
}

// IsOpen reports whether the goal is still actively being worked on (not completed/cancelled/superseded).
func (g *GoalRecord) IsOpen() bool {
	if g == nil || g.IsConversational() {
		return false
	}
	return g.Status == GoalStatusActive || g.Status == GoalStatusPartial || g.Status == GoalStatusBlocked
}

// RemainingCount returns how many additional verified items are still needed to satisfy TargetCount.
func (g *GoalRecord) RemainingCount() int {
	if g == nil || g.Constraints.TargetCount <= 0 {
		return 0
	}
	rem := g.Constraints.TargetCount - g.VerifiedCount
	if rem < 0 {
		return 0
	}
	return rem
}

// GoalLedger is the single source of truth for active goals, constraints, obligations,
// and cumulative verified evidence within a session. It is projected into CompletionContract,
// CompactionState, Plan, and ResumableTask checkpoints, and NEVER grants permissions.
type GoalLedger struct {
	Version       int                  `json:"version"`
	SessionID     string               `json:"session_id,omitempty"`
	Revision      int64                `json:"revision"`
	ActiveGoal    *GoalRecord          `json:"active_goal,omitempty"`
	ArchivedGoals []GoalRecord         `json:"archived_goals,omitempty"`
	History       []GoalRevisionRecord `json:"history,omitempty"`
	UpdatedAt     string               `json:"updated_at,omitempty"`
}

// NewGoalLedger constructs an empty GoalLedger bound to sessionID.
func NewGoalLedger(sessionID string) *GoalLedger {
	return &GoalLedger{
		Version:   goalLedgerSchemaVersion,
		SessionID: strings.TrimSpace(sessionID),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
}

// CloneGoalConstraints returns a deep copy of GoalConstraints.
func CloneGoalConstraints(src GoalConstraints) GoalConstraints {
	out := src
	out.TargetFiles = append([]string(nil), src.TargetFiles...)
	out.Deliverables = append([]string(nil), src.Deliverables...)
	return out
}

// CloneGoalRecord returns a deep copy of GoalRecord.
func CloneGoalRecord(src *GoalRecord) *GoalRecord {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Constraints = CloneGoalConstraints(src.Constraints)
	cp.Obligations = append([]GoalObligation(nil), src.Obligations...)
	cp.VerifiedResources = append([]GoalResourceRef(nil), src.VerifiedResources...)
	return &cp
}

// CloneGoalLedger returns a deep copy safe for concurrent readers, checkpoints, and compaction snapshots.
func CloneGoalLedger(src *GoalLedger) *GoalLedger {
	if src == nil {
		return nil
	}
	cp := *src
	cp.ActiveGoal = CloneGoalRecord(src.ActiveGoal)
	if len(src.ArchivedGoals) > 0 {
		cp.ArchivedGoals = make([]GoalRecord, len(src.ArchivedGoals))
		for i := range src.ArchivedGoals {
			cp.ArchivedGoals[i] = *CloneGoalRecord(&src.ArchivedGoals[i])
		}
	}
	if len(src.History) > 0 {
		cp.History = make([]GoalRevisionRecord, len(src.History))
		for i := range src.History {
			rec := src.History[i]
			rec.Constraints = CloneGoalConstraints(rec.Constraints)
			cp.History[i] = rec
		}
	}
	return &cp
}

// HasActiveNonConversationalGoal reports whether the ledger tracks an open non-conversational goal.
func (l *GoalLedger) HasActiveNonConversationalGoal() bool {
	return l != nil && l.ActiveGoal != nil && l.ActiveGoal.IsOpen()
}

// HasOpenExecutionObligation evaluates structured GoalLedger obligations to decide whether
// a zero-tool assistant turn leaves an unmet execution obligation (primary D13 gate).
// currentTurnCategory allows genuine conversational side-turns to pass when explicitly declared.
func (l *GoalLedger) HasOpenExecutionObligation(currentTurnCategory GoalCategory, executedToolCount int) (bool, string) {
	if executedToolCount > 0 || l == nil || l.ActiveGoal == nil {
		return false, ""
	}
	if currentTurnCategory == GoalCategoryConversational {
		return false, ""
	}
	g := l.ActiveGoal
	if !g.IsOpen() {
		return false, ""
	}
	if g.RequiresStateMutation {
		return true, "GOAL_LEDGER_OPEN_STATE_MUTATION_OBLIGATION"
	}
	if g.RequiresDeliverableArtifact {
		return true, "GOAL_LEDGER_OPEN_DELIVERABLE_OBLIGATION"
	}
	if g.Constraints.TargetCount > 0 && g.VerifiedCount < g.Constraints.TargetCount {
		return true, fmt.Sprintf("GOAL_LEDGER_TARGET_COUNT_UNMET(%d/%d)", g.VerifiedCount, g.Constraints.TargetCount)
	}
	if g.RequiresToolEvidence {
		return true, "GOAL_LEDGER_OPEN_TOOL_EVIDENCE_OBLIGATION:" + string(g.Category)
	}
	for _, ob := range g.Obligations {
		if ob.Status == "open" || ob.Status == "in_progress" {
			if ob.RequiresStateMutation || ob.RequiresToolEvidence || (ob.TargetCount > 0 && ob.VerifiedCount < ob.TargetCount) {
				return true, "GOAL_LEDGER_OPEN_OBLIGATION:" + ob.ID
			}
		}
	}
	switch g.Category {
	case GoalCategoryExternalResearch, GoalCategoryDiagnostic, GoalCategoryCoding, GoalCategoryMutation:
		return true, "GOAL_LEDGER_OPEN_EXECUTION_OBLIGATION:" + string(g.Category)
	}
	return false, ""
}

// ClassifyGoalResourceRef deterministically distinguishes URLs, filesystem paths,
// opaque resource identities (e.g. package IDs, DOI/arXiv IDs, repo slugs, trial IDs),
// and tool/receipt evidence references without conflating them.
func ClassifyGoalResourceRef(raw, workspaceRoot string) GoalResourceRef {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return GoalResourceRef{}
	}
	lower := strings.ToLower(trimmed)

	// 1. Tool/receipt evidence references (explicit technical prefixes).
	if strings.HasPrefix(lower, "receipt:") ||
		strings.HasPrefix(lower, "evidence:") ||
		strings.HasPrefix(lower, "op_") ||
		strings.HasPrefix(lower, "call_") ||
		strings.HasPrefix(lower, "sha256:") ||
		strings.HasPrefix(lower, "tool:") {
		return GoalResourceRef{
			Kind:  ResourceKindToolEvidence,
			Value: trimmed,
		}
	}

	// 2. URLs (RFC scheme + non-empty host or mailto).
	if strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "ftp://") ||
		strings.HasPrefix(lower, "ws://") ||
		strings.HasPrefix(lower, "wss://") {
		if parsed, err := url.Parse(trimmed); err == nil && parsed.Host != "" {
			return GoalResourceRef{
				Kind:  ResourceKindURL,
				Value: trimmed,
			}
		}
	}

	// 3. Filesystem paths:
	//    - Absolute paths (Windows drive C:\..., UNC \\..., POSIX /...)
	//    - Explicit relative paths (./..., ../..., .\..., ..\...)
	//    - Contains backslash (Windows path)
	//    - Existing path inside workspaceRoot
	//    - Relative path with a recognized file extension (not scoped package @scope/pkg)
	if isLikelyFilesystemPath(trimmed, workspaceRoot) {
		return GoalResourceRef{
			Kind:  ResourceKindFilesystemPath,
			Value: filepath.ToSlash(filepath.Clean(trimmed)),
		}
	}

	// 4. Everything else is an opaque external/domain resource identity
	//    (e.g., "arxiv:2601.12345", "NCT05123456", "@types/node", "org/project").
	return GoalResourceRef{
		Kind:  ResourceKindResourceIdentity,
		Value: trimmed,
	}
}

func isLikelyFilesystemPath(s, workspaceRoot string) bool {
	if s == "" {
		return false
	}
	// Windows drive letter: C:\ or C:/
	if len(s) >= 3 && unicode.IsLetter(rune(s[0])) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	// UNC or explicit backslash path
	if strings.Contains(s, `\`) {
		return true
	}
	// POSIX absolute or explicit dot-relative path
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return true
	}
	// Reject scoped package names (@org/pkg) or URI-like schemes (arxiv:..., doi:..., pkg:...)
	if strings.HasPrefix(s, "@") || strings.Contains(s, ":") {
		return false
	}
	// Check actual workspace existence when workspaceRoot is supplied.
	if ws := strings.TrimSpace(workspaceRoot); ws != "" {
		cand := filepath.Join(ws, filepath.FromSlash(s))
		if _, err := os.Stat(cand); err == nil {
			return true
		}
	}
	// Relative path containing a known source/document/artifact file extension.
	ext := strings.ToLower(filepath.Ext(s))
	if ext != "" && len(ext) <= 10 && !strings.ContainsAny(s, " \t") {
		switch ext {
		case ".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs",
			".py", ".rs", ".java", ".kt", ".c", ".cc", ".cpp", ".h", ".hpp", ".cs", ".rb", ".php", ".swift",
			".json", ".yaml", ".yml", ".toml", ".xml", ".ini", ".env", ".cfg", ".conf",
			".md", ".txt", ".csv", ".tsv", ".html", ".htm", ".css", ".scss", ".svg",
			".sql", ".db", ".sqlite", ".pdf", ".docx", ".xlsx", ".pptx", ".log", ".sh", ".ps1", ".bat",
			".zip", ".tar", ".gz", ".png", ".jpg", ".jpeg", ".webp", ".gif":
			return true
		}
	}
	return false
}

// GoalReconcileInput supplies structured host + model signals for updating a session GoalLedger.
type GoalReconcileInput struct {
	SessionID         string
	TurnUserText      string
	Proposal          *TurnExecutionProposal
	Contract          CompletionContract
	EffectiveScope    ActionScope
	ExecutedToolCount int
	IsResume          bool
}

// ReconcileGoalLedgerTurn applies a model-proposed <turn_contract> and host-validated
// CompletionContract onto the session GoalLedger.
// Zero keyword classification: casual turns never overwrite ActiveGoal or OriginalObjective,
// and tool defaults never overwrite Constraints.TargetCount.
func ReconcileGoalLedgerTurn(ledger *GoalLedger, in GoalReconcileInput) *GoalLedger {
	if ledger == nil {
		ledger = NewGoalLedger(in.SessionID)
	}
	if ledger.Version == 0 {
		ledger.Version = goalLedgerSchemaVersion
	}
	if ledger.SessionID == "" && strings.TrimSpace(in.SessionID) != "" {
		ledger.SessionID = strings.TrimSpace(in.SessionID)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)

	prop := in.Proposal
	hasProp := prop != nil

	// Determine effective category & action purely from structured proposal + host contract.
	cat := GoalCategory("")
	act := GoalAction("")
	if hasProp {
		cat = prop.GoalCategory
		act = prop.GoalAction
		if cat == "" {
			cat = inferCategoryFromStructuredProposal(*prop)
		}
	}
	if cat == "" {
		cat = inferCategoryFromStructuredContract(in.Contract)
	}

	// Explicit cancellation archives active goal and stops carrying obligations forward.
	if act == GoalActionCancel {
		if ledger.ActiveGoal != nil {
			archived := *CloneGoalRecord(ledger.ActiveGoal)
			archived.Status = GoalStatusCancelled
			archived.UpdatedAt = now
			for i := range archived.Obligations {
				if archived.Obligations[i].Status == "open" || archived.Obligations[i].Status == "in_progress" {
					archived.Obligations[i].Status = "cancelled"
				}
			}
			ledger.archiveGoal(archived)
			ledger.ActiveGoal = nil
			ledger.Revision++
			ledger.recordHistory(GoalActionCancel, archived.ID, "explicit_user_or_model_cancel", archived.Objective, archived.Constraints, now)
			ledger.UpdatedAt = now
		}
		return ledger
	}

	// Pure conversational turn (greeting / chat / side Q&A):
	// NEVER creates an ActiveGoal and NEVER overwrites an existing ActiveGoal's objective!
	if cat == GoalCategoryConversational && act != GoalActionSwitch && act != GoalActionRevise {
		return ledger
	}
	if cat == "" && !hasProp && !in.Contract.RequiresAction && in.ExecutedToolCount == 0 {
		// Unannotated zero-tool turn with no host contract obligation:
		// If an open active goal already exists, keep it intact untouched; if none exists, stay empty.
		return ledger
	}

	canMutate := scopeHasAnyMutationCapability(in.EffectiveScope)
	canDeliver := in.EffectiveScope.HasCapability(CapScratchWrite) || in.EffectiveScope.HasCapability(CapProjectWrite)

	// Switch archives any existing active goal as superseded and starts fresh.
	if act == GoalActionSwitch && ledger.ActiveGoal != nil {
		archived := *CloneGoalRecord(ledger.ActiveGoal)
		if archived.Status == GoalStatusActive || archived.Status == GoalStatusPartial || archived.Status == GoalStatusBlocked {
			archived.Status = GoalStatusSuperseded
		}
		archived.UpdatedAt = now
		ledger.archiveGoal(archived)
		ledger.ActiveGoal = nil
	}

	// Revision updates an existing active goal in place while carrying forward untouched constraints.
	if act == GoalActionRevise && ledger.ActiveGoal != nil {
		g := ledger.ActiveGoal
		ledger.Revision++
		g.Revision = ledger.Revision
		g.UpdatedAt = now
		if cat != "" && cat != GoalCategoryConversational {
			g.Category = cat
		}
		if hasProp {
			if obj := strings.TrimSpace(prop.Objective); obj != "" {
				g.Objective = compactText(obj, 480)
			}
			if prop.TargetCount > 0 {
				g.Constraints.TargetCount = prop.TargetCount
			}
			if tw := strings.TrimSpace(prop.TimeWindow); tw != "" {
				g.Constraints.TimeWindow = tw
			}
			if tz := strings.TrimSpace(prop.Timezone); tz != "" {
				g.Constraints.Timezone = tz
			}
			if rt := strings.TrimSpace(prop.ResourceType); rt != "" {
				g.Constraints.ResourceType = rt
			}
			for _, tf := range prop.TargetFiles {
				g.Constraints.TargetFiles = appendUniqueString(g.Constraints.TargetFiles, tf)
			}
			for _, d := range prop.ExpectedDeliverables {
				g.Constraints.Deliverables = appendUniqueString(g.Constraints.Deliverables, d)
			}
			if prop.Expectation != ExpectationDefault {
				g.Expectation = clampExpectationToScope(prop.Expectation, canMutate, canDeliver)
			}
			if prop.RequiresToolEvidence {
				g.RequiresToolEvidence = true
			}
		}
		applyContractConstraintsToGoal(g, in.Contract, canMutate, canDeliver)
		recomputeGoalStatusAndObligations(g)
		ledger.recordHistory(GoalActionRevise, g.ID, "structured_goal_revision", g.Objective, g.Constraints, now)
		ledger.UpdatedAt = now
		return ledger
	}

	// Continuation merges new optional fields into the existing open ActiveGoal WITHOUT
	// shrinking or overwriting an existing TargetCount or erasing verified resources.
	if (act == GoalActionContinue || (act == "" && ledger.ActiveGoal != nil && ledger.ActiveGoal.IsOpen())) && ledger.ActiveGoal != nil && ledger.ActiveGoal.IsOpen() {
		g := ledger.ActiveGoal
		changed := false
		if hasProp {
			if g.Category == "" && cat != "" && cat != GoalCategoryConversational {
				g.Category = cat
				changed = true
			}
			// Only set TargetCount on continue if previously unset (0); explicit revision is required to change it!
			if g.Constraints.TargetCount == 0 && prop.TargetCount > 0 {
				g.Constraints.TargetCount = prop.TargetCount
				changed = true
			}
			if g.Constraints.TimeWindow == "" && strings.TrimSpace(prop.TimeWindow) != "" {
				g.Constraints.TimeWindow = strings.TrimSpace(prop.TimeWindow)
				changed = true
			}
			if g.Constraints.Timezone == "" && strings.TrimSpace(prop.Timezone) != "" {
				g.Constraints.Timezone = strings.TrimSpace(prop.Timezone)
				changed = true
			}
			if g.Constraints.ResourceType == "" && strings.TrimSpace(prop.ResourceType) != "" {
				g.Constraints.ResourceType = strings.TrimSpace(prop.ResourceType)
				changed = true
			}
			for _, tf := range prop.TargetFiles {
				before := len(g.Constraints.TargetFiles)
				g.Constraints.TargetFiles = appendUniqueString(g.Constraints.TargetFiles, tf)
				if len(g.Constraints.TargetFiles) > before {
					changed = true
				}
			}
			for _, d := range prop.ExpectedDeliverables {
				before := len(g.Constraints.Deliverables)
				g.Constraints.Deliverables = appendUniqueString(g.Constraints.Deliverables, d)
				if len(g.Constraints.Deliverables) > before {
					changed = true
				}
			}
			if prop.RequiresToolEvidence && !g.RequiresToolEvidence {
				g.RequiresToolEvidence = true
				changed = true
			}
		}
		if applyContractConstraintsToGoal(g, in.Contract, canMutate, canDeliver) {
			changed = true
		}
		if changed || act == GoalActionContinue {
			ledger.Revision++
			g.Revision = ledger.Revision
			g.UpdatedAt = now
			recomputeGoalStatusAndObligations(g)
			ledger.recordHistory(GoalActionContinue, g.ID, "structured_goal_continue", g.Objective, g.Constraints, now)
			ledger.UpdatedAt = now
		}
		return ledger
	}

	// New goal creation (also archives any previously finished ActiveGoal cleanly).
	if ledger.ActiveGoal != nil {
		archived := *CloneGoalRecord(ledger.ActiveGoal)
		if archived.IsOpen() {
			archived.Status = GoalStatusSuperseded
		}
		archived.UpdatedAt = now
		ledger.archiveGoal(archived)
	}

	if cat == "" {
		cat = GoalCategoryDiagnostic
	}
	objective := ""
	if hasProp {
		objective = strings.TrimSpace(prop.Objective)
	}
	if objective == "" {
		objective = strings.TrimSpace(in.Contract.Outcome)
	}
	if objective == "" {
		objective = strings.TrimSpace(in.TurnUserText)
	}
	objective = compactText(objective, 480)

	ledger.Revision++
	goalID := fmt.Sprintf("goal_%d_%d", ledger.Revision, time.Now().UnixMilli()%100000)
	g := &GoalRecord{
		ID:        goalID,
		Category:  cat,
		Status:    GoalStatusActive,
		Objective: objective,
		CreatedAt: now,
		UpdatedAt: now,
		Revision:  ledger.Revision,
	}
	if hasProp {
		g.Expectation = clampExpectationToScope(prop.Expectation, canMutate, canDeliver)
		g.Constraints.TargetCount = prop.TargetCount
		g.Constraints.TimeWindow = strings.TrimSpace(prop.TimeWindow)
		g.Constraints.Timezone = strings.TrimSpace(prop.Timezone)
		g.Constraints.ResourceType = strings.TrimSpace(prop.ResourceType)
		if canMutate {
			for _, tf := range prop.TargetFiles {
				g.Constraints.TargetFiles = appendUniqueString(g.Constraints.TargetFiles, tf)
			}
		}
		if canDeliver {
			for _, d := range prop.ExpectedDeliverables {
				g.Constraints.Deliverables = appendUniqueString(g.Constraints.Deliverables, d)
			}
		}
		clampedUnauthorizedMutation := (prop.Expectation == ExpectationStateChange && !canMutate) ||
			(prop.Expectation == ExpectationDeliverableArtifact && !canDeliver)
		if !clampedUnauthorizedMutation {
			g.RequiresToolEvidence = prop.RequiresToolEvidence
		}
		if g.Expectation == ExpectationStateChange && canMutate {
			g.RequiresStateMutation = true
			g.RequiresToolEvidence = true
		}
		if g.Expectation == ExpectationDeliverableArtifact && canDeliver {
			g.RequiresDeliverableArtifact = true
			g.RequiresToolEvidence = true
		}
	}
	applyContractConstraintsToGoal(g, in.Contract, canMutate, canDeliver)
	if g.Constraints.TargetCount > 0 {
		g.RequiresToolEvidence = true
	}
	recomputeGoalStatusAndObligations(g)
	ledger.ActiveGoal = g
	recAction := act
	if recAction == "" {
		recAction = GoalActionNew
	}
	ledger.recordHistory(recAction, g.ID, "structured_goal_created", g.Objective, g.Constraints, now)
	ledger.UpdatedAt = now
	return ledger
}

func inferCategoryFromStructuredProposal(p TurnExecutionProposal) GoalCategory {
	if p.GoalCategory != "" {
		return p.GoalCategory
	}
	if p.TargetCount > 0 || strings.TrimSpace(p.TimeWindow) != "" || strings.TrimSpace(p.ResourceType) != "" {
		return GoalCategoryExternalResearch
	}
	switch p.Expectation {
	case ExpectationDirectAnswer:
		if !p.RequiresToolEvidence && len(p.TargetFiles) == 0 && len(p.ExpectedDeliverables) == 0 {
			return GoalCategoryConversational
		}
	case ExpectationStateChange:
		if len(p.TargetFiles) > 0 {
			return GoalCategoryCoding
		}
		return GoalCategoryMutation
	case ExpectationDeliverableArtifact:
		return GoalCategoryMutation
	case ExpectationInspectionReport, ExpectationStructuredPlan:
		return GoalCategoryDiagnostic
	}
	for _, c := range p.Capabilities {
		switch c {
		case CapProjectWrite:
			return GoalCategoryCoding
		case CapScratchWrite, CapDesktopControl, CapExternalMutation, CapScheduleWrite, CapCommandExec, CapAgentDelegation:
			return GoalCategoryMutation
		}
	}
	if p.RequiresToolEvidence {
		return GoalCategoryDiagnostic
	}
	return ""
}

func inferCategoryFromStructuredContract(c CompletionContract) GoalCategory {
	if c.RequestedPatch != nil || c.RequiresStateMutation || c.requireIDEDelegation {
		return GoalCategoryCoding
	}
	if c.RequiresDeliverableArtifact || len(c.ExpectedDeliverables) > 0 {
		return GoalCategoryMutation
	}
	if len(c.TargetFiles) > 0 || strings.TrimSpace(c.GateCommand) != "" {
		return GoalCategoryCoding
	}
	switch c.Expectation {
	case ExpectationStateChange:
		return GoalCategoryCoding
	case ExpectationDeliverableArtifact:
		return GoalCategoryMutation
	case ExpectationInspectionReport, ExpectationStructuredPlan:
		return GoalCategoryDiagnostic
	case ExpectationDirectAnswer:
		return GoalCategoryConversational
	}
	if c.RequiresAction {
		return GoalCategoryDiagnostic
	}
	return ""
}

func clampExpectationToScope(exp CompletionExpectation, canMutate, canDeliver bool) CompletionExpectation {
	if exp == ExpectationStateChange && !canMutate {
		return ExpectationInspectionReport
	}
	if exp == ExpectationDeliverableArtifact && !canDeliver {
		return ExpectationInspectionReport
	}
	return exp
}

func applyContractConstraintsToGoal(g *GoalRecord, contract CompletionContract, canMutate, canDeliver bool) bool {
	if g == nil {
		return false
	}
	changed := false
	if contract.Expectation != ExpectationDefault && g.Expectation == ExpectationDefault {
		g.Expectation = clampExpectationToScope(contract.Expectation, canMutate, canDeliver)
		changed = true
	}
	if contract.RequiresStateMutation && canMutate && !g.RequiresStateMutation {
		g.RequiresStateMutation = true
		g.RequiresToolEvidence = true
		changed = true
	}
	if contract.RequiresDeliverableArtifact && canDeliver && !g.RequiresDeliverableArtifact {
		g.RequiresDeliverableArtifact = true
		g.RequiresToolEvidence = true
		changed = true
	}
	if contract.RequiresAction && !g.RequiresToolEvidence {
		g.RequiresToolEvidence = true
		changed = true
	}
	for _, tf := range contract.TargetFiles {
		before := len(g.Constraints.TargetFiles)
		g.Constraints.TargetFiles = appendUniqueString(g.Constraints.TargetFiles, tf)
		if len(g.Constraints.TargetFiles) > before {
			changed = true
		}
	}
	for _, d := range contract.ExpectedDeliverables {
		before := len(g.Constraints.Deliverables)
		g.Constraints.Deliverables = appendUniqueString(g.Constraints.Deliverables, d)
		if len(g.Constraints.Deliverables) > before {
			changed = true
		}
	}
	if cmd := strings.TrimSpace(contract.GateCommand); cmd != "" && g.Constraints.VerifyCommand == "" {
		g.Constraints.VerifyCommand = cmd
		changed = true
	}
	return changed
}

func recomputeGoalStatusAndObligations(g *GoalRecord) {
	if g == nil || g.IsConversational() {
		return
	}
	status := "open"
	if g.Status == GoalStatusCompleted {
		status = "satisfied"
	} else if g.Status == GoalStatusCancelled {
		status = "cancelled"
	} else if g.Status == GoalStatusBlocked {
		status = "blocked"
	} else if g.VerifiedCount > 0 {
		status = "in_progress"
	}
	primary := GoalObligation{
		ID:                    "ob_primary",
		Description:           g.Objective,
		Category:              g.Category,
		Expectation:           g.Expectation,
		Status:                status,
		RequiresToolEvidence:  g.RequiresToolEvidence,
		RequiresStateMutation: g.RequiresStateMutation,
		TargetCount:           g.Constraints.TargetCount,
		VerifiedCount:         g.VerifiedCount,
	}
	if len(g.Obligations) == 0 {
		g.Obligations = []GoalObligation{primary}
	} else {
		g.Obligations[0] = primary
	}
	if g.Status != GoalStatusCancelled && g.Status != GoalStatusSuperseded && g.Status != GoalStatusBlocked {
		if g.Constraints.TargetCount > 0 {
			if g.VerifiedCount >= g.Constraints.TargetCount {
				g.Status = GoalStatusCompleted
				g.Obligations[0].Status = "satisfied"
			} else if g.VerifiedCount > 0 {
				g.Status = GoalStatusPartial
				g.Obligations[0].Status = "in_progress"
			} else {
				g.Status = GoalStatusActive
				g.Obligations[0].Status = "open"
			}
		}
	}
}

// RecordTurnEvidence ingests host-verified tool receipts and structured evidence records
// into the active GoalRecord without ever overwriting Constraints.TargetCount with tool defaults.
func (l *GoalLedger) RecordTurnEvidence(receipts []ExecutionReceipt, evidenceLedger *HostStructuredEvidenceLedger, workspaceRoot string, verdictAccepted bool) {
	if l == nil || l.ActiveGoal == nil || l.ActiveGoal.IsConversational() {
		return
	}
	g := l.ActiveGoal
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seenKey := make(map[string]bool, len(g.VerifiedResources))
	for _, ref := range g.VerifiedResources {
		seenKey[resourceRefKey(ref)] = true
	}

	addedCountableItem := false
	addResource := func(ref GoalResourceRef) bool {
		if ref.Value == "" {
			return false
		}
		k := resourceRefKey(ref)
		if seenKey[k] {
			return false
		}
		seenKey[k] = true
		if len(g.VerifiedResources) < 128 {
			g.VerifiedResources = append(g.VerifiedResources, ref)
		}
		return true
	}

	// 1. Structured retrieval records (URLs & opaque resource identities from fetch/search receipts).
	//    NEVER touch g.Constraints.TargetCount — only accumulate unique verified items!
	if evidenceLedger != nil {
		for _, item := range evidenceLedger.Records {
			val := strings.TrimSpace(item.URL)
			if val == "" {
				val = strings.TrimSpace(item.Identity)
			}
			if val == "" {
				continue
			}
			ref := ClassifyGoalResourceRef(val, workspaceRoot)
			ref.Display = strings.TrimSpace(item.Identity)
			ts := strings.TrimSpace(item.CreatedAt)
			if ts == "" {
				ts = strings.TrimSpace(item.PublishedAt)
			}
			if ts == "" {
				ts = strings.TrimSpace(item.UpdatedAt)
			}
			ref.Timestamp = ts
			ref.SourceTool = strings.TrimSpace(item.CanonicalTool)
			ref.ReceiptCallID = strings.TrimSpace(item.ReceiptCallID)
			ref.Verified = true
			if addResource(ref) {
				addedCountableItem = true
			}
		}
	}

	// 2. Host-verified file writes and tool execution receipts.
	hasVerifiedWrite := false
	hasVerifiedAnyTool := false
	for _, rec := range receipts {
		if !rec.Success || !rec.Verified {
			continue
		}
		hasVerifiedAnyTool = true
		if receiptHasEffect(rec.Effects, EffectFileWrite) && strings.TrimSpace(rec.CanonicalTarget) != "" {
			hasVerifiedWrite = true
			ref := ClassifyGoalResourceRef(rec.CanonicalTarget, workspaceRoot)
			ref.Kind = ResourceKindFilesystemPath
			ref.SourceTool = rec.CanonicalID
			ref.ReceiptCallID = rec.CallID
			ref.Verified = true
			addResource(ref)
		} else if strings.TrimSpace(rec.CallID) != "" {
			ref := GoalResourceRef{
				Kind:          ResourceKindToolEvidence,
				Value:         "receipt:" + strings.TrimSpace(rec.CallID),
				Display:       rec.CanonicalID,
				SourceTool:    rec.CanonicalID,
				ReceiptCallID: rec.CallID,
				Verified:      true,
			}
			addResource(ref)
		}
	}

	// Recompute cumulative unique countable verified items (URLs & resource identities for count-bounded research/collection goals).
	countable := 0
	for _, ref := range g.VerifiedResources {
		if ref.Verified && (ref.Kind == ResourceKindURL || ref.Kind == ResourceKindResourceIdentity) {
			countable++
		}
	}
	if countable > g.VerifiedCount {
		g.VerifiedCount = countable
	}
	// If search_web verified count exceeded structured extracted URLs in this turn (e.g. search_web without fetch),
	// reflect it ONLY when no URL/identity records were parsed yet.
	if countable == 0 && evidenceLedger != nil && evidenceLedger.SearchVerifiedMatchedCount > g.VerifiedCount {
		g.VerifiedCount = evidenceLedger.SearchVerifiedMatchedCount
	}

	if g.Constraints.TargetCount > 0 {
		if g.VerifiedCount >= g.Constraints.TargetCount {
			g.Status = GoalStatusCompleted
		} else if g.VerifiedCount > 0 || hasVerifiedAnyTool {
			g.Status = GoalStatusPartial
		}
	} else if verdictAccepted && hasVerifiedAnyTool {
		if !g.RequiresStateMutation || hasVerifiedWrite {
			g.Status = GoalStatusCompleted
		}
	} else if addedCountableItem {
		g.Status = GoalStatusPartial
	}

	recomputeGoalStatusAndObligations(g)
	g.UpdatedAt = now
	l.Revision++
	g.Revision = l.Revision
	l.UpdatedAt = now
}

func resourceRefKey(r GoalResourceRef) string {
	return string(r.Kind) + "\x00" + strings.ToLower(strings.TrimSpace(r.Value))
}

// SyncToCompletionContract projects active GoalLedger constraints onto CompletionContract,
// strictly clamped to effectiveScope so GoalLedger NEVER expands execution authority.
func (l *GoalLedger) SyncToCompletionContract(base CompletionContract, effectiveScope ActionScope) CompletionContract {
	if l == nil || l.ActiveGoal == nil || !l.ActiveGoal.IsOpen() {
		return base
	}
	g := l.ActiveGoal
	out := base
	canMutate := scopeHasAnyMutationCapability(effectiveScope)
	canDeliver := effectiveScope.HasCapability(CapScratchWrite) || effectiveScope.HasCapability(CapProjectWrite)

	if strings.TrimSpace(out.Outcome) == "" && strings.TrimSpace(g.Objective) != "" {
		out.Outcome = g.Objective
	}
	if out.Expectation == ExpectationDefault && g.Expectation != ExpectationDefault {
		out.Expectation = clampExpectationToScope(g.Expectation, canMutate, canDeliver)
	}
	if g.Constraints.TargetCount > 0 || (g.RequiresToolEvidence && g.Expectation != ExpectationInspectionReport) {
		out.RequiresAction = true
	}
	if g.RequiresStateMutation && canMutate {
		out.RequiresStateMutation = true
		out.RequiresAction = true
	}
	if g.RequiresDeliverableArtifact && canDeliver {
		out.RequiresDeliverableArtifact = true
		out.RequiresAction = true
	}
	for _, tf := range g.Constraints.TargetFiles {
		if effectiveScope.Enforced && (effectiveScope.RestrictTargets || len(effectiveScope.AllowedTargets) > 0) {
			clamped, _ := intersectTargetSlices(effectiveScope.WorkspaceRoot, effectiveScope.AllowedTargets, true, []string{tf}, true)
			for _, c := range clamped {
				out.TargetFiles = appendUniqueString(out.TargetFiles, c)
			}
		} else {
			out.TargetFiles = appendUniqueString(out.TargetFiles, tf)
		}
	}
	if canDeliver {
		for _, d := range g.Constraints.Deliverables {
			out.ExpectedDeliverables = appendUniqueString(out.ExpectedDeliverables, d)
		}
	}
	if out.GateCommand == "" && strings.TrimSpace(g.Constraints.VerifyCommand) != "" && effectiveScope.HasCapability(CapCommandExec) {
		out.GateCommand = strings.TrimSpace(g.Constraints.VerifyCommand)
	}
	return out
}

// SyncFromTodos updates auxiliary todo-linked obligations on the active goal.
func (l *GoalLedger) SyncFromTodos(todos []todoItem) {
	if l == nil || l.ActiveGoal == nil || l.ActiveGoal.IsConversational() {
		return
	}
	g := l.ActiveGoal
	var primary *GoalObligation
	if len(g.Obligations) > 0 && g.Obligations[0].ID == "ob_primary" {
		cp := g.Obligations[0]
		primary = &cp
	}
	next := make([]GoalObligation, 0, len(todos)+1)
	if primary != nil {
		next = append(next, *primary)
	}
	for _, item := range todos {
		st := "open"
		switch item.Status {
		case "completed":
			st = "satisfied"
		case "in_progress":
			st = "in_progress"
		case "cancelled":
			st = "cancelled"
		case "failed":
			st = "blocked"
		}
		next = append(next, GoalObligation{
			ID:          "todo_" + strings.TrimSpace(item.ID),
			Description: compactText(item.Content, 160),
			Category:    g.Category,
			Status:      st,
		})
	}
	g.Obligations = next
}

// RenderDynamicEnvelopeBlock renders a compact, cache-friendly dynamic turn summary
// strictly when an open non-conversational goal is active. Returns "" on casual chat
// or completed/cancelled goals (zero prompt bloat).
func (l *GoalLedger) RenderDynamicEnvelopeBlock() string {
	if l == nil || l.ActiveGoal == nil || !l.ActiveGoal.IsOpen() {
		return ""
	}
	g := l.ActiveGoal
	var sb strings.Builder
	sb.WriteString("[ACTIVE GOAL LEDGER — HOST STATE]\n")
	sb.WriteString(fmt.Sprintf("- goal_id: %s | category: %s | status: %s | rev: %d\n", g.ID, g.Category, g.Status, g.Revision))
	if g.Objective != "" {
		sb.WriteString("- objective: " + g.Objective + "\n")
	}
	var cParts []string
	if g.Constraints.TargetCount > 0 {
		cParts = append(cParts, fmt.Sprintf("target_count=%d (verified=%d, remaining=%d)", g.Constraints.TargetCount, g.VerifiedCount, g.RemainingCount()))
	}
	if g.Constraints.TimeWindow != "" {
		cParts = append(cParts, "time_window="+g.Constraints.TimeWindow)
	}
	if g.Constraints.Timezone != "" {
		cParts = append(cParts, "timezone="+g.Constraints.Timezone)
	}
	if g.Constraints.ResourceType != "" {
		cParts = append(cParts, "resource_type="+g.Constraints.ResourceType)
	}
	if len(g.Constraints.TargetFiles) > 0 {
		cParts = append(cParts, "target_files=["+strings.Join(g.Constraints.TargetFiles, ", ")+"]")
	}
	if len(g.Constraints.Deliverables) > 0 {
		cParts = append(cParts, "deliverables=["+strings.Join(g.Constraints.Deliverables, ", ")+"]")
	}
	if g.Constraints.VerifyCommand != "" {
		cParts = append(cParts, "verify_command="+g.Constraints.VerifyCommand)
	}
	if len(cParts) > 0 {
		sb.WriteString("- constraints: " + strings.Join(cParts, " | ") + "\n")
	}
	// List already-verified URL/identity items so follow-ups avoid duplicates and collect remaining items.
	var verifiedList []string
	for _, ref := range g.VerifiedResources {
		if !ref.Verified || (ref.Kind != ResourceKindURL && ref.Kind != ResourceKindResourceIdentity) {
			continue
		}
		entry := ref.Value
		if ref.Display != "" && ref.Display != ref.Value {
			entry = ref.Display + " (" + ref.Value + ")"
		}
		if ref.Timestamp != "" {
			entry += " [" + ref.Timestamp + "]"
		}
		verifiedList = append(verifiedList, entry)
		if len(verifiedList) >= 20 {
			break
		}
	}
	if len(verifiedList) > 0 {
		sb.WriteString("- verified_items_so_far: " + strings.Join(verifiedList, "; ") + "\n")
	}
	sb.WriteString("[/ACTIVE GOAL LEDGER]")
	return sb.String()
}

func (l *GoalLedger) archiveGoal(g GoalRecord) {
	l.ArchivedGoals = append(l.ArchivedGoals, g)
	if len(l.ArchivedGoals) > 16 {
		l.ArchivedGoals = append([]GoalRecord(nil), l.ArchivedGoals[len(l.ArchivedGoals)-16:]...)
	}
}

func (l *GoalLedger) recordHistory(action GoalAction, goalID, reason, objective string, constraints GoalConstraints, now string) {
	l.History = append(l.History, GoalRevisionRecord{
		Revision:    l.Revision,
		Action:      action,
		GoalID:      goalID,
		Reason:      reason,
		Objective:   objective,
		Constraints: CloneGoalConstraints(constraints),
		RecordedAt:  now,
	})
	if len(l.History) > 32 {
		l.History = append([]GoalRevisionRecord(nil), l.History[len(l.History)-32:]...)
	}
}

// =============================================================================
// Parent -> Child CompletionContract & GoalLedger Context Propagation
// =============================================================================

type (
	inheritedCompletionContractKey struct{}
	parentGoalLedgerKey            struct{}
)

// WithInheritedCompletionContract attaches a structured parent CompletionContract onto ctx
// for delegated child executions (ide_control / spawn_subagent). It NEVER grants permissions;
// the child always clamps it against its own effective ActionScope.
func WithInheritedCompletionContract(ctx context.Context, contract CompletionContract) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cp := cloneCompletionContract(contract)
	return context.WithValue(ctx, inheritedCompletionContractKey{}, cp)
}

// InheritedCompletionContractFromContext extracts an inherited CompletionContract if present.
func InheritedCompletionContractFromContext(ctx context.Context) (CompletionContract, bool) {
	if ctx == nil {
		return CompletionContract{}, false
	}
	c, ok := ctx.Value(inheritedCompletionContractKey{}).(CompletionContract)
	if !ok {
		return CompletionContract{}, false
	}
	return cloneCompletionContract(c), true
}

// WithParentGoalLedger attaches a cloned snapshot of the parent GoalLedger onto ctx.
func WithParentGoalLedger(ctx context.Context, ledger *GoalLedger) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if ledger == nil {
		return ctx
	}
	return context.WithValue(ctx, parentGoalLedgerKey{}, CloneGoalLedger(ledger))
}

// ParentGoalLedgerFromContext extracts a cloned parent GoalLedger snapshot if present.
func ParentGoalLedgerFromContext(ctx context.Context) (*GoalLedger, bool) {
	if ctx == nil {
		return nil, false
	}
	l, ok := ctx.Value(parentGoalLedgerKey{}).(*GoalLedger)
	if !ok || l == nil {
		return nil, false
	}
	return CloneGoalLedger(l), true
}

func cloneCompletionContract(c CompletionContract) CompletionContract {
	out := c
	out.RequiredCapabilities = append([]ActionCapability(nil), c.RequiredCapabilities...)
	out.TargetFiles = append([]string(nil), c.TargetFiles...)
	out.ExpectedDeliverables = append([]string(nil), c.ExpectedDeliverables...)
	out.unresolvedWriteAttempts = append([]writeAttemptEvidence(nil), c.unresolvedWriteAttempts...)
	if c.RequestedPatch != nil {
		p := *c.RequestedPatch
		out.RequestedPatch = &p
	}
	return out
}

// MergeInheritedCompletionContract merges a parent-propagated CompletionContract into
// a child's base CompletionContract, strictly clamped to the child's effective ActionScope.
// Never expands authority beyond effectiveScope.
func MergeInheritedCompletionContract(base, inherited CompletionContract, effectiveScope ActionScope) CompletionContract {
	out := cloneCompletionContract(base)
	canMutate := scopeHasAnyMutationCapability(effectiveScope)
	canDeliver := effectiveScope.HasCapability(CapScratchWrite) || effectiveScope.HasCapability(CapProjectWrite)

	if out.Expectation == ExpectationDefault && inherited.Expectation != ExpectationDefault {
		out.Expectation = clampExpectationToScope(inherited.Expectation, canMutate, canDeliver)
	}
	if inherited.RequiresAction {
		out.RequiresAction = true
	}
	if inherited.RequiresStateMutation && canMutate {
		out.RequiresStateMutation = true
		out.RequiresAction = true
		if out.Expectation == ExpectationDefault {
			out.Expectation = ExpectationStateChange
		}
	}
	if inherited.RequiresDeliverableArtifact && canDeliver {
		out.RequiresDeliverableArtifact = true
		out.RequiresAction = true
	}
	for _, capName := range inherited.RequiredCapabilities {
		if effectiveScope.HasCapability(capName) {
			out.RequiredCapabilities = appendUniqueCapability(out.RequiredCapabilities, capName)
		}
	}
	for _, tf := range inherited.TargetFiles {
		if effectiveScope.Enforced && (effectiveScope.RestrictTargets || len(effectiveScope.AllowedTargets) > 0) {
			clamped, _ := intersectTargetSlices(effectiveScope.WorkspaceRoot, effectiveScope.AllowedTargets, true, []string{tf}, true)
			for _, c := range clamped {
				out.TargetFiles = appendUniqueString(out.TargetFiles, c)
			}
		} else {
			out.TargetFiles = appendUniqueString(out.TargetFiles, tf)
		}
	}
	if canDeliver {
		for _, d := range inherited.ExpectedDeliverables {
			out.ExpectedDeliverables = appendUniqueString(out.ExpectedDeliverables, d)
		}
	}
	if out.GateCommand == "" && strings.TrimSpace(inherited.GateCommand) != "" && effectiveScope.HasCapability(CapCommandExec) {
		out.GateCommand = strings.TrimSpace(inherited.GateCommand)
		if out.GateWorkDir == "" {
			out.GateWorkDir = strings.TrimSpace(inherited.GateWorkDir)
		}
	}
	return out
}
