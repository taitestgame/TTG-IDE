package experiments

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"ttgide/internal/capabilities"
)

// InspectWorkspaceIdentity validates inputs first. Runtime database contents
// are never read: file-set identity is distinct from source-content identity.
type WorkspaceIdentity struct {
	Source             Manifest `json:"source"`
	Files              []string `json:"files"`
	RuntimeFiles       []string `json:"runtime_files"`
	FileSetFingerprint string   `json:"file_set_fingerprint"`
}

func InspectWorkspaceIdentity(root string, targets ...string) (WorkspaceIdentity, error) {
	m, err := sourceManifest(root, targets...)
	w := WorkspaceIdentity{Source: m, Files: []string{}, RuntimeFiles: []string{}}
	if err != nil {
		return w, err
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(root, path)
		if e != nil {
			return e
		}
		rel = filepath.ToSlash(rel)
		if rel == ".git" && d.IsDir() {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		w.Files = append(w.Files, rel)
		if strings.HasPrefix(rel, ".ttgide/") {
			w.RuntimeFiles = append(w.RuntimeFiles, rel)
		}
		return nil
	})
	sort.Strings(w.Files)
	sort.Strings(w.RuntimeFiles)
	w.FileSetFingerprint = capabilities.ExecutionDigest(w.Files)
	return w, err
}

type WorkspaceIdentityComparison struct {
	SourceUnchanged              bool `json:"SOURCE_UNCHANGED"`
	WorkspaceFileSetUnchanged    bool `json:"WORKSPACE_FILESET_UNCHANGED"`
	ExpectedRuntimeArtifactsOnly bool `json:"EXPECTED_RUNTIME_ARTIFACTS_ONLY"`
}

func CompareWorkspaceIdentity(before, after WorkspaceIdentity) WorkspaceIdentityComparison {
	c := WorkspaceIdentityComparison{SourceUnchanged: before.Source.Fingerprint == after.Source.Fingerprint, WorkspaceFileSetUnchanged: before.FileSetFingerprint == after.FileSetFingerprint}
	runtime := map[string]bool{}
	for _, p := range append(append([]string{}, before.RuntimeFiles...), after.RuntimeFiles...) {
		runtime[p] = true
	}
	old := map[string]bool{}
	next := map[string]bool{}
	for _, p := range before.Files {
		old[p] = true
	}
	for _, p := range after.Files {
		next[p] = true
	}
	allowed := true
	for p := range old {
		if !next[p] && !runtime[p] {
			allowed = false
		}
	}
	for p := range next {
		if !old[p] && !runtime[p] {
			allowed = false
		}
	}
	c.ExpectedRuntimeArtifactsOnly = c.SourceUnchanged && !c.WorkspaceFileSetUnchanged && allowed
	return c
}
