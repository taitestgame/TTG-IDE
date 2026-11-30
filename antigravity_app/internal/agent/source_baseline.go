package agent

import (
	"context"
	"fmt"
	"strings"
	"ttgide/internal/capabilities"
)

// ReviewedBaseline is host-pinned and immutable. A dirty workspace snapshot is
// deliberately not created here: that needs an explicit reviewed secret-safe
// file allowlist and a disposable repository, never a commit in the user's tree.
type ReviewedBaseline struct{ root, commit, tree, fingerprint string }
type reviewedBaselineKey struct{}

func (b *ReviewedBaseline) Fingerprint() string {
	if b == nil {
		return ""
	}
	return b.fingerprint
}

type BaselineReference struct {
	Root        string `json:"root"`
	Commit      string `json:"commit"`
	Tree        string `json:"tree"`
	Fingerprint string `json:"fingerprint"`
}

func (b *ReviewedBaseline) Reference() BaselineReference {
	if b == nil {
		return BaselineReference{}
	}
	return BaselineReference{b.root, b.commit, b.tree, b.fingerprint}
}

type ReviewedWorktree struct {
	value    *subagentWorktree
	baseline *ReviewedBaseline
}

func (w *ReviewedWorktree) Root() string {
	if w == nil || w.value == nil {
		return ""
	}
	return w.value.Path
}
func (w *ReviewedWorktree) Diff(ctx context.Context) (string, error) {
	if err := w.Validate(ctx); err != nil {
		return "", err
	}
	result, err := runSubagentGit(ctx, w.Root(), "diff", "--no-ext-diff", "--no-textconv", w.baseline.commit, "--", ".")
	if err != nil || result.code != 0 {
		return "", fmt.Errorf("worktree diff unavailable")
	}
	return result.stdout, nil
}
func (b *ReviewedBaseline) CreateWorktree(ctx context.Context, id string) (*ReviewedWorktree, error) {
	if b == nil {
		return nil, fmt.Errorf("REVIEWED_BASELINE_REQUIRED")
	}
	ctx = WithReviewedBaseline(ctx, b)
	if _, err := RequireReviewedBaseline(ctx, b.root); err != nil {
		return nil, err
	}
	w, err := createSubagentWorktree(ctx, b.root, id)
	if err != nil {
		return nil, err
	}
	return &ReviewedWorktree{value: w, baseline: b}, nil
}
func (b *ReviewedBaseline) OpenWorktree(ctx context.Context, path string) (*ReviewedWorktree, error) {
	if b == nil || b.fingerprint == "" {
		return nil, fmt.Errorf("REVIEWED_BASELINE_REQUIRED")
	}
	w := &ReviewedWorktree{value: &subagentWorktree{Path: path, RepoRoot: b.root, BaseCommit: b.commit, SourceFingerprint: b.fingerprint, BaselinePolicy: "reviewed-clean-commit-v1"}, baseline: b}
	if err := w.Validate(ctx); err != nil {
		return nil, err
	}
	return w, nil
}
func (w *ReviewedWorktree) Validate(ctx context.Context) error {
	if w == nil || w.baseline == nil || w.value == nil {
		return fmt.Errorf("invalid reviewed worktree")
	}
	root, e := runSubagentGit(ctx, w.Root(), "rev-parse", "--show-toplevel")
	if e != nil || root.code != 0 || capabilities.CanonicalFileTarget(root.stdout) != capabilities.CanonicalFileTarget(w.Root()) || capabilities.CanonicalFileTarget(w.Root()) == capabilities.CanonicalFileTarget(w.baseline.root) {
		return fmt.Errorf("WORKTREE_ROOT_MISMATCH")
	}
	head, e := runSubagentGit(ctx, w.Root(), "rev-parse", "HEAD")
	if e != nil || head.code != 0 || head.stdout != w.baseline.commit {
		return fmt.Errorf("WORKTREE_BASELINE_MISMATCH")
	}
	common, e := runSubagentGit(ctx, w.Root(), "rev-parse", "--path-format=absolute", "--git-common-dir")
	if e != nil || common.code != 0 {
		return fmt.Errorf("worktree ownership unavailable")
	}
	parent, e := runSubagentGit(ctx, w.baseline.root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if e != nil || parent.code != 0 || common.stdout != parent.stdout {
		return fmt.Errorf("WORKTREE_OWNER_MISMATCH")
	}
	return nil
}

func PinReviewedBaseline(ctx context.Context, workspace, commit string) (*ReviewedBaseline, error) {
	if len(commit) != 40 && len(commit) != 64 {
		return nil, fmt.Errorf("explicit full reviewed commit required")
	}
	for _, c := range commit {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return nil, fmt.Errorf("invalid reviewed commit")
		}
	}
	root, e := runSubagentGit(ctx, workspace, "rev-parse", "--show-toplevel")
	if e != nil || root.code != 0 {
		return nil, fmt.Errorf("baseline repository unavailable")
	}
	if err := requireCleanSource(ctx, root.stdout); err != nil {
		return nil, err
	}
	head, e := runSubagentGit(ctx, root.stdout, "rev-parse", "HEAD")
	if e != nil || head.code != 0 || head.stdout != commit {
		return nil, fmt.Errorf("reviewed commit does not match current clean HEAD")
	}
	tree, e := runSubagentGit(ctx, root.stdout, "rev-parse", commit+"^{tree}")
	if e != nil || tree.code != 0 {
		return nil, fmt.Errorf("reviewed tree unavailable")
	}
	return &ReviewedBaseline{root: root.stdout, commit: commit, tree: tree.stdout, fingerprint: capabilities.ExecutionDigest([]string{"reviewed-clean-commit-v1", commit, tree.stdout})}, nil
}
func WithReviewedBaseline(ctx context.Context, b *ReviewedBaseline) context.Context {
	return context.WithValue(ctx, reviewedBaselineKey{}, b)
}
func requireCleanSource(ctx context.Context, root string) error {
	status, e := runSubagentGit(ctx, root, "-c", "core.fsmonitor=false", "status", "--porcelain=v1", "--untracked-files=all")
	if e != nil || status.code != 0 {
		return fmt.Errorf("BASELINE_UNAVAILABLE: source status cannot be verified")
	}
	if strings.TrimSpace(status.stdout) != "" {
		return fmt.Errorf("DIRTY_BASELINE_BLOCKED: worktree would omit dirty/untracked source; pin a reviewed clean commit or an explicitly authorized disposable snapshot")
	}
	return nil
}
func RequireReviewedBaseline(ctx context.Context, workspace string) (*ReviewedBaseline, error) {
	b, ok := ctx.Value(reviewedBaselineKey{}).(*ReviewedBaseline)
	if !ok || b == nil || b.fingerprint == "" {
		return nil, fmt.Errorf("REVIEWED_BASELINE_REQUIRED")
	}
	current, err := PinReviewedBaseline(ctx, workspace, b.commit)
	if err != nil {
		return nil, err
	}
	if current.root != b.root || current.fingerprint != b.fingerprint {
		return nil, fmt.Errorf("STALE_BASELINE")
	}
	return b, nil
}
