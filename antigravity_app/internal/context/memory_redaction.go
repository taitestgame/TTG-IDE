// ============================================================================
// TỆP: internal/context/memory_redaction.go
// MỤC ĐÍCH: Che dữ liệu nhạy cảm trước khi bộ nhớ gửi ra ngoài hoặc hiển thị lại.
// LIÊN KẾT: redactMemoryEgress và RedactRecallText được memory.go/memory_provider.go và nơi hiển thị recall gọi.
// ============================================================================

package context

import (
	"regexp"
	"strings"
)

var memorySecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`),
	regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9_]{20,}|AKIA[A-Z0-9]{16}|AIza[0-9A-Za-z_-]{35})\b`),
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
}

var memoryAssignment = regexp.MustCompile("(?i)\\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|password|passwd|client[_-]?secret|secret[_-]?key|api[_-]?token|private[_-]?key)\\b[\"']?\\s*[:=]\\s*")

// Consume escaped quotes as part of the value. Fail closed for unfinished strings.
func redactAssignments(s string) string {
	var out strings.Builder
	for {
		loc := memoryAssignment.FindStringIndex(s)
		if loc == nil {
			out.WriteString(s)
			return out.String()
		}
		out.WriteString(s[:loc[1]])
		s = s[loc[1]:]
		if len(s) == 0 {
			return out.String()
		}
		quote := s[0]
		if quote != '\'' && quote != '"' && quote != 96 {
			end := strings.IndexAny(s, " \t\r\n,;}")
			if end < 0 {
				end = len(s)
			}
			out.WriteString("[REDACTED]")
			s = s[end:]
			continue
		}
		out.WriteByte(quote)
		out.WriteString("[REDACTED]")
		out.WriteByte(quote)
		i := 1
		for i < len(s) {
			c := s[i]
			i++
			if c == '\\' && i < len(s) {
				i++
				continue
			}
			if c == quote {
				break
			}
		}
		s = s[i:]
	}
}

func sanitizedStrings(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = redactMemoryEgress(v)
	}
	return out
}

func sanitizedMemory(v ProjectMemory) ProjectMemory {
	v.ProjectName = redactMemoryEgress(v.ProjectName)
	v.TechStack = redactMemoryEgress(v.TechStack)
	v.Architecture = redactMemoryEgress(v.Architecture)
	v.Database = redactMemoryEgress(v.Database)
	v.Rules = sanitizedStrings(v.Rules)
	v.Lessons = sanitizedStrings(v.Lessons)
	return v
}
func redactMemoryEgress(value string) string {
	for _, pattern := range memorySecretPatterns {
		value = pattern.ReplaceAllString(value, "[REDACTED]")
	}
	value = redactAssignments(value)
	return strings.TrimSpace(value)
}

// RedactRecallText reuses the memory secret policy for locally retrieved excerpts.
// [RedactRecallText] Tác dụng: Xử lý nghiệp vụ redact recall text | Gọi tới: redactMemoryEgress.
func RedactRecallText(value string) string { return redactMemoryEgress(value) }

// TruncateUTF8BytesSafe truncates s to at most maxBytes without splitting multi-byte UTF-8 runes.
func TruncateUTF8BytesSafe(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		cut = i
	}
	return s[:cut]
}
