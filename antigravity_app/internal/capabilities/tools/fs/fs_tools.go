// TỆP: internal/capabilities/tools/fs/fs_tools.go
// MỤC ĐÍCH: Đăng ký và thực thi các công cụ quản lý thư mục/tệp tin (list_dir, file_ops, delete_file, move_file), kiểm tra an toàn đường dẫn và theo dõi trạng thái đọc tệp.

package fs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"ttgide/internal/capabilities"
)

var (
	readTrackerLock sync.RWMutex
	readTrackerData = make(map[string]bool)
)

// RegisterFSTools điều phối đăng ký toàn bộ các công cụ thao tác tệp và thư mục
// [RegisterFSTools] Tác dụng: Đăng ký năng lực / công cụ fs danh sách công cụ (Tools) | Gọi tới: RegisterReadFileTool, RegisterWriteFileTool, RegisterEditFileTool, RegisterListDirTool, RegisterFileOpsTool.
func RegisterFSTools(m *capabilities.Manager, workspaceRoot string) {
	RegisterReadFileTool(m, workspaceRoot)
	RegisterWriteFileTool(m, workspaceRoot)
	RegisterEditFileTool(m, workspaceRoot)
	RegisterListDirTool(m, workspaceRoot)
	RegisterFileOpsTool(m, workspaceRoot)
}

// [MarkFileRead] Tác dụng: Xử lý nghiệp vụ mark tệp tin read | Gọi tới: filepath.Clean.
func MarkFileRead(path string) {
	if path == "" {
		return
	}
	clean := strings.ToLower(filepath.Clean(path))
	readTrackerLock.Lock()
	readTrackerData[clean] = true
	readTrackerLock.Unlock()
}

// [HasFileBeenRead] Tác dụng: Kiểm tra sự tồn tại của tệp tin been read | Gọi tới: filepath.Clean.
func HasFileBeenRead(path string) bool {
	if path == "" {
		return false
	}
	clean := strings.ToLower(filepath.Clean(path))
	readTrackerLock.RLock()
	defer readTrackerLock.RUnlock()
	return readTrackerData[clean]
}

// [ResetReadTracker] Tác dụng: Đặt lại trạng thái read tracker | Tệp: internal/capabilities/tools/fs/fs_tools.go.
func ResetReadTracker() {
	readTrackerLock.Lock()
	defer readTrackerLock.Unlock()
	readTrackerData = make(map[string]bool)
}

// [CheckOverwriteGuard] Tác dụng: Kiểm tra tính hợp lệ / trạng thái overwrite guard | Gọi tới: os.Stat, info.IsDir, filepath.ToSlash, filepath.Clean, isBinaryExtension, HasFileBeenRead.
func CheckOverwriteGuard(rawPath, resolvedPath string, explicitOverwrite bool) error {
	if explicitOverwrite {
		return nil
	}
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		return fmt.Errorf("cannot write to %q: path is a directory", rawPath)
	}
	lowerClean := filepath.ToSlash(strings.ToLower(filepath.Clean(resolvedPath)))
	if strings.Contains(lowerClean, "/.ttgide/assistant/workspace/") || isBinaryExtension(resolvedPath) || strings.EqualFold(filepath.Ext(resolvedPath), ".docx") {
		return nil
	}
	if !HasFileBeenRead(resolvedPath) {
		return fmt.Errorf(
			"%s exists but this task has not seen its current content (never read). Read the file first using 'read_file', or use 'edit_file' for targeted edits; do not blindly overwrite existing disk content",
			rawPath,
		)
	}
	return nil
}

// [rejectProtectedWrite] Tác dụng: Xử lý nghiệp vụ reject protected write | Gọi tới: isWindowsNamespacePath, filepath.Clean, filepath.Base.
func rejectProtectedWrite(rawPath, resolvedPath string) error {
	if isWindowsNamespacePath(rawPath) {
		return fmt.Errorf("write denied: Windows device/NT namespace paths are not allowed")
	}
	parts := strings.FieldsFunc(filepath.Clean(resolvedPath), func(r rune) bool {
		return r == '/' || r == '\\'
	})
	for i, part := range parts {
		lower := strings.ToLower(part)
		switch lower {
		case ".git":
			return fmt.Errorf("write denied: protected runtime directory %q", part)
		case ".ttgide":
			if i+3 < len(parts) && strings.EqualFold(parts[i+1], "assistant") && strings.EqualFold(parts[i+2], "workspace") {
				continue
			}
			return fmt.Errorf("write denied: protected runtime directory %q", part)
		case ".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure":
			return fmt.Errorf("write denied: protected credential directory %q", part)
		}
	}
	base := strings.ToLower(filepath.Base(resolvedPath))
	if base == ".env" || (strings.HasPrefix(base, ".env.") && base != ".env.example" && base != ".env.sample" && base != ".env.template") {
		return fmt.Errorf("write denied: protected environment file %q", filepath.Base(resolvedPath))
	}
	switch base {
	case ".netrc", ".npmrc", ".pypirc", ".git-credentials", "authorized_keys", "id_rsa", "id_ed25519":
		return fmt.Errorf("write denied: protected credential file %q", filepath.Base(resolvedPath))
	}
	return nil
}

// [isWindowsNamespacePath] Tác dụng: Kiểm tra điều kiện windows namespace đường dẫn tệp | Tệp: internal/capabilities/tools/fs/fs_tools.go.
func isWindowsNamespacePath(path string) bool {
	s := strings.ReplaceAll(strings.TrimSpace(path), "/", "\\")
	if strings.HasPrefix(s, `\??\`) || strings.HasPrefix(s, `\\.\`) {
		return true
	}
	if strings.HasPrefix(s, `\\?\`) {
		rest := strings.ToUpper(strings.TrimPrefix(s, `\\?\`))
		return strings.HasPrefix(rest, "UNC\\") || strings.HasPrefix(rest, "GLOBALROOT\\")
	}
	return false
}

// [cleanPath] Tác dụng: Xử lý nghiệp vụ clean đường dẫn tệp | Gọi tới: regexp.MustCompile, reLineSuffix.ReplaceAllString.
func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.Trim(p, "\"'`")
	for {
		orig := p
		p = strings.TrimPrefix(p, "{}")
		p = strings.TrimPrefix(p, "[]")
		p = strings.TrimPrefix(p, "()")
		p = strings.TrimPrefix(p, "⚛️")
		p = strings.TrimPrefix(p, "📄")
		p = strings.TrimPrefix(p, "📁")
		p = strings.TrimSpace(p)
		if p == orig {
			break
		}
	}
	reLineSuffix := regexp.MustCompile(`(?i)(?::#L\d+(?:-\d+)?|:\d+(?:-\d+)?)$`)
	p = reLineSuffix.ReplaceAllString(p, "")
	return strings.TrimSpace(p)
}

// [resolvePath] Tác dụng: Phân giải và đối chiếu đường dẫn tệp | Gọi tới: filepath.Abs, filepath.EvalSymlinks, cleanPath, filepath.IsAbs, filepath.Clean, os.Lstat, filepath.Rel, ensureWithinRoot, os.IsNotExist, filepath.Dir.
// checkHostSecurityBoundary denies model/tool filesystem access to host-only cryptographic
// sealing keys and provenance replay ledgers even if present inside a mounted directory.
func checkHostSecurityBoundary(resolved string) error {
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(resolved)))
	base := strings.ToLower(filepath.Base(resolved))
	switch base {
	case ".provenance_seal.key", ".host_seal.key", ".provenance_consumed.json", ".provenance_consumed.lock":
		return fmt.Errorf("HOST_SECURITY_BOUNDARY_DENIED: access to trusted host security file %q is forbidden", base)
	}
	if strings.Contains(norm, "/host_security_state/") || strings.HasSuffix(norm, "/host_security_state") {
		return fmt.Errorf("HOST_SECURITY_BOUNDARY_DENIED: access to trusted host security state directory is forbidden")
	}
	return nil
}

func resolvePath(root, p string) (string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("invalid workspace path: %w", err)
	}
	rootAbs, err = filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("cannot resolve workspace path: %w", err)
	}
	p = cleanPath(p)
	fullPath := p
	if filepath.IsAbs(p) {
		fullPath = filepath.Clean(p)
	} else {
		fullPath = filepath.Join(rootAbs, p)
	}
	fullPath, err = filepath.Abs(fullPath)
	if err != nil {
		return "", err
	}
	ancestor := fullPath
	for {
		_, statErr := os.Lstat(ancestor)
		if statErr == nil {
			resolved, err := filepath.EvalSymlinks(ancestor)
			if err != nil {
				return "", fmt.Errorf("cannot resolve path: %w", err)
			}
			relSuffix, _ := filepath.Rel(ancestor, fullPath)
			resolved = filepath.Join(resolved, relSuffix)
			if err := ensureWithinRoot(rootAbs, resolved); err != nil {
				return "", err
			}
			cleanResolved := filepath.Clean(resolved)
			if err := checkHostSecurityBoundary(cleanResolved); err != nil {
				return "", err
			}
			return cleanResolved, nil
		}
		if !os.IsNotExist(statErr) {
			return "", fmt.Errorf("cannot inspect path: %w", statErr)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("path has no existing ancestor inside workspace")
		}
		ancestor = parent
	}
}

// [ensureWithinRoot] Tác dụng: Đảm bảo khởi tạo sẵn sàng cho within root | Gọi tới: filepath.Rel.
func ensureWithinRoot(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path %q is outside the workspace", path)
	}
	return nil
}

// [ResolvePath] Tác dụng: Phân giải và đối chiếu đường dẫn tệp | Gọi tới: resolvePath.
func ResolvePath(root, path string) (string, error) { return resolvePath(root, path) }

// [isIgnoredDir] Tác dụng: Kiểm tra điều kiện ignored dir | Tệp: internal/capabilities/tools/fs/fs_tools.go.
func isIgnoredDir(name string) bool {
	ignored := map[string]bool{
		".git": true, "node_modules": true, "vendor": true, ".ttgide": true,
		".idea": true, ".vscode": true, "dist": true, "bin": true,
		".gemini": true, "venv": true, "__pycache__": true,
	}
	return ignored[name]
}

// [countChildren] Tác dụng: Xử lý nghiệp vụ count children | Gọi tới: os.ReadDir, isIgnoredDir, e.Name.
func countChildren(dirPath string) int {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		if !isIgnoredDir(e.Name()) {
			count++
		}
	}
	return count
}

// [formatFileSize] Tác dụng: Định dạng dữ liệu đầu ra tệp tin size | Tệp: internal/capabilities/tools/fs/fs_tools.go.
func formatFileSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	} else if bytes < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(bytes)/(1024*1024))
}

// [RegisterListDirTool] Tác dụng: Đăng ký năng lực / công cụ list dir công cụ (Tool Call) | Gọi tới: m.Register, resolvePath, os.Stat, info.IsDir, os.ReadDir, isIgnoredDir, e.IsDir, walkLevel, f.Info, formatFileSize, m.RegisterAlias.
func RegisterListDirTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "list_dir",
			Description: "List directory structure compactly, showing file sizes and children counts. Automatically filters out noisy directories like node_modules, .git, dist, etc.",
			Category:    "fs",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":  map[string]any{"type": "string", "description": "Directory path to inspect (optional, default: workspace root)"},
					"depth": map[string]any{"type": "integer", "minimum": 1, "maximum": 3, "description": "Depth level for listing subdirectories (optional, default: 1, max: 3)"},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			var relPath string
			for _, key := range []string{"path", "DirectoryPath", "directoryPath", "dir_path", "dir"} {
				if v, ok := args[key].(string); ok && v != "" {
					relPath = v
					break
				}
			}
			targetDir, err := resolvePath(workspaceRoot, relPath)
			if err != nil {
				return "", err
			}
			targetSlash := strings.ToLower(filepath.ToSlash(filepath.Clean(targetDir)))
			isAsstContainerDir := strings.HasSuffix(targetSlash, "/.ttgide/assistant/workspace") ||
				strings.HasSuffix(targetSlash, "/.ttgide/assistant/workspace/sessions")
			if !isAsstContainerDir {
				if err := checkSessionIsolationBoundary(targetDir, args); err != nil {
					return "", err
				}
			}

			depth := 1
			if d, ok := args["depth"].(float64); ok && d > 0 {
				depth = min(int(d), 3)
			}

			info, err := os.Stat(targetDir)
			if err != nil {
				return "", fmt.Errorf("directory does not exist or cannot be accessed: %w", err)
			}
			if !info.IsDir() {
				return "", fmt.Errorf("path '%s' is a file, not a directory", relPath)
			}

			var lines []string
			count := 0
			maxItems := 120

			var walkLevel func(currentDir string, currentDepth int, prefix string) error
			walkLevel = func(currentDir string, currentDepth int, prefix string) error {
				if currentDepth > depth || count >= maxItems {
					return nil
				}
				entries, err := os.ReadDir(currentDir)
				if err != nil {
					return err
				}
				var dirs, files []os.DirEntry
				for _, e := range entries {
					eName := e.Name()
					lowerEName := strings.ToLower(eName)
					if isIgnoredDir(eName) || lowerEName == "ai_traffic.log" || lowerEName == "out.log" || strings.HasSuffix(lowerEName, ".ertb.lock") || (strings.Contains(lowerEName, ".ertb.") && strings.HasSuffix(lowerEName, ".tmp")) {
						continue
					}
					entryPath := filepath.Join(currentDir, eName)
					entrySlash := strings.ToLower(filepath.ToSlash(filepath.Clean(entryPath)))
					isOwnBucketContainer := e.IsDir() && strings.HasSuffix(entrySlash, "/.ttgide/assistant/workspace/sessions")
					if !isOwnBucketContainer && checkSessionIsolationBoundary(entryPath, args) != nil {
						continue
					}
					if e.IsDir() {
						dirs = append(dirs, e)
					} else {
						files = append(files, e)
					}
				}
				sort.Slice(dirs, func(i, j int) bool { return dirs[i].Name() < dirs[j].Name() })
				sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })

				for _, d := range dirs {
					if count >= maxItems {
						break
					}
					subPath := filepath.Join(currentDir, d.Name())
					lines = append(lines, fmt.Sprintf("%s[DIR]  %s/ (%d items)", prefix, d.Name(), countChildren(subPath)))
					count++
					if currentDepth < depth {
						_ = walkLevel(subPath, currentDepth+1, prefix+"  ")
					}
				}
				for _, f := range files {
					if count >= maxItems {
						break
					}
					sizeStr := "unknown"
					if fInfo, err := f.Info(); err == nil {
						sizeStr = formatFileSize(fInfo.Size())
					}
					lines = append(lines, fmt.Sprintf("%s[FILE] %s (%s)", prefix, f.Name(), sizeStr))
					count++
				}
				return nil
			}

			if err := walkLevel(targetDir, 1, ""); err != nil {
				return "", fmt.Errorf("error reading directory: %w", err)
			}

			displayPath := relPath
			if displayPath == "" {
				displayPath = "."
			}
			header := fmt.Sprintf("=== DIRECTORY: %s (%d entries, depth: %d) ===\n", displayPath, len(lines), depth)
			result := header + strings.Join(lines, "\n")
			if count >= maxItems {
				result += "\n\n... [TRUNCATED: Showing first 120 entries] ..."
			}
			return result, nil
		},
	})
	m.RegisterAlias("list_files", "list_dir")
}

// [RegisterFileOpsTool] Tác dụng: Đăng ký năng lực / công cụ tệp tin ops công cụ (Tool Call) | Gọi tới: m.Register, resolveTarget, extractFilePathArg, resolvePath, rejectProtectedWrite, os.RemoveAll, os.MkdirAll, os.Rename, MarkFileRead, os.Open, in.Close, os.Create, out.Close, io.Copy, m.RegisterAlias.
func RegisterFileOpsTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "file_ops",
			Description:  "Unified file/folder operations: delete, move/rename, or copy.",
			Category:     "fs",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"delete", "move", "copy"}},
					"path":        map[string]any{"type": "string", "description": "Source file or directory path"},
					"target_path": map[string]any{"type": "string", "description": "Destination path (required for move or copy)"},
				},
				"required": []string{"action", "path"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			resolveTarget := func() string {
				for _, k := range []string{"target_path", "destination", "dest", "to", "new_path"} {
					if v, ok := args[k].(string); ok && v != "" {
						return v
					}
				}
				return ""
			}
			action, _ := args["action"].(string)
			if action == "" {
				if resolveTarget() != "" {
					action = "move"
				} else {
					action = "delete"
				}
			}
			path := extractFilePathArg(args)
			if path == "" {
				for _, k := range []string{"source", "src", "from"} {
					if v, ok := args[k].(string); ok && v != "" {
						path = v
						break
					}
				}
			}
			if path == "" {
				return "", fmt.Errorf("thieu tham so 'path'")
			}
			src, err := resolvePath(workspaceRoot, path)
			if err != nil {
				return "", err
			}
			if err := checkSessionIsolationBoundary(src, args); err != nil {
				return "", err
			}

			switch action {
			case "delete":
				if err := rejectProtectedWrite(path, src); err != nil {
					return "", err
				}
				if err := os.RemoveAll(src); err != nil {
					return "", fmt.Errorf("xoa file/thu muc that bai: %w", err)
				}
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
					WorkspaceRoot: workspaceRoot,
					Files:         map[string]string{src: "MISSING"},
				})
				return fmt.Sprintf("Da xoa thanh cong: %s", path), nil

			case "move":
				target := resolveTarget()
				if target == "" {
					return "", fmt.Errorf("thieu tham so 'target_path' cho hanh dong move")
				}
				dst, err := resolvePath(workspaceRoot, target)
				if err != nil {
					return "", err
				}
				if err := checkSessionIsolationBoundary(dst, args); err != nil {
					return "", err
				}
				if err := rejectProtectedWrite(path, src); err != nil {
					return "", err
				}
				if err := rejectProtectedWrite(target, dst); err != nil {
					return "", err
				}
				if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
					return "", fmt.Errorf("khong the tao thu muc cha cho dich den: %w", err)
				}
				if err := os.Rename(src, dst); err != nil {
					return "", fmt.Errorf("di chuyen/doi ten that bai: %w", err)
				}
				MarkFileRead(dst)
				if ver, vErr := capabilities.FileVersion(dst); vErr == nil {
					capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
						WorkspaceRoot: workspaceRoot,
						Files:         map[string]string{dst: ver, src: "MISSING"},
					})
				}
				return fmt.Sprintf("Da di chuyen/doi ten tu %s sang %s", path, target), nil

			case "copy":
				target := resolveTarget()
				if target == "" {
					return "", fmt.Errorf("thieu tham so 'target_path' cho hanh dong copy")
				}
				dst, err := resolvePath(workspaceRoot, target)
				if err != nil {
					return "", err
				}
				if err := checkSessionIsolationBoundary(dst, args); err != nil {
					return "", err
				}
				if err := rejectProtectedWrite(target, dst); err != nil {
					return "", err
				}
				if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
					return "", fmt.Errorf("khong the tao thu muc cha cho dich den: %w", err)
				}
				in, err := os.Open(src)
				if err != nil {
					return "", fmt.Errorf("khong the mo file nguon: %w", err)
				}
				defer in.Close()
				if err := replaceFileFromReaderChecked(ctx, dst, in); err != nil {
					return "", fmt.Errorf("sao chep file that bai: %w", err)
				}
				MarkFileRead(dst)
				return fmt.Sprintf("Da sao chep tu %s sang %s", path, target), nil

			default:
				return "", fmt.Errorf("hanh dong '%s' khong hop le. Cac hanh dong ho tro: delete, move, copy", action)
			}
		},
	})
	m.RegisterAlias("delete_file", "file_ops")
	m.RegisterAlias("move_file", "file_ops")
}
