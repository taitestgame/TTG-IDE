package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"ttgide/internal/capabilities"
)

func buildBloatedAPIPayload(count int, extraFillerLen int) string {
	items := make([]map[string]any, 0, count)
	filler := strings.Repeat("x", extraFillerLen)
	for i := 1; i <= count; i++ {
		name := fmt.Sprintf("org%d/project-%02d", i, i)
		items = append(items, map[string]any{
			"id":                1000 + i,
			"full_name":         name,
			"name":              fmt.Sprintf("project-%02d", i),
			"html_url":          fmt.Sprintf("https://example.org/%s", name),
			"url":               fmt.Sprintf("https://api.example.org/repos/%s", name),
			"created_at":        fmt.Sprintf("2026-12-01T%02d:15:00Z", (i%12)+1),
			"updated_at":        fmt.Sprintf("2026-12-01T%02d:45:00Z", (i%12)+1),
			"description":       fmt.Sprintf("Verified project %d description %s", i, filler),
			"stargazers_count":  i * 7,
			"language":          "Go",
			"forks_url":         fmt.Sprintf("https://api.example.org/repos/%s/forks", name),
			"keys_url":          fmt.Sprintf("https://api.example.org/repos/%s/keys{/key_id}", name),
			"collaborators_url": fmt.Sprintf("https://api.example.org/repos/%s/collaborators{/collaborator}", name),
			"teams_url":         fmt.Sprintf("https://api.example.org/repos/%s/teams", name),
			"hooks_url":         fmt.Sprintf("https://api.example.org/repos/%s/hooks", name),
			"issue_events_url":  fmt.Sprintf("https://api.example.org/repos/%s/issues/events{/number}", name),
			"events_url":        fmt.Sprintf("https://api.example.org/repos/%s/events", name),
			"assignees_url":     fmt.Sprintf("https://api.example.org/repos/%s/assignees{/user}", name),
			"branches_url":      fmt.Sprintf("https://api.example.org/repos/%s/branches{/branch}", name),
			"tags_url":          fmt.Sprintf("https://api.example.org/repos/%s/tags", name),
			"blobs_url":         fmt.Sprintf("https://api.example.org/repos/%s/git/blobs{/sha}", name),
			"git_tags_url":      fmt.Sprintf("https://api.example.org/repos/%s/git/tags{/sha}", name),
			"git_refs_url":      fmt.Sprintf("https://api.example.org/repos/%s/git/refs{/sha}", name),
			"trees_url":         fmt.Sprintf("https://api.example.org/repos/%s/git/trees{/sha}", name),
			"statuses_url":      fmt.Sprintf("https://api.example.org/repos/%s/statuses/{sha}", name),
			"languages_url":     fmt.Sprintf("https://api.example.org/repos/%s/languages", name),
			"stargazers_url":    fmt.Sprintf("https://api.example.org/repos/%s/stargazers", name),
			"contributors_url":  fmt.Sprintf("https://api.example.org/repos/%s/contributors", name),
			"subscribers_url":   fmt.Sprintf("https://api.example.org/repos/%s/subscribers", name),
			"subscription_url":  fmt.Sprintf("https://api.example.org/repos/%s/subscription", name),
			"commits_url":       fmt.Sprintf("https://api.example.org/repos/%s/commits{/sha}", name),
			"git_commits_url":   fmt.Sprintf("https://api.example.org/repos/%s/git/commits{/sha}", name),
			"comments_url":      fmt.Sprintf("https://api.example.org/repos/%s/comments{/number}", name),
			"issue_comment_url": fmt.Sprintf("https://api.example.org/repos/%s/issues/comments{/number}", name),
			"contents_url":      fmt.Sprintf("https://api.example.org/repos/%s/contents/{+path}", name),
			"compare_url":       fmt.Sprintf("https://api.example.org/repos/%s/compare/{base}...{head}", name),
			"merges_url":        fmt.Sprintf("https://api.example.org/repos/%s/merges", name),
			"archive_url":       fmt.Sprintf("https://api.example.org/repos/%s/{archive_format}{/ref}", name),
			"downloads_url":     fmt.Sprintf("https://api.example.org/repos/%s/downloads", name),
			"issues_url":        fmt.Sprintf("https://api.example.org/repos/%s/issues{/number}", name),
			"pulls_url":         fmt.Sprintf("https://api.example.org/repos/%s/pulls{/number}", name),
			"milestones_url":    fmt.Sprintf("https://api.example.org/repos/%s/milestones{/number}", name),
			"owner": map[string]any{
				"login":               fmt.Sprintf("org%d", i),
				"id":                  500 + i,
				"avatar_url":          fmt.Sprintf("https://avatars.example.org/u/%d", 500+i),
				"followers_url":       fmt.Sprintf("https://api.example.org/users/org%d/followers", i),
				"following_url":       fmt.Sprintf("https://api.example.org/users/org%d/following{/other_user}", i),
				"gists_url":           fmt.Sprintf("https://api.example.org/users/org%d/gists{/gist_id}", i),
				"starred_url":         fmt.Sprintf("https://api.example.org/users/org%d/starred{/owner}{/repo}", i),
				"subscriptions_url":   fmt.Sprintf("https://api.example.org/users/org%d/subscriptions", i),
				"organizations_url":   fmt.Sprintf("https://api.example.org/users/org%d/orgs", i),
				"repos_url":           fmt.Sprintf("https://api.example.org/users/org%d/repos", i),
				"events_url":          fmt.Sprintf("https://api.example.org/users/org%d/events{/privacy}", i),
				"received_events_url": fmt.Sprintf("https://api.example.org/users/org%d/received_events", i),
			},
		})
	}
	payload := map[string]any{
		"total_count":        227896,
		"incomplete_results": false,
		"items":              items,
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func parseFetchMetaFromOutput(t *testing.T, out string) FetchWebMetadata {
	t.Helper()
	const startTag = "<fetch_web_metadata_json>\n"
	const endTag = "\n</fetch_web_metadata_json>"
	s := strings.Index(out, startTag)
	if s < 0 {
		t.Fatalf("missing <fetch_web_metadata_json> in output: %s", out[:min(300, len(out))])
	}
	e := strings.Index(out[s+len(startTag):], endTag)
	if e <= 0 {
		t.Fatalf("unterminated <fetch_web_metadata_json>")
	}
	var meta FetchWebMetadata
	if err := json.Unmarshal([]byte(out[s+len(startTag):s+len(startTag)+e]), &meta); err != nil {
		t.Fatalf("invalid fetch metadata json: %v", err)
	}
	return meta
}

func TestFetchWebRequestProjectsNestedComparisonFields(t *testing.T) {
	t.Run("item-relative", func(t *testing.T) {
		checkNestedComparisonFields(t, []string{"id", "measures.Score", "measures.observed_at"})
	})
	t.Run("collection-prefixed", func(t *testing.T) {
		checkNestedComparisonFields(t, []string{"Observations.id", "Observations.measures.Score", "observations.measures.observed_at", "unrelated.measures.extra"})
	})
	t.Run("collection-item-marker", func(t *testing.T) {
		checkNestedComparisonFields(t, []string{"Observations.#.id", "Observations.#.measures.Score", "observations.#.measures.observed_at", "unrelated.#.measures.extra"})
	})
}

func checkNestedComparisonFields(t *testing.T, fields []string) {
	t.Helper()
	const data = `{"observations":[{"id":"one","measures":{"score":4.2,"observed_at":1700000000000,"extra":"omit"}},{"id":"two","measures":{"score":6.3,"observed_at":1700000002000}}]}`
	content, metadata, ok := compactStructuredJSONPayload(data, 4096, 0, 20, fields)
	var projected struct {
		Observations []struct {
			ID       string
			Measures map[string]any
		}
	}
	if !ok || metadata.Truncated || metadata.ItemsDelivered != 2 || json.Unmarshal([]byte(content), &projected) != nil ||
		len(projected.Observations) != 2 {
		t.Fatalf("invalid collection projection: %s", content)
	}
	for i, expected := range []float64{4.2, 6.3} {
		measure := projected.Observations[i]
		wantUTC := []string{"2023-11-14T22:13:20Z", "2023-11-14T22:13:22Z"}[i]
		if measure.ID == "" || len(measure.Measures) != 3 || measure.Measures["score"] != expected ||
			measure.Measures["observed_at"] != float64(1700000000000+2000*i) ||
			measure.Measures["observed_at_utc"] != wantUTC {
			t.Fatalf("row %d lost its comparison fields: %+v", i, measure)
		}
	}
}

func TestFetchWebRequestProjectsRecordsInMixedRootArray(t *testing.T) {
	const payload = `[{"page":1,"pages":1,"total":2},[{"id":"a","value":14},{"id":"b","value":9}]]`
	output, meta, ok := compactStructuredJSONPayload(payload, 4096, 0, 20, []string{"1.id", "[1].value"})
	var root []json.RawMessage
	if !ok || json.Unmarshal([]byte(output), &root) != nil || len(root) != 2 {
		t.Fatalf("lost mixed-array envelope: %s", output)
	}
	var metadata struct{ Total int }
	if json.Unmarshal(root[0], &metadata) != nil || metadata.Total != 2 {
		t.Fatalf("lost mixed-array metadata: %s", output)
	}
	var records []struct {
		ID    string
		Value int
	}
	if json.Unmarshal(root[1], &records) != nil || len(records) != 2 || records[0].Value != 14 ||
		records[1].ID != "b" || meta.ItemsDelivered != 2 {
		t.Fatalf("lost mixed-array records: %s", output)
	}
}

func TestFetchWebRequest_Incident55KBJSONCompactsAll10ItemsIntact(t *testing.T) {
	raw55KB := buildBloatedAPIPayload(10, 40)
	if len(raw55KB) < 25000 {
		t.Fatalf("expected large bloated JSON payload >25KB, got %d bytes", len(raw55KB))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(raw55KB))
	}))
	defer srv.Close()

	mgr := capabilities.NewManager()
	RegisterHTTPRequestTool(mgr)
	out, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{
		"url": srv.URL + "/search/repositories?q=created:2026-12-01&per_page=10",
	})
	if err != nil {
		t.Fatalf("fetch_web_request failed: %v", err)
	}
	meta := parseFetchMetaFromOutput(t, out)
	if !meta.JSONStructured || !meta.Compacted {
		t.Fatalf("expected json_structured=true and compacted=true, got %+v", meta)
	}
	if meta.Truncated {
		t.Fatalf("expected all 10 compacted items to fit without truncation, got truncated=true (delivered=%d/%d)", meta.ItemsDelivered, meta.ItemsReceived)
	}
	if meta.ItemsReceived != 10 || meta.ItemsDelivered != 10 || len(meta.ExtractedRecords) != 10 {
		t.Fatalf("expected 10/10 intact items & extracted records, got received=%d delivered=%d extracted=%d", meta.ItemsReceived, meta.ItemsDelivered, len(meta.ExtractedRecords))
	}
	if meta.JSONTotalCount != 227896 {
		t.Fatalf("expected total_count=227896 preserved, got %d", meta.JSONTotalCount)
	}
	// Verify every single item including item #3 and item #10 preserved its exact created_at and URL!
	for i, rec := range meta.ExtractedRecords {
		wantID := fmt.Sprintf("org%d/project-%02d", i+1, i+1)
		if rec.Identity != wantID || rec.CreatedAt == "" || rec.URL == "" {
			t.Fatalf("item %d incomplete: %+v", i+1, rec)
		}
	}
	// Verify auxiliary template URLs were stripped cleanly.
	if strings.Contains(out, "collaborators{/collaborator}") || strings.Contains(out, "received_events_url") {
		t.Fatalf("expected boilerplate *_url template fields to be compacted out")
	}
}

func TestFetchWebRequest_GenericNonGitHubJSONPaginationAndCleanBoundaries(t *testing.T) {
	// Top-level JSON array of 12 generic research papers (completely non-GitHub schema).
	papers := make([]map[string]any, 0, 12)
	for i := 1; i <= 12; i++ {
		papers = append(papers, map[string]any{
			"title":        fmt.Sprintf("Distributed Verification Paper #%02d", i),
			"link":         fmt.Sprintf("https://papers.example.net/p/%02d", i),
			"publishedAt":  fmt.Sprintf("2026-12-01T%02d:00:00Z", i),
			"abstract":     strings.Repeat(fmt.Sprintf("Analysis %d ", i), 90),
			"metrics_url":  fmt.Sprintf("https://papers.example.net/api/p/%02d/metrics{/id}", i),
			"citation_cnt": i * 3,
		})
	}
	body, _ := json.Marshal(papers)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	mgr := capabilities.NewManager()
	RegisterHTTPRequestTool(mgr)

	// Page 1: max_items=5, offset=0
	out1, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{
		"url":       srv.URL + "/papers",
		"max_items": float64(5),
		"offset":    float64(0),
	})
	if err != nil {
		t.Fatalf("page 1 failed: %v", err)
	}
	m1 := parseFetchMetaFromOutput(t, out1)
	if m1.ItemsReceived != 12 || m1.ItemsDelivered != 5 || m1.NextOffset != 5 {
		t.Fatalf("unexpected page 1 pagination metadata: %+v", m1)
	}

	// Page 2: offset=5, max_items=5
	out2, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{
		"url":       srv.URL + "/papers",
		"max_items": float64(5),
		"offset":    float64(5),
	})
	if err != nil {
		t.Fatalf("page 2 failed: %v", err)
	}
	m2 := parseFetchMetaFromOutput(t, out2)
	if m2.ItemsDelivered != 5 || m2.NextOffset != 10 || m2.ExtractedRecords[0].Identity != "Distributed Verification Paper #06" {
		t.Fatalf("unexpected page 2 metadata: %+v", m2)
	}
}

func TestFetchWebRequest_OverflowStopsOnCleanItemBoundaryWithNextOffset(t *testing.T) {
	// Build 30 records with large non-URL text fields so compacted output still exceeds 12KB.
	records := make([]map[string]any, 0, 30)
	for i := 1; i <= 30; i++ {
		records = append(records, map[string]any{
			"name":       fmt.Sprintf("dataset-%02d", i),
			"url":        fmt.Sprintf("https://data.example.org/d/%02d", i),
			"created_at": "2026-12-01T10:00:00Z",
			"summary":    strings.Repeat("S", 380),
			"notes":      strings.Repeat("N", 380),
			"extra":      strings.Repeat("E", 380),
		})
	}
	payload, _ := json.Marshal(map[string]any{"results": records, "totalResults": 30})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	mgr := capabilities.NewManager()
	RegisterHTTPRequestTool(mgr)
	out, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{
		"url":       srv.URL + "/datasets",
		"max_items": float64(30),
	})
	if err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	meta := parseFetchMetaFromOutput(t, out)
	if !meta.Truncated {
		t.Fatalf("expected truncated=true when 30 large items exceed 12KB budget")
	}
	if meta.ItemsDelivered == 0 || meta.ItemsDelivered >= 30 {
		t.Fatalf("expected partial clean delivery 0 < delivered < 30, got %d", meta.ItemsDelivered)
	}
	if meta.NextOffset != meta.ItemsDelivered {
		t.Fatalf("expected next_offset=%d, got %d", meta.ItemsDelivered, meta.NextOffset)
	}
	// Ensure delivered JSON body after </fetch_web_metadata_json> parses cleanly with ZERO mid-object slicing!
	idx := strings.Index(out, "</fetch_web_metadata_json>\n")
	if idx < 0 {
		t.Fatalf("missing closing metadata tag")
	}
	jsonBody := strings.TrimSpace(out[idx+len("</fetch_web_metadata_json>\n"):])
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonBody), &parsed); err != nil {
		t.Fatalf("compacted JSON body was sliced mid-object (invalid JSON): %v", err)
	}
}

func TestFetchWebRequest_SecuritySSRFAndHTTPStatusPreserved(t *testing.T) {
	mgr := capabilities.NewManager()
	RegisterHTTPRequestTool(mgr)

	def, ok := mgr.GetDefinition("fetch_web_request")
	if !ok || !def.RequiresAuth {
		t.Fatalf("fetch_web_request must remain registered with RequiresAuth=true")
	}
	if _, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{
		"url": "http://169.254.169.254/latest/meta-data/",
	}); err == nil {
		t.Fatalf("expected SSRF private metadata IP to be blocked")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	if _, err := mgr.Execute(context.Background(), "fetch_web_request", map[string]any{
		"url": srv.URL,
	}); err == nil || !strings.Contains(err.Error(), "RATE_LIMITED") ||
		!strings.Contains(err.Error(), "Retry-After") || strings.Contains(err.Error(), "fetch_web_browser") {
		t.Fatalf("expected an API rate-limit result with Retry-After, got %v", err)
	}
}

func BenchmarkCompactStructuredJSONPayload55KB(b *testing.B) {
	raw := buildBloatedAPIPayload(10, 40)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, meta, ok := compactStructuredJSONPayload(raw, 12000, 0, 20, nil)
		if !ok || meta.ItemsDelivered != 10 {
			b.Fatalf("unexpected compaction result: ok=%v delivered=%d", ok, meta.ItemsDelivered)
		}
	}
}
