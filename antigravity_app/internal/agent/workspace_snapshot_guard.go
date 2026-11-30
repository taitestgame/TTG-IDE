// File: internal/agent/workspace_snapshot_guard.go
// Purpose: Secondary defense-in-depth workspace integrity snapshot and verified rollback guard.
//          Enforces a hard 32 MiB cumulative byte cap, explicit completeness/coverage metadata,
//          directory and FileMode tracking, non-silent error capture, Lstat/reparse-point
//          anti-redirect path integrity checks, concurrent host user edit preservation,
//          post-restore SHA-256 verification, and fail-closed UNKNOWN_OUTCOME reporting.
//          Never used as a primary substitute for OS-level process authorization.

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"ttgide/internal/capabilities"
)

const (
	DefaultMaxSnapshotTotalBytes      int64 = 32 << 20 // 32 MiB hard cumulative cap
	DefaultMaxSnapshotSingleFileBytes int64 = 2 << 20  // 2 MiB single-file cap
	DefaultMaxSnapshotTrackedFiles    int   = 2000

	SnapshotStatusComplete   = "COMPLETE"
	SnapshotStatusIncomplete = "INCOMPLETE"

	winFileAttributeReparsePoint uint32 = 0x0400
)

// SnapshotFSOps allows unit tests to deterministically inject filesystem read/write/remove/chmod
// failures without weakening production OS defaults.
type SnapshotFSOps struct {
	ReadFile  func(path string) ([]byte, error)
	WriteFile func(path string, data []byte, perm os.FileMode) error
	Chmod     func(path string, mode os.FileMode) error
	Remove    func(path string) error
	MkdirAll  func(path string, perm os.FileMode) error
	Lstat     func(path string) (os.FileInfo, error)
}

func defaultSnapshotFSOps() SnapshotFSOps {
	return SnapshotFSOps{
		ReadFile:  os.ReadFile,
		WriteFile: os.WriteFile,
		Chmod:     os.Chmod,
		Remove:    os.Remove,
		MkdirAll:  os.MkdirAll,
		Lstat:     os.Lstat,
	}
}

func (ops SnapshotFSOps) withDefaults() SnapshotFSOps {
	def := defaultSnapshotFSOps()
	if ops.ReadFile == nil {
		ops.ReadFile = def.ReadFile
	}
	if ops.WriteFile == nil {
		ops.WriteFile = def.WriteFile
	}
	if ops.Chmod == nil {
		ops.Chmod = def.Chmod
	}
	if ops.Remove == nil {
		ops.Remove = def.Remove
	}
	if ops.MkdirAll == nil {
		ops.MkdirAll = def.MkdirAll
	}
	if ops.Lstat == nil {
		ops.Lstat = def.Lstat
	}
	return ops
}

// WorkspaceSnapshotOptions configures byte/file limits and optional test FS hooks.
type WorkspaceSnapshotOptions struct {
	MaxTotalBytes      int64
	MaxSingleFileBytes int64
	MaxTrackedFiles    int
	FSOps              SnapshotFSOps
}

func (o WorkspaceSnapshotOptions) normalized() WorkspaceSnapshotOptions {
	if o.MaxTotalBytes <= 0 {
		o.MaxTotalBytes = DefaultMaxSnapshotTotalBytes
	}
	if o.MaxSingleFileBytes <= 0 {
		o.MaxSingleFileBytes = DefaultMaxSnapshotSingleFileBytes
	}
	if o.MaxTrackedFiles <= 0 {
		o.MaxTrackedFiles = DefaultMaxSnapshotTrackedFiles
	}
	o.FSOps = o.FSOps.withDefaults()
	return o
}

// SnapshotFileEntry stores the pre-image content, digest, and metadata of a regular file.
type SnapshotFileEntry struct {
	RelPath string
	Mode    os.FileMode
	Size    int64
	ModTime time.Time
	SHA256  string
	Bytes   []byte
}

// SnapshotDirEntry stores the pre-image directory metadata.
type SnapshotDirEntry struct {
	RelPath string
	Mode    os.FileMode
}

// SnapshotCoverage explicitly reports whether the workspace snapshot covered 100% of
// in-scope files and directories or degraded to INCOMPLETE due to caps, symlinks, or errors.
type SnapshotCoverage struct {
	Complete            bool     `json:"complete"`
	Status              string   `json:"status"`
	SnapshotScope       string   `json:"snapshotScope,omitempty"`
	TrackedFiles        int      `json:"trackedFiles"`
	TrackedDirs         int      `json:"trackedDirs"`
	ExcludedDirCount    int      `json:"excludedDirCount,omitempty"`
	ExcludedPaths       []string `json:"excludedPaths,omitempty"`
	TotalBytes          int64    `json:"totalBytes"`
	MaxTotalBytes       int64    `json:"maxTotalBytes"`
	SkippedOversize     []string `json:"skippedOversize,omitempty"`
	SkippedOverCapCount int      `json:"skippedOverCapCount,omitempty"`
	SkippedSymlinks     []string `json:"skippedSymlinks,omitempty"`
	WalkErrors          []string `json:"walkErrors,omitempty"`
}

// WorkspaceSnapshot holds the captured defense-in-depth workspace state and its coverage.
type WorkspaceSnapshot struct {
	ProjectRoot string
	CapturedAt  time.Time
	Files       map[string]SnapshotFileEntry
	Dirs        map[string]SnapshotDirEntry
	Coverage    SnapshotCoverage
}

// SnapshotRollbackOptions configures verification and concurrent user edit preservation.
type SnapshotRollbackOptions struct {
	SnapshotOptions          WorkspaceSnapshotOptions
	ConcurrentUserEdits      map[string]string // optional relPath -> expected user SHA256 ("DELETED" for user delete)
	ObservedAgentSideEffects map[string]bool   // optional relPath -> true if attributed to agent execution; unattributed changes are treated as unverified concurrent edits and never overwritten
	KernelReadOnlyEnforced   bool
}

// SnapshotRollbackReport captures the exact outcome of post-execution integrity reconciliation.
type SnapshotRollbackReport struct {
	UnauthorizedChanges        []string                   `json:"unauthorizedChanges,omitempty"`
	RestoredPaths              []string                   `json:"restoredPaths,omitempty"`
	PreservedConcurrentEdits   []string                   `json:"preservedConcurrentEdits,omitempty"`
	RefusedUnverifiedOverwrite []string                   `json:"refusedUnverifiedOverwrite,omitempty"`
	RollbackErrors             []string                   `json:"rollbackErrors,omitempty"`
	BeforeCoverage             SnapshotCoverage           `json:"beforeCoverage"`
	AfterCoverage              SnapshotCoverage           `json:"afterCoverage"`
	VerifiedClean              bool                       `json:"verifiedClean"`
	Outcome                    capabilities.EffectOutcome `json:"outcome"`
}

type hostUserEditRecord struct {
	SHA256    string
	Deleted   bool
	UpdatedAt time.Time
}

var (
	hostUserEditsMu sync.RWMutex
	hostUserEdits   = map[string]hostUserEditRecord{} // lower(cleanAbsPath) -> record
)

// RecordHostUserEdit records an authenticated host/UI user write so concurrent defense-in-depth
// rollback checks never overwrite legitimate user edits made in the IDE editor.
func RecordHostUserEdit(workspaceRoot, targetPath, sha256Hex string) {
	full := resolveHostEditAbsPath(workspaceRoot, targetPath)
	if full == "" {
		return
	}
	if strings.TrimSpace(sha256Hex) == "" {
		if data, err := os.ReadFile(full); err == nil {
			sha256Hex = computeSnapshotBytesSHA256(data)
		}
	}
	if strings.TrimSpace(sha256Hex) == "" {
		return
	}
	hostUserEditsMu.Lock()
	hostUserEdits[strings.ToLower(full)] = hostUserEditRecord{
		SHA256:    strings.ToLower(strings.TrimSpace(sha256Hex)),
		Deleted:   false,
		UpdatedAt: time.Now(),
	}
	hostUserEditsMu.Unlock()
}

// RecordHostUserDelete records an authenticated host/UI user file deletion.
func RecordHostUserDelete(workspaceRoot, targetPath string) {
	full := resolveHostEditAbsPath(workspaceRoot, targetPath)
	if full == "" {
		return
	}
	hostUserEditsMu.Lock()
	hostUserEdits[strings.ToLower(full)] = hostUserEditRecord{
		Deleted:   true,
		UpdatedAt: time.Now(),
	}
	hostUserEditsMu.Unlock()
}

func lookupHostUserEdit(fullPath string, since time.Time) (hostUserEditRecord, bool) {
	key := strings.ToLower(filepath.Clean(fullPath))
	hostUserEditsMu.RLock()
	rec, ok := hostUserEdits[key]
	hostUserEditsMu.RUnlock()
	if !ok {
		return hostUserEditRecord{}, false
	}
	if !since.IsZero() && rec.UpdatedAt.Before(since.Add(-50*time.Millisecond)) {
		return hostUserEditRecord{}, false
	}
	return rec, true
}

func resolveHostEditAbsPath(workspaceRoot, targetPath string) string {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return ""
	}
	if !filepath.IsAbs(trimmed) {
		if strings.TrimSpace(workspaceRoot) == "" {
			return ""
		}
		trimmed = filepath.Join(workspaceRoot, trimmed)
	}
	return filepath.Clean(trimmed)
}

func computeSnapshotBytesSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func isSkippedSnapshotDir(name string) bool {
	switch strings.ToLower(name) {
	case ".git", ".ttgide", "node_modules", "dist", "build", "vendor", "__pycache__", ".venv", "venv":
		return true
	default:
		return false
	}
}

func isFileInfoLinkOrReparsePoint(info os.FileInfo) bool {
	if info == nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 {
		return true
	}
	if runtime.GOOS == "windows" && info.Sys() != nil {
		rv := reflect.ValueOf(info.Sys())
		if rv.Kind() == reflect.Ptr && !rv.IsNil() {
			elem := rv.Elem()
			if elem.Kind() == reflect.Struct {
				if attr := elem.FieldByName("FileAttributes"); attr.IsValid() && attr.CanUint() {
					if uint32(attr.Uint())&winFileAttributeReparsePoint != 0 {
						return true
					}
				}
			}
		}
	}
	return false
}

// CaptureWorkspaceSnapshot walks projectRoot enforcing a strict cumulative byte limit
// (default 32 MiB) and recording complete coverage metadata without silencing errors.
func CaptureWorkspaceSnapshot(projectRoot string, opts WorkspaceSnapshotOptions) WorkspaceSnapshot {
	opts = opts.normalized()
	cleanRoot := filepath.Clean(strings.TrimSpace(projectRoot))
	snap := WorkspaceSnapshot{
		ProjectRoot: cleanRoot,
		CapturedAt:  time.Now(),
		Files:       make(map[string]SnapshotFileEntry),
		Dirs:        make(map[string]SnapshotDirEntry),
		Coverage: SnapshotCoverage{
			SnapshotScope: "project_source_excluding_ignored_dirs",
			MaxTotalBytes: opts.MaxTotalBytes,
		},
	}
	if cleanRoot == "" {
		snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, "empty project root")
		snap.Coverage.Status = SnapshotStatusIncomplete
		return snap
	}
	rootInfo, rootErr := opts.FSOps.Lstat(cleanRoot)
	if rootErr != nil {
		snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("root lstat %s: %v", cleanRoot, rootErr))
		snap.Coverage.Status = SnapshotStatusIncomplete
		return snap
	}
	if isFileInfoLinkOrReparsePoint(rootInfo) || !rootInfo.IsDir() {
		snap.Coverage.SkippedSymlinks = append(snap.Coverage.SkippedSymlinks, ".")
		snap.Coverage.Status = SnapshotStatusIncomplete
		return snap
	}

	walkErr := filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("walk %s: %v", path, err))
			return nil
		}
		if path == cleanRoot {
			return nil
		}
		rel, relErr := filepath.Rel(cleanRoot, path)
		if relErr != nil {
			snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("rel %s: %v", path, relErr))
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		linfo, lerr := opts.FSOps.Lstat(path)
		if lerr != nil {
			snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("lstat %s: %v", relSlash, lerr))
			return nil
		}
		if isFileInfoLinkOrReparsePoint(linfo) {
			snap.Coverage.SkippedSymlinks = append(snap.Coverage.SkippedSymlinks, relSlash)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if linfo.IsDir() {
			if isSkippedSnapshotDir(d.Name()) {
				snap.Coverage.ExcludedDirCount++
				if len(snap.Coverage.ExcludedPaths) < 128 {
					snap.Coverage.ExcludedPaths = append(snap.Coverage.ExcludedPaths, relSlash)
				}
				return filepath.SkipDir
			}
			snap.Dirs[relSlash] = SnapshotDirEntry{
				RelPath: relSlash,
				Mode:    linfo.Mode(),
			}
			snap.Coverage.TrackedDirs++
			return nil
		}
		if !linfo.Mode().IsRegular() {
			snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("irregular file %s (mode=%s)", relSlash, linfo.Mode().String()))
			return nil
		}
		if snap.Coverage.TrackedFiles >= opts.MaxTrackedFiles {
			snap.Coverage.SkippedOverCapCount++
			return nil
		}
		if linfo.Size() > opts.MaxSingleFileBytes {
			snap.Coverage.SkippedOversize = append(snap.Coverage.SkippedOversize, relSlash)
			return nil
		}
		if snap.Coverage.TotalBytes+linfo.Size() > opts.MaxTotalBytes {
			snap.Coverage.SkippedOverCapCount++
			return nil
		}
		data, readErr := opts.FSOps.ReadFile(path)
		if readErr != nil {
			snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("read %s: %v", relSlash, readErr))
			return nil
		}
		if int64(len(data)) > opts.MaxSingleFileBytes {
			snap.Coverage.SkippedOversize = append(snap.Coverage.SkippedOversize, relSlash)
			return nil
		}
		if snap.Coverage.TotalBytes+int64(len(data)) > opts.MaxTotalBytes {
			snap.Coverage.SkippedOverCapCount++
			return nil
		}
		snap.Files[relSlash] = SnapshotFileEntry{
			RelPath: relSlash,
			Mode:    linfo.Mode(),
			Size:    int64(len(data)),
			ModTime: linfo.ModTime(),
			SHA256:  computeSnapshotBytesSHA256(data),
			Bytes:   data,
		}
		snap.Coverage.TrackedFiles++
		snap.Coverage.TotalBytes += int64(len(data))
		return nil
	})
	if walkErr != nil {
		snap.Coverage.WalkErrors = append(snap.Coverage.WalkErrors, fmt.Sprintf("walk root: %v", walkErr))
	}
	snap.Coverage.Complete = len(snap.Coverage.SkippedOversize) == 0 &&
		snap.Coverage.SkippedOverCapCount == 0 &&
		len(snap.Coverage.SkippedSymlinks) == 0 &&
		len(snap.Coverage.WalkErrors) == 0
	if snap.Coverage.Complete {
		snap.Coverage.Status = SnapshotStatusComplete
	} else {
		snap.Coverage.Status = SnapshotStatusIncomplete
	}
	return snap
}

func verifyNoReparseOrLinkOnChain(projectRoot, fullTarget string, ops SnapshotFSOps) error {
	if err := VerifyWorkspaceTargetAtExecutionTime(projectRoot, fullTarget); err != nil {
		return err
	}
	cleanRoot := filepath.Clean(projectRoot)
	cleanTarget := filepath.Clean(fullTarget)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("target %s escapes project root %s", cleanTarget, cleanRoot)
	}
	rootInfo, rootErr := ops.Lstat(cleanRoot)
	if rootErr != nil {
		return fmt.Errorf("project root lstat failed: %w", rootErr)
	}
	if isFileInfoLinkOrReparsePoint(rootInfo) {
		return fmt.Errorf("project root %s is a symlink or reparse point", cleanRoot)
	}
	cur := cleanRoot
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, lerr := ops.Lstat(cur)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				continue
			}
			return fmt.Errorf("lstat %s failed: %w", cur, lerr)
		}
		if isFileInfoLinkOrReparsePoint(info) {
			return fmt.Errorf("refusing rollback across symlink/reparse point %s", cur)
		}
	}
	return nil
}

func isAuthorizedConcurrentUserChange(projectRoot, relSlash string, curExists bool, curSHA string, since time.Time, opts SnapshotRollbackOptions) bool {
	full := filepath.Join(projectRoot, filepath.FromSlash(relSlash))
	if rec, ok := lookupHostUserEdit(full, since); ok {
		if rec.Deleted && !curExists {
			return true
		}
		if !rec.Deleted && curExists && strings.EqualFold(rec.SHA256, curSHA) {
			return true
		}
	}
	if len(opts.ConcurrentUserEdits) > 0 {
		if want, ok := opts.ConcurrentUserEdits[relSlash]; ok {
			if strings.EqualFold(want, "DELETED") && !curExists {
				return true
			}
			if curExists && strings.EqualFold(want, curSHA) {
				return true
			}
		}
	}
	return false
}

// ReconcileAndRollbackSnapshot compares the post-execution workspace state against before,
// preserves verified concurrent host user edits, refuses to traverse symlinks/reparse points,
// restores any unauthorized file/directory mutations with mode preservation, cryptographically
// re-verifies every restored SHA-256 and deletion on disk, and fails closed with OutcomeUnknown
// ([RECOVERY_HALT:UNKNOWN_OUTCOME]) whenever coverage is incomplete or restoration cannot be proven.
func ReconcileAndRollbackSnapshot(projectRoot string, before WorkspaceSnapshot, opts SnapshotRollbackOptions) (SnapshotRollbackReport, error) {
	snapOpts := opts.SnapshotOptions.normalized()
	after := CaptureWorkspaceSnapshot(projectRoot, snapOpts)
	report := SnapshotRollbackReport{
		BeforeCoverage: before.Coverage,
		AfterCoverage:  after.Coverage,
		Outcome:        capabilities.OutcomeNoEffect,
		VerifiedClean:  true,
	}

	var unauthorizedModifiedOrDeleted []string
	var unauthorizedCreated []string
	var unauthorizedCreatedDirs []string
	var missingDirs []string

	for rel, origDir := range before.Dirs {
		if _, exists := after.Dirs[rel]; !exists {
			missingDirs = append(missingDirs, origDir.RelPath)
		}
	}
	sort.Strings(missingDirs)

	isUnverifiedConcurrentOrigin := func(rel string) bool {
		if opts.KernelReadOnlyEnforced {
			return true
		}
		if opts.ObservedAgentSideEffects != nil && !opts.ObservedAgentSideEffects[rel] {
			return true
		}
		return false
	}

	for rel, orig := range before.Files {
		cur, exists := after.Files[rel]
		if !exists || cur.SHA256 != orig.SHA256 || cur.Mode.Perm() != orig.Mode.Perm() {
			if isAuthorizedConcurrentUserChange(before.ProjectRoot, rel, exists, cur.SHA256, before.CapturedAt, opts) {
				report.PreservedConcurrentEdits = append(report.PreservedConcurrentEdits, rel)
				continue
			}
			if isUnverifiedConcurrentOrigin(rel) {
				report.RefusedUnverifiedOverwrite = append(report.RefusedUnverifiedOverwrite, rel)
				continue
			}
			unauthorizedModifiedOrDeleted = append(unauthorizedModifiedOrDeleted, rel)
		}
	}
	for rel, cur := range after.Files {
		if _, existed := before.Files[rel]; !existed {
			if isAuthorizedConcurrentUserChange(before.ProjectRoot, rel, true, cur.SHA256, before.CapturedAt, opts) {
				report.PreservedConcurrentEdits = append(report.PreservedConcurrentEdits, rel)
				continue
			}
			if isUnverifiedConcurrentOrigin(rel) {
				report.RefusedUnverifiedOverwrite = append(report.RefusedUnverifiedOverwrite, rel)
				continue
			}
			unauthorizedCreated = append(unauthorizedCreated, rel)
		}
	}
	for rel := range after.Dirs {
		if _, existed := before.Dirs[rel]; !existed {
			hasPreservedChild := false
			prefix := rel + "/"
			for _, p := range append(append([]string(nil), report.PreservedConcurrentEdits...), report.RefusedUnverifiedOverwrite...) {
				if strings.HasPrefix(p, prefix) {
					hasPreservedChild = true
					break
				}
			}
			if !hasPreservedChild && !opts.KernelReadOnlyEnforced {
				unauthorizedCreatedDirs = append(unauthorizedCreatedDirs, rel)
			}
		}
	}

	sort.Strings(report.PreservedConcurrentEdits)
	sort.Strings(report.RefusedUnverifiedOverwrite)
	sort.Strings(unauthorizedModifiedOrDeleted)
	sort.Strings(unauthorizedCreated)
	// Remove deepest created directories first.
	sort.Slice(unauthorizedCreatedDirs, func(i, j int) bool {
		return len(unauthorizedCreatedDirs[i]) > len(unauthorizedCreatedDirs[j])
	})

	report.UnauthorizedChanges = append(report.UnauthorizedChanges, unauthorizedModifiedOrDeleted...)
	report.UnauthorizedChanges = append(report.UnauthorizedChanges, unauthorizedCreated...)
	sort.Strings(report.UnauthorizedChanges)

	for _, rel := range missingDirs {
		origDir := before.Dirs[rel]
		full := filepath.Join(before.ProjectRoot, filepath.FromSlash(rel))
		if err := verifyNoReparseOrLinkOnChain(before.ProjectRoot, full, snapOpts.FSOps); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("dir path integrity failed for %s: %v", rel, err))
			continue
		}
		if err := snapOpts.FSOps.MkdirAll(full, origDir.Mode.Perm()); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("mkdir %s failed: %v", rel, err))
			continue
		}
		_ = snapOpts.FSOps.Chmod(full, origDir.Mode.Perm())
	}

	for _, rel := range unauthorizedModifiedOrDeleted {
		orig := before.Files[rel]
		full := filepath.Join(before.ProjectRoot, filepath.FromSlash(rel))
		if err := verifyNoReparseOrLinkOnChain(before.ProjectRoot, full, snapOpts.FSOps); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("path integrity failed for %s: %v", rel, err))
			continue
		}
		parentDir := filepath.Dir(full)
		if err := snapOpts.FSOps.MkdirAll(parentDir, 0755); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("mkdir parent for %s failed: %v", rel, err))
			continue
		}
		if curInfo, lerr := snapOpts.FSOps.Lstat(full); lerr == nil && curInfo.IsDir() {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("cannot restore regular file %s over directory replacement", rel))
			continue
		}
		// Ensure writable bit on Windows if target was marked read-only before overwrite.
		_ = snapOpts.FSOps.Chmod(full, 0666)
		perm := orig.Mode.Perm()
		if perm == 0 {
			perm = 0644
		}
		if err := snapOpts.FSOps.WriteFile(full, orig.Bytes, perm); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("write restore for %s failed: %v", rel, err))
			continue
		}
		if err := snapOpts.FSOps.Chmod(full, perm); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("chmod restore for %s failed: %v", rel, err))
			continue
		}
		postInfo, postStatErr := snapOpts.FSOps.Lstat(full)
		if postStatErr != nil || isFileInfoLinkOrReparsePoint(postInfo) || !postInfo.Mode().IsRegular() {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("post-restore lstat verification failed for %s: %v", rel, postStatErr))
			continue
		}
		postBytes, postReadErr := snapOpts.FSOps.ReadFile(full)
		if postReadErr != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("post-restore readback failed for %s: %v", rel, postReadErr))
			continue
		}
		if gotSHA := computeSnapshotBytesSHA256(postBytes); gotSHA != orig.SHA256 {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("post-restore SHA256 mismatch for %s: got %s want %s", rel, gotSHA, orig.SHA256))
			continue
		}
		report.RestoredPaths = append(report.RestoredPaths, rel)
	}

	for _, rel := range unauthorizedCreated {
		full := filepath.Join(before.ProjectRoot, filepath.FromSlash(rel))
		if err := verifyNoReparseOrLinkOnChain(before.ProjectRoot, full, snapOpts.FSOps); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("delete path integrity failed for %s: %v", rel, err))
			continue
		}
		_ = snapOpts.FSOps.Chmod(full, 0666)
		if err := snapOpts.FSOps.Remove(full); err != nil && !os.IsNotExist(err) {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("remove unauthorized file %s failed: %v", rel, err))
			continue
		}
		if _, postErr := snapOpts.FSOps.Lstat(full); !os.IsNotExist(postErr) {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("post-remove verification failed for %s: still exists or stat error=%v", rel, postErr))
			continue
		}
		report.RestoredPaths = append(report.RestoredPaths, rel)
	}

	for _, rel := range unauthorizedCreatedDirs {
		full := filepath.Join(before.ProjectRoot, filepath.FromSlash(rel))
		if err := verifyNoReparseOrLinkOnChain(before.ProjectRoot, full, snapOpts.FSOps); err != nil {
			report.RollbackErrors = append(report.RollbackErrors, fmt.Sprintf("rmdir path integrity failed for %s: %v", rel, err))
			continue
		}
		_ = snapOpts.FSOps.Remove(full)
	}

	sort.Strings(report.RestoredPaths)

	if !before.Coverage.Complete || !after.Coverage.Complete {
		report.VerifiedClean = false
		report.Outcome = capabilities.OutcomeUnknown
		return report, fmt.Errorf("[RECOVERY_HALT:UNKNOWN_OUTCOME] workspace snapshot coverage is incomplete (before=%s, after=%s, skipped_oversize=%d/%d, over_cap=%d/%d, symlinks=%d/%d, walk_errors=%d/%d); full workspace integrity cannot be cryptographically proven",
			before.Coverage.Status, after.Coverage.Status,
			len(before.Coverage.SkippedOversize), len(after.Coverage.SkippedOversize),
			before.Coverage.SkippedOverCapCount, after.Coverage.SkippedOverCapCount,
			len(before.Coverage.SkippedSymlinks), len(after.Coverage.SkippedSymlinks),
			len(before.Coverage.WalkErrors), len(after.Coverage.WalkErrors))
	}

	if len(report.RollbackErrors) > 0 {
		report.VerifiedClean = false
		report.Outcome = capabilities.OutcomeUnknown
		return report, fmt.Errorf("[RECOVERY_HALT:UNKNOWN_OUTCOME] unauthorized workspace mutation detected (%v) and verified rollback failed: %s",
			report.UnauthorizedChanges, strings.Join(report.RollbackErrors, "; "))
	}

	if len(report.RefusedUnverifiedOverwrite) > 0 {
		report.VerifiedClean = false
		report.Outcome = capabilities.OutcomeUnknown
		return report, fmt.Errorf("[RECOVERY_HALT:UNKNOWN_OUTCOME] concurrent workspace modification of unverified origin detected (%v); refusing to overwrite unverified concurrent changes",
			report.RefusedUnverifiedOverwrite)
	}

	if len(report.UnauthorizedChanges) > 0 {
		report.VerifiedClean = true
		report.Outcome = capabilities.OutcomeNoEffect
		return report, fmt.Errorf("[PROJECT_WRITE_PROHIBITED_SIDE_EFFECT] unauthorized project file mutation detected (%v) while project_write is disabled; pre-images were restored and SHA-256 verified",
			report.UnauthorizedChanges)
	}

	return report, nil
}
