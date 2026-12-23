package agent

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Scope counts to the actual time filter reported by the search capability.
// Untimed fallback results cannot satisfy the earlier freshness check.
type nativeSearchCoverage struct {
	timeRange, dateField string
	requested, verified  int
	otherSources         bool
	otherTaskEvidence    bool
}

func (c *nativeSearchCoverage) observe(receipt ExecutionReceipt) {
	meta := receipt.Metadata
	if receipt.CanonicalID == "search_web" {
		period := meta["search_time_range"]
		if meta["search_evidence_present"] != "true" || period == "" || period == "any" {
			return
		}
		requested, requestedErr := strconv.Atoi(meta["search_requested_count"])
		verified, verifiedErr := strconv.Atoi(meta["search_verified_matched_count"])
		if requestedErr != nil || verifiedErr != nil || requested < 1 || verified < 0 {
			return
		}
		if c.requested == 0 {
			c.timeRange, c.dateField = period, meta["search_date_field"]
		}
		if c.timeRange == period && c.dateField == meta["search_date_field"] {
			c.requested = max(c.requested, requested)
			c.verified = max(c.verified, verified)
		}
		return
	}
	if receipt.CanonicalID == "fetch_web_request" {
		status, _ := strconv.Atoi(meta["fetch_status_code"])
		delivered, _ := strconv.Atoi(meta["fetch_delivered_bytes"])
		c.otherSources = c.otherSources || status >= 200 && status < 300 && delivered > 0
	} else if strings.HasPrefix(receipt.CanonicalID, "mcp__") {
		c.otherSources = true
	} else if receipt.CanonicalID != "" {
		// The caller supplies verified non-discovery observations. A web
		// shortfall must not erase work completed by another tool.
		c.otherTaskEvidence = true
	}
}

func (c nativeSearchCoverage) onlyUnverified() bool {
	return c.requested > 0 && c.verified == 0 && !c.otherSources
}

func (c nativeSearchCoverage) guidance() string {
	if c.requested == 0 || c.verified >= c.requested {
		return ""
	}
	return fmt.Sprintf("The time-filtered search found fewer dated matches than requested (%s). Untimed or wider searches do not meet that filter. If the results identify a primary source, use fetch_web_request to read it before running another broad search. Keep the requested date and cite the sources you actually read. In the user-facing answer, report results and limitations in plain language. Leave tool counters and backend diagnostics in the tool history. Keep successful results from other requested steps.", c.timeRange)
}

func nativeSearchResultForModel(result string, receipt *ExecutionReceipt) string {
	if receipt == nil || receipt.CanonicalID != "search_web" || receipt.Metadata["search_evidence_present"] != "true" {
		return result
	}
	const marker = "\n<search_web_metadata_json>"
	beforeMetadata, _, found := strings.Cut(result, marker)
	if !found {
		return result
	}
	header, entries, found := strings.Cut(beforeMetadata, "\n\n")
	if !found || !strings.HasPrefix(header, "### Search Results for: ") {
		return result
	}
	queryHeading, _, _ := strings.Cut(header, "\n")
	return queryHeading + "\n\n" + strings.TrimSpace(entries)
}

func (c nativeSearchCoverage) qualify(raw json.RawMessage, query string) (json.RawMessage, bool, error) {
	if c.requested == 0 {
		return raw, false, nil
	}
	var message map[string]any
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, false, err
	}
	original, _ := message["content"].(string)
	answer := original
	if c.onlyUnverified() && !c.otherTaskEvidence {
		answer = "I couldn't find results that match the requested dates."
		if detectHostReportLanguage(query, "") == HostReportLangVietnamese {
			answer = "Tôi chưa tìm được kết quả đúng khoảng thời gian bạn yêu cầu."
		}
	} else if strings.Contains(original, "verified_matched=") {
		// Drop diagnostic lines copied verbatim from search_web. Keep nearby
		// explanations and results from the other tools.
		lines := strings.Split(original, "\n")
		kept := lines[:0]
		for _, line := range lines {
			if !strings.HasPrefix(strings.TrimLeft(line, " \t>-*`"), "verified_matched=") {
				kept = append(kept, line)
			}
		}
		answer = strings.TrimSpace(strings.Join(kept, "\n"))
	}
	if answer == original || answer == "" {
		return raw, false, nil
	}
	message["content"] = answer
	qualified, err := json.Marshal(message)
	return qualified, true, err
}

// A bare request for today's repositories means newly created repositories.
// Leave ranking, trending, named hosts, and other qualified requests to the model.
var simpleDailyRepositorySearch = regexp.MustCompile(`(?i)^(?:(?:hãy )?(?:kiếm|tìm|tìm kiếm|liệt kê)(?: cho tôi| cho mình)? |(?:please )?(?:find|list|show me|give me) )([1-9][0-9]?) (?:(?:new |mới )?(?:repo(?:sitories|s)?|kho mã nguồn)(?: (?:được tạo|tạo mới|created))?) (?:today|hôm nay)[.!?]?$`)

var repositoryIdentity = regexp.MustCompile(`^[a-zA-Z0-9_.-]+(/[a-zA-Z0-9_.-]+)+$`)

type dailyRepositorySearch struct {
	limit    int
	day, end time.Time
}

func newDailyRepositorySearch(goal string, now time.Time) dailyRepositorySearch {
	match := simpleDailyRepositorySearch.FindStringSubmatch(strings.Join(strings.Fields(goal), " "))
	if match == nil {
		return dailyRepositorySearch{}
	}
	limit, _ := strconv.Atoi(match[1])
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return dailyRepositorySearch{limit: limit, day: day, end: day.AddDate(0, 0, 1)}
}

func (d dailyRepositorySearch) guidance() string {
	if d.limit == 0 {
		return ""
	}
	return fmt.Sprintf("Use a first-party public repository API with fetch_web_request first. Find %d repositories created in [%s, %s). Request repository name, html_url, created_at and a repository type field such as default_branch. Keep the explicit UTC time bounds when paging. Only those verified records count. Do not use trending pages, raw HTML or terminal scripts for this lookup.", d.limit, d.day.UTC().Format(time.RFC3339), d.end.UTC().Format(time.RFC3339))
}

func (d dailyRepositorySearch) verified(calls []ToolCall, excluded func(any) bool, now time.Time) []HostStructuredEvidenceRecord {
	if d.limit == 0 {
		return nil
	}
	var receipts []ExecutionReceipt
	for _, call := range calls {
		r := call.Receipt
		if r == nil || r.CanonicalID != "fetch_web_request" || r.Metadata["fetch_json_structured"] != "true" {
			continue
		}
		status, _ := strconv.Atoi(r.Metadata["fetch_status_code"])
		if status >= 200 && status < 300 {
			receipts = append(receipts, *r)
		}
	}
	ledger := BuildHostStructuredEvidenceLedger(receipts)
	if ledger == nil {
		return nil
	}
	results := make([]HostStructuredEvidenceRecord, 0, d.limit)
	for _, rec := range ledger.Records {
		created, err := time.Parse(time.RFC3339, rec.CreatedAt)
		if err != nil || created.Before(d.day) || !created.Before(d.end) || created.After(now) ||
			rec.ResourceType != "repository" || !repositoryIdentity.MatchString(rec.Identity) || excluded(rec.Identity) ||
			excluded(rec.URL) || excluded(rec.SourceURL) || excluded(rec.CreatedAt) {
			continue
		}
		source, err := url.Parse(rec.SourceURL)
		repo, repoErr := url.Parse(rec.URL)
		if err != nil || repoErr != nil || source.Scheme != "https" || repo.Scheme != "https" ||
			source.User != nil || repo.User != nil || repo.Hostname() == "" ||
			(source.Hostname() != repo.Hostname() && source.Hostname() != "api."+repo.Hostname()) ||
			strings.Trim(repo.Path, "/") != rec.Identity {
			continue
		}
		repo.RawQuery, repo.Fragment, repo.ForceQuery = "", "", false
		// Keep public search controls without copying authentication or tracking parameters.
		query := url.Values{}
		for key, values := range source.Query() {
			switch key {
			case "q", "query", "search", "created", "created_after", "created_before",
				"page", "per_page", "limit", "offset", "sort", "order", "order_by", "sort_by":
				query[key] = values
			}
		}
		source.RawQuery, source.Fragment, source.ForceQuery = query.Encode(), "", false
		rec.URL, rec.SourceURL = repo.String(), source.String()
		results = append(results, rec)
		if len(results) == d.limit {
			break
		}
	}
	return results
}

func (d dailyRepositorySearch) render(records []HostStructuredEvidenceRecord, query string) string {
	vi := detectHostReportLanguage(query, "") == HostReportLangVietnamese
	format := "Repositories created on %s (%s)"
	empty := "I couldn't find repositories created on %s (%s)."
	shortfall := "I found %d matching repositories and couldn't confirm any more for that day."
	source := "Source"
	if vi {
		format = "Repo được tạo ngày %s (%s)"
		empty = "Tôi chưa tìm được repo được tạo ngày %s (%s)."
		shortfall = "Tôi tìm được %d repo đúng ngày và chưa có thêm kết quả phù hợp."
		source = "Nguồn"
	}
	day, zone := d.day.Format(time.DateOnly), d.day.Location()
	if len(records) == 0 {
		return fmt.Sprintf(empty, day, zone)
	}
	var b strings.Builder
	fmt.Fprintf(&b, format, day, zone)
	for i, rec := range records {
		created, _ := time.Parse(time.RFC3339, rec.CreatedAt)
		fmt.Fprintf(&b, "\n%d. [%s](<%s>) · %s · [%s](<%s>)", i+1, rec.Identity, rec.URL,
			created.In(d.day.Location()).Format(time.RFC3339), source, rec.SourceURL)
	}
	if len(records) < d.limit {
		b.WriteString("\n\n")
		fmt.Fprintf(&b, shortfall, len(records))
	}
	return b.String()
}
