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
	regexp.MustCompile("(?i)(\\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|password|passwd|client[_-]?secret|secret[_-]?key)\\b\\s*[:=]\\s*)([^\\s\\\"'`,;]+)"),
	regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`),
	regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9_]{20,}|AKIA[A-Z0-9]{16}|AIza[0-9A-Za-z_-]{35})\b`),
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
}

var quotedMemorySecret = regexp.MustCompile(`(?i)(\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|auth[_-]?token|password|passwd|client[_-]?secret|secret[_-]?key)\b"?\s*[:=]\s*")[^"\r\n]*"`)

// [redactMemoryEgress] Tác dụng: Xử lý nghiệp vụ redact bộ nhớ dài hạn egress | Gọi tới: quotedMemorySecret.ReplaceAllString, pattern.ReplaceAllString.
func redactMemoryEgress(value string) string {
	value = quotedMemorySecret.ReplaceAllString(value, `${1}[REDACTED]"`)
	for index, pattern := range memorySecretPatterns {
		replacement := "[REDACTED]"
		if index == 0 {
			replacement = "$1[REDACTED]"
		}
		value = pattern.ReplaceAllString(value, replacement)
	}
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
