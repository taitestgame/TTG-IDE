package impact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	fsTools "ttgide/internal/capabilities/tools/fs"
)

const MaxFiles = 600
const MaxBytes = 16 << 20
const MaxFileBytes = 512 << 10
const maxIndexNodes = 8000
const maxIndexEdges = 20000

type sourceFile struct {
	path                  string
	data                  []byte
	moduleDir, modulePath string
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func canonical(root string) (string, error) {
	p, e := filepath.Abs(root)
	if e != nil {
		return "", e
	}
	return filepath.EvalSymlinks(p)
}
func readBounded(path string) ([]byte, string, bool, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, "", false, e
	}
	defer f.Close()
	before, e := f.Stat()
	if e != nil {
		return nil, "", false, e
	}
	if !before.Mode().IsRegular() {
		return nil, "", false, fmt.Errorf("not a regular file")
	}
	b, e := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if e != nil {
		return nil, "", false, e
	}
	if len(b) > MaxFileBytes {
		return nil, "", false, fmt.Errorf("file exceeds %d bytes", MaxFileBytes)
	}
	after, e := f.Stat()
	if e != nil {
		return nil, "", false, e
	}
	stamp := func(info os.FileInfo) string { return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano()) }
	changed := stamp(before) != stamp(after) || int64(len(b)) != after.Size()
	return b, stamp(after), changed, nil
}

// scan revalidates every path using the same workspace primitive as file tools.
// Links/reparse directories are not traversed. Only current-platform build files
// are analyzed. No go list/go generate/project process is executed.
func scan(ctx context.Context, root string) ([]sourceFile, Snapshot, []string, error) {
	s := Snapshot{Mode: "DISK_SNAPSHOT", AnalyzedAt: time.Now().UTC(), Complete: true, Versions: map[string]string{}, Metadata: map[string]string{}}
	files := []sourceFile{}
	warnings := []string{}
	mods := map[string]string{}
	bc := build.Default
	if os.Getenv("CGO_ENABLED") == "0" {
		bc.CgoEnabled = false
	}
	visited := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		visited++
		if visited > 12000 {
			s.Complete = false
			return fs.SkipAll
		}
		if walkErr != nil {
			s.Complete = false
			if len(warnings) < 40 {
				warnings = append(warnings, "UNREADABLE_PATH: "+path)
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != root {
				switch d.Name() {
				case ".git", ".ttgide", "node_modules", "vendor", "build", "dist", "results", "testdata":
					return fs.SkipDir
				}
			}
			resolved, e := fsTools.ResolvePath(root, path)
			if e != nil || !samePath(resolved, path) {
				s.Complete = false
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			s.Complete = false
			if len(warnings) < 40 {
				warnings = append(warnings, "SYMLINK_SKIPPED: "+path)
			}
			return nil
		}
		if d.Name() != "go.mod" && !strings.HasSuffix(path, ".go") {
			return nil
		}
		if len(s.Versions) >= MaxFiles || s.Bytes >= MaxBytes {
			s.Complete = false
			return fs.SkipAll
		}
		resolved, e := fsTools.ResolvePath(root, path)
		if e != nil || !samePath(resolved, path) {
			s.Complete = false
			return nil
		}
		b, stamp, changed, e := readBounded(path)
		if e != nil {
			s.Complete = false
			if len(warnings) < 40 {
				warnings = append(warnings, "READ_LIMIT: "+path+": "+e.Error())
			}
			return nil
		}
		if again, e := fsTools.ResolvePath(root, path); e != nil || !samePath(again, path) {
			s.Complete = false
			return nil
		}
		if s.Bytes+int64(len(b)) > MaxBytes {
			s.Complete = false
			return fs.SkipAll
		}
		s.Bytes += int64(len(b))
		s.Versions[path] = digest(b)
		s.Metadata[path] = stamp
		if changed {
			s.Stale = true
		}
		if d.Name() == "go.mod" {
			for _, line := range strings.Split(string(b), "\n") {
				v := strings.Fields(line)
				if len(v) >= 2 && v[0] == "module" {
					mods[filepath.Dir(path)] = strings.Trim(v[1], "\"")
					break
				}
			}
			return nil
		}
		matched, e := bc.MatchFile(filepath.Dir(path), d.Name())
		if e != nil {
			s.Complete = false
		}
		if !matched {
			return nil
		}
		files = append(files, sourceFile{path: path, data: b})
		return nil
	})
	if err != nil {
		return nil, s, warnings, err
	}
	for i := range files {
		for dir := filepath.Dir(files[i].path); ; dir = filepath.Dir(dir) {
			if m, ok := mods[dir]; ok {
				files[i].moduleDir, files[i].modulePath = dir, m
				break
			}
			if samePath(dir, root) || filepath.Dir(dir) == dir {
				break
			}
		}
		if files[i].moduleDir == "" {
			files[i].moduleDir, files[i].modulePath = root, "workspace.local"
		}
	}
	keys := make([]string, 0, len(s.Versions))
	for k := range s.Versions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		rel, _ := filepath.Rel(root, k)
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", filepath.ToSlash(rel), s.Versions[k], s.Metadata[k])
	}
	fmt.Fprintf(h, "complete=%v", s.Complete)
	s.ID = hex.EncodeToString(h.Sum(nil))
	s.Files = len(keys)
	if !s.Complete {
		warnings = append(warnings, "WORKSPACE_COVERAGE_INCOMPLETE: limits, unreadable paths, or links; missing edges are not proof of absence")
	}
	return files, s, warnings, nil
}
func samePath(a, b string) bool {
	if filepath.Separator == '\\' {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// ValidateSnapshot detects changes including additions and go.mod/build-file
// changes in the bounded scan. It does not claim a filesystem transaction.
func ValidateSnapshot(ctx context.Context, root string, s Snapshot) error {
	_, current, _, err := scan(ctx, root)
	if err != nil {
		return err
	}
	if current.ID != s.ID || current.Stale || s.Stale {
		return fmt.Errorf("STALE_SNAPSHOT: analyze again before running tests")
	}
	return nil
}
