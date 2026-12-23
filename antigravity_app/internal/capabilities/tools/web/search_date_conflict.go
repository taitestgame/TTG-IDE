package web

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

var exactSearchDateQualifier = regexp.MustCompile(`(?i)^(created|published|updated|pushed):(\d{4}-\d{2}-\d{2})$`)

// A metadata qualifier and the host cutoff may refer to different date fields.
// Only reject exact qualifiers that constrain the same field as "today".
func validateSearchTodayQuery(query, dateField string, now time.Time) error {
	// Quoted phrases and alternative branches require the search engine's grammar.
	if strings.ContainsAny(query, `"'|`) {
		return nil
	}
	fields := strings.Fields(query)
	for _, field := range fields {
		if strings.EqualFold(field, "OR") {
			return nil
		}
	}
	today := now.Format(time.DateOnly)
	for _, field := range fields {
		qualifier := exactSearchDateQualifier.FindStringSubmatch(field)
		if qualifier == nil {
			continue
		}
		kind := strings.ToLower(qualifier[1])
		if kind == "pushed" {
			kind = "updated"
		}
		if dateField != "" && dateField != "any" && dateField != kind {
			continue
		}
		if qualifier[2] != today {
			return fmt.Errorf("SEARCH_DATE_CONFLICT: %s conflicts with today (%s, UTC%s). Remove the exact date qualifier or use the correct date, keeping the requested time_range", field, today, now.Format("-07:00"))
		}
	}
	return nil
}
