package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

type webRoundTripFunc func(*http.Request) (*http.Response, error)

func (f webRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func webMockResp(status int, ct, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{ct}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func extractReportJSON(t *testing.T, output string) SearchWebReport {
	t.Helper()
	const startTag = "<search_web_metadata_json>\n"
	const endTag = "\n</search_web_metadata_json>"
	s := strings.Index(output, startTag)
	e := strings.Index(output, endTag)
	if s < 0 || e < 0 || e <= s+len(startTag) {
		t.Fatalf("missing <search_web_metadata_json> in output:\n%s", output)
	}
	var rep SearchWebReport
	if err := json.Unmarshal([]byte(output[s+len(startTag):e]), &rep); err != nil {
		t.Fatalf("invalid SearchWebReport JSON: %v", err)
	}
	return rep
}

func TestSearchWebIntelligence_NoSilentRSSPadding_Dedup_TypeAndTimeFilter(t *testing.T) {
	origTransport := http.DefaultTransport
	origClock := searchWebClock
	defer func() {
		http.DefaultTransport = origTransport
		searchWebClock = origClock
	}()

	locICT := time.FixedZone("ICT", 7*3600)
	searchWebClock = func() time.Time {
		return time.Date(2026, 12, 1, 17, 33, 11, 0, locICT)
	}

	ddgHTML := `<html><body>
<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Ftrending">Trending repositories on GitHub today</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Ftrending">Trending listing</a></div>
<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Ftopics%2Ftrending-repositories">trending-repositories topic</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Ftopics%2Ftrending-repositories">Topic page</a></div>
<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Falpha-tool%3Futm_source%3Dddg">acme/alpha-tool</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Falpha-tool%3Futm_source%3Dddg">Alpha tool repo</a></div>
<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Falpha-tool%2F%23readme">acme/alpha-tool duplicate</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Facme%2Falpha-tool%2F%23readme">Duplicate with fragment</a></div>
<div class="result"><a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Fbeta%2Fdelta-lib">beta/delta-lib</a><a class="result__snippet" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgithub.com%2Fbeta%2Fdelta-lib">Beta delta lib</a></div>
</body></html>`

	rssMixed := `<?xml version="1.0" encoding="UTF-8"?><rss><channel>
<item><title>Old 2011 OpenLibrary</title><link>https://news.google.com/rss/articles/CBMi2011</link><pubDate>Tue, 28 Jun 2011 07:00:00 GMT</pubDate><source>GitHub</source></item>
<item><title>Old 2014 SubtitleEdit</title><link>https://news.google.com/rss/articles/CBMi2014</link><pubDate>Tue, 04 Feb 2014 08:00:00 GMT</pubDate><source>GitHub</source></item>
<item><title>Old Nov 27 2026 Article</title><link>https://news.google.com/rss/articles/CBMi20261127</link><pubDate>Fri, 27 Nov 2026 08:00:00 GMT</pubDate><source>TechNews</source></item>
<item><title>Fresh Dec 1 2026 Launch</title><link>https://news.google.com/rss/articles/CBMi20261201</link><pubDate>Tue, 01 Dec 2026 09:00:00 GMT</pubDate><source>TechNews</source></item>
</channel></rss>`

	var lastDDGURL string
	rssCalls := 0
	http.DefaultTransport = webRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Host, "duckduckgo.com") {
			lastDDGURL = req.URL.String()
			return webMockResp(200, "text/html", ddgHTML), nil
		}
		if strings.Contains(req.URL.Host, "news.google.com") {
			rssCalls++
			return webMockResp(200, "application/rss+xml", rssMixed), nil
		}
		return origTransport.RoundTrip(req)
	})

	mgr := capabilities.NewManager()
	RegisterSearchWebTool(mgr)

	// Case 1: Repository search with time_range=day MUST pass df=d, exclude listing/topic pages,
	// deduplicate utm/fragment URLs, NEVER silently call Google News RSS, and report partial_result=true!
	out, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query":       "site:github.com fresh repos",
		"num_results": 10,
		"time_range":  "day",
		"timezone":    "Asia/Ho_Chi_Minh",
		"result_type": "repository",
	})
	if err != nil {
		t.Fatalf("search_web failed: %v", err)
	}
	if !strings.Contains(lastDDGURL, "df=d") {
		t.Fatalf("expected df=d on DuckDuckGo query URL, got: %s", lastDDGURL)
	}
	if rssCalls != 0 {
		t.Fatalf("expected ZERO silent Google News RSS calls when allow_news_fallback=false, got %d", rssCalls)
	}
	rep := extractReportJSON(t, out)
	// P1: HTML results have timestamp_unknown -> MUST NOT be counted as verified_matched_count!
	if rep.RequestedCount != 10 || rep.RetrievedCount != 2 || rep.VerifiedMatchedCount != 0 || rep.UnverifiedCount != 2 || rep.ActualMatchedCount != 0 || !rep.PartialResult {
		t.Fatalf("expected requested=10 retrieved=2 verified=0 unverified=2 actual=0 partial=true, got %+v", rep)
	}
	if rep.DeduplicatedCount != 1 || rep.ExcludedWrongTypeCount != 2 {
		t.Fatalf("expected deduplicated=1 excluded_wrong_type=2, got %+v", rep)
	}
	if rep.FallbackUsed || rep.FallbackStatus != "skipped_news_rss_not_requested" {
		t.Fatalf("unexpected fallback status: %+v", rep)
	}
	if rep.FreshnessVerificationStatus != "unverified_source_timestamps" {
		t.Fatalf("expected unverified_source_timestamps for HTML scrape, got %s", rep.FreshnessVerificationStatus)
	}
	if rep.Results[0].CanonicalURL != "https://github.com/acme/alpha-tool" || rep.Results[0].CreatedAt != "" || rep.Results[0].UpdatedAt != "" {
		t.Fatalf("unexpected canonical/timestamp fields on result[0]: %+v", rep.Results[0])
	}

	// Case 2: Explicit news search with time_range=today & date_field=published MUST filter out
	// 2011, 2014, and Nov 27 2026 items and verify ONLY Dec 1 2026 item!
	outNews, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query":               "tech launch",
		"num_results":         5,
		"time_range":          "today",
		"date_field":          "published",
		"timezone":            "Asia/Ho_Chi_Minh",
		"result_type":         "news_article",
		"allow_news_fallback": true,
	})
	if err != nil {
		t.Fatalf("news search_web failed: %v", err)
	}
	repNews := extractReportJSON(t, outNews)
	if !repNews.FallbackUsed || repNews.RetrievedCount != 1 || repNews.VerifiedMatchedCount != 1 || repNews.UnverifiedCount != 0 || repNews.ExcludedStaleCount < 3 || !repNews.PartialResult {
		t.Fatalf("expected 1 verified Dec-1 RSS item (partial=true vs requested=5) and >=3 excluded stale items, got %+v", repNews)
	}
	if repNews.Results[0].PublishedAt != "2026-12-01T09:00:00Z" || repNews.Results[0].CreatedAt != "" || repNews.Results[0].URLResolved {
		t.Fatalf("unexpected RSS item metadata: %+v", repNews.Results[0])
	}
	if repNews.FreshnessVerificationStatus != "verified_within_window" {
		t.Fatalf("expected verified_within_window for fresh RSS match, got %s", repNews.FreshnessVerificationStatus)
	}

	// Case 3 (P1 date_field distinction): Asking for date_field="created" on RSS news articles
	// MUST NOT treat RSS published_at as a verified created_at timestamp!
	outCreated, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query":               "tech launch",
		"num_results":         5,
		"time_range":          "today",
		"date_field":          "created",
		"timezone":            "Asia/Ho_Chi_Minh",
		"result_type":         "news_article",
		"allow_news_fallback": true,
	})
	if err != nil {
		t.Fatalf("created date_field search_web failed: %v", err)
	}
	repCreated := extractReportJSON(t, outCreated)
	if repCreated.VerifiedMatchedCount != 0 || repCreated.UnverifiedCount != 1 || repCreated.RetrievedCount != 1 || !repCreated.PartialResult {
		t.Fatalf("RSS published_at must NEVER verify date_field=created: got %+v", repCreated)
	}
}

func TestSearchWebIntelligence_TodayVs24h_InvalidTimezone_AndBackendErrors(t *testing.T) {
	origTransport := http.DefaultTransport
	origClock := searchWebClock
	defer func() {
		http.DefaultTransport = origTransport
		searchWebClock = origClock
	}()

	// Local clock: 2026-12-01 17:33:11 +07:00 (10:33:11Z)
	// Item published: 2026-11-30 22:00:00 +07:00 (15:00:00Z) -> 19.5h ago (NOT today in +07:00, YES within last 24h!)
	locICT := time.FixedZone("ICT", 7*3600)
	searchWebClock = func() time.Time {
		return time.Date(2026, 12, 1, 17, 33, 11, 0, locICT)
	}
	rssYesterdayEvening := `<?xml version="1.0" encoding="UTF-8"?><rss><channel>
<item><title>Last Night Release</title><link>https://news.google.com/rss/articles/CBMiLASTNIGHT</link><pubDate>Mon, 30 Nov 2026 15:00:00 GMT</pubDate><source>TechNews</source></item>
</channel></rss>`

	http.DefaultTransport = webRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Host, "duckduckgo.com") {
			return webMockResp(200, "text/html", `<html><body></body></html>`), nil
		}
		if strings.Contains(req.URL.Host, "news.google.com") {
			return webMockResp(200, "application/rss+xml", rssYesterdayEvening), nil
		}
		return origTransport.RoundTrip(req)
	})

	mgr := capabilities.NewManager()
	RegisterSearchWebTool(mgr)

	// 1. time_range="today" in Asia/Ho_Chi_Minh excludes 2026-11-30 22:00 +07:00!
	outToday, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query": "release", "num_results": 1, "time_range": "today", "date_field": "published",
		"timezone": "Asia/Ho_Chi_Minh", "result_type": "news_article", "allow_news_fallback": true,
	})
	if err != nil {
		t.Fatalf("today search failed: %v", err)
	}
	repToday := extractReportJSON(t, outToday)
	if repToday.VerifiedMatchedCount != 0 || repToday.ExcludedStaleCount < 1 {
		t.Fatalf("expected time_range=today to exclude yesterday 22:00 +07:00, got %+v", repToday)
	}

	// 2. time_range="24h" in Asia/Ho_Chi_Minh includes 2026-11-30 22:00 +07:00 (19.5h ago)!
	out24h, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query": "release", "num_results": 1, "time_range": "24h", "date_field": "published",
		"timezone": "Asia/Ho_Chi_Minh", "result_type": "news_article", "allow_news_fallback": true,
	})
	if err != nil {
		t.Fatalf("24h search failed: %v", err)
	}
	rep24h := extractReportJSON(t, out24h)
	if rep24h.VerifiedMatchedCount != 1 || rep24h.PartialResult {
		t.Fatalf("expected time_range=24h to include 19.5h-old item (verified=1, partial=false), got %+v", rep24h)
	}

	// 3. Invalid timezone MUST fail closed (never silently fall back to local timezone!)
	if _, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query": "release", "time_range": "today", "timezone": "Mars/Olympus_Mons",
	}); err == nil || !strings.Contains(err.Error(), "invalid timezone") {
		t.Fatalf("expected explicit error on invalid timezone, got: %v", err)
	}

	// 4. Backend HTTP 503 error MUST fail closed (never silently report 0 results found!)
	http.DefaultTransport = webRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return webMockResp(503, "text/plain", "Service Unavailable"), nil
	})
	if _, err := mgr.Execute(context.Background(), "search_web", map[string]any{
		"query": "release", "num_results": 5, "time_range": "today",
	}); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("expected explicit HTTP 503 error, got: %v", err)
	}
}

func TestFetchWebRequest_SSRFProtectionAndRequiresAuthPreserved(t *testing.T) {
	mgr := capabilities.NewManager()
	RegisterHTTPRequestTool(mgr)

	def, ok := mgr.GetDefinition("fetch_web_request")
	if !ok || !def.RequiresAuth {
		t.Fatalf("fetch_web_request MUST preserve RequiresAuth=true, got ok=%v def=%+v", ok, def)
	}
	for _, blockedURL := range []string{
		"http://127.0.0.1:8080/secret",
		"http://localhost/admin",
		"http://169.254.169.254/latest/meta-data/",
		"file:///etc/passwd",
	} {
		if _, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{"url": blockedURL}); err == nil {
			t.Fatalf("SECURITY FAILURE: SSRF/unsafe URL %q was NOT blocked!", blockedURL)
		}
	}
}
