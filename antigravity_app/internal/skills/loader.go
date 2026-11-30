// ============================================================================
// TỆP: internal/skills/loader.go
// MỤC ĐÍCH: Nạp, liệt kê và lọc catalog kỹ năng SKILL.md theo công cụ, nền tảng và điều kiện hiển thị.
// LIÊN KẾT: Manager (NewManager, LoadAll, GetSkill, ListSkills) và Catalog/CatalogForTools được app.go, context engine, tool skills gọi.
// ============================================================================

package skills

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Skill đại diện cho một gói hướng dẫn kỹ năng chuyên môn dạng module cho AI Agent
// [Skill] Cấu trúc dữ liệu (struct) biểu diễn kỹ năng chuyên môn (Skill) (internal/skills/loader.go).
type Skill struct {
	Name          string   `json:"name"`        // Tên kỹ năng (vd: react, flutter, go, debugging)
	Description   string   `json:"description"` // Mô tả mục đích của kỹ năng
	Category      string   `json:"category,omitempty"`
	ConflictsWith []string `json:"conflictsWith,omitempty"`
	Content       string   `json:"content"` // Nội dung hướng dẫn Markdown bên trong SKILL.md
	Path          string   `json:"path"`    // Đường dẫn file
}

// Manager phụ trách nạp và tìm kiếm các kỹ năng sẵn có trong thư mục skills/
// [Manager] Cấu trúc dữ liệu (struct) biểu diễn manager (internal/skills/loader.go).
type Manager struct {
	skillsDir string
	skills    map[string]Skill
}

// NewManager khởi tạo bộ quản lý kỹ năng
// [NewManager] Tác dụng: Khởi tạo đối tượng mới cho manager | Tệp: internal/skills/loader.go.
func NewManager(skillsDir string) *Manager {
	return &Manager{
		skillsDir: skillsDir,
		skills:    make(map[string]Skill),
	}
}

// Catalog reads only skill metadata so prompts can advertise skills without
// spending tokens on every skill body.
// [Catalog] Tác dụng: Xử lý nghiệp vụ catalog | Gọi tới: CatalogForTools.
func Catalog(roots ...string) []Skill {
	return CatalogForTools(nil, nil, roots...)
}

// CatalogForTools applies TTG IDE' offer-time requires/fallback conditions using
// the tools and tool categories currently registered by the IDE.
// [CatalogForTools] Tác dụng: Xử lý nghiệp vụ catalog for danh sách công cụ (Tools) | Gọi tới: filepath.WalkDir, entry.IsDir, entry.Name, entry.Type, filepath.Rel, os.Open, io.ReadAll, file.Close, PlatformSupported, EnvironmentRelevant, ConditionsSupported, filepath.ToSlash, skillDescription.
func CatalogForTools(availableTools, availableToolsets []string, roots ...string) []Skill {
	byName := make(map[string]Skill)
	for _, root := range roots {
		if root == "" {
			continue
		}
		st, stPresent, curatorCorrupt := loadCuratorStateForRoot(root)
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() && (entry.Name() == ".archive" || entry.Name() == ".versions") {
				return fs.SkipDir
			}
			if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 || !strings.EqualFold(entry.Name(), "SKILL.md") {
				return nil
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil || rel == "." {
				return nil
			}
			name := filepath.ToSlash(rel)
			// Fail closed for managed skills when .curator.json is missing/corrupt, state is non-active,
			// verification metadata is missing, or on-disk SKILL.md SHA-256 mismatches stored hash.
			if active, _ := isSkillActiveInCuratorState(name, filepath.Dir(path), st, stPresent, curatorCorrupt); !active {
				return nil
			}
			file, err := os.Open(path)
			if err != nil {
				return nil
			}
			data, _ := io.ReadAll(io.LimitReader(file, 8*1024))
			_ = file.Close()
			content := string(data)
			if !PlatformSupported(content) || !EnvironmentRelevant(content) || !ConditionsSupported(content, availableTools, availableToolsets) {
				return nil
			}
			if _, exists := byName[name]; exists {
				return nil
			}
			category := filepath.ToSlash(filepath.Dir(rel))
			if category == "." {
				category = "general"
			}
			byName[name] = Skill{
				Name:          name,
				Description:   skillDescription(content),
				Category:      category,
				ConflictsWith: skillConflictsWith(content),
				Path:          path,
			}
			return nil
		})
	}
	result := make([]Skill, 0, len(byName))
	for _, skill := range byName {
		result = append(result, skill)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// loadCuratorStateForRoot reads .curator.json in a skills root.
// Returns (state, present=true, corrupt=false) when valid, (empty, false, false) when missing,
// and (empty, true, true) when unreadable/empty/corrupt.
func loadCuratorStateForRoot(root string) (curatorState, bool, bool) {
	statePath := filepath.Join(root, curatorStateFile)
	raw, err := os.ReadFile(statePath)
	if err != nil {
		if os.IsNotExist(err) {
			return curatorState{}, false, false
		}
		return curatorState{}, true, true
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return curatorState{}, true, true
	}
	var st curatorState
	if json.Unmarshal(raw, &st) != nil {
		return curatorState{}, true, true
	}
	if st.Skills == nil {
		st.Skills = map[string]skillUsage{}
	}
	return st, true, false
}

func isCuratorManagedSkillDir(skillDir string) bool {
	if _, err := os.Stat(filepath.Join(skillDir, ".versions")); err == nil {
		return true
	}
	if raw, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md")); err == nil {
		if strings.Contains(string(raw), "\ntask_id:") || strings.Contains(string(raw), "## Provenance") {
			return true
		}
	}
	return false
}

func isSkillActiveInCuratorState(name, skillDir string, st curatorState, present, corrupt bool) (bool, string) {
	baseName := filepath.Base(skillDir)
	rec, inState := st.Skills[name]
	if !inState && baseName != name {
		rec, inState = st.Skills[baseName]
	}
	managed := isCuratorManagedSkillDir(skillDir) || (inState && rec.Managed)
	if !managed {
		// Unmanaged user-installed skill: remains active unless explicitly marked inactive in state.
		if inState {
			switch rec.State {
			case SkillStateCandidate, SkillStateStale, SkillStateRevoked, SkillStateArchived:
				return false, rec.State
			}
		}
		return true, SkillStateActive
	}
	// Managed skills MUST fail closed on missing/corrupt metadata, non-active state,
	// missing verification metadata, or on-disk SKILL.md SHA-256 mismatch.
	if !present {
		return false, "missing_curator_metadata"
	}
	if corrupt {
		return false, "corrupt_curator_metadata"
	}
	if !inState {
		return false, "unregistered_managed_skill"
	}
	if rec.State != SkillStateActive {
		if rec.State == "" {
			return false, "unknown_state"
		}
		return false, rec.State
	}
	if rec.LastVerification == nil || !rec.LastVerification.Passed || strings.TrimSpace(rec.LastVerification.OracleDigest) == "" {
		return false, "missing_verification_metadata"
	}
	raw, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		return false, "unreadable_skill_content"
	}
	if ValidateSkillContent(string(raw)) != nil {
		return false, "invalid_skill_content"
	}
	if rec.ContentSHA256 == "" || rec.ContentSHA256 != skillContentSHA256(raw) {
		return false, "content_hash_mismatch"
	}
	return true, SkillStateActive
}

// IsSkillActiveForExecution checks whether a skill in root is eligible to be loaded as an active
// execution instruction. Managed skills fail closed on missing/corrupt .curator.json, non-active
// state, missing verification metadata, or on-disk content hash mismatch.
// Unmanaged user-installed skills remain active (without being treated as experimentally verified).
func IsSkillActiveForExecution(root, name string) (bool, string) {
	st, present, corrupt := loadCuratorStateForRoot(root)
	skillDir := filepath.Join(root, filepath.FromSlash(name))
	return isSkillActiveInCuratorState(name, skillDir, st, present, corrupt)
}

// ConditionsSupported mirrors TTG IDE' skill offer rules. Nil tool lists mean
// the IDE has not supplied capability information, so conditions fail open.
// [ConditionsSupported] Tác dụng: Xử lý nghiệp vụ conditions supported | Gọi tới: metadataStrings.
func ConditionsSupported(content string, availableTools, availableToolsets []string) bool {
	if availableTools == nil && availableToolsets == nil {
		return true
	}
	toolSet := make(map[string]bool, len(availableTools))
	for _, name := range availableTools {
		toolSet[name] = true
	}
	toolsetSet := make(map[string]bool, len(availableToolsets))
	for _, name := range availableToolsets {
		toolsetSet[name] = true
	}
	for _, condition := range []struct {
		suffix    string
		available map[string]bool
		fallback  bool
	}{
		{"fallback_for_toolsets", toolsetSet, true},
		{"requires_toolsets", toolsetSet, false},
		{"fallback_for_tools", toolSet, true},
		{"requires_tools", toolSet, false},
	} {
		values, _ := metadataStrings(content, condition.suffix)
		for _, value := range values {
			present := condition.available[value]
			if condition.fallback && present || !condition.fallback && !present {
				return false
			}
		}
	}
	return true
}

// [skillDescription] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) description | Tệp: internal/skills/loader.go.
func skillDescription(content string) string {
	content = strings.TrimPrefix(content, "\uFEFF")
	lines := strings.Split(content, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), "description") {
			value = strings.TrimSpace(value)
			if value != ">" && value != "|" && value != ">-" && value != "|-" && value != ">+" && value != "|+" {
				return strings.Trim(value, "\"'")
			}
			var parts []string
			for _, raw := range lines[i+1:] {
				if strings.TrimSpace(raw) == "" {
					continue
				}
				if raw[0] != ' ' && raw[0] != '\t' {
					break
				}
				parts = append(parts, strings.TrimSpace(raw))
			}
			separator := " "
			if strings.HasPrefix(value, "|") {
				separator = "\n"
			}
			return strings.Join(parts, separator)
		}
	}
	return ""
}

// skillConflictsWith extracts optional `conflicts_with` frontmatter entries (either YAML inline list
// `[skill-a, skill-b]` or comma-separated names) so retrieval can surface conflicting active skills.
func skillConflictsWith(content string) []string {
	content = strings.TrimPrefix(content, "\uFEFF")
	lines := strings.Split(content, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		name := strings.TrimSpace(strings.Trim(raw, "\"'"))
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "---" {
			break
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "conflicts_with") {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
			for _, item := range strings.Split(value[1:len(value)-1], ",") {
				add(item)
			}
			break
		}
		if value != "" {
			for _, item := range strings.Split(value, ",") {
				add(item)
			}
			break
		}
		for _, raw := range lines[i+1:] {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			if !strings.HasPrefix(trimmed, "-") {
				break
			}
			add(strings.TrimPrefix(trimmed, "-"))
		}
		break
	}
	sort.Strings(out)
	return out
}

// LoadAll quét toàn bộ thư mục skills/ và nạp tất cả các file SKILL.md vào bộ nhớ
// [Manager.LoadAll] Tác dụng: Nạp dữ liệu all | Gọi tới: os.Stat, os.IsNotExist, filepath.WalkDir, d.IsDir, d.Name, os.ReadFile, filepath.Base.
func (m *Manager) LoadAll() error {
	if _, err := os.Stat(m.skillsDir); os.IsNotExist(err) {
		return nil
	}

	return filepath.WalkDir(m.skillsDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.EqualFold(d.Name(), "SKILL.md") {
			data, readErr := os.ReadFile(p)
			if readErr == nil {
				skillName := filepath.Base(filepath.Dir(p))
				m.skills[skillName] = Skill{
					Name:    skillName,
					Content: string(data),
					Path:    p,
				}
			}
		}
		return nil
	})
}

// GetSkill lấy thông tin một kỹ năng cụ thể theo tên
// [Manager.GetSkill] Tác dụng: Lấy thông tin / trạng thái của kỹ năng chuyên môn (Skill) | Tệp: internal/skills/loader.go.
func (m *Manager) GetSkill(name string) (Skill, error) {
	s, ok := m.skills[name]
	if !ok {
		return Skill{}, fmt.Errorf("không tìm thấy kỹ năng có tên '%s'", name)
	}
	return s, nil
}

// ListSkills trả về danh sách toàn bộ các kỹ năng đã được nạp
// [Manager.ListSkills] Tác dụng: Liệt kê danh sách bộ kỹ năng (Skills) | Tệp: internal/skills/loader.go.
func (m *Manager) ListSkills() []Skill {
	res := make([]Skill, 0, len(m.skills))
	for _, s := range m.skills {
		res = append(res, s)
	}
	return res
}
