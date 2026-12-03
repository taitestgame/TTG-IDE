package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	termTool "ttgide/internal/capabilities/tools/terminal"
	"ttgide/internal/checkpoint"
	tfContext "ttgide/internal/context"
	"ttgide/internal/impact"
)

// Verified Coding durable transaction & lifecycle states.
const (
	VCStatusVerifiedAwaitingApproval = "VERIFIED_AWAITING_APPROVAL"
	VCStatusRejectedVerification     = "REJECTED_VERIFICATION_FAILED"
	VCStatusPending                  = "PENDING"
	VCStatusCommitted                = "COMMITTED"
	VCStatusRolledBack               = "ROLLED_BACK"
	VCStatusConflict                 = "CONFLICT"
	VCStatusUnknown                  = "UNKNOWN"
)

// VerifiedCodingRequest defines a bounded AI coding request executed through TTG Research Lab's
// Verified Coding pipeline: AI patch proposal (isolated staging) -> Impact Lab analysis ->
// hermetic independent verification -> explicit trusted host approval -> atomic WAL commit -> CAS rollback.
type VerifiedCodingRequest struct {
	TaskID        string   `json:"taskId"`
	Goal          string   `json:"goal"`
	TargetFiles   []string `json:"targetFiles"`
	OraclePackage string   `json:"oraclePackage"` // relative package e.g. "." or "./..."
	RequiredTests []string `json:"requiredTests"` // optional required Go test names
	ImpactSeedIDs []string `json:"impactSeedIds,omitempty"`
}

// VerifiedCodingFileSnapshot captures exact preimage/postimage bytes & SHA-256 for atomic commit & CAS rollback.
type VerifiedCodingFileSnapshot struct {
	RelPath         string `json:"relPath"`
	PreimageSHA256  string `json:"preimageSha256"`
	PostimageSHA256 string `json:"postimageSha256"`
	Changed         bool   `json:"changed"`
	PreimageBytes   []byte `json:"preimageBytes"`
	PostimageBytes  []byte `json:"postimageBytes"`
}

// VerifiedCodingVerification captures real hermetic compile + independent Go test oracle results.
type VerifiedCodingVerification struct {
	CompilePassed   bool                                    `json:"compilePassed"`
	CompileBoundary *capabilities.ExecutionBoundaryEvidence `json:"compileBoundary,omitempty"`
	OraclePassed    bool                                    `json:"oraclePassed"`
	OracleExitCode  *int                                    `json:"oracleExitCode,omitempty"`
	OracleBoundary  *capabilities.ExecutionBoundaryEvidence `json:"oracleBoundary,omitempty"`
	TestsObserved   map[string]string                       `json:"testsObserved,omitempty"`
	RawOracleOutput string                                  `json:"rawOracleOutput,omitempty"`
	FailureReason   string                                  `json:"failureReason,omitempty"`
}

// VerifiedCodingWAL records durable transactional intent and outcome for multi-file commit/rollback.
type VerifiedCodingWAL struct {
	TransactionID string            `json:"transactionId"`
	ProposalID    string            `json:"proposalId"`
	Operation     string            `json:"operation"` // COMMIT | ROLLBACK
	Status        string            `json:"status"`    // PENDING | COMMITTED | ROLLED_BACK | CONFLICT | UNKNOWN
	FilesWritten  []string          `json:"filesWritten,omitempty"`
	Error         string            `json:"error,omitempty"`
	UpdatedAt     string            `json:"updatedAt"`
	Preimages     map[string]string `json:"preimages,omitempty"`
	Postimages    map[string]string `json:"postimages,omitempty"`
}

// VerifiedCodingProposal records the complete, HMAC-sealed, durably persisted Verified Coding lifecycle.
type VerifiedCodingProposal struct {
	Version             int                          `json:"version"`
	ID                  string                       `json:"id"`
	TaskID              string                       `json:"taskId"`
	Workspace           string                       `json:"workspace"`
	WorkspaceGeneration uint64                       `json:"workspaceGeneration"`
	SourceSnapshotID    string                       `json:"sourceSnapshotId"`
	Status              string                       `json:"status"`
	CheckpointID        string                       `json:"checkpointId,omitempty"`
	Files               []VerifiedCodingFileSnapshot `json:"files"`
	DependencyHashes    map[string]string            `json:"dependencyHashes"`
	OraclePackage       string                       `json:"oraclePackage"`
	RequiredTests       []string                     `json:"requiredTests,omitempty"`
	OracleFileHashes    map[string]string            `json:"oracleFileHashes"`
	OracleDigest        string                       `json:"oracleDigest"`
	BindingDigest       string                       `json:"bindingDigest"`
	ImpactSummary       impact.LivingIndexSummary    `json:"impactSummary"`
	AffectedSymbols     []string                     `json:"affectedSymbols,omitempty"`
	AffectedFiles       []string                     `json:"affectedFiles,omitempty"`
	AffectedTests       []string                     `json:"affectedTests,omitempty"`
	ModelUsed           string                       `json:"modelUsed"`
	RuntimeSessionID    string                       `json:"runtimeSessionId"`
	ReceiptRefs         []string                     `json:"receiptRefs,omitempty"`
	Verification        VerifiedCodingVerification   `json:"verification"`
	ApprovalTokenID     string                       `json:"approvalTokenId,omitempty"`
	ApprovalNote        string                       `json:"approvalNote,omitempty"`
	LastTransaction     *VerifiedCodingWAL           `json:"lastTransaction,omitempty"`
	CreatedAt           string                       `json:"createdAt"`
	CommittedAt         string                       `json:"committedAt,omitempty"`
	RolledBackAt        string                       `json:"rolledBackAt,omitempty"`
	HostHMAC            string                       `json:"hostHmac,omitempty"`
}

// VerifiedCodingApprovalGrant is an unforgeable, single-use, host-minted approval token bound to
// workspace, workspace generation, proposal ID, postimage digest, dependency digest, and oracle digest.
// Model tools cannot construct or pass a boolean flag to bypass host approval authority.
type VerifiedCodingApprovalGrant struct {
	mu                  sync.Mutex
	owner               *App
	tokenID             string
	workspace           string
	workspaceGeneration uint64
	proposalID          string
	bindingDigest       string
	note                string
	expiresAt           time.Time
	consumed            bool
}

func (g *VerifiedCodingApprovalGrant) consume(app *App, ws string, gen uint64, proposalID, bindingDigest string) (string, string, error) {
	if g == nil {
		return "", "", fmt.Errorf("APPROVAL_GRANT_REQUIRED: trusted host VerifiedCodingApprovalGrant is required")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.owner == nil || g.owner != app || g.tokenID == "" {
		return "", "", fmt.Errorf("APPROVAL_GRANT_UNTRUSTED: grant was not minted by this trusted host")
	}
	if g.consumed {
		return "", "", fmt.Errorf("APPROVAL_GRANT_ALREADY_CONSUMED: single-use approval token cannot be replayed")
	}
	if time.Now().UTC().After(g.expiresAt) {
		return "", "", fmt.Errorf("APPROVAL_GRANT_EXPIRED")
	}
	if !sameWorkspace(g.workspace, ws) || g.workspaceGeneration != gen {
		return "", "", fmt.Errorf("APPROVAL_GRANT_SCOPE_MISMATCH: workspace/generation mismatch")
	}
	if g.proposalID != proposalID || g.bindingDigest != bindingDigest {
		return "", "", fmt.Errorf("APPROVAL_GRANT_BINDING_MISMATCH: proposal or verification binding changed")
	}
	g.consumed = true
	return g.tokenID, g.note, nil
}

// Test-only fault injection hook for deterministic transaction failure/crash testing (nil in production).
var (
	verifiedCodingFaultMu   sync.RWMutex
	verifiedCodingFaultHook func(stage, target string) error
)

func setVerifiedCodingFaultHookForTest(fn func(stage, target string) error) {
	verifiedCodingFaultMu.Lock()
	verifiedCodingFaultHook = fn
	verifiedCodingFaultMu.Unlock()
}

func triggerVerifiedCodingFault(stage, target string) error {
	verifiedCodingFaultMu.RLock()
	fn := verifiedCodingFaultHook
	verifiedCodingFaultMu.RUnlock()
	if fn != nil {
		return fn(stage, target)
	}
	return nil
}

var (
	vcProposalLocksMu sync.Mutex
	vcProposalLocks   = map[string]*sync.Mutex{}
)

func vcProposalMutex(ws, id string) *sync.Mutex {
	k := strings.ToLower(filepath.ToSlash(filepath.Clean(ws))) + "|" + strings.TrimSpace(id)
	vcProposalLocksMu.Lock()
	defer vcProposalLocksMu.Unlock()
	if m, ok := vcProposalLocks[k]; ok {
		return m
	}
	m := &sync.Mutex{}
	vcProposalLocks[k] = m
	return m
}

func vcSha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func verifiedCodingStoreDir(ws string) (string, error) {
	secDir, err := agent.HostProvenanceSecurityDir(ws)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(secDir, "verified_coding")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func lockVerifiedCodingProposal(ws, proposalID string) (func(), error) {
	mu := vcProposalMutex(ws, proposalID)
	mu.Lock()
	dir, err := verifiedCodingStoreDir(ws)
	if err != nil {
		mu.Unlock()
		return nil, err
	}
	lockPath := filepath.Join(dir, ".vc_"+proposalID+".lock")
	deadline := time.Now().Add(5 * time.Second)
	var f *os.File
	var lErr error
	for {
		f, lErr = os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if lErr == nil {
			break
		}
		if !os.IsExist(lErr) {
			mu.Unlock()
			return nil, fmt.Errorf("VC_LOCK_FAILED: %w", lErr)
		}
		if time.Now().After(deadline) {
			mu.Unlock()
			return nil, fmt.Errorf("VC_LOCK_TIMEOUT: proposal %s busy", proposalID)
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = f.Close()
	return func() {
		_ = os.Remove(lockPath)
		mu.Unlock()
	}, nil
}

func atomicWriteFileDurable(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ttg_vc_*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if mode != 0 {
		_ = tmp.Chmod(mode)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func computeVerifiedCodingBindingDigest(prop *VerifiedCodingProposal) string {
	var b strings.Builder
	b.WriteString("ttg_vc_binding_v2\x00")
	b.WriteString(prop.Workspace)
	b.WriteByte('\x00')
	b.WriteString(fmt.Sprintf("%d\x00", prop.WorkspaceGeneration))
	b.WriteString(prop.SourceSnapshotID)
	b.WriteByte('\x00')
	b.WriteString(prop.OracleDigest)
	b.WriteByte('\x00')
	for _, f := range prop.Files {
		b.WriteString("F:" + f.RelPath + ":" + f.PreimageSHA256 + "->" + f.PostimageSHA256 + "\x00")
	}
	depKeys := make([]string, 0, len(prop.DependencyHashes))
	for k := range prop.DependencyHashes {
		depKeys = append(depKeys, k)
	}
	sort.Strings(depKeys)
	for _, k := range depKeys {
		b.WriteString("D:" + k + ":" + prop.DependencyHashes[k] + "\x00")
	}
	oraKeys := make([]string, 0, len(prop.OracleFileHashes))
	for k := range prop.OracleFileHashes {
		oraKeys = append(oraKeys, k)
	}
	sort.Strings(oraKeys)
	for _, k := range oraKeys {
		b.WriteString("O:" + k + ":" + prop.OracleFileHashes[k] + "\x00")
	}
	return vcSha256Hex([]byte(b.String()))
}

func computeVerifiedCodingProposalHMAC(key []byte, prop VerifiedCodingProposal) (string, error) {
	cp := prop
	cp.HostHMAC = ""
	raw, err := json.Marshal(cp)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("ttg_vc_proposal_v2\x00"))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func persistVerifiedCodingProposal(ws string, prop *VerifiedCodingProposal) error {
	dir, err := verifiedCodingStoreDir(ws)
	if err != nil {
		return err
	}
	key, err := agent.LoadOrCreateProvenanceSealKey(ws)
	if err != nil {
		return err
	}
	prop.Version = 2
	prop.BindingDigest = computeVerifiedCodingBindingDigest(prop)
	sig, err := computeVerifiedCodingProposalHMAC(key, *prop)
	if err != nil {
		return err
	}
	prop.HostHMAC = sig
	raw, err := json.MarshalIndent(prop, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFileDurable(filepath.Join(dir, prop.ID+".json"), raw, 0600)
}

func persistVerifiedCodingWAL(ws string, wal *VerifiedCodingWAL) error {
	dir, err := verifiedCodingStoreDir(ws)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(wal, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFileDurable(filepath.Join(dir, wal.ProposalID+".wal.json"), raw, 0600)
}

func loadVerifiedCodingProposal(ws, proposalID string) (*VerifiedCodingProposal, error) {
	if strings.TrimSpace(proposalID) == "" || strings.ContainsAny(proposalID, `/\:.`) {
		return nil, fmt.Errorf("INVALID_PROPOSAL_ID: %q", proposalID)
	}
	dir, err := verifiedCodingStoreDir(ws)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, proposalID+".json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("VERIFIED_CODING_PROPOSAL_NOT_FOUND: %q", proposalID)
		}
		return nil, fmt.Errorf("VERIFIED_CODING_PROPOSAL_READ_FAILED: %w", err)
	}
	var prop VerifiedCodingProposal
	if err := json.Unmarshal(raw, &prop); err != nil {
		return nil, fmt.Errorf("VERIFIED_CODING_PROPOSAL_CORRUPT: %w", err)
	}
	if prop.Version != 2 || prop.ID != proposalID || prop.HostHMAC == "" {
		return nil, fmt.Errorf("VERIFIED_CODING_PROPOSAL_SCHEMA_INVALID")
	}
	key, err := agent.LoadOrCreateProvenanceSealKey(ws)
	if err != nil {
		return nil, err
	}
	expectedMAC, err := computeVerifiedCodingProposalHMAC(key, prop)
	if err != nil || !hmac.Equal([]byte(prop.HostHMAC), []byte(expectedMAC)) {
		return nil, fmt.Errorf("VERIFIED_CODING_PROPOSAL_HMAC_INVALID: durable state tampered")
	}
	return &prop, nil
}

// GetVerifiedCodingProposal loads the verified durable proposal state for the active workspace.
func (a *App) GetVerifiedCodingProposal(proposalID string) (VerifiedCodingProposal, error) {
	ws := a.activeWorkspace()
	if strings.TrimSpace(ws) == "" {
		return VerifiedCodingProposal{}, fmt.Errorf("NO_ACTIVE_WORKSPACE")
	}
	p, err := loadVerifiedCodingProposal(ws, proposalID)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	return *p, nil
}

// scanWorkspaceDepsAndOracles hashes all dependency files (non-target .go + go.mod) and all oracle files (*_test.go),
// rejecting any symlinks or non-regular files in the workspace Go source tree.
func scanWorkspaceDepsAndOracles(ws string, targetSet map[string]bool) (deps map[string]string, oracles map[string]string, err error) {
	deps = map[string]string{}
	oracles = map[string]string{}
	excluded := map[string]bool{
		".git": true, ".ttgide": true, "node_modules": true, "dist": true, "build": true, "vendor": true,
	}
	err = filepath.WalkDir(ws, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, rErr := filepath.Rel(ws, path)
		if rErr != nil || rel == "." {
			return rErr
		}
		if d.IsDir() {
			if excluded[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return nil
		}
		relSlash := filepath.ToSlash(filepath.Clean(rel))
		lower := strings.ToLower(relSlash)
		isGo := strings.HasSuffix(lower, ".go")
		isMod := lower == "go.mod" || strings.HasSuffix(lower, "/go.mod")
		if !isGo && !isMod {
			return nil
		}
		linfo, lErr := os.Lstat(path)
		if lErr != nil {
			return lErr
		}
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return fmt.Errorf("SYMLINK_OR_IRREGULAR_SOURCE_BLOCKED: %s", relSlash)
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		h := vcSha256Hex(raw)
		if strings.HasSuffix(lower, "_test.go") {
			oracles[relSlash] = h
		} else if !targetSet[relSlash] {
			deps[relSlash] = h
		}
		return nil
	})
	return deps, oracles, err
}

func computeOracleDigest(pkg string, reqTests []string, oracleHashes map[string]string) string {
	var b strings.Builder
	b.WriteString("vc_oracle_v2\x00" + strings.TrimSpace(pkg) + "\x00")
	ts := append([]string(nil), reqTests...)
	sort.Strings(ts)
	b.WriteString(strings.Join(ts, ",") + "\x00")
	keys := make([]string, 0, len(oracleHashes))
	for k := range oracleHashes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k + "=" + oracleHashes[k] + "\x00")
	}
	return vcSha256Hex([]byte(b.String()))
}

func equalHashMaps(a, b map[string]string) (bool, string) {
	if len(a) != len(b) {
		return false, fmt.Sprintf("file count drifted (%d -> %d)", len(a), len(b))
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va != vb {
			return false, fmt.Sprintf("file %s hash drifted", k)
		}
	}
	return true, ""
}

// copyWorkspaceGoTree copies regular non-hidden workspace files into an isolated staging directory
// so AI patch generation and independent verification NEVER touch the live workspace before approval.
func copyWorkspaceGoTree(srcRoot, dstRoot string) error {
	excluded := map[string]bool{
		".git": true, ".ttgide": true, "node_modules": true, "dist": true, "build": true, "vendor": true,
	}
	return filepath.WalkDir(srcRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rErr := filepath.Rel(srcRoot, path)
		if rErr != nil {
			return rErr
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if excluded[strings.ToLower(d.Name())] {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstRoot, rel), 0700)
		}
		info, lErr := os.Lstat(path)
		if lErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		b, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		target := filepath.Join(dstRoot, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		return os.WriteFile(target, b, 0600)
	})
}

// runHermeticGoTestInStaging executes `go test -json -count=1 <pkg>` inside stagingDir strictly
// through canonical run_command with Windows Low-MIC (write-protected) + Job Object + Sanitized Env + pure-Go AST closure.
// Never falls back to unconstrained host execution.
func runHermeticGoTestInStaging(ctx context.Context, stagingDir, relPkg string) (int, string, *capabilities.ExecutionBoundaryEvidence, map[string]string, error) {
	if strings.TrimSpace(relPkg) == "" {
		relPkg = "./..."
	}
	goExe, err := exec.LookPath("go")
	if err != nil || strings.TrimSpace(goExe) == "" {
		return -1, "", nil, nil, fmt.Errorf("GO_TOOLCHAIN_UNAVAILABLE: %w", err)
	}
	cmdStr := fmt.Sprintf("go test -json -count=1 %s", strings.TrimSpace(relPkg))
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	runCtx = capabilities.WithStrictExecutionBoundary(runCtx, true)
	runCtx = capabilities.WithReadOnlyProjectBoundary(runCtx, capabilities.ReadOnlyProjectBoundary{
		EnforceReadOnlyProject: true,
		ProjectRoot:            stagingDir,
	})
	runCtx, evSink := capabilities.WithToolEvidenceSink(runCtx)
	runCtx, capTask := termTool.CaptureManagedTask(runCtx)

	cm := capabilities.NewManager()
	termTool.RegisterRunCommandTool(cm, stagingDir)
	out, execErr := cm.ExecuteUserAction(runCtx, "run_command", map[string]any{
		"command":     cmdStr,
		"cwd":         stagingDir,
		"wait_ms":     float64(55000),
		"_session_id": "verified_coding_oracle",
	})
	ev := evSink.Snapshot()
	var boundary *capabilities.ExecutionBoundaryEvidence
	if ev.Boundary != nil {
		cp := *ev.Boundary
		boundary = &cp
	}
	exitCode := -1
	rawOut := out
	if task := capTask.Task(); task != nil {
		_, _, ec, done, _, taskOut := task.GetSummary(256 << 10)
		if done {
			exitCode = ec
		}
		if strings.TrimSpace(taskOut) != "" {
			rawOut = taskOut
		}
	}
	if boundary == nil || !boundary.Enforced || !boundary.ExternalEffectsBlocked || boundary.Kind == "unconstrained_host_process" {
		return exitCode, rawOut, boundary, nil, fmt.Errorf("VERIFIED_CODING_BOUNDARY_NOT_HERMETIC: %+v (err=%v)", boundary, execErr)
	}

	tests := map[string]string{}
	for _, line := range strings.Split(rawOut, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var evJSON struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if json.Unmarshal([]byte(line), &evJSON) == nil && evJSON.Test != "" {
			switch evJSON.Action {
			case "pass":
				tests[evJSON.Test] = "PASS"
			case "fail":
				tests[evJSON.Test] = "FAIL"
			case "skip":
				tests[evJSON.Test] = "SKIP"
			}
		}
	}
	return exitCode, rawOut, boundary, tests, execErr
}

// ProposeAndVerifyCodingPatch runs the canonical Verified Coding pipeline with complete verification binding:
//  1. Rejects any oracle (*_test.go), symlink, junction, or path-escape targets before execution.
//  2. Captures Living Codebase snapshot, dependency hashes, oracle hashes, and target preimage hashes.
//  3. Runs canonical AgentRuntime inside isolated staging (live workspace untouched).
//  4. Verifies oracle files in staging were NEVER altered by candidate execution.
//  5. Runs hermetic compile + independent hermetic Go test oracle.
//  6. Persists HMAC-sealed proposal durably to disk (no authoritative global map).
func (a *App) ProposeAndVerifyCodingPatch(ctx context.Context, req VerifiedCodingRequest) (VerifiedCodingProposal, error) {
	ws := a.activeWorkspace()
	if strings.TrimSpace(ws) == "" {
		return VerifiedCodingProposal{}, fmt.Errorf("NO_ACTIVE_WORKSPACE")
	}
	if a.agentRuntime == nil {
		return VerifiedCodingProposal{}, fmt.Errorf("AGENT_RUNTIME_UNAVAILABLE")
	}
	if strings.TrimSpace(req.Goal) == "" || len(req.TargetFiles) == 0 {
		return VerifiedCodingProposal{}, fmt.Errorf("INVALID_VERIFIED_CODING_REQUEST: goal and targetFiles required")
	}
	gen := a.currentWorkspaceGeneration()

	// 1. Validate target files (forbid oracle *_test.go, symlinks/junctions, path escape) & snapshot preimages.
	fileSnaps := make([]VerifiedCodingFileSnapshot, 0, len(req.TargetFiles))
	normTargets := make([]string, 0, len(req.TargetFiles))
	targetSet := map[string]bool{}
	for _, tf := range req.TargetFiles {
		rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(tf)))
		if rel == "" || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return VerifiedCodingProposal{}, fmt.Errorf("PATH_ESCAPE_BLOCKED: invalid target file %q", tf)
		}
		if strings.HasSuffix(strings.ToLower(rel), "_test.go") {
			return VerifiedCodingProposal{}, fmt.Errorf("ORACLE_FILE_IN_TARGET_SCOPE_DENIED: candidate cannot modify oracle test file %q", rel)
		}
		if targetSet[rel] {
			continue
		}
		abs := filepath.Join(ws, filepath.FromSlash(rel))
		if err := agent.VerifyWorkspaceTargetAtExecutionTime(ws, abs); err != nil {
			return VerifiedCodingProposal{}, fmt.Errorf("TARGET_BOUNDARY_VIOLATION (%s): %w", rel, err)
		}
		linfo, lErr := os.Lstat(abs)
		if lErr != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			return VerifiedCodingProposal{}, fmt.Errorf("TARGET_SYMLINK_OR_UNREADABLE (%s): %v", rel, lErr)
		}
		raw, err := os.ReadFile(abs)
		if err != nil {
			return VerifiedCodingProposal{}, fmt.Errorf("READ_PREIMAGE_FAILED (%s): %w", rel, err)
		}
		targetSet[rel] = true
		normTargets = append(normTargets, rel)
		fileSnaps = append(fileSnaps, VerifiedCodingFileSnapshot{
			RelPath:        rel,
			PreimageSHA256: vcSha256Hex(raw),
			PreimageBytes:  append([]byte(nil), raw...),
		})
	}
	sort.Strings(normTargets)
	sort.Slice(fileSnaps, func(i, j int) bool { return fileSnaps[i].RelPath < fileSnaps[j].RelPath })

	// 2. Hash ALL workspace dependencies & independent oracle files + Living Codebase refresh.
	depHashes, oracleHashes, err := scanWorkspaceDepsAndOracles(ws, targetSet)
	if err != nil {
		return VerifiedCodingProposal{}, fmt.Errorf("WORKSPACE_DEPENDENCY_SCAN_FAILED: %w", err)
	}
	if len(oracleHashes) == 0 {
		return VerifiedCodingProposal{}, fmt.Errorf("INDEPENDENT_ORACLE_MISSING: no *_test.go oracle files found in workspace")
	}
	oracleDigest := computeOracleDigest(req.OraclePackage, req.RequiredTests, oracleHashes)

	idx, err := a.livingCodebaseForGeneration(gen, ws)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	impactSummary, err := idx.Refresh(ctx, "vc_impact_"+req.TaskID, nil)
	if err != nil {
		return VerifiedCodingProposal{}, fmt.Errorf("LIVING_CODEBASE_REFRESH_FAILED: %w", err)
	}
	seedIDs := append([]string(nil), req.ImpactSeedIDs...)
	if len(seedIDs) == 0 {
		for _, rel := range normTargets {
			res, sErr := idx.FindSymbol(ctx, filepath.Base(rel), "", 32)
			if sErr == nil {
				for _, m := range res.Matches {
					seedIDs = append(seedIDs, m.ID)
				}
			}
		}
	}
	var affSymbols, affFiles, affTests []string
	if len(seedIDs) > 0 {
		if aff, aErr := idx.GetAffectedSymbols(ctx, seedIDs, 4); aErr == nil {
			for _, n := range aff.GuaranteedStatic {
				affSymbols = append(affSymbols, n.Name)
			}
			affFiles = append([]string(nil), aff.AffectedFiles...)
			for _, t := range aff.RelatedTests {
				affTests = append(affTests, t.Name)
			}
		}
	}
	sort.Strings(affSymbols)
	sort.Strings(affTests)

	// 3. Stage isolated workspace copy — live workspace NEVER mutated during AI generation or verification!
	stagingDir, err := os.MkdirTemp("", "ttg_verified_coding_*")
	if err != nil {
		return VerifiedCodingProposal{}, fmt.Errorf("CREATE_STAGING_FAILED: %w", err)
	}
	defer os.RemoveAll(stagingDir)
	if err := copyWorkspaceGoTree(ws, stagingDir); err != nil {
		return VerifiedCodingProposal{}, fmt.Errorf("COPY_STAGING_FAILED: %w", err)
	}

	// Execute canonical AgentRuntime strictly bounded to stagingDir & TargetFiles!
	cm := capabilities.NewManager()
	fsTool.RegisterFSTools(cm, stagingDir)
	ce := tfContext.NewEngine(stagingDir, nil)
	rt := agent.NewAgentRuntime(ce, cm, checkpoint.NewManager(stagingDir), nil)
	rt.SetSessionReviewHandler(nil)
	tmpSessDir, err := os.MkdirTemp("", "ttg_vc_sess_")
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	defer os.RemoveAll(tmpSessDir)

	cfg := a.agentRuntime.GetConfig()
	cfg.WorkspaceRoot = stagingDir
	cfg.SessionDir = tmpSessDir
	if cfg.MaxTurns < 8 {
		cfg.MaxTurns = 8
	}
	cfg.MaxRepairs = 1
	cfg.AutoRecoveryCycles = 1
	cfg.FallbackModels = nil
	cfg.EscalationModel = nil
	rt.SetConfig(cfg)
	rt.SetPermissionMode("full")

	sessID := fmt.Sprintf("vc_%s_%d", strings.TrimSpace(req.TaskID), time.Now().UnixNano())
	grant := agent.NewHostTaskGrant("host_vc_"+sessID, []agent.ActionCapability{
		agent.CapProjectRead,
		agent.CapProjectWrite,
	}, normTargets)
	execCtx := agent.WithHostTaskGrant(ctx, grant)
	execCtx = agent.WithUsageAttribution(execCtx, req.TaskID, sessID, "", "verified_coding")

	plan, execErr := a.nativeSession(execCtx, gen, ws, rt, sessID, "", req.Goal, "", nil, cfg)
	if execErr != nil {
		msg := execErr.Error()
		for _, hard := range []string{"PHASE_09A_BUDGET", "PHASE_09A_PROXY_HALTED", "UNRESOLVED_USAGE_HALT", "SECURITY_VIOLATION"} {
			if strings.Contains(msg, hard) {
				return VerifiedCodingProposal{}, execErr
			}
		}
	}
	if plan != nil && plan.UnknownOutcome {
		return VerifiedCodingProposal{}, fmt.Errorf("VERIFIED_CODING_UNKNOWN_OUTCOME: cannot verify uncertain execution")
	}

	// 4. Verify candidate NEVER tampered with oracle files or non-target dependencies in stagingDir!
	stageDeps, stageOracles, scanErr := scanWorkspaceDepsAndOracles(stagingDir, targetSet)
	if scanErr != nil {
		return VerifiedCodingProposal{}, fmt.Errorf("STAGING_INTEGRITY_SCAN_FAILED: %w", scanErr)
	}
	if okOra, diffMsg := equalHashMaps(oracleHashes, stageOracles); !okOra {
		return VerifiedCodingProposal{}, fmt.Errorf("ORACLE_TAMPERED_BY_CANDIDATE: %s", diffMsg)
	}
	if okDep, diffMsg := equalHashMaps(depHashes, stageDeps); !okDep {
		return VerifiedCodingProposal{}, fmt.Errorf("NON_TARGET_DEPENDENCY_TAMPERED_BY_CANDIDATE: %s", diffMsg)
	}

	var receiptRefs []string
	if plan != nil {
		for _, rec := range agent.BuildExecutionReceipts(plan.ToolCalls, cm) {
			if rec.Success {
				receiptRefs = append(receiptRefs, fmt.Sprintf("%s:%s@%s", rec.CanonicalID, rec.CallID, rec.PostimageSHA256))
			}
		}
	}

	// Read proposed postimages from stagingDir
	anyChanged := false
	for i := range fileSnaps {
		postBytes, rErr := os.ReadFile(filepath.Join(stagingDir, filepath.FromSlash(fileSnaps[i].RelPath)))
		if rErr != nil {
			return VerifiedCodingProposal{}, fmt.Errorf("READ_POSTIMAGE_FAILED (%s): %w", fileSnaps[i].RelPath, rErr)
		}
		fileSnaps[i].PostimageBytes = append([]byte(nil), postBytes...)
		fileSnaps[i].PostimageSHA256 = vcSha256Hex(postBytes)
		fileSnaps[i].Changed = fileSnaps[i].PostimageSHA256 != fileSnaps[i].PreimageSHA256
		if fileSnaps[i].Changed {
			anyChanged = true
		}
	}

	// 5. Independent hermetic compile + test oracle verification in stagingDir!
	expMgr, err := a.controlledExperimentsForGeneration(gen, ws)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	ver := VerifiedCodingVerification{}
	compRC, compOut, compErr := expMgr.VerifyCandidateCompile(ctx, stagingDir)
	ver.CompileBoundary = compRC.Boundary
	ver.CompilePassed = compErr == nil && compRC.Done && compRC.ExitCode != nil && *compRC.ExitCode == 0 &&
		compRC.Boundary != nil && compRC.Boundary.Enforced && compRC.Boundary.ExternalEffectsBlocked

	if !ver.CompilePassed {
		ver.FailureReason = fmt.Sprintf("HERMETIC_COMPILE_FAILED: err=%v out=%s", compErr, strings.TrimSpace(compOut))
	} else {
		exitCode, rawOut, oracleBoundary, testsObs, testErr := runHermeticGoTestInStaging(ctx, stagingDir, req.OraclePackage)
		ver.OracleBoundary = oracleBoundary
		ver.RawOracleOutput = rawOut
		ver.TestsObserved = testsObs
		ecCopy := exitCode
		ver.OracleExitCode = &ecCopy
		oracleOK := testErr == nil && exitCode == 0 && oracleBoundary != nil && oracleBoundary.Enforced && oracleBoundary.ExternalEffectsBlocked
		if oracleOK && len(req.RequiredTests) > 0 {
			for _, reqT := range req.RequiredTests {
				if testsObs[reqT] != "PASS" {
					oracleOK = false
					ver.FailureReason = fmt.Sprintf("REQUIRED_TEST_NOT_PASSED: %s=%q", reqT, testsObs[reqT])
					break
				}
			}
		}
		if oracleOK && len(testsObs) == 0 {
			oracleOK = false
			ver.FailureReason = "ORACLE_RAN_ZERO_TESTS"
		}
		if !oracleOK && ver.FailureReason == "" {
			ver.FailureReason = fmt.Sprintf("HERMETIC_ORACLE_FAILED: exit=%d err=%v", exitCode, testErr)
		}
		ver.OraclePassed = oracleOK
	}

	status := VCStatusRejectedVerification
	if anyChanged && ver.CompilePassed && ver.OraclePassed {
		status = VCStatusVerifiedAwaitingApproval
	} else if !anyChanged && ver.FailureReason == "" {
		ver.FailureReason = "NO_SOURCE_CHANGE_PROPOSED"
	}

	nonceBytes := make([]byte, 6)
	_, _ = rand.Read(nonceBytes)
	prop := &VerifiedCodingProposal{
		Version:             2,
		ID:                  fmt.Sprintf("vcp_%d_%s", time.Now().UnixNano(), hex.EncodeToString(nonceBytes)),
		TaskID:              req.TaskID,
		Workspace:           ws,
		WorkspaceGeneration: gen,
		SourceSnapshotID:    impactSummary.Metadata.DiskSnapshotID,
		Status:              status,
		Files:               fileSnaps,
		DependencyHashes:    depHashes,
		OraclePackage:       req.OraclePackage,
		RequiredTests:       append([]string(nil), req.RequiredTests...),
		OracleFileHashes:    oracleHashes,
		OracleDigest:        oracleDigest,
		ImpactSummary:       impactSummary,
		AffectedSymbols:     affSymbols,
		AffectedFiles:       affFiles,
		AffectedTests:       affTests,
		ModelUsed:           cfg.Model,
		RuntimeSessionID:    sessID,
		ReceiptRefs:         receiptRefs,
		Verification:        ver,
		CreatedAt:           time.Now().UTC().Format(time.RFC3339),
	}

	if err := persistVerifiedCodingProposal(ws, prop); err != nil {
		return VerifiedCodingProposal{}, fmt.Errorf("PERSIST_PROPOSAL_FAILED: %w", err)
	}
	return *prop, nil
}

// AuthorizeLocalVerifiedCodingApproval mints a single-use, host-owned approval grant bound to the
// exact proposal, workspace, generation, preimages, postimages, dependencies, and oracle digest.
// Only trusted Go host / user UI actions can invoke this; model tools cannot mint approval grants.
func (a *App) AuthorizeLocalVerifiedCodingApproval(proposalID, approvalNote string) (*VerifiedCodingApprovalGrant, error) {
	ws := a.activeWorkspace()
	if strings.TrimSpace(ws) == "" {
		return nil, fmt.Errorf("NO_ACTIVE_WORKSPACE")
	}
	gen := a.currentWorkspaceGeneration()
	prop, err := loadVerifiedCodingProposal(ws, proposalID)
	if err != nil {
		return nil, err
	}
	if prop.Status != VCStatusVerifiedAwaitingApproval {
		return nil, fmt.Errorf("VERIFIED_CODING_CANNOT_APPROVE: status=%q (must be VERIFIED_AWAITING_APPROVAL)", prop.Status)
	}
	if !prop.Verification.CompilePassed || !prop.Verification.OraclePassed {
		return nil, fmt.Errorf("VERIFIED_CODING_UNVERIFIED_PATCH_BLOCKED")
	}
	if prop.WorkspaceGeneration != gen || !sameWorkspace(prop.Workspace, ws) {
		return nil, fmt.Errorf("VERIFIED_CODING_WORKSPACE_GENERATION_CHANGED")
	}
	tokBytes := make([]byte, 12)
	if _, err := rand.Read(tokBytes); err != nil {
		return nil, err
	}
	return &VerifiedCodingApprovalGrant{
		owner:               a,
		tokenID:             "vcgrant_" + hex.EncodeToString(tokBytes),
		workspace:           ws,
		workspaceGeneration: gen,
		proposalID:          prop.ID,
		bindingDigest:       prop.BindingDigest,
		note:                strings.TrimSpace(approvalNote),
		expiresAt:           time.Now().UTC().Add(5 * time.Minute),
	}, nil
}

// ApproveAndCommitVerifiedPatch is the trusted Go host binding that mints a local user approval grant
// and commits atomically via CommitVerifiedPatchWithGrant.
func (a *App) ApproveAndCommitVerifiedPatch(proposalID, approvalNote string) (VerifiedCodingProposal, error) {
	grant, err := a.AuthorizeLocalVerifiedCodingApproval(proposalID, approvalNote)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	return a.CommitVerifiedPatchWithGrant(proposalID, grant)
}

// CommitVerifiedPatchWithGrant enforces:
//   - Exclusive proposal + canonical target locks (serialized concurrency).
//   - Single-use trusted host VerifiedCodingApprovalGrant bound to full verification binding digest.
//   - Live workspace generation, symlink/TOCTOU, preimage CAS, dependency hash, and oracle hash re-verification.
//   - Durable WAL PENDING intent + canonical checkpoint.Manager preimage snapshot + atomic per-file write + readback.
//   - Compensating rollback on mid-transaction partial failure (or UNKNOWN if recovery/receipt fails; NEVER false COMMITTED).
func (a *App) CommitVerifiedPatchWithGrant(proposalID string, grant *VerifiedCodingApprovalGrant) (VerifiedCodingProposal, error) {
	ws := a.activeWorkspace()
	if strings.TrimSpace(ws) == "" {
		return VerifiedCodingProposal{}, fmt.Errorf("NO_ACTIVE_WORKSPACE")
	}
	gen := a.currentWorkspaceGeneration()

	unlockProp, err := lockVerifiedCodingProposal(ws, proposalID)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	defer unlockProp()

	prop, err := loadVerifiedCodingProposal(ws, proposalID)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	if prop.Status != VCStatusVerifiedAwaitingApproval {
		return *prop, fmt.Errorf("VERIFIED_CODING_CANNOT_COMMIT: status=%q (must be VERIFIED_AWAITING_APPROVAL)", prop.Status)
	}
	if !prop.Verification.CompilePassed || !prop.Verification.OraclePassed {
		return *prop, fmt.Errorf("VERIFIED_CODING_UNVERIFIED_PATCH_BLOCKED")
	}
	if a.currentWorkspaceGeneration() != prop.WorkspaceGeneration || !sameWorkspace(ws, prop.Workspace) {
		return *prop, fmt.Errorf("VERIFIED_CODING_WORKSPACE_GENERATION_CHANGED")
	}

	// Verify & consume single-use host approval grant bound to exact verification binding digest.
	tokID, note, err := grant.consume(a, ws, gen, prop.ID, prop.BindingDigest)
	if err != nil {
		return *prop, err
	}

	// Acquire canonical ordered target locks across all target files.
	fullPaths := make([]string, 0, len(prop.Files))
	targetSet := map[string]bool{}
	for _, f := range prop.Files {
		targetSet[f.RelPath] = true
		fullPaths = append(fullPaths, filepath.Join(ws, filepath.FromSlash(f.RelPath)))
	}
	unlockTargets, err := agent.LockCheckpointTargets(ws, fullPaths)
	if err != nil {
		return *prop, fmt.Errorf("TARGET_LOCK_FAILED: %w", err)
	}
	defer unlockTargets()

	// Re-verify ALL target boundaries (symlink/junction/escape/TOCTOU), preimage CAS, dependency hashes, and oracle hashes!
	preMap := map[string]string{}
	postMap := map[string]string{}
	for _, f := range prop.Files {
		abs := filepath.Join(ws, filepath.FromSlash(f.RelPath))
		if bErr := agent.VerifyWorkspaceTargetAtExecutionTime(ws, abs); bErr != nil {
			prop.Status = VCStatusConflict
			_ = persistVerifiedCodingProposal(ws, prop)
			return *prop, fmt.Errorf("COMMIT_TARGET_BOUNDARY_CONFLICT (%s): %w", f.RelPath, bErr)
		}
		linfo, lErr := os.Lstat(abs)
		if lErr != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			prop.Status = VCStatusConflict
			_ = persistVerifiedCodingProposal(ws, prop)
			return *prop, fmt.Errorf("COMMIT_SYMLINK_OR_TOCTOU_CONFLICT (%s): %v", f.RelPath, lErr)
		}
		actual, vErr := capabilities.FileVersion(abs)
		if vErr != nil || actual != f.PreimageSHA256 {
			prop.Status = VCStatusConflict
			_ = persistVerifiedCodingProposal(ws, prop)
			return *prop, fmt.Errorf("PREIMAGE_CAS_CONFLICT (%s): expected=%s actual=%s", f.RelPath, f.PreimageSHA256, actual)
		}
		preMap[f.RelPath] = f.PreimageSHA256
		postMap[f.RelPath] = f.PostimageSHA256
	}
	curDeps, curOracles, scanErr := scanWorkspaceDepsAndOracles(ws, targetSet)
	if scanErr != nil {
		prop.Status = VCStatusConflict
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("POST_VERIFY_DEPENDENCY_SCAN_FAILED: %w", scanErr)
	}
	if okDep, diffMsg := equalHashMaps(prop.DependencyHashes, curDeps); !okDep {
		prop.Status = VCStatusConflict
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("VERIFICATION_BINDING_INVALIDATED_DEPENDENCY: %s; reverify required", diffMsg)
	}
	if okOra, diffMsg := equalHashMaps(prop.OracleFileHashes, curOracles); !okOra {
		prop.Status = VCStatusConflict
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("VERIFICATION_BINDING_INVALIDATED_ORACLE: %s; reverify required", diffMsg)
	}

	// Create canonical checkpoint preimage snapshot before mutating any file.
	if a.checkpointMgr == nil {
		a.checkpointMgr = checkpoint.NewManager(ws)
	}
	cp, err := a.checkpointMgr.CreateCheckpoint(prop.RuntimeSessionID, "verified_coding:"+prop.ID, fullPaths)
	if err != nil {
		return *prop, fmt.Errorf("CHECKPOINT_CREATE_FAILED: %w", err)
	}
	prop.CheckpointID = cp.ID
	prop.ApprovalTokenID = tokID
	prop.ApprovalNote = note

	// Write durable WAL PENDING intent BEFORE touching any live file!
	wal := &VerifiedCodingWAL{
		TransactionID: fmt.Sprintf("tx_commit_%d", time.Now().UnixNano()),
		ProposalID:    prop.ID,
		Operation:     "COMMIT",
		Status:        VCStatusPending,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Preimages:     preMap,
		Postimages:    postMap,
	}
	if err := triggerVerifiedCodingFault("before_wal_pending", prop.ID); err != nil {
		return *prop, fmt.Errorf("WAL_PENDING_FAULT: %w", err)
	}
	prop.Status = VCStatusPending
	prop.LastTransaction = wal
	if err := persistVerifiedCodingWAL(ws, wal); err != nil {
		return *prop, fmt.Errorf("WAL_PENDING_PERSIST_FAILED: %w", err)
	}
	if err := persistVerifiedCodingProposal(ws, prop); err != nil {
		return *prop, fmt.Errorf("PROPOSAL_PENDING_PERSIST_FAILED: %w", err)
	}

	// Execute multi-file atomic commit with compensating rollback on mid-transaction failure!
	var written []VerifiedCodingFileSnapshot
	var writeErr error
	for _, f := range prop.Files {
		if !f.Changed {
			continue
		}
		target := filepath.Join(ws, filepath.FromSlash(f.RelPath))
		if err := triggerVerifiedCodingFault("before_write_file", f.RelPath); err != nil {
			writeErr = err
			break
		}
		if err := agent.VerifyWorkspaceTargetAtExecutionTime(ws, target); err != nil {
			writeErr = err
			break
		}
		if err := atomicWriteFileDurable(target, f.PostimageBytes, 0644); err != nil {
			writeErr = err
			break
		}
		// Readback verify committed bytes!
		actual, rbErr := capabilities.FileVersion(target)
		if rbErr != nil || actual != f.PostimageSHA256 {
			written = append(written, f)
			writeErr = fmt.Errorf("COMMIT_READBACK_MISMATCH (%s): expected=%s actual=%s err=%v", f.RelPath, f.PostimageSHA256, actual, rbErr)
			break
		}
		written = append(written, f)
		wal.FilesWritten = append(wal.FilesWritten, f.RelPath)
		if err := triggerVerifiedCodingFault("after_write_file", f.RelPath); err != nil {
			writeErr = err
			break
		}
	}

	if writeErr != nil {
		// Compensating rollback for all already-written files!
		compOK := true
		for i := len(written) - 1; i >= 0; i-- {
			wf := written[i]
			target := filepath.Join(ws, filepath.FromSlash(wf.RelPath))
			if rErr := triggerVerifiedCodingFault("compensate_write_file", wf.RelPath); rErr != nil {
				compOK = false
				continue
			}
			if rErr := atomicWriteFileDurable(target, wf.PreimageBytes, 0644); rErr != nil {
				compOK = false
				continue
			}
			if got, vErr := capabilities.FileVersion(target); vErr != nil || got != wf.PreimageSHA256 {
				compOK = false
			}
		}
		if compOK {
			wal.Status = VCStatusRolledBack
			wal.Error = "COMMIT_ABORTED_COMPENSATED: " + writeErr.Error()
			prop.Status = VCStatusRolledBack
		} else {
			wal.Status = VCStatusUnknown
			wal.Error = "COMMIT_PARTIAL_COMPENSATION_FAILED: " + writeErr.Error()
			prop.Status = VCStatusUnknown
		}
		wal.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		prop.LastTransaction = wal
		_ = persistVerifiedCodingWAL(ws, wal)
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("COMMIT_FAILED (%s): %w", prop.Status, writeErr)
	}

	// Record committed postimage hashes into canonical checkpoint.Manager!
	committedFullHashes := map[string]string{}
	for _, f := range prop.Files {
		committedFullHashes[filepath.Join(ws, filepath.FromSlash(f.RelPath))] = f.PostimageSHA256
	}
	if err := triggerVerifiedCodingFault("before_checkpoint_record", prop.ID); err != nil {
		wal.Status = VCStatusUnknown
		wal.Error = "CHECKPOINT_RECORD_FAULT: " + err.Error()
		prop.Status = VCStatusUnknown
		prop.LastTransaction = wal
		_ = persistVerifiedCodingWAL(ws, wal)
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("COMMIT_OUTCOME_UNKNOWN: files written but checkpoint record failed: %w", err)
	}
	if err := a.checkpointMgr.RecordCommittedFiles(cp.ID, committedFullHashes); err != nil {
		wal.Status = VCStatusUnknown
		wal.Error = "CHECKPOINT_RECORD_FAILED: " + err.Error()
		prop.Status = VCStatusUnknown
		prop.LastTransaction = wal
		_ = persistVerifiedCodingWAL(ws, wal)
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("COMMIT_OUTCOME_UNKNOWN: checkpoint postimage persistence failed: %w", err)
	}

	// Finalize WAL & durable proposal as COMMITTED!
	if err := triggerVerifiedCodingFault("before_wal_commit", prop.ID); err != nil {
		wal.Status = VCStatusUnknown
		wal.Error = "DURABLE_COMMIT_RECEIPT_FAULT: " + err.Error()
		prop.Status = VCStatusUnknown
		prop.LastTransaction = wal
		_ = persistVerifiedCodingWAL(ws, wal)
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("COMMIT_OUTCOME_UNKNOWN: durable receipt persistence failed: %w", err)
	}
	wal.Status = VCStatusCommitted
	wal.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prop.Status = VCStatusCommitted
	prop.CommittedAt = time.Now().UTC().Format(time.RFC3339)
	prop.LastTransaction = wal
	if err := persistVerifiedCodingWAL(ws, wal); err != nil {
		return *prop, fmt.Errorf("COMMIT_OUTCOME_UNKNOWN: wal commit persist failed: %w", err)
	}
	if err := persistVerifiedCodingProposal(ws, prop); err != nil {
		return *prop, fmt.Errorf("COMMIT_OUTCOME_UNKNOWN: proposal commit persist failed: %w", err)
	}

	// Refresh Living Codebase so committed changes are immediately reflected in the graph.
	if idx, err := a.livingCodebaseForGeneration(prop.WorkspaceGeneration, prop.Workspace); err == nil {
		_, _ = idx.Refresh(context.Background(), "vc_post_commit_"+prop.ID, nil)
	}
	return *prop, nil
}

// RollbackVerifiedPatch enforces strict postimage CAS on EVERY committed file BEFORE restoring a single byte.
// If a user modified ANY file after commit, rollback fails closed with ROLLBACK_CONFLICT (status=CONFLICT)
// and preserves 100% of the user's edits (never force-overwrites).
func (a *App) RollbackVerifiedPatch(proposalID string) (VerifiedCodingProposal, error) {
	ws := a.activeWorkspace()
	if strings.TrimSpace(ws) == "" {
		return VerifiedCodingProposal{}, fmt.Errorf("NO_ACTIVE_WORKSPACE")
	}

	unlockProp, err := lockVerifiedCodingProposal(ws, proposalID)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	defer unlockProp()

	prop, err := loadVerifiedCodingProposal(ws, proposalID)
	if err != nil {
		return VerifiedCodingProposal{}, err
	}
	if prop.Status != VCStatusCommitted {
		return *prop, fmt.Errorf("VERIFIED_CODING_NOT_COMMITTED: status=%q", prop.Status)
	}
	if a.currentWorkspaceGeneration() != prop.WorkspaceGeneration || !sameWorkspace(ws, prop.Workspace) {
		return *prop, fmt.Errorf("VERIFIED_CODING_WORKSPACE_GENERATION_CHANGED")
	}

	// Acquire canonical ordered target locks across all files before CAS check.
	fullPaths := make([]string, 0, len(prop.Files))
	preMap := map[string]string{}
	postMap := map[string]string{}
	for _, f := range prop.Files {
		fullPaths = append(fullPaths, filepath.Join(ws, filepath.FromSlash(f.RelPath)))
		preMap[f.RelPath] = f.PreimageSHA256
		postMap[f.RelPath] = f.PostimageSHA256
	}
	unlockTargets, err := agent.LockCheckpointTargets(ws, fullPaths)
	if err != nil {
		return *prop, fmt.Errorf("TARGET_LOCK_FAILED: %w", err)
	}
	defer unlockTargets()

	// P10-01 STRICT POSTIMAGE CAS CHECK: verify EVERY file matches committed postimage SHA-256 BEFORE touching disk!
	for _, f := range prop.Files {
		if !f.Changed {
			continue
		}
		target := filepath.Join(ws, filepath.FromSlash(f.RelPath))
		if bErr := agent.VerifyWorkspaceTargetAtExecutionTime(ws, target); bErr != nil {
			prop.Status = VCStatusConflict
			_ = persistVerifiedCodingProposal(ws, prop)
			return *prop, fmt.Errorf("ROLLBACK_CONFLICT: %s target boundary changed (%v); user edits preserved", f.RelPath, bErr)
		}
		linfo, lErr := os.Lstat(target)
		if lErr != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
			prop.Status = VCStatusConflict
			_ = persistVerifiedCodingProposal(ws, prop)
			return *prop, fmt.Errorf("ROLLBACK_CONFLICT: %s missing or irregular (%v); no files restored", f.RelPath, lErr)
		}
		actual, vErr := capabilities.FileVersion(target)
		if vErr != nil || actual != f.PostimageSHA256 {
			walConflict := &VerifiedCodingWAL{
				TransactionID: fmt.Sprintf("tx_rb_%d", time.Now().UnixNano()),
				ProposalID:    prop.ID,
				Operation:     "ROLLBACK",
				Status:        VCStatusConflict,
				Error:         fmt.Sprintf("ROLLBACK_CONFLICT: %s postimage mismatch (expected=%s actual=%s)", f.RelPath, f.PostimageSHA256, actual),
				UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
				Preimages:     preMap,
				Postimages:    postMap,
			}
			prop.Status = VCStatusConflict
			prop.LastTransaction = walConflict
			_ = persistVerifiedCodingWAL(ws, walConflict)
			_ = persistVerifiedCodingProposal(ws, prop)
			return *prop, fmt.Errorf("ROLLBACK_CONFLICT: %s has later user edits (expected=%s actual=%s); user edits preserved, no files restored", f.RelPath, f.PostimageSHA256, actual)
		}
	}

	// Write durable WAL PENDING intent for rollback.
	wal := &VerifiedCodingWAL{
		TransactionID: fmt.Sprintf("tx_rb_%d", time.Now().UnixNano()),
		ProposalID:    prop.ID,
		Operation:     "ROLLBACK",
		Status:        VCStatusPending,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Preimages:     preMap,
		Postimages:    postMap,
	}
	prop.Status = VCStatusPending
	prop.LastTransaction = wal
	if err := persistVerifiedCodingWAL(ws, wal); err != nil {
		return *prop, fmt.Errorf("ROLLBACK_WAL_PENDING_FAILED: %w", err)
	}
	if err := persistVerifiedCodingProposal(ws, prop); err != nil {
		return *prop, fmt.Errorf("ROLLBACK_PROPOSAL_PENDING_FAILED: %w", err)
	}

	// Restore every changed file using canonical CAS RestoreCheckpointBytes with mid-rollback failure compensation.
	var restored []VerifiedCodingFileSnapshot
	var rbErr error
	for _, f := range prop.Files {
		if !f.Changed {
			continue
		}
		target := filepath.Join(ws, filepath.FromSlash(f.RelPath))
		if err := triggerVerifiedCodingFault("before_rollback_write", f.RelPath); err != nil {
			rbErr = err
			break
		}
		if err := fsTool.RestoreCheckpointBytes(context.Background(), target, f.PreimageBytes, f.PostimageSHA256); err != nil {
			rbErr = err
			break
		}
		got, vErr := capabilities.FileVersion(target)
		if vErr != nil || got != f.PreimageSHA256 {
			restored = append(restored, f)
			rbErr = fmt.Errorf("ROLLBACK_READBACK_MISMATCH (%s): expected=%s actual=%s", f.RelPath, f.PreimageSHA256, got)
			break
		}
		restored = append(restored, f)
		wal.FilesWritten = append(wal.FilesWritten, f.RelPath)
	}

	if rbErr != nil {
		// Re-apply postimage to any partially restored files so workspace returns to consistent COMMITTED state,
		// or mark UNKNOWN if re-application fails!
		reapplied := true
		for i := len(restored) - 1; i >= 0; i-- {
			rf := restored[i]
			target := filepath.Join(ws, filepath.FromSlash(rf.RelPath))
			if err := atomicWriteFileDurable(target, rf.PostimageBytes, 0644); err != nil {
				reapplied = false
			}
		}
		if reapplied {
			wal.Status = VCStatusCommitted
			wal.Error = "ROLLBACK_ABORTED_REVERTED_TO_COMMITTED: " + rbErr.Error()
			prop.Status = VCStatusCommitted
		} else {
			wal.Status = VCStatusUnknown
			wal.Error = "ROLLBACK_PARTIAL_UNKNOWN: " + rbErr.Error()
			prop.Status = VCStatusUnknown
		}
		wal.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		prop.LastTransaction = wal
		_ = persistVerifiedCodingWAL(ws, wal)
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("ROLLBACK_FAILED (%s): %w", prop.Status, rbErr)
	}

	if err := triggerVerifiedCodingFault("before_wal_rollback", prop.ID); err != nil {
		wal.Status = VCStatusUnknown
		wal.Error = "ROLLBACK_RECEIPT_FAULT: " + err.Error()
		prop.Status = VCStatusUnknown
		prop.LastTransaction = wal
		_ = persistVerifiedCodingWAL(ws, wal)
		_ = persistVerifiedCodingProposal(ws, prop)
		return *prop, fmt.Errorf("ROLLBACK_OUTCOME_UNKNOWN: %w", err)
	}
	wal.Status = VCStatusRolledBack
	wal.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prop.Status = VCStatusRolledBack
	prop.RolledBackAt = time.Now().UTC().Format(time.RFC3339)
	prop.LastTransaction = wal
	if err := persistVerifiedCodingWAL(ws, wal); err != nil {
		return *prop, fmt.Errorf("ROLLBACK_OUTCOME_UNKNOWN: wal persist failed: %w", err)
	}
	if err := persistVerifiedCodingProposal(ws, prop); err != nil {
		return *prop, fmt.Errorf("ROLLBACK_OUTCOME_UNKNOWN: proposal persist failed: %w", err)
	}

	if idx, err := a.livingCodebaseForGeneration(prop.WorkspaceGeneration, prop.Workspace); err == nil {
		_, _ = idx.Refresh(context.Background(), "vc_post_rollback_"+prop.ID, nil)
	}
	return *prop, nil
}
