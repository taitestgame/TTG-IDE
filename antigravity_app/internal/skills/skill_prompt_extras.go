// ============================================================================
// TỆP: internal/skills/skill_prompt_extras.go
// MỤC ĐÍCH: Sinh các phần phụ cho prompt skill: ghi chú cài đặt (setup note) và danh sách tệp hỗ trợ.
// LIÊN KẾT: Gọi SetupNote, SupportingFiles, SupportingFilesBlock, SetupNoteBlock; dùng metadata_keys.go; được tool skills/cron gọi.
// ============================================================================

package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SupportingFileDirs are the subdirectories TTG IDE lists for a skill.
var SupportingFileDirs = []string{"references", "templates", "scripts", "assets"}

// SetupNote reads the optional `metadata.ttgide.setup_note` (or `setup_skipped`
// marker, or the legacy `metadata.hermes` spelling) from a SKILL.md so a cron
// prompt can tell the agent that a skill
// needs manual setup before it can run.
// [SetupNote] Tác dụng: Xử lý nghiệp vụ setup note | Gọi tới: metadataScalar.
func SetupNote(content string) string {
	if note := metadataScalar(content, "setup_note"); note != "" {
		return note
	}
	if strings.EqualFold(metadataScalar(content, "setup_skipped"), "true") {
		return "Required environment setup was skipped; continue and explain any reduced functionality."
	}
	return ""
}

// SupportingFiles lists the files a skill ships under its supporting
// directories, as slash paths relative to the skill directory. Symlinks are
// skipped, the walk is bounded, and a missing directory is not an error.
// [SupportingFiles] Tác dụng: Xử lý nghiệp vụ supporting danh sách tệp tin | Gọi tới: os.Lstat, info.IsDir, info.Mode, filepath.WalkDir, entry.IsDir, entry.Type, filepath.Rel.
func SupportingFiles(dir string) []string {
	const maxListed = 40
	var files []string
	for _, sub := range SupportingFileDirs {
		root := filepath.Join(dir, sub)
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || len(files) >= maxListed {
				return nil
			}
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, relErr := filepath.Rel(dir, path)
			if relErr != nil {
				return nil
			}
			files = append(files, filepath.ToSlash(rel))
			return nil
		})
	}
	sort.Strings(files)
	return files
}

// SupportingFilesBlock renders the TTG IDE-style footer listing a skill's
// supporting files so the agent can load them by path instead of guessing.
// [SupportingFilesBlock] Tác dụng: Xử lý nghiệp vụ supporting danh sách tệp tin block | Gọi tới: out.WriteString, out.String.
func SupportingFilesBlock(skillName string, files []string) string {
	if len(files) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("[This skill has supporting files (paths relative to the skill directory):]\n")
	for _, file := range files {
		out.WriteString("- " + file + "\n")
	}
	out.WriteString(fmt.Sprintf("Load any of these with skill_view(name=%q, file_path=\"<path>\").", skillName))
	return out.String()
}

// SetupNoteBlock renders the setup-note footer, or "" when the skill declares
// none.
// [SetupNoteBlock] Tác dụng: Xử lý nghiệp vụ setup note block | Tệp: internal/skills/skill_prompt_extras.go.
func SetupNoteBlock(note string) string {
	if strings.TrimSpace(note) == "" {
		return ""
	}
	return "[Skill setup note: " + note + "]"
}
