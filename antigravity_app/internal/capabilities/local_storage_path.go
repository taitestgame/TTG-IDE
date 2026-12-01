package capabilities

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	unexpandedWindowsVariable = regexp.MustCompile(`%[A-Za-z_][A-Za-z0-9_]*%`)
	containedRetentionMu      sync.Mutex
)

// ValidateLocalStoragePath checks an explicit storage path without creating,
// moving or deleting data. Existing links (including Windows junction aliases)
// are rejected rather than silently redirecting a workspace's private state.
func ValidateLocalStoragePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || unexpandedWindowsVariable.MatchString(path) {
		return fmt.Errorf("storage path must be absolute, normalized and expanded")
	}
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("storage path link rejected")
		}
		if err == nil {
			linked, e := storageReparsePoint(p)
			if e != nil {
				return e
			}
			if linked {
				return fmt.Errorf("storage reparse point rejected")
			}
		}
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("storage path inspection failed: %w", err)
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	want := path
	if runtime.GOOS == "windows" {
		want = strings.ToLower(want)
	}
	if CanonicalFileTarget(path) != want {
		return fmt.Errorf("storage path alias/junction rejected")
	}
	return nil
}

// EnsureContainedDirectory validates rootDir with ValidateLocalStoragePath and walks/creates
// each path segment of relSubpath one level at a time using os.Mkdir (never blind MkdirAll),
// rejecting symlinks, Windows junctions/reparse points, and containment escapes BEFORE creating
// any child directory.
func EnsureContainedDirectory(rootDir string, relSegments ...string) (string, error) {
	rootClean := strings.TrimSpace(rootDir)
	if rootClean == "" {
		return "", fmt.Errorf("contained storage root is empty")
	}
	absRoot, err := filepath.Abs(rootClean)
	if err != nil {
		return "", fmt.Errorf("invalid contained storage root: %w", err)
	}
	absRoot = filepath.Clean(absRoot)
	if err := ValidateLocalStoragePath(absRoot); err != nil {
		return "", fmt.Errorf("contained storage root rejected: %w", err)
	}
	rootInfo, err := os.Lstat(absRoot)
	if err != nil {
		return "", fmt.Errorf("contained storage root unavailable: %w", err)
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("contained storage root must be a real directory")
	}
	if rp, rpErr := storageReparsePoint(absRoot); rpErr != nil || rp {
		return "", fmt.Errorf("contained storage root reparse point rejected")
	}

	cur := absRoot
	for _, rawSeg := range relSegments {
		seg := strings.TrimSpace(rawSeg)
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `/\:*?"<>|`) {
			return "", fmt.Errorf("invalid contained storage path segment %q", rawSeg)
		}
		next := filepath.Join(cur, seg)
		// Validate target path BEFORE attempting creation (rejects existing symlink/junction/reparse).
		if err := ValidateLocalStoragePath(next); err != nil {
			return "", fmt.Errorf("contained directory segment %q rejected: %w", seg, err)
		}
		info, statErr := os.Lstat(next)
		if statErr == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("contained directory segment %q is not a real directory", seg)
			}
			if rp, rpErr := storageReparsePoint(next); rpErr != nil || rp {
				return "", fmt.Errorf("contained directory segment %q is a reparse point", seg)
			}
		} else if os.IsNotExist(statErr) {
			if mkErr := os.Mkdir(next, 0700); mkErr != nil && !os.IsExist(mkErr) {
				return "", fmt.Errorf("create contained directory %q: %w", seg, mkErr)
			}
			// Re-verify after creation against TOCTOU symlink/junction races.
			if err := ValidateLocalStoragePath(next); err != nil {
				return "", fmt.Errorf("post-create validation rejected %q: %w", seg, err)
			}
			postInfo, postErr := os.Lstat(next)
			if postErr != nil || !postInfo.IsDir() || postInfo.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("post-create stat rejected %q", seg)
			}
			if rp, rpErr := storageReparsePoint(next); rpErr != nil || rp {
				return "", fmt.Errorf("post-create reparse point rejected %q", seg)
			}
		} else {
			return "", fmt.Errorf("inspect contained directory %q: %w", seg, statErr)
		}
		rel, rErr := filepath.Rel(absRoot, next)
		if rErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return "", fmt.Errorf("contained directory escaped root")
		}
		cur = next
	}
	return cur, nil
}

// WriteContainedAtomicFile persists bounded payload bytes inside rootDir/<relSegments...>
// using O_WRONLY|O_CREATE|O_EXCL with a fresh cryptographic nonce filename so existing files,
// symlinks, junctions, and pre-planted hardlinks can NEVER be overwritten or followed.
// Post-write validation re-verifies containment and hardlink count == 1 (TOCTOU defense).
func WriteContainedAtomicFile(rootDir string, relSegments []string, prefix, ext string, payload []byte, maxBytes int) (finalPath string, written int, shaHex string, err error) {
	if len(payload) == 0 {
		return "", 0, "", fmt.Errorf("empty payload")
	}
	if maxBytes > 0 && len(payload) > maxBytes {
		payload = payload[:maxBytes]
	}
	dir, err := EnsureContainedDirectory(rootDir, relSegments...)
	if err != nil {
		return "", 0, "", err
	}
	sum := sha256.Sum256(payload)
	shaHex = hex.EncodeToString(sum[:])

	var nonceBytes [8]byte
	if _, rErr := rand.Read(nonceBytes[:]); rErr != nil {
		return "", 0, "", fmt.Errorf("nonce generation failed: %w", rErr)
	}
	nonceHex := hex.EncodeToString(nonceBytes[:])
	safePrefix := strings.TrimSpace(prefix)
	if safePrefix == "" || strings.ContainsAny(safePrefix, `/\:*?"<>|.`) {
		safePrefix = "artifact"
	}
	if !strings.HasPrefix(ext, ".") || strings.ContainsAny(ext, `/\:*?"<>|`) {
		ext = ".txt"
	}
	name := fmt.Sprintf("%s_%s_%s%s", safePrefix, shaHex[:12], nonceHex, ext)
	fullPath := filepath.Join(dir, name)
	if err := ValidateLocalStoragePath(fullPath); err != nil {
		return "", 0, "", fmt.Errorf("atomic artifact target rejected: %w", err)
	}

	// O_CREATE|O_EXCL atomically refuses to follow a symlink or overwrite a pre-existing hardlink.
	f, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", 0, "", fmt.Errorf("atomic artifact create failed: %w", err)
	}
	n, wErr := f.Write(payload)
	syncErr := f.Sync()
	closeErr := f.Close()
	if wErr != nil || syncErr != nil || closeErr != nil || n != len(payload) {
		_ = os.Remove(fullPath)
		if wErr != nil {
			return "", 0, "", wErr
		}
		if syncErr != nil {
			return "", 0, "", syncErr
		}
		if closeErr != nil {
			return "", 0, "", closeErr
		}
		return "", 0, "", fmt.Errorf("short artifact write")
	}

	// Post-write TOCTOU, reparse-point, and hardlink check (nlink MUST equal 1).
	if vErr := ValidateLocalStoragePath(fullPath); vErr != nil {
		_ = os.Remove(fullPath)
		return "", 0, "", fmt.Errorf("post-write storage boundary rejected: %w", vErr)
	}
	if nlink, lErr := storageFileHardlinkCount(fullPath); lErr != nil || nlink != 1 {
		_ = os.Remove(fullPath)
		return "", 0, "", fmt.Errorf("hardlink count anomaly rejected (nlink=%d, err=%v)", nlink, lErr)
	}
	return fullPath, n, shaHex, nil
}

// PruneContainedFiles enforces bounded retention inside a validated contained directory
// under a mutex, touching only regular non-reparse, single-link files matching prefix.
func PruneContainedFiles(dir, prefix string, maxKeep int) {
	if maxKeep <= 0 || strings.TrimSpace(dir) == "" {
		return
	}
	containedRetentionMu.Lock()
	defer containedRetentionMu.Unlock()

	if err := ValidateLocalStoragePath(dir); err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= maxKeep {
		return
	}
	type item struct {
		path string
		mod  time.Time
	}
	var list []item
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		linfo, lErr := os.Lstat(p)
		if lErr != nil || !linfo.Mode().IsRegular() || linfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if rp, rpErr := storageReparsePoint(p); rpErr != nil || rp {
			continue
		}
		if nlink, nErr := storageFileHardlinkCount(p); nErr != nil || nlink != 1 {
			continue
		}
		list = append(list, item{path: p, mod: linfo.ModTime()})
	}
	if len(list) <= maxKeep {
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mod.After(list[j].mod) })
	for idx := maxKeep; idx < len(list); idx++ {
		_ = os.Remove(list[idx].path)
	}
}
