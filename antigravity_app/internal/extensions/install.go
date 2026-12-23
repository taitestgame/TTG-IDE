// ============================================================================
// TỆP: internal/extensions/install.go
// MỤC ĐÍCH: Cài gói extension: clone git vào staging, kiểm tra manifest/server MCP rồi xuất bản.
// LIÊN KẾT: Install được extensions.Manager gọi; dùng readPackage, validateServer, runGit và logger.
// ============================================================================

package extensions

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ttgide/internal/logger"
)

const installTimeout = 3 * time.Minute

// Install fetches the manifest's repository at the pinned commit and returns
// the parsed package. No code from the package is executed: only mcp.json and
// skill directories are read, so an installed package is configuration.
// [Install] Tác dụng: Xử lý nghiệp vụ install | Gọi tới: manifest.Validate, os.MkdirAll, filepath.Dir, os.MkdirTemp, os.RemoveAll, context.WithTimeout, cancel, runGit, os.Stat, info.IsDir, readPackage, filepath.Rel, publishTree.
func Install(ctx context.Context, manifest Manifest, installRoot string) (*Package, error) {
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	target := filepath.Join(installRoot, manifest.Name)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return nil, fmt.Errorf("create install root: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), ".staging-"+manifest.Name+"-")
	if err != nil {
		return nil, fmt.Errorf("reserve staging directory: %w", err)
	}
	defer os.RemoveAll(staging)

	cloneCtx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()

	// Blobless clone, then fetch exactly the pinned commit. A plain clone would
	// download every branch history for a catalog of 900 entries.
	if out, err := runGit(cloneCtx, filepath.Dir(staging), "clone", "--filter=blob:none", "--no-checkout", manifest.Repo, staging); err != nil {
		return nil, fmt.Errorf("clone %s: %v: %s", manifest.Repo, err, truncateOutput(out))
	}
	if out, err := runGit(cloneCtx, staging, "fetch", "--depth=1", "origin", manifest.SHA); err != nil {
		return nil, fmt.Errorf("fetch pinned commit %s: %v: %s", manifest.SHA, err, truncateOutput(out))
	}
	if out, err := runGit(cloneCtx, staging, "checkout", "--detach", "FETCH_HEAD"); err != nil {
		return nil, fmt.Errorf("check out pinned commit: %v: %s", err, truncateOutput(out))
	}
	head, err := runGit(cloneCtx, staging, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("verify checked-out commit: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(head), manifest.SHA) {
		return nil, fmt.Errorf("checked-out commit %s does not match the pinned %s", strings.TrimSpace(head), manifest.SHA)
	}
	root := staging
	if manifest.Subdir != "" {
		root = filepath.Join(staging, filepath.FromSlash(manifest.Subdir))
		info, err := os.Stat(root)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("package %q subdir %q does not exist at the pinned commit", manifest.Name, manifest.Subdir)
		}
	}
	pkg, err := readPackage(root, manifest)
	if err != nil {
		return nil, err
	}
	// Record paths relative to staging so they can be re-rooted after the
	// rename; the staging path itself stops existing at that point.
	relRoot, err := filepath.Rel(staging, pkg.Root)
	if err != nil {
		return nil, fmt.Errorf("resolve package root: %w", err)
	}
	relSkills := make([]string, len(pkg.Skills))
	for i := range pkg.Skills {
		rel, err := filepath.Rel(staging, pkg.Skills[i])
		if err != nil {
			return nil, fmt.Errorf("resolve skill path: %w", err)
		}
		relSkills[i] = rel
	}
	if err := publishTree(staging, target); err != nil {
		return nil, err
	}
	pkg.Root = filepath.Join(target, relRoot)
	for i := range relSkills {
		pkg.Skills[i] = filepath.Join(target, relSkills[i])
	}
	return pkg, nil
}

// publishTree moves a fully prepared package tree into place without ever
// destroying a working install: the previous tree is moved aside first, and
// a failed swap restores it. A successful swap removes the backup.
// [publishTree] Tác dụng: Xử lý nghiệp vụ publish tree | Gọi tới: os.Lstat, UnixNano, os.Rename, os.RemoveAll, logger.Log.
func publishTree(staging, target string) error {
	backup := ""
	if _, err := os.Lstat(target); err == nil {
		backup = target + ".old-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		if err := os.Rename(target, backup); err != nil {
			return fmt.Errorf("move previous install aside: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if backup != "" {
			if restoreErr := os.Rename(backup, target); restoreErr != nil {
				return fmt.Errorf("publish install: %w (previous install left at %s: %v)", err, backup, restoreErr)
			}
		}
		return fmt.Errorf("publish install: %w", err)
	}
	if backup != "" {
		if err := os.RemoveAll(backup); err != nil {
			logger.Log("WARN", "Extensions", "cannot remove previous install backup "+backup+": "+err.Error())
		}
	}
	return nil
}

// readPackage reads the Agent Plugins v1 files. A package may ship mcp.json,
// skills/, or both; an empty package is refused so the UI cannot show a dead
// install.
// [readPackage] Tác dụng: Đọc dữ liệu package | Gọi tới: os.Lstat, IsRegular, info.Mode, os.ReadFile, json.Unmarshal, validateServer, os.IsNotExist, os.ReadDir, entry.IsDir, entry.Type.
func readPackage(root string, manifest Manifest) (*Package, error) {
	pkg := &Package{Manifest: manifest, Root: root}
	mcpPath := filepath.Join(root, "mcp.json")
	// mcp.json decides which command the MCP client will spawn, so a
	// symlinked or non-regular file is refused rather than followed.
	if info, lerr := os.Lstat(mcpPath); lerr == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("package %q: mcp.json must be a regular file, not a symlink", manifest.Name)
	}
	if data, err := os.ReadFile(mcpPath); err == nil {
		var cfg MCPConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("package %q: invalid mcp.json: %w", manifest.Name, err)
		}
		for i := range cfg.Servers {
			if err := validateServer(cfg.Servers[i]); err != nil {
				return nil, fmt.Errorf("package %q: %w", manifest.Name, err)
			}
		}
		pkg.MCP = &cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("package %q: read mcp.json: %w", manifest.Name, err)
	}
	skillsRoot := filepath.Join(root, "skills")
	if entries, err := os.ReadDir(skillsRoot); err == nil {
		for _, entry := range entries {
			// A symlinked skill directory or SKILL.md could point outside the
			// checked-out tree, so neither is accepted. A package is
			// configuration, not a filesystem handle.
			if !entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
				continue
			}
			dir := filepath.Join(skillsRoot, entry.Name())
			metadata := filepath.Join(dir, "SKILL.md")
			if info, err := os.Lstat(metadata); err != nil || !info.Mode().IsRegular() {
				continue
			}
			pkg.Skills = append(pkg.Skills, dir)
		}
	}
	if (pkg.MCP == nil || len(pkg.MCP.Servers) == 0) && len(pkg.Skills) == 0 {
		return nil, fmt.Errorf("package %q ships neither mcp.json nor skills/*/SKILL.md", manifest.Name)
	}
	return pkg, nil
}

// [validateServer] Tác dụng: Xác thực dữ liệu server | Tệp: internal/extensions/install.go.
func validateServer(server MCPServer) error {
	if strings.TrimSpace(server.Name) == "" {
		return fmt.Errorf("mcp server entry requires a name")
	}
	transport := strings.ToLower(strings.TrimSpace(server.Transport))
	switch transport {
	case "", "stdio":
		if strings.TrimSpace(server.Command) == "" {
			return fmt.Errorf("mcp server %q requires a command for stdio transport", server.Name)
		}
	case "streamable-http", "http", "sse":
		if strings.TrimSpace(server.URL) == "" {
			return fmt.Errorf("mcp server %q requires a url for %s transport", server.Name, transport)
		}
	default:
		return fmt.Errorf("mcp server %q uses unsupported transport %q", server.Name, server.Transport)
	}
	return nil
}

// runGit runs git without a terminal prompt and without reading user or
// system config, so an install cannot be redirected by ambient settings.
// [runGit] Tác dụng: Chạy luồng xử lý quản lý phiên bản Git | Gọi tới: exec.CommandContext, gitEnvironment, os.Environ, cmd.Run, stdout.String, stderr.String.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnvironment(os.Environ())
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		return stdout.String() + stderr.String(), err
	}
	return strings.TrimSpace(stdout.String()), nil
}

// [gitEnvironment] Tác dụng: Xử lý nghiệp vụ quản lý phiên bản Git environment | Tệp: internal/extensions/install.go.
func gitEnvironment(environment []string) []string {
	filtered := make([]string, 0, len(environment)+3)
	for _, entry := range environment {
		key := entry
		if i := strings.IndexByte(key, '='); i >= 0 {
			key = key[:i]
		}
		switch strings.ToUpper(key) {
		case "GIT_TERMINAL_PROMPT", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL":
			continue
		}
		filtered = append(filtered, entry)
	}
	return append(filtered, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
}

// [truncateOutput] Tác dụng: Xử lý nghiệp vụ truncate output | Tệp: internal/extensions/install.go.
func truncateOutput(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 300 {
		return value[:300] + "..."
	}
	return value
}
