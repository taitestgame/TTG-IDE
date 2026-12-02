package agent

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var calendarLiterals = []struct {
	window string
	text   *regexp.Regexp
}{
	{"today", calendarWords("today(?:'s)?|hôm\\s+nay")},
	{"yesterday", calendarWords("yesterday|hôm\\s+qua")},
	{"last_24h", calendarWords("(?:last|past)\\s+24\\s+hours|24\\s+giờ\\s+qua")},
	{"last_7_days", calendarWords("(?:last|past)\\s+7\\s+days|7\\s+ngày\\s+qua")},
	{"last_30_days", calendarWords("(?:last|past)\\s+30\\s+days|30\\s+ngày\\s+qua")},
}

func calendarWords(expression string) *regexp.Regexp {
	return regexp.MustCompile("(?i)(?:^|[^\\pL\\pN])(?:" + expression + ")(?:$|[^\\pL\\pN])")
}

var competingCalendarConstraint = calendarWords("tomorrow|(?:this|last|next)\\s+(?:week|month|year)|ngày\\s+mai|(?:tuần|tháng|năm)\\s+(?:này|trước|sau)")
var calendarDateLiteral = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:\s*\.\.\s*\d{4}-\d{2}-\d{2})?\b`)
var explicitLatest = calendarWords("latest|newest|mới\\s+nhất")
var explicitEarliest = calendarWords("oldest|earliest|cũ\\s+nhất")
var explicitCreated = calendarWords("created|được\\s+tạo|tạo\\s+ngày")
var explicitPublished = calendarWords("published|công\\s+bố|xuất\\s+bản")
var explicitUpdated = calendarWords("updated|cập\\s+nhật")
var explicitFixedTimezone = regexp.MustCompile("(?i)\\b(?:UTC|GMT)[+-]\\d{1,2}(?::?\\d{2})?\\b")
var isolatedGoalCount = regexp.MustCompile(`(?:^|\s)([1-9]\d{0,3})(?:\s|$)`)

// Bind unambiguous user-supplied constraints. These literals do not identify
// domains, choose tools, or confer permission.
func explicitUserCalendarWindow(userText string) string {
	unquoted, _ := StripQuotedAndCodeSpans(userText)
	if competingCalendarConstraint.MatchString(unquoted) {
		return ""
	}
	dates := calendarDateLiteral.FindAllString(unquoted, -1)
	var window string
	if len(dates) == 1 {
		window = strings.ReplaceAll(dates[0], " ", "")
	} else if len(dates) > 1 {
		return ""
	}
	for _, literal := range calendarLiterals {
		if literal.text.MatchString(unquoted) {
			if window != "" {
				return ""
			}
			window = literal.window
		}
	}
	return window
}

func explicitGoalOrder(userText string) string {
	unquoted, _ := StripQuotedAndCodeSpans(userText)
	switch newest, oldest := explicitLatest.MatchString(unquoted), explicitEarliest.MatchString(unquoted); {
	case newest && !oldest:
		return "timestamp_desc"
	case oldest && !newest:
		return "timestamp_asc"
	default:
		return ""
	}
}

func explicitGoalTimestampField(userText string) string {
	unquoted, _ := StripQuotedAndCodeSpans(userText)
	created := explicitCreated.MatchString(unquoted)
	published := explicitPublished.MatchString(unquoted)
	updated := explicitUpdated.MatchString(unquoted)
	switch {
	case created && !published && !updated:
		return "created_at"
	case !created && published && !updated:
		return "published_at"
	case !created && !published && updated:
		return "updated_at"
	default:
		return ""
	}
}

func explicitGoalTimezone(userText string) string {
	unquoted, _ := StripQuotedAndCodeSpans(userText)
	candidates := explicitFixedTimezone.FindAllString(unquoted, -1)
	if len(candidates) != 1 {
		return ""
	}
	return strings.ToUpper(candidates[0])
}

func explicitRankedGoalCount(userText string) int {
	unquoted, _ := StripQuotedAndCodeSpans(userText)
	unquoted = explicitFixedTimezone.ReplaceAllString(calendarDateLiteral.ReplaceAllString(unquoted, ""), "")
	for _, literal := range calendarLiterals {
		unquoted = literal.text.ReplaceAllString(unquoted, " ")
	}
	matches := isolatedGoalCount.FindAllStringSubmatch(strings.Join(strings.Fields(unquoted), "  "), -1)
	if len(matches) != 1 {
		return 0
	}
	count, _ := strconv.Atoi(matches[0][1])
	return count
}

func adviseSearchCalendarMismatch(userText string, arguments map[string]any) string {
	want := explicitUserCalendarWindow(userText)
	if want == "" {
		return ""
	}
	window, _ := arguments["time_range"].(string)
	window = strings.ToLower(strings.TrimSpace(window))
	if window == want || (want == "today" && (window == "day" || window == "d")) {
		return ""
	}
	return fmt.Sprintf("\n\n[HOST GOAL CONSTRAINT] The user's calendar window remains %s. The search used a different window. Verify the requested timestamp field using an authorized source.", want)
}

func bindGoalWindow(c *GoalConstraints, ref time.Time, hostCalendar bool) {
	if c.TimeWindow == "" {
		return
	}
	if c.Timezone == "" && hostCalendar {
		c.Timezone = ref.Format("-07:00")
	}
	loc, ok := parseGoalTimezone(c.Timezone)
	if !ok {
		return
	}
	start, end, ok := resolveGoalTimeWindow(c.TimeWindow, ref.In(loc), loc)
	if !ok {
		return
	}
	c.WindowStart = start.UTC().Format(time.RFC3339Nano)
	c.WindowEnd = end.UTC().Format(time.RFC3339Nano)
}
