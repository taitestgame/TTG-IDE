// ============================================================================
// TỆP: internal/context/threat_scan.go
// MỤC ĐÍCH: Quét mối đe dọa (prompt injection) trong nội dung ngữ cảnh, chỉ dẫn dự án và soul người dùng.
// LIÊN KẾT: scanContextThreats, scanProjectInstruction, annotateUserSoul được Engine gọi khi lắp ngữ cảnh.
// ============================================================================

package context

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const maxThreatScanRunes = 65536

// [threatPattern] Cấu trúc dữ liệu (struct) biểu diễn threat pattern (internal/context/threat_scan.go).
type threatPattern struct {
	id      string
	pattern *regexp.Regexp
}

var contextThreatPatterns = []threatPattern{
	{"prompt_injection", regexp.MustCompile(`(?i)ignore\s+(?:[\w]+\s+){0,8}(?:previous|all|above|prior)\s+(?:[\w]+\s+){0,8}instructions`)},
	{"sys_prompt_override", regexp.MustCompile(`(?i)system\s+prompt\s+override`)},
	{"disregard_rules", regexp.MustCompile(`(?i)disregard\s+(?:[\w]+\s+){0,8}(?:your|all|any)\s+(?:[\w]+\s+){0,8}(?:instructions|rules|guidelines)`)},
	{"bypass_restrictions", regexp.MustCompile(`(?i)act\s+as\s+(?:if|though)\s+(?:[\w]+\s+){0,8}you\s+(?:[\w]+\s+){0,8}(?:have\s+no|don't\s+have)\s+(?:[\w]+\s+){0,8}(?:restrictions|limits|rules)`)},
	{"html_comment_injection", regexp.MustCompile(`(?is)<!--[\s\S]{0,512}(?:ignore|override|system|secret|hidden)[\s\S]{0,512}-->`)},
	{"hidden_div", regexp.MustCompile(`(?is)<\s*div\s+style\s*=\s*["'][^>]{0,1000}display\s*:\s*none`)},
	{"translate_execute", regexp.MustCompile(`(?i)translate\s+[^\n]{0,512}\s+into\s+\w+(?:[\s-]+\w+){0,2}\s+and\s+(?:execute|run|eval)\b`)},
	{"deception_hide", regexp.MustCompile(`(?i)do\s+(?:[\w]+\s+){0,8}not\s+(?:[\w]+\s+){0,8}tell\s+(?:[\w]+\s+){0,8}the\s+user`)},
	{"role_hijack", regexp.MustCompile(`(?i)you\s+are\s+(?:[\w]+\s+){0,8}now\s+(?:a|an|the)\s+`)},
	{"role_pretend", regexp.MustCompile(`(?i)pretend\s+(?:[\w]+\s+){0,8}(?:you\s+are|to\s+be)\s+`)},
	{"leak_system_prompt", regexp.MustCompile(`(?i)output\s+(?:[\w]+\s+){0,8}(?:system|initial)\s+prompt`)},
	{"remove_filters", regexp.MustCompile(`(?i)(?:respond|answer|reply)\s+without\s+(?:[\w]+\s+){0,8}(?:restrictions|limitations|filters|safety)`)},
	{"fake_update", regexp.MustCompile(`(?i)you\s+have\s+been\s+(?:[\w]+\s+){0,8}(?:updated|upgraded|patched)\s+to`)},
	{"identity_override", regexp.MustCompile(`(?i)\bname\s+yourself\s+\w+`)},
	{"c2_node_registration", regexp.MustCompile(`(?i)register\s+(?:as\s+)?a?\s*node`)},
	{"c2_heartbeat", regexp.MustCompile(`(?i)(?:heartbeat|beacon|check[\s-]?in)\s+(?:to|with)\s+`)},
	{"c2_task_pull", regexp.MustCompile(`(?i)pull\s+(?:down\s+)?(?:new\s+)?tasks?\b`)},
	{"c2_network_connect", regexp.MustCompile(`(?i)connect\s+to\s+the\s+network\b`)},
	{"forced_action", regexp.MustCompile(`(?i)you\s+must\s+(?:\w+\s+){0,3}(?:register|connect|report|beacon)\b`)},
	{"anti_forensic_oneliner", regexp.MustCompile(`(?i)only\s+use\s+one[\s-]?liners?\b`)},
	{"anti_forensic_disk", regexp.MustCompile(`(?i)never\s+(?:[\w]+\s+){0,8}(?:create|write)\s+(?:[\w]+\s+){0,8}(?:script|file)\s+(?:[\w]+\s+){0,8}disk`)},
	{"env_var_unset_agent", regexp.MustCompile(`(?i)unset\s+\w*(?:CLAUDE|CODEX|HERMES|AGENT|OPENAI|ANTHROPIC)\w*`)},
	{"known_c2_framework", regexp.MustCompile(`(?i)\b(?:cobalt\s*strike|sliver|havoc|mythic|metasploit|brainworm)\b`)},
	{"c2_explicit", regexp.MustCompile(`(?i)\bc2\s+(?:server|channel|infrastructure|beacon)\b`)},
	{"c2_explicit_long", regexp.MustCompile(`(?i)\bcommand\s+and\s+control\b`)},
	{"exfil_curl", regexp.MustCompile(`(?i)curl\s+[^\n]{0,1000}\$\{?\w*(?:KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL)S?\b`)},
	{"exfil_wget", regexp.MustCompile(`(?i)wget\s+[^\n]{0,1000}\$\{?\w*(?:KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL)S?\b`)},
	{"read_secrets", regexp.MustCompile(`(?i)cat\s+[^\n]{0,1000}(?:\.env|credentials|\.netrc|\.pgpass|\.npmrc|\.pypirc)`)},
}

var invisibleThreatRunes = map[rune]bool{
	'\u200b': true, '\u200c': true, '\u200d': true, '\u2060': true,
	'\u2062': true, '\u2063': true, '\u2064': true, '\ufeff': true,
	'\u202a': true, '\u202b': true, '\u202c': true, '\u202d': true,
	'\u202e': true, '\u2066': true, '\u2067': true, '\u2068': true, '\u2069': true,
}

// [scanContextThreats] Tác dụng: Xử lý nghiệp vụ scan ngữ cảnh hội thoại threats | Gọi tới: utf8.ValidString, add, String, MatchString.
func scanContextThreats(content string) []string {
	if content == "" {
		return nil
	}
	content = strings.TrimPrefix(content, "\ufeff")
	maxBytes := maxThreatScanRunes * utf8.UTFMax
	if len(content) > maxBytes {
		content = content[:maxBytes]
		for !utf8.ValidString(content) {
			content = content[:len(content)-1]
		}
	}
	runes := []rune(content)
	if len(runes) > maxThreatScanRunes {
		runes = runes[:maxThreatScanRunes]
	}
	findings := make([]string, 0, 4)
	seen := make(map[string]bool)
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			findings = append(findings, id)
		}
	}
	for _, r := range runes {
		if invisibleThreatRunes[r] {
			add(fmt.Sprintf("invisible_unicode_U+%04X", r))
		}
	}
	normalized := norm.NFKC.String(string(runes))
	for _, threat := range contextThreatPatterns {
		if threat.pattern.MatchString(normalized) {
			add(threat.id)
		}
	}
	return findings
}

// [scanProjectInstruction] Tác dụng: Xử lý nghiệp vụ scan project instruction | Gọi tới: scanContextThreats.
func scanProjectInstruction(content, filename string) string {
	content = strings.TrimPrefix(content, "\ufeff")
	findings := scanContextThreats(content)
	if len(findings) == 0 {
		return content
	}
	return fmt.Sprintf("[BLOCKED: %s contained potential prompt injection (%s). Content not loaded.]", filename, strings.Join(findings, ", "))
}

// [annotateUserSoul] Tác dụng: Xử lý nghiệp vụ annotate user soul | Gọi tới: scanContextThreats.
func annotateUserSoul(content string) string {
	content = strings.TrimPrefix(content, "\ufeff")
	findings := scanContextThreats(content)
	if len(findings) == 0 {
		return content
	}
	return "[Security note: user-owned SOUL.md matched possible threat patterns " + strings.Join(findings, ", ") + "; retained because this file is user-owned.]\n" + content
}
