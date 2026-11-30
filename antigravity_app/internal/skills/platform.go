// ============================================================================
// TỆP: internal/skills/platform.go
// MỤC ĐÍCH: Kiểm tra skill có hỗ trợ hệ điều hành hiện tại không và phân tích frontmatter liên quan.
// LIÊN KẾT: PlatformSupported được loader.go gọi; dùng metadata_keys.go (metadataPaths).
// ============================================================================

package skills

import (
	"runtime"
	"strings"
)

// PlatformSupported matches TTG IDE' skill platforms: offer all skills when
// the field is absent, otherwise require one declared platform to match.
// [PlatformSupported] Tác dụng: Xử lý nghiệp vụ platform supported | Gọi tới: platformSupportedOn.
func PlatformSupported(content string) bool {
	return platformSupportedOn(content, runtime.GOOS)
}

// [platformSupportedOn] Tác dụng: Xử lý nghiệp vụ platform supported on | Gọi tới: frontmatterStrings.
func platformSupportedOn(content, goos string) bool {
	platforms, declared := frontmatterStrings(content, "platforms")
	if !declared || len(platforms) == 0 {
		return true
	}
	for _, platform := range platforms {
		platform = strings.ToLower(strings.TrimSpace(platform))
		switch platform {
		case "macos":
			platform = "darwin"
		case "windows":
			platform = "win32"
		}
		if goos == platform || platform == "win32" && goos == "windows" {
			return true
		}
	}
	return false
}

// [frontmatterStrings] Tác dụng: Xử lý nghiệp vụ frontmatter strings | Gọi tới: cleanMetadataValue.
func frontmatterStrings(content, wantedKey string) ([]string, bool) {
	content = strings.TrimPrefix(content, "\uFEFF")
	lines := strings.Split(content, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return nil, false
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return nil, false
	}
	parts := strings.Split(wantedKey, ".")
	var parents []metadataParent
	for i := 1; i < end; i++ {
		raw := strings.TrimRight(lines[i], "\r\t ")
		indent := len(raw) - len(strings.TrimLeft(raw, " \t"))
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		for len(parents) > 0 && indent <= parents[len(parents)-1].indent {
			parents = parents[:len(parents)-1]
		}
		path := make([]string, 0, len(parents)+1)
		for _, parent := range parents {
			path = append(path, parent.key)
		}
		path = append(path, key)
		if len(path) != len(parts) {
			if value = cleanMetadataValue(value); value == "" {
				parents = append(parents, metadataParent{key: key, indent: indent})
			}
			continue
		}
		match := true
		for n := range parts {
			if !strings.EqualFold(path[n], parts[n]) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		value = cleanMetadataValue(value)
		if value == "" {
			var values []string
			for _, raw := range lines[i+1 : end] {
				trimmed := strings.TrimSpace(raw)
				if trimmed == "" {
					continue
				}
				if len(raw)-len(strings.TrimLeft(raw, " \t")) <= indent {
					break
				}
				if strings.HasPrefix(trimmed, "- ") {
					values = append(values, cleanMetadataValue(trimmed[2:]))
				}
			}
			return values, true
		}
		if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
			value = strings.TrimSpace(value[1 : len(value)-1])
			var values []string
			for _, item := range strings.Split(value, ",") {
				if item = cleanMetadataValue(item); item != "" {
					values = append(values, item)
				}
			}
			return values, true
		}
		return []string{cleanMetadataValue(value)}, true
	}
	return nil, false
}

// [metadataParent] Cấu trúc dữ liệu (struct) biểu diễn metadata parent (internal/skills/platform.go).
type metadataParent struct {
	key    string
	indent int
}

// [cleanMetadataValue] Tác dụng: Xử lý nghiệp vụ clean metadata value | Tệp: internal/skills/platform.go.
func cleanMetadataValue(value string) string {
	value, _, _ = strings.Cut(strings.TrimSpace(value), " #")
	return strings.Trim(strings.TrimSpace(value), "\"'")
}
