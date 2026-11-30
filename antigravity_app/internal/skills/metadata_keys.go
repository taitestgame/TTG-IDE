// ============================================================================
// TỆP: internal/skills/metadata_keys.go
// MỤC ĐÍCH: Đọc các khóa metadata trong frontmatter SKILL.md qua nhiều namespace (ttgide ưu tiên, hermes tương thích).
// LIÊN KẾT: Được platform.go, skill_config.go, skill_prompt_extras.go, loader.go dùng qua metadataStrings/metadataScalar.
// ============================================================================

package skills

import "strings"

// MetadataKeys are the frontmatter namespaces a SKILL.md may use. TTG IDE's
// name is canonical; the TTG IDE name stays accepted so skills written for the
// upstream catalog keep working unchanged.
var MetadataKeys = []string{"ttgide", "hermes"}

// isMetadataNamespace reports whether a frontmatter key names a supported
// metadata namespace.
// [isMetadataNamespace] Tác dụng: Kiểm tra điều kiện metadata namespace | Tệp: internal/skills/metadata_keys.go.
func isMetadataNamespace(key string) bool {
	for _, candidate := range MetadataKeys {
		if strings.EqualFold(strings.TrimSpace(key), candidate) {
			return true
		}
	}
	return false
}

// metadataPaths returns the frontmatter paths for a metadata suffix, canonical
// first. Callers try them in order, so a skill that declares both wins on the
// TTG IDE value.
// [metadataPaths] Tác dụng: Xử lý nghiệp vụ metadata paths | Tệp: internal/skills/metadata_keys.go.
func metadataPaths(suffix string) []string {
	paths := make([]string, 0, len(MetadataKeys))
	for _, key := range MetadataKeys {
		paths = append(paths, "metadata."+key+"."+suffix)
	}
	return paths
}

// metadataStrings reads a metadata list value, trying each namespace in order
// and returning the first that is present.
// [metadataStrings] Tác dụng: Xử lý nghiệp vụ metadata strings | Gọi tới: metadataPaths, frontmatterStrings.
func metadataStrings(content, suffix string) ([]string, bool) {
	for _, path := range metadataPaths(suffix) {
		if values, ok := frontmatterStrings(content, path); ok {
			return values, true
		}
	}
	return nil, false
}

// metadataScalar reads a single metadata string value across namespaces.
// [metadataScalar] Tác dụng: Xử lý nghiệp vụ metadata scalar | Gọi tới: metadataStrings.
func metadataScalar(content, suffix string) string {
	values, _ := metadataStrings(content, suffix)
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(values[0])
}
