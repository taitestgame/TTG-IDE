package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"ttgide/internal/capabilities"
)

func receiptOperationIdentity(call ToolCall) *capabilities.OperationExecutionMeta {
	if call.hostExecution == nil {
		return nil
	}
	id := *call.hostExecution
	return &id
}

func terminalAction(args map[string]any) string {
	action, _ := args["action"].(string)
	return strings.ToLower(strings.TrimSpace(action))
}

func trustedJobStopped(ev *capabilities.ToolEvidence) bool {
	return ev != nil && ev.Boundary != nil && ev.Boundary.Kind == capabilities.DeveloperProcessBoundary &&
		ev.Boundary.JobObjectIsolated && ev.Process != nil && ev.Process.TaskID != "" &&
		ev.Process.Done && ev.Process.ExitCode != nil && *ev.Process.ExitCode >= 0
}

func receiptEffectOutcome(call ToolCall, effects []EffectKind, evidence []capabilities.EvidenceRecord) capabilities.EffectOutcome {
	if call.hostExecution == nil {
		return ""
	}
	// Never mask an explicit host UNKNOWN_OUTCOME even if partial file hashes exist.
	if call.hostOutcome == capabilities.OutcomeUnknown {
		return capabilities.OutcomeUnknown
	}
	if call.hostEvidence != nil && call.hostEvidence.ExternalCall != nil {
		ec := call.hostEvidence.ExternalCall
		if ec.IdentityMismatch ||
			ec.RemoteState == capabilities.ExternalRemoteAccepted ||
			ec.RemoteState == capabilities.ExternalRemotePending ||
			ec.EffectState == capabilities.ExternalEffectUnknown ||
			ec.EffectState == capabilities.ExternalEffectUnverified ||
			ec.EffectState == capabilities.ExternalEffectAcceptedPending {
			return capabilities.OutcomeUnknown
		}
		if ec.ReadOnlyTool &&
			ec.TransportAck &&
			ec.ProtocolStatus == capabilities.ExternalProtocolSuccess &&
			ec.RemoteState == capabilities.ExternalRemoteCompleted &&
			ec.EffectState == capabilities.ExternalEffectReadOnly &&
			call.hostHandlerSuccess {
			return capabilities.OutcomeNoEffect
		}
	}
	if call.hostEvidence != nil && call.hostEvidence.Process != nil {
		ls := strings.TrimSpace(call.hostEvidence.Process.LifecycleState)
		if call.hostEvidence.Process.Canceled || ls == capabilities.ProcessLifecycleUnknown || ls == capabilities.ProcessLifecycleStarted || ls == capabilities.ProcessLifecycleRunning {
			return capabilities.OutcomeUnknown
		}
	}
	for _, ev := range evidence {
		if ev.Kind == capabilities.EvidenceCommitted {
			return capabilities.OutcomeCommitted
		}
	}
	if call.hostOutcome == capabilities.OutcomeFailed {
		return capabilities.OutcomeFailed
	}
	mutating := false
	for _, effect := range effects {
		if effect != EffectRead {
			mutating = true
		}
	}
	if !mutating || call.hostOutcome == capabilities.OutcomeNoEffect {
		return capabilities.OutcomeNoEffect
	}
	if call.hostEvidence != nil && call.hostHandlerSuccess && len(call.hostEvidence.Files) == 0 {
		if call.hostEvidence.MemoryCandidate != nil {
			return capabilities.OutcomeNoEffect
		}
		if call.hostEvidence.TaskID != "" {
			if call.hostEvidence.TaskState == "failed_no_effect" {
				return capabilities.OutcomeFailed
			}
			if call.hostEvidence.TaskState == "running" {
				// Async handoff launch itself is non-mutating until awaited; BuildExecutionReceipt
				// sets verified=false (BACKGROUND_SUBAGENT_NOT_COMPLETED) so completion STILL
				// strictly requires a subsequent verified task_status receipt for the same TaskID!
				return capabilities.OutcomeNoEffect
			}
			if call.hostEvidence.TaskState != "failed" {
				return capabilities.OutcomeNoEffect
			}
		}
	}
	return capabilities.OutcomeUnknown
}

// Legacy Verified remains unchanged. Stronger evidence is only derived from
// private host fields, never call.Result, call.Receipt, arguments or model JSON.
// Process exit code 0 proves process execution (EvidenceProcess) ONLY — never
// side-effect commit (EvidenceCommitted) without host snapshot/readback proof.
func executionAssurance(call ToolCall) []capabilities.EvidenceRecord {
	if call.hostExecution == nil {
		return nil
	}
	id := *call.hostExecution
	e := []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceResponse, VerifierID: "runtime/handler-return", Identity: id}}
	if call.hostHandlerSuccess {
		e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceHandler, VerifierID: "runtime/handler-return", Identity: id})
	}
	files := map[string]string{}
	if host := call.hostEvidence; host != nil && host.Process != nil && host.Process.Done && host.Process.ExitCode != nil {
		exit := *host.Process.ExitCode
		e = append(e, capabilities.EvidenceRecord{
			Kind:       capabilities.EvidenceProcess,
			VerifierID: "terminal/managed-process",
			Identity:   id,
			ExitCode:   &exit,
			WorkDir:    host.Process.WorkDir,
		})
	}
	if call.hostEvidence != nil {
		evRoot := strings.TrimSpace(call.hostEvidence.WorkspaceRoot)
		for path, hash := range call.hostEvidence.Files {
			checkPath := path
			if !filepath.IsAbs(checkPath) && evRoot != "" {
				checkPath = filepath.Join(evRoot, filepath.FromSlash(checkPath))
			}
			if actual, err := capabilities.FileVersion(checkPath); err == nil && strings.EqualFold(actual, hash) {
				files[path] = hash
			}
		}
	}
	if len(files) > 0 {
		e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceReadback, VerifierID: "host/file-sha256", Identity: id, ArtifactHashes: files})
	}
	if call.hostEvidence != nil && call.hostEvidence.Schedule != nil && call.hostEvidence.Schedule.ReadbackVerified {
		e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceReadback, VerifierID: "host/schedule-readback", Identity: id})
		if call.hostHandlerSuccess {
			e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceCommitted, VerifierID: "store+schedule-readback", Identity: id})
		}
	}
	if host := call.hostEvidence; host != nil && host.StateReadbackSHA256 != "" {
		e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceReadback, VerifierID: "host/state-readback", Identity: id, StateSHA256: host.StateReadbackSHA256})
		if call.hostHandlerSuccess && call.hostOutcome == capabilities.OutcomeCommitted {
			e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceCommitted, VerifierID: "journal+state-readback", Identity: id, StateSHA256: host.StateReadbackSHA256})
		}
	}
	if call.hostEvidence != nil && call.hostEvidence.ExternalCall != nil {
		ec := call.hostEvidence.ExternalCall
		// RPC response digest alone NEVER proves external mutation commit.
		// Require independent readback verification without identity mismatch.
		if ec.ReadbackVerified &&
			!ec.IdentityMismatch &&
			ec.TransportAck &&
			ec.ProtocolStatus == capabilities.ExternalProtocolSuccess &&
			ec.RemoteState == capabilities.ExternalRemoteCompleted &&
			ec.EffectState == capabilities.ExternalEffectVerifiedCommitted &&
			strings.TrimSpace(ec.ReadbackDigest) != "" {
			e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceReadback, VerifierID: "host/mcp-independent-readback", Identity: id})
			if call.hostHandlerSuccess && call.hostOutcome == capabilities.OutcomeCommitted {
				e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceCommitted, VerifierID: "journal+mcp-independent-readback", Identity: id})
			}
		}
	}
	if call.hostOutcome == capabilities.OutcomeCommitted && len(files) > 0 {
		e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceCommitted, VerifierID: "journal+file-readback", Identity: id, ArtifactHashes: files})
	}
	if call.hostReconciled && call.hostOutcome == capabilities.OutcomeCommitted {
		e = append(e, capabilities.EvidenceRecord{Kind: capabilities.EvidenceCommitted, VerifierID: "capability/reconciler", Identity: id})
	}
	return e
}

type commandSnapshotPair struct {
	projRoot    string
	scratchRoot string
	beforeProj  *WorkspaceSnapshot
	beforeScr   *WorkspaceSnapshot
}

type commandReconciliationResult struct {
	Outcome                    capabilities.EffectOutcome
	Reconciled                 bool
	CoverageStatus             string
	UnverifiedReason           string
	ProcessStarted             bool
	PreLaunchBlocked           bool
	ProcessExecutionVerified   bool
	WorkspaceChangesReconciled bool
	ExecutionBoundaryVerified  bool
	ExternalSideEffects        string // "blocked_by_host_boundary" | "none_process_not_started" | "unknown"
	BoundaryKind               string
	ExcludedPaths              []string
	VerifiedFiles              map[string]string
	HasFileList                bool
	OverrideErr                error
}

func captureCommandSnapshots(scope ActionScope, workingDir string) commandSnapshotPair {
	var out commandSnapshotPair
	projRoot := ownerProjectRootForScope(scope.WorkspaceRoot)
	if projRoot == "" {
		projRoot = strings.TrimSpace(scope.WorkspaceRoot)
	}
	if projRoot != "" {
		if info, err := os.Stat(projRoot); err == nil && info.IsDir() {
			snap := CaptureWorkspaceSnapshot(projRoot, WorkspaceSnapshotOptions{})
			out.projRoot = projRoot
			out.beforeProj = &snap
		}
	}
	scr := strings.TrimSpace(workingDir)
	if scr != "" && !strings.EqualFold(capabilities.CanonicalFileTarget(scr), capabilities.CanonicalFileTarget(projRoot)) &&
		strings.Contains(strings.ToLower(filepath.ToSlash(scr)), "/.ttgide/assistant/workspace") {
		if info, err := os.Stat(scr); err == nil && info.IsDir() {
			sSnap := CaptureWorkspaceSnapshot(scr, WorkspaceSnapshotOptions{})
			out.scratchRoot = scr
			out.beforeScr = &sSnap
		}
	}
	return out
}

// collectNonInternalSnapshotExcludedPaths returns any snapshot-excluded workspace paths
// other than TTG's internal `.ttgide` runtime state directory. When any excluded path
// (such as .git, node_modules, dist, build, vendor, __pycache__, .venv, venv) exists,
// a WorkspaceSnapshot cannot prove absence of file changes inside those directories.
func collectNonInternalSnapshotExcludedPaths(covs ...SnapshotCoverage) []string {
	seen := map[string]bool{}
	var out []string
	for _, cov := range covs {
		for _, raw := range cov.ExcludedPaths {
			rel := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(raw)))), "./")
			lower := strings.ToLower(rel)
			if lower == "" || lower == "." || lower == ".ttgide" || strings.HasPrefix(lower, ".ttgide/") {
				continue
			}
			if !seen[rel] {
				seen[rel] = true
				out = append(out, rel)
			}
		}
	}
	sort.Strings(out)
	return out
}

func scopeAllowsCommandProjectFile(scope ActionScope, projRoot, fullPath string) bool {
	if !scope.Enforced || (!scope.RestrictTargets && len(scope.AllowedTargets) == 0) {
		return true
	}
	wantCanon := capabilities.CanonicalFileTarget(fullPath)
	for _, allowed := range scope.AllowedTargets {
		if strings.TrimSpace(allowed) == "" {
			continue
		}
		allowedAbs := scopeTargetPath(projRoot, allowed)
		if capabilities.CanonicalFileTarget(allowedAbs) == wantCanon {
			return true
		}
	}
	return false
}

func diffSnapshotsVerified(root string, before WorkspaceSnapshot, after WorkspaceSnapshot) (changed map[string]string, deleted []string, dirDiffs int, diskConsistent bool) {
	changed = make(map[string]string)
	diskConsistent = true
	for rel, orig := range before.Files {
		cur, exists := after.Files[rel]
		if !exists {
			if isAuthorizedConcurrentUserChange(root, rel, false, "", before.CapturedAt, SnapshotRollbackOptions{}) {
				continue
			}
			full := filepath.Join(root, filepath.FromSlash(rel))
			if _, stErr := os.Lstat(full); !os.IsNotExist(stErr) {
				diskConsistent = false
			}
			deleted = append(deleted, full)
			continue
		}
		if cur.SHA256 != orig.SHA256 || cur.Mode.Perm() != orig.Mode.Perm() {
			if isAuthorizedConcurrentUserChange(root, rel, true, cur.SHA256, before.CapturedAt, SnapshotRollbackOptions{}) {
				continue
			}
			full := filepath.Join(root, filepath.FromSlash(rel))
			liveVer, vErr := capabilities.FileVersion(full)
			if vErr != nil || !strings.EqualFold(liveVer, cur.SHA256) {
				diskConsistent = false
			} else {
				changed[full] = liveVer
			}
		}
	}
	for rel, cur := range after.Files {
		if _, existed := before.Files[rel]; !existed {
			if isAuthorizedConcurrentUserChange(root, rel, true, cur.SHA256, before.CapturedAt, SnapshotRollbackOptions{}) {
				continue
			}
			full := filepath.Join(root, filepath.FromSlash(rel))
			liveVer, vErr := capabilities.FileVersion(full)
			if vErr != nil || !strings.EqualFold(liveVer, cur.SHA256) {
				diskConsistent = false
			} else {
				changed[full] = liveVer
			}
		}
	}
	for rel := range before.Dirs {
		if _, exists := after.Dirs[rel]; !exists {
			dirDiffs++
		}
	}
	for rel := range after.Dirs {
		if _, existed := before.Dirs[rel]; !existed {
			dirDiffs++
		}
	}
	sort.Strings(deleted)
	return changed, deleted, dirDiffs, diskConsistent
}

// reconcileExecutedCommandSideEffects reconciles OS process evidence, workspace/scratch
// snapshots, and host-verified execution boundary evidence without EVER using command-name
// blacklists or shell token heuristics, and without treating a COMPLETE workspace snapshot
// alone as proof that external host/network state remained unchanged.
func reconcileExecutedCommandSideEffects(
	scope ActionScope,
	_ map[string]any,
	snaps commandSnapshotPair,
	hostEv capabilities.ToolEvidence,
	execErr error,
	ctxErr error,
) commandReconciliationResult {
	res := commandReconciliationResult{
		ExternalSideEffects: "unknown",
	}
	proc := hostEv.Process
	res.ProcessStarted = proc != nil
	if hostEv.Boundary != nil && strings.TrimSpace(hostEv.Boundary.Kind) != "" {
		res.BoundaryKind = strings.TrimSpace(hostEv.Boundary.Kind)
	}

	procVerified := proc != nil && proc.Done && !proc.Canceled && proc.ExitCode != nil && *proc.ExitCode >= 0 && strings.TrimSpace(proc.WorkDir) != ""
	res.ProcessExecutionVerified = procVerified
	if b := hostEv.Boundary; b != nil && b.Kind == capabilities.DeveloperProcessBoundary && b.JobObjectIsolated && proc != nil && proc.PID > 0 &&
		(proc.Done && proc.ExitCode != nil && *proc.ExitCode >= 0 ||
			!proc.Done && !proc.Canceled && proc.TaskID != "" && proc.LifecycleState == capabilities.ProcessLifecycleRunning) {
		res.Outcome = capabilities.OutcomeObserved
		res.ExternalSideEffects = "unverified_trusted_developer"
		res.VerifiedFiles = hostEv.Files
		res.HasFileList = len(hostEv.Files) > 0
		return res
	}

	// Host-confirmed launch refusal and isolated execution can prove no effects
	// without a snapshot. A low-integrity token or a clean exit alone cannot.
	if b := hostEv.Boundary; b != nil && b.Enforced && len(hostEv.Files) == 0 {
		switch {
		case proc == nil && b.PreLaunchBlocked && execErr != nil:
			res.PreLaunchBlocked = true
			res.ExternalSideEffects = "none_process_not_started"
		case b.WorkspaceWritesBlocked && b.ExternalEffectsBlocked && b.JobObjectIsolated && b.SanitizedEnv:
			observedRunning := proc != nil && proc.PID > 0 && proc.TaskID != "" &&
				proc.LifecycleState == capabilities.ProcessLifecycleRunning && !proc.Done && !proc.Canceled
			if (!procVerified && !observedRunning) || ctxErr != nil {
				res.Outcome = capabilities.OutcomeUnknown
				res.UnverifiedReason = "ISOLATED_PROCESS_EXIT_UNVERIFIED"
				return res
			}
			res.ExternalSideEffects = "blocked_by_host_boundary"
		}
		if res.ExternalSideEffects != "unknown" {
			res.ExecutionBoundaryVerified = true
			res.WorkspaceChangesReconciled = true
			res.Outcome = capabilities.OutcomeNoEffect
			res.VerifiedFiles = map[string]string{}
			res.HasFileList = true
			return res
		}
	}

	workDirInWorkspace := false
	if proc != nil && strings.TrimSpace(proc.WorkDir) != "" {
		wd := strings.TrimSpace(proc.WorkDir)
		inProj := snaps.projRoot != "" && isPathContainedInWorkspace(snaps.projRoot, wd)
		inScr := snaps.scratchRoot != "" && isPathContainedInWorkspace(snaps.scratchRoot, wd)
		workDirInWorkspace = inProj || inScr
	}

	if hostEv.Boundary != nil && hostEv.Boundary.Enforced && hostEv.Boundary.ExternalEffectsBlocked && workDirInWorkspace {
		res.ExecutionBoundaryVerified = true
		res.ExternalSideEffects = "blocked_by_host_boundary"
	}

	var afterProj *WorkspaceSnapshot
	var afterScr *WorkspaceSnapshot
	var observedCoverages []SnapshotCoverage
	hasProjSnap := snaps.beforeProj != nil && snaps.projRoot != ""
	coverageComplete := hasProjSnap || (snaps.beforeScr != nil && snaps.scratchRoot != "")
	if hasProjSnap {
		ap := CaptureWorkspaceSnapshot(snaps.projRoot, WorkspaceSnapshotOptions{})
		afterProj = &ap
		res.CoverageStatus = ap.Coverage.Status
		observedCoverages = append(observedCoverages, snaps.beforeProj.Coverage, ap.Coverage)
		if !snaps.beforeProj.Coverage.Complete || !ap.Coverage.Complete {
			coverageComplete = false
		}
	}
	if snaps.beforeScr != nil && snaps.scratchRoot != "" {
		as := CaptureWorkspaceSnapshot(snaps.scratchRoot, WorkspaceSnapshotOptions{})
		afterScr = &as
		if res.CoverageStatus == "" || !as.Coverage.Complete {
			res.CoverageStatus = as.Coverage.Status
		}
		observedCoverages = append(observedCoverages, snaps.beforeScr.Coverage, as.Coverage)
		if !snaps.beforeScr.Coverage.Complete || !as.Coverage.Complete {
			coverageComplete = false
		}
	}
	res.ExcludedPaths = collectNonInternalSnapshotExcludedPaths(observedCoverages...)
	hasExcludedPaths := len(res.ExcludedPaths) > 0

	// 1. Read-only project scope enforcement (preserve exact Low-Integrity + snapshot rollback behavior).
	if scope.Enforced && !scope.HasCapability(CapProjectWrite) && snaps.beforeProj != nil {
		rbRep, rbErr := ReconcileAndRollbackSnapshot(snaps.projRoot, *snaps.beforeProj, SnapshotRollbackOptions{
			KernelReadOnlyEnforced: true,
		})
		res.CoverageStatus = rbRep.AfterCoverage.Status
		if rbErr != nil && (len(rbRep.UnauthorizedChanges) > 0 || len(rbRep.RollbackErrors) > 0 || len(rbRep.RefusedUnverifiedOverwrite) > 0) {
			res.OverrideErr = rbErr
			res.Outcome = rbRep.Outcome
			if rbRep.Outcome == capabilities.OutcomeUnknown {
				res.UnverifiedReason = "READONLY_ROLLBACK_OR_CONCURRENT_UNKNOWN_OUTCOME"
			}
			return res
		}
		if !rbRep.BeforeCoverage.Complete || !rbRep.AfterCoverage.Complete {
			coverageComplete = false
		}
	}

	// 2. Scoped target enforcement when CapProjectWrite IS enabled with AllowedTargets.
	if scope.Enforced && scope.HasCapability(CapProjectWrite) && (scope.RestrictTargets || len(scope.AllowedTargets) > 0) && snaps.beforeProj != nil && afterProj != nil {
		projChanged, projDeleted, _, _ := diffSnapshotsVerified(snaps.projRoot, *snaps.beforeProj, *afterProj)
		var disallowedRels []string
		observedMap := map[string]bool{}
		allowedPreserved := map[string]string{}
		for absP, h := range projChanged {
			rel, rErr := filepath.Rel(snaps.projRoot, absP)
			if rErr != nil {
				continue
			}
			relSlash := filepath.ToSlash(rel)
			if !scopeAllowsCommandProjectFile(scope, snaps.projRoot, absP) {
				disallowedRels = append(disallowedRels, relSlash)
				observedMap[relSlash] = true
			} else {
				allowedPreserved[relSlash] = h
			}
		}
		for _, absDel := range projDeleted {
			rel, rErr := filepath.Rel(snaps.projRoot, absDel)
			if rErr != nil {
				continue
			}
			relSlash := filepath.ToSlash(rel)
			if !scopeAllowsCommandProjectFile(scope, snaps.projRoot, absDel) {
				disallowedRels = append(disallowedRels, relSlash)
				observedMap[relSlash] = true
			} else {
				allowedPreserved[relSlash] = "DELETED"
			}
		}
		if len(disallowedRels) > 0 {
			sort.Strings(disallowedRels)
			rbRep, rbErr := ReconcileAndRollbackSnapshot(snaps.projRoot, *snaps.beforeProj, SnapshotRollbackOptions{
				ConcurrentUserEdits:      allowedPreserved,
				ObservedAgentSideEffects: observedMap,
			})
			res.CoverageStatus = rbRep.AfterCoverage.Status
			if rbRep.Outcome == capabilities.OutcomeUnknown {
				res.Outcome = capabilities.OutcomeUnknown
				res.OverrideErr = rbErr
				res.UnverifiedReason = "OUT_OF_SCOPE_COMMAND_ROLLBACK_UNKNOWN_OUTCOME"
				return res
			}
			if res.ExecutionBoundaryVerified && !hasExcludedPaths && coverageComplete {
				res.Outcome = capabilities.OutcomeNoEffect
			} else {
				res.Outcome = capabilities.OutcomeFailed
			}
			res.VerifiedFiles = map[string]string{}
			res.HasFileList = true
			res.OverrideErr = fmt.Errorf("TARGET_OUT_OF_SCOPE: command mutated unauthorized workspace target(s) %v outside allowed targets %v; pre-images were restored and SHA-256 verified", disallowedRels, scope.AllowedTargets)
			return res
		}
	}

	// 3. Diff verified files across project + scratch snapshots.
	allChanged := map[string]string{}
	var allDeleted []string
	totalDirDiffs := 0
	if snaps.beforeProj != nil && afterProj != nil {
		ch, del, dd, okDisk := diffSnapshotsVerified(snaps.projRoot, *snaps.beforeProj, *afterProj)
		if !okDisk {
			coverageComplete = false
		}
		for k, v := range ch {
			allChanged[k] = v
		}
		allDeleted = append(allDeleted, del...)
		totalDirDiffs += dd
	}
	if snaps.beforeScr != nil && afterScr != nil {
		ch, del, dd, okDisk := diffSnapshotsVerified(snaps.scratchRoot, *snaps.beforeScr, *afterScr)
		if !okDisk {
			coverageComplete = false
		}
		for k, v := range ch {
			allChanged[k] = v
		}
		allDeleted = append(allDeleted, del...)
		totalDirDiffs += dd
	}

	res.WorkspaceChangesReconciled = coverageComplete && !hasExcludedPaths && workDirInWorkspace

	// 3b. Pre-launch boundary refusal: command was rejected BEFORE spawning any OS process.
	// Proven no effect ONLY when hostEv.Process == nil, host recorded PreLaunchBlocked=true,
	// and before/after workspace snapshots confirm zero filesystem changes.
	// An executed process with external_side_effects="unknown" NEVER enters this branch.
	if proc == nil && hostEv.Boundary != nil && hostEv.Boundary.Enforced && hostEv.Boundary.PreLaunchBlocked && execErr != nil {
		if coverageComplete && !hasExcludedPaths && len(allChanged) == 0 && len(allDeleted) == 0 && totalDirDiffs == 0 {
			res.ProcessStarted = false
			res.PreLaunchBlocked = true
			res.ProcessExecutionVerified = false
			res.WorkspaceChangesReconciled = true
			res.ExecutionBoundaryVerified = true
			res.ExternalSideEffects = "none_process_not_started"
			res.BoundaryKind = "pre_launch_boundary_refusal"
			res.Outcome = capabilities.OutcomeNoEffect
			res.VerifiedFiles = map[string]string{}
			res.HasFileList = true
			return res
		}
		res.Outcome = capabilities.OutcomeUnknown
		res.UnverifiedReason = "PRE_LAUNCH_BLOCKED_SNAPSHOT_UNVERIFIED"
		return res
	}

	// 4. Backgrounded or unobserved child process: side effects remain unresolved while process runs.
	if ctxErr == nil && (proc == nil || !proc.Canceled) && !procVerified {
		res.Outcome = capabilities.OutcomeUnknown
		res.UnverifiedReason = "PROCESS_BACKGROUNDED_OR_INCOMPLETE"
		return res
	}

	// 5. Canceled or timed-out command.
	if ctxErr != nil || (proc != nil && proc.Canceled) {
		if res.WorkspaceChangesReconciled && res.ExecutionBoundaryVerified && len(allChanged) == 0 && len(allDeleted) == 0 && totalDirDiffs == 0 {
			res.Outcome = capabilities.OutcomeNoEffect
			res.VerifiedFiles = map[string]string{}
			res.HasFileList = true
			return res
		}
		res.Outcome = capabilities.OutcomeUnknown
		res.UnverifiedReason = "CANCELED_COMMAND_SIDE_EFFECTS_UNVERIFIED"
		if len(allChanged) > 0 {
			res.VerifiedFiles = allChanged
			res.HasFileList = true
		}
		return res
	}

	// 6. Deterministic non-zero process exit.
	if execErr != nil || (proc != nil && proc.ExitCode != nil && *proc.ExitCode != 0) {
		if len(allChanged) > 0 {
			res.VerifiedFiles = allChanged
			res.HasFileList = true
		}
		if !coverageComplete || hasExcludedPaths {
			res.Outcome = capabilities.OutcomeUnknown
			if hasExcludedPaths {
				res.UnverifiedReason = "FAILED_COMMAND_SNAPSHOT_EXCLUDED_PATHS"
			} else {
				res.UnverifiedReason = "FAILED_COMMAND_INCOMPLETE_SNAPSHOT_COVERAGE"
			}
			return res
		}
		res.Outcome = capabilities.OutcomeFailed
		return res
	}

	// 7. Process exited cleanly with ExitCode == 0.
	// Distinguish process execution verified vs workspace reconciliation vs execution boundary containment!
	if !res.WorkspaceChangesReconciled {
		res.Outcome = capabilities.OutcomeUnknown
		switch {
		case !coverageComplete:
			res.UnverifiedReason = "INCOMPLETE_SNAPSHOT_COVERAGE"
		case hasExcludedPaths:
			res.UnverifiedReason = "SNAPSHOT_EXCLUDED_PATHS_PRESENT:" + strings.Join(res.ExcludedPaths, ",")
		default:
			res.UnverifiedReason = "MISSING_OR_OUT_OF_WORKSPACE_PROCESS_WORKDIR"
		}
		if len(allChanged) > 0 {
			res.VerifiedFiles = allChanged
			res.HasFileList = true
		}
		return res
	}
	if !res.ExecutionBoundaryVerified {
		res.Outcome = capabilities.OutcomeUnknown
		res.UnverifiedReason = "EXTERNAL_SIDE_EFFECTS_UNKNOWN_WITHOUT_HOST_BOUNDARY"
		if len(allChanged) > 0 {
			res.VerifiedFiles = allChanged
			res.HasFileList = true
		}
		return res
	}

	res.VerifiedFiles = allChanged
	res.HasFileList = true
	if len(allChanged) == 0 && len(allDeleted) == 0 && totalDirDiffs == 0 {
		res.Outcome = capabilities.OutcomeNoEffect
		return res
	}
	res.Outcome = capabilities.OutcomeCommitted
	res.Reconciled = true
	return res
}
