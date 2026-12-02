package agent

import (
	"regexp"
	"strings"
)

var todayConstraint = regexp.MustCompile(`(?i)(?:^|[^\pL\pN])(?:today(?:'s)?|hôm\s+nay)(?:$|[^\pL\pN])`)
var competingCalendarConstraint = regexp.MustCompile(`(?i)(?:^|[^\pL\pN])(?:yesterday|tomorrow|(?:this|last|next)\s+(?:week|month|year)|last\s+24\s*hours|hôm\s+qua|ngày\s+mai|(?:tuần|tháng|năm)\s+(?:này|trước|sau))(?:$|[^\pL\pN])`)

// Bind an unambiguous calendar literal from user text only. This does not
// select a tool, classify a task, or infer the timestamp field of a record.
func explicitUserCalendarWindow(userText string) string {
	unquoted, _ := StripQuotedAndCodeSpans(userText)
	if todayConstraint.MatchString(unquoted) && !competingCalendarConstraint.MatchString(unquoted) {
		return "today"
	}
	return ""
}

func adviseSearchCalendarMismatch(userText string, arguments map[string]any) string {
	if explicitUserCalendarWindow(userText) != "today" {
		return ""
	}
	window, _ := arguments["time_range"].(string)
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "today", "day", "d":
		return ""
	default:
		return "\n\n[HOST GOAL CONSTRAINT] The user's time window remains today in the user's calendar. The search used a different window, so it does not satisfy this constraint. Use an authorized structured source and verify the appropriate timestamp field for the requested entity. A trending list does not establish creation, update, or publication time."
	}
}
