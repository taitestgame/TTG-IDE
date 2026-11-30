// ============================================================================
// TỆP: internal/assistant/cron/workspace.go
// MỤC ĐÍCH: Kiểm tra an toàn đường dẫn thư mục làm việc và đọc tệp chỉ thị
//           (Instruction Files) cho các tác vụ hẹn giờ (Cron Jobs).
// ============================================================================

package cron

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// [ResolveWorkingDirectory] Tác dụng: Phân giải và đối chiếu working directory | Gọi tới: filepath.IsLocal, filepath.FromSlash, filepath.IsAbs, filepath.Abs, filepath.EvalSymlinks, filepath.Rel, os.Stat, info.IsDir, filepath.ToSlash.
func ResolveWorkingDirectory(workspace, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(requested)) || filepath.IsAbs(requested) {
		return "", fmt.Errorf("cron WorkingDirectory must be a relative path inside the workspace")
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	target := filepath.Join(root, filepath.FromSlash(requested))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve cron workspace: %w", err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("cron WorkingDirectory %q does not exist: %w", requested, err)
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("cron WorkingDirectory resolves outside the workspace")
	}
	info, err := os.Stat(resolvedTarget)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("cron WorkingDirectory %q is not a directory", requested)
	}
	return filepath.ToSlash(rel), nil
}

// [InstructionFilesBlock] Tác dụng: Xử lý nghiệp vụ instruction danh sách tệp tin block | Gọi tới: ResolveInstructionFiles, filepath.Abs, os.ReadFile, out.WriteString, out.String.
func InstructionFilesBlock(workspace string, requested []string) (string, error) {
	files, err := ResolveInstructionFiles(workspace, requested)
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", nil
	}
	const perFileLimit = 32 * 1024
	const totalLimit = 64 * 1024
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	total := 0
	for _, rel := range files {
		if total >= totalLimit {
			break
		}
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return "", fmt.Errorf("read cron instruction file %q: %w", rel, err)
		}
		content := string(data)
		if len(content) > perFileLimit {
			content = content[:perFileLimit] + "\n...[truncated]..."
		}
		if remaining := totalLimit - total; len(content) > remaining {
			content = content[:remaining] + "\n...[truncated]..."
		}
		total += len(content)
		out.WriteString(fmt.Sprintf("[Instruction file: %s]\n%s\n\n", rel, content))
	}
	return out.String(), nil
}

// [ResolveInstructionFiles] Tác dụng: Phân giải và đối chiếu instruction danh sách tệp tin | Gọi tới: filepath.Abs, filepath.EvalSymlinks, filepath.IsLocal, filepath.FromSlash, filepath.IsAbs, filepath.Rel, os.Stat, IsRegular.
func ResolveInstructionFiles(workspace string, requested []string) ([]string, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	if len(requested) > 8 {
		return nil, fmt.Errorf("cron InstructionFiles supports at most 8 files")
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve cron workspace: %w", err)
	}
	seen := make(map[string]bool, len(requested))
	resolved := make([]string, 0, len(requested))
	for _, entry := range requested {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("cron InstructionFiles entries must be non-empty")
		}
		if !filepath.IsLocal(filepath.FromSlash(entry)) || filepath.IsAbs(entry) {
			return nil, fmt.Errorf("cron InstructionFiles entry %q must be relative to the workspace", entry)
		}
		target := filepath.Join(root, filepath.FromSlash(entry))
		resolvedTarget, err := filepath.EvalSymlinks(target)
		if err != nil {
			return nil, fmt.Errorf("cron InstructionFiles entry %q does not exist: %w", entry, err)
		}
		rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return nil, fmt.Errorf("cron InstructionFiles entry %q resolves outside the workspace", entry)
		}
		info, err := os.Stat(resolvedTarget)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("cron InstructionFiles entry %q must be a regular file", entry)
		}
		if seen[resolvedTarget] {
			continue
		}
		seen[resolvedTarget] = true
		resolved = append(resolved, rel)
	}
	return resolved, nil
}

