// ============================================================================
// TỆP: internal/extensions/skill_tool.go
// MỤC ĐÍCH: Đăng ký công cụ đọc tệp skill của một gói extension.
// LIÊN KẾT: RegisterPackageSkillTool dùng capabilities.Manager, được extensions.Manager.applyRecord gọi.
// ============================================================================

package extensions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ttgide/internal/capabilities"
)

// RegisterPackageSkillTool exposes one packaged skill as its own capability.
// The tool name is derived from the package and skill name only, so the same
// registration can be reversed after a restart without reading state files
// from the package.
// [RegisterPackageSkillTool] Tác dụng: Đăng ký năng lực / công cụ package kỹ năng chuyên môn (Skill) công cụ (Tool Call) | Gọi tới: filepath.Clean, os.ReadFile, firstDescription, cm.Register, packageSkillToolName, readPackageSkillFile.
func RegisterPackageSkillTool(cm *capabilities.Manager, packageName, skillName, dir string) {
	if cm == nil || dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	skillFile := filepath.Join(dir, "SKILL.md")
	description := "Packaged skill " + packageName + "/" + skillName
	if data, err := os.ReadFile(skillFile); err == nil {
		if summary := firstDescription(string(data)); summary != "" {
			description = summary
		}
	}
	cm.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        packageSkillToolName(packageName, skillName),
			Description: description + " (extension package " + packageName + ")",
			Category:    "extensions",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{
				"file_path": map[string]any{"type": "string", "description": "Optional file inside the skill folder."},
			}},
		},
		Handler: func(_ context.Context, args map[string]any) (string, error) {
			return readPackageSkillFile(dir, args)
		},
	})
}

// readPackageSkillFile reads SKILL.md or a file inside the skill folder. Both
// the directory and the resolved target must stay inside the skill folder, and
// reads are capped at 64 KiB like the built-in skill viewer.
// [readPackageSkillFile] Tác dụng: Đọc dữ liệu package kỹ năng chuyên môn (Skill) tệp tin | Gọi tới: filepath.FromSlash, filepath.IsAbs, filepath.VolumeName, filepath.EvalSymlinks, filepath.Clean, filepath.Rel, os.Stat, IsRegular, info.Size, os.ReadFile.
func readPackageSkillFile(dir string, args map[string]any) (string, error) {
	relative, _ := args["file_path"].(string)
	if relative == "" {
		relative = "SKILL.md"
	}
	relative = filepath.FromSlash(strings.ReplaceAll(relative, `\`, "/"))
	if filepath.IsAbs(relative) || filepath.VolumeName(relative) != "" || strings.Contains(relative, ":") {
		return "", fmt.Errorf("skill file path must be relative to its skill directory")
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("skill directory is unavailable: %w", err)
	}
	target := filepath.Join(dir, filepath.Clean(relative))
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("skill file was not found")
	}
	rel, err := filepath.Rel(resolvedDir, resolvedTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("skill file path escapes its skill directory")
	}
	info, err := os.Stat(resolvedTarget)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("skill file is not a regular file")
	}
	if info.Size() > 64*1024 {
		return "", fmt.Errorf("skill file exceeds the 64 KiB read limit")
	}
	data, err := os.ReadFile(resolvedTarget)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// firstDescription extracts the description line from SKILL.md frontmatter.
// [firstDescription] Tác dụng: Xử lý nghiệp vụ first description | Tệp: internal/extensions/skill_tool.go.
func firstDescription(content string) string {
	content = strings.TrimPrefix(content, "\ufeff")
	lines := strings.Split(content, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" {
			return ""
		}
		key, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), "description") {
			return strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return ""
}
