package experiments

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"ttgide/internal/capabilities"
)

var sourceFiles = []string{"go.mod", "impl.go"}

const harnessName = "phase3c_oracle_test.go"
const dataName = "phase3c_oracle_data.json"
const resultName = "phase3c_oracle_result.json"

func sourceManifest(root string, targets ...string) (Manifest, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return Manifest{}, err
	}
	root = filepath.Clean(abs)
	if err := capabilities.ValidateLocalStoragePath(root); err != nil {
		return Manifest{}, err
	}
	if len(targets) == 0 {
		targets = []string{"impl.go"}
	}
	files := append([]string{"go.mod"}, targets...)
	m := Manifest{Files: []FileHash{}}
	allowed := map[string]bool{"go.mod": true, "impl.go": true, harnessName: true, dataName: true, resultName: true, ".git": true}
	for _, file := range targets {
		if !filepath.IsLocal(file) || filepath.ToSlash(filepath.Clean(file)) != file {
			return m, fmt.Errorf("invalid declared source path %s", file)
		}
		allowed[file] = true
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("source symlink rejected")
		}
		if err := capabilities.ValidateLocalStoragePath(path); err != nil {
			return fmt.Errorf("invalid workspace path %s: %w", rel, err)
		}
		if rel == ".git" && d.IsDir() {
			return filepath.SkipDir
		}
		if !d.IsDir() && (rel == "ai_traffic.log" || strings.HasPrefix(rel, "ai_traffic.log.") || rel == "out.log") {
			return nil
		}
		if strings.HasPrefix(rel, ".ttgide/") {
			// Declared application database/sidecars/runtime dirs, not candidate source.
			if d.IsDir() && (rel == ".ttgide/assistant" || rel == ".ttgide/operations" || rel == ".ttgide/skills" || rel == ".ttgide/memory" || rel == ".ttgide/sessions" || rel == ".ttgide/experiments" || rel == ".ttgide/knowledge" || rel == ".ttgide/cache" || rel == ".ttgide/tmp") {
				return filepath.SkipDir
			}
			if !d.IsDir() && (rel == ".ttgide/ttgide.db" || rel == ".ttgide/ttgide.db-wal" || rel == ".ttgide/ttgide.db-shm") {
				info, err := d.Info()
				if err != nil || !info.Mode().IsRegular() {
					return fmt.Errorf("irregular runtime database")
				}
				return nil
			}
			if rel == ".ttgide/checkpoints" && d.IsDir() {
				return nil
			}
			if strings.HasPrefix(rel, ".ttgide/checkpoints/cp_") && !d.IsDir() && strings.HasSuffix(rel, ".json") {
				return nil
			}
			if d.IsDir() {
				if rel == ".ttgide/operation_target_locks" || rel == ".ttgide/command-output" {
					return nil
				}
				return fmt.Errorf("unexpected runtime directory: %s", rel)
			}
			if strings.HasPrefix(rel, ".ttgide/operation_target_locks/") && strings.HasSuffix(rel, ".lock") {
				return nil
			}
			if strings.HasPrefix(rel, ".ttgide/command-output/") && strings.HasSuffix(rel, ".log") {
				return nil
			}
			return fmt.Errorf("unexpected runtime file")
		}
		if d.IsDir() {
			if rel == ".ttgide" {
				return nil
			}
			return fmt.Errorf("unexpected source directory")
		}
		if !allowed[rel] {
			return fmt.Errorf("unexpected/untracked source input %s", rel)
		}
		return nil
	})
	if err != nil {
		return m, err
	}
	for _, rel := range files {
		path := filepath.Join(root, rel)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return m, fmt.Errorf("missing/irregular declared source %s", rel)
		}
		hash, err := digestFile(path)
		if err != nil {
			return m, err
		}
		m.Files = append(m.Files, FileHash{rel, hash})
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	m.Fingerprint = capabilities.ExecutionDigest(m.Files)
	return m, nil
}
func (m *Manager) verifyOracleFiles(exp Experiment, root string) error {
	for rel, want := range exp.Oracle.HarnessHashes {
		got, err := digestFile(filepath.Join(root, rel))
		if err != nil || got != want {
			return fmt.Errorf("ORACLE_INTEGRITY_MISMATCH: %s", rel)
		}
	}
	return nil
}
func (m *Manager) installOracle(exp Experiment, root string) error {
	for rel, want := range exp.Oracle.HarnessHashes {
		path := filepath.Join(root, rel)
		if _, err := os.Lstat(path); err == nil {
			got, err := digestFile(path)
			if err != nil || got != want {
				return fmt.Errorf("candidate changed immutable oracle")
			}
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		b, err := os.ReadFile(filepath.Join(m.root, exp.ID, "oracle", rel))
		if err != nil {
			return err
		}
		if err = os.WriteFile(path, b, 0600); err != nil {
			return err
		}
	}
	return m.verifyOracleFiles(exp, root)
}
func (m *Manager) verifyParent(ctx context.Context, exp Experiment) error {
	if _, err := m.pinBaseline(ctx, exp); err != nil {
		return err
	}
	current, err := sourceManifest(exp.Baseline.Root, exp.TargetFiles...)
	if err != nil {
		return err
	}
	if current.Fingerprint != exp.ParentSource.Fingerprint {
		return fmt.Errorf("PARENT_SOURCE_CHANGED")
	}
	return nil
}
