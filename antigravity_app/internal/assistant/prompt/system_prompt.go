// File: internal/assistant/prompt/system_prompt.go
// Purpose: Dynamic Assistant turn context envelope (session recall, retrieved RAG evidence,
//          and authoritative system timestamp). Core prompt instructions are owned once
//          by internal/agent/prompt_composer.go to prevent duplication across roles/profiles.

package prompt

import (
	"strings"
	"time"
	"unicode/utf8"
)

// SystemPrompt holds the canonical English Assistant role summary for standalone callers.
// During AgentRuntime execution, ComposeUnifiedSystemPrompt owns the full 10-section prompt.
const SystemPrompt = `You are TTG Assistant, the personal AI coordinator built into **TTG IDE** (ttgide.exe) across Desktop and Telegram.`

// CompactSystemPrompt aliases SystemPrompt; Full and Compact share one unified prompt composer.
const CompactSystemPrompt = SystemPrompt

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// BuildTurnSystemPrompt formats only the turn-specific dynamic Assistant context (recall, RAG
// evidence, and authoritative system clock) so ComposeUnifiedSystemPrompt merges it under Section 8
// without repeating identity, security, or tool instructions.
func BuildTurnSystemPrompt(recall, knowledge string, now time.Time) string {
	return BuildTurnSystemPromptForProfile("full", recall, knowledge, now)
}

// BuildTurnSystemPromptForProfile formats the dynamic Assistant turn context for Full or Compact profile.
// Uses the caller's provided time.Location (falling back to time.Local when unset) plus UTC, never hardcoding a fixed timezone.
func BuildTurnSystemPromptForProfile(profile, recall, knowledge string, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	localTime := now
	if localTime.Location() == nil {
		localTime = localTime.In(time.Local)
	}
	var sb strings.Builder
	sb.WriteString("[ASSISTANT TURN DYNAMIC CONTEXT]\n")
	sb.WriteString("Current system time: " + localTime.Format("2006-01-02 15:04:05 -07:00 (MST)") + " | UTC: " + localTime.UTC().Format("2006-01-02 15:04:05Z") + " (authoritative for relative date/time questions).\n")
	isCompact := strings.EqualFold(strings.TrimSpace(profile), "compact")
	if trimmedRecall := strings.TrimSpace(recall); trimmedRecall != "" {
		if isCompact && len(trimmedRecall) > 1200 {
			trimmedRecall = truncateUTF8Bytes(trimmedRecall, 1200) + "... [truncated for compact profile]"
		}
		sb.WriteString(trimmedRecall + "\n")
	}
	if trimmedKnowledge := strings.TrimSpace(knowledge); trimmedKnowledge != "" {
		if isCompact && len(trimmedKnowledge) > 1600 {
			trimmedKnowledge = truncateUTF8Bytes(trimmedKnowledge, 1600) + "... [truncated for compact profile]"
		}
		sb.WriteString(trimmedKnowledge + "\n")
	}
	return strings.TrimSpace(sb.String())
}
