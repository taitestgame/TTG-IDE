// ============================================================================
// TỆP: internal/skills/environment.go
// MỤC ĐÍCH: Lọc skill theo môi trường (environments) trong SKILL.md; nhãn lạ vẫn hiển thị (fail-open).
// LIÊN KẾT: Dùng bởi catalog trong loader.go qua EnvironmentRelevant; gọi detectSkillEnvironment.
// ============================================================================

package skills

import (
	"os"
	"strings"
)

// EnvironmentRelevant applies TTG IDE' offer-time environments gate. Unknown
// labels intentionally remain visible, matching TTG IDE' fail-open behavior.
// [EnvironmentRelevant] Tác dụng: Xử lý nghiệp vụ environment relevant | Gọi tới: environmentRelevantWith.
func EnvironmentRelevant(content string) bool {
	return environmentRelevantWith(content, detectSkillEnvironment)
}

// [environmentRelevantWith] Tác dụng: Xử lý nghiệp vụ environment relevant with | Gọi tới: frontmatterStrings, detect.
func environmentRelevantWith(content string, detect func(string) (known, active bool)) bool {
	environments, declared := frontmatterStrings(content, "environments")
	if !declared || len(environments) == 0 {
		return true
	}
	for _, environment := range environments {
		environment = strings.ToLower(strings.TrimSpace(environment))
		if environment == "" {
			continue
		}
		known, active := detect(environment)
		if !known || active {
			return true
		}
	}
	return false
}

// [detectSkillEnvironment] Tác dụng: Xử lý nghiệp vụ detect kỹ năng chuyên môn (Skill) environment | Gọi tới: os.Stat, info.IsDir.
func detectSkillEnvironment(name string) (known, active bool) {
	switch name {
	case "docker":
		for _, path := range []string{"/.dockerenv", "/run/.containerenv"} {
			if _, err := os.Stat(path); err == nil {
				return true, true
			}
		}
		return true, false
	case "s6":
		for _, path := range []string{"/run/s6", "/package/admin/s6-overlay"} {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				return true, true
			}
		}
		return true, false
	case "kanban":
		// TTG has no built-in Kanban worker/toolset to activate this skill.
		return true, false
	default:
		return false, true
	}
}
