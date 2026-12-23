// TỆP: internal/capabilities/tools/web/web_tools.go
// MỤC ĐÍCH: Đăng ký và thực thi các công cụ Web, Tìm kiếm, Tạo ảnh, Phân tích thị giác (Vision) và kiểm soát SSRF.

package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/desktop"
)

const (
	maxFetchArtifactBytes = 2 << 20 // 2 MiB hard ceiling per spilled web artifact (D12)
	maxFetchArtifactFiles = 32      // bounded retention count per session/workspace artifact dir
)

// truncateUTF8BytesWeb truncates s to at most maxBytes strictly on a valid UTF-8 rune boundary (D12).
func truncateUTF8BytesWeb(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// spillFetchArtifact persists an oversized HTTP payload into a bounded, session-isolated,
// containment-verified artifact file using capabilities.WriteContainedAtomicFile (reusing
// the canonical ValidateLocalStoragePath + reparse-point + hardlink + O_CREATE|O_EXCL boundary).
// Never calls blind MkdirAll, never overwrites pre-existing files/hardlinks, and never expands
// fetch_web_request mutation permissions outside the bounded .ttgide/fetch_artifacts cache (D12).
func spillFetchArtifact(ctx context.Context, fallbackRoot, contentType string, raw []byte) (artifactPath string, written int, shaHex string) {
	if len(raw) == 0 {
		return "", 0, ""
	}
	baseDir := ""
	if boundary, enforced := capabilities.ReadOnlyProjectBoundaryFromContext(ctx); enforced {
		// Respect read-only project boundary: spill ONLY into the session's AllowedScratchDir.
		baseDir = strings.TrimSpace(boundary.AllowedScratchDir)
	} else {
		baseDir = strings.TrimSpace(fallbackRoot)
	}
	if baseDir == "" {
		return "", 0, ""
	}

	ext := ".txt"
	lowerCT := strings.ToLower(contentType)
	switch {
	case strings.Contains(lowerCT, "json"):
		ext = ".json"
	case strings.Contains(lowerCT, "html"):
		ext = ".html"
	case strings.Contains(lowerCT, "xml"):
		ext = ".xml"
	}

	// Session-isolate spilled artifacts using canonical SessionWorkspaceBucket.
	sessionBucket := "default"
	if corr := strings.TrimSpace(capabilities.TaskCorrelation(ctx, "")); corr != "" {
		sessionBucket = capabilities.SessionWorkspaceBucket(corr)
	} else if ns := strings.TrimSpace(capabilities.TaskNamespace(ctx, "")); ns != "" {
		sessionBucket = capabilities.SessionWorkspaceBucket(ns)
	}
	relSegments := []string{".ttgide", "fetch_artifacts", sessionBucket}

	fullPath, n, sha, err := capabilities.WriteContainedAtomicFile(baseDir, relSegments, "fetch", ext, raw, maxFetchArtifactBytes)
	if err != nil {
		return "", 0, ""
	}
	capabilities.PruneContainedFiles(filepath.Dir(fullPath), "fetch_", maxFetchArtifactFiles)
	return fullPath, n, sha
}

// --- web_tools.go ---
// RegisterWebTools dieu phoi dang ky toan bo 2 cong cu Web:
// 1. fetch_web_request.go -> fetch_web_request (HTTP request nhanh, nhe)
// 2. fetch_web_browser.go -> fetch_web_browser (Headless Chrome/Edge chay JS)
// [RegisterWebTools] Tác dụng: Đăng ký năng lực / công cụ web danh sách công cụ (Tools) | Gọi tới: RegisterHTTPRequestTool, RegisterBrowserTool, RegisterBrowserControlTool, RegisterGenerateImageTool, RegisterSearchWebTool, m.RegisterAlias.
func RegisterWebTools(m *capabilities.Manager, workspaceRoot string, controllers ...*ChromeController) {
	RegisterHTTPRequestTool(m, workspaceRoot)
	RegisterBrowserTool(m, workspaceRoot)
	var controller *ChromeController
	if len(controllers) > 0 {
		controller = controllers[0]
	}
	RegisterBrowserControlTool(m, workspaceRoot, controller)
	RegisterGenerateImageTool(m, workspaceRoot)
	RegisterSearchWebTool(m)

	// Aliases cho Antigravity, Cline & standard model conventions
	m.RegisterAlias("read_url_content", "fetch_web_request")
	m.RegisterAlias("browser_subagent", "fetch_web_browser")
	m.RegisterAlias("browser_action", "fetch_web_browser")
	m.RegisterAlias("web_search", "search_web")
	m.RegisterAlias("google_search", "search_web")
}

// FetchStructuredRecord captures a generic, domain-agnostic item extracted from a structured JSON response.
type FetchStructuredRecord struct {
	Identity     string `json:"identity,omitempty"`
	URL          string `json:"url,omitempty"`
	ResourceType string `json:"resource_type,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	PublishedAt  string `json:"published_at,omitempty"`
	Description  string `json:"description,omitempty"`
}

// FetchWebMetadata reports deterministic host-verified payload, compaction, and truncation metadata.
type FetchWebMetadata struct {
	FinalURL         string                  `json:"final_url"`
	StatusCode       int                     `json:"status_code"`
	ContentType      string                  `json:"content_type"`
	RawBytes         int                     `json:"raw_bytes"`
	DeliveredBytes   int                     `json:"delivered_bytes"`
	Truncated        bool                    `json:"truncated"`
	Compacted        bool                    `json:"compacted"`
	JSONStructured   bool                    `json:"json_structured"`
	JSONArrayKey     string                  `json:"json_array_key,omitempty"`
	JSONTotalCount   int                     `json:"json_total_count,omitempty"`
	ItemsReceived    int                     `json:"items_received,omitempty"`
	ItemsDelivered   int                     `json:"items_delivered,omitempty"`
	Offset           int                     `json:"offset,omitempty"`
	NextOffset       int                     `json:"next_offset,omitempty"`
	ArtifactPath     string                  `json:"artifact_path,omitempty"`
	ArtifactBytes    int                     `json:"artifact_bytes,omitempty"`
	ArtifactSHA256   string                  `json:"artifact_sha256,omitempty"`
	ExtractedRecords []FetchStructuredRecord `json:"extracted_records,omitempty"`
	SourcePreviews   []SourcePreview         `json:"source_previews,omitempty"`
}

func firstNonEmptyStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func firstHTTPURLField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok {
				s = strings.TrimSpace(s)
				lower := strings.ToLower(s)
				if (strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")) && !strings.Contains(s, "{") {
					return s
				}
			}
		}
	}
	return ""
}

func inferGenericRecordResourceType(m map[string]any) string {
	if explicit := firstNonEmptyStringField(m, "resource_type", "resourceType", "entity_type", "object", "kind", "type"); explicit != "" {
		low := strings.ToLower(strings.TrimSpace(explicit))
		// Ignore generic owner/visibility values like "public"/"private"/"user" when stronger structural fields exist.
		if low != "public" && low != "private" && low != "internal" {
			return low
		}
	}
	_, hasDefaultBranch := m["default_branch"]
	_, hasStargazers := m["stargazers_count"]
	_, hasForks := m["forks_count"]
	_, hasGitURL := m["git_url"]
	_, hasCloneURL := m["clone_url"]
	if hasDefaultBranch || hasStargazers || hasForks || hasGitURL || hasCloneURL {
		return "repository"
	}
	if _, hasPR := m["pull_request"]; hasPR {
		return "pull_request"
	}
	if _, hasMerged := m["merged_at"]; hasMerged {
		return "pull_request"
	}
	if _, hasAccession := m["accessionNumber"]; hasAccession {
		return "filing"
	}
	if _, hasDistTags := m["dist-tags"]; hasDistTags {
		return "package"
	}
	if _, hasAbstract := m["abstract"]; hasAbstract {
		return "paper"
	}
	if _, hasPub := m["published_at"]; hasPub {
		return "article"
	}
	if _, hasPub2 := m["pubDate"]; hasPub2 {
		return "article"
	}
	return ""
}

func extractGenericStructuredRecord(m map[string]any) FetchStructuredRecord {
	rec := FetchStructuredRecord{
		Identity:     firstNonEmptyStringField(m, "full_name", "name", "title", "slug", "login", "handle", "key", "package"),
		URL:          firstHTTPURLField(m, "html_url", "web_url", "url", "link", "permalink", "homepage"),
		ResourceType: inferGenericRecordResourceType(m),
		CreatedAt:    firstNonEmptyStringField(m, "created_at", "createdAt", "created", "date_created"),
		UpdatedAt:    firstNonEmptyStringField(m, "updated_at", "updatedAt", "updated", "pushed_at", "modified_at", "last_modified"),
		PublishedAt:  firstNonEmptyStringField(m, "published_at", "publishedAt", "pubDate", "date_published", "date"),
		Description:  firstNonEmptyStringField(m, "description", "summary", "excerpt", "snippet", "abstract"),
	}
	if rec.Identity == "" {
		if idVal, ok := m["id"]; ok && idVal != nil {
			rec.Identity = strings.TrimSpace(fmt.Sprint(idVal))
		}
	}
	if len(rec.Description) > 240 {
		rec.Description = strings.TrimSpace(rec.Description[:240]) + "..."
	}
	return rec
}

func isBoilerplateAuxiliaryURLField(key string, val any) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "html_url" || lk == "url" || lk == "web_url" || lk == "homepage" || lk == "link" || lk == "permalink" {
		if s, ok := val.(string); ok && strings.Contains(s, "{") {
			return true
		}
		return false
	}
	if strings.HasSuffix(lk, "_url") || strings.HasSuffix(lk, "url") {
		if s, ok := val.(string); ok {
			if strings.Contains(s, "{") || strings.HasSuffix(lk, "_url") {
				return true
			}
		}
	}
	return false
}

func selectJSONFields(item map[string]any, fields map[string]bool, prefix string) map[string]any {
	selected := make(map[string]any)
	for key, value := range item {
		path := prefix + strings.ToLower(key)
		if fields[path] {
			selected[key] = value
			if utc, ok := utcFromJSONEpochMillis(key, value); ok {
				derivedName := key + "_utc"
				if _, sourceAlreadyHasField := item[derivedName]; !sourceAlreadyHasField {
					selected[derivedName] = utc
				}
			}
			continue
		}
		child, ok := value.(map[string]any)
		if !ok {
			continue
		}
		for field := range fields {
			if strings.HasPrefix(field, path+".") {
				if projected := selectJSONFields(child, fields, path+"."); len(projected) > 0 {
					selected[key] = projected
				}
				break
			}
		}
	}
	return selected
}

func utcFromJSONEpochMillis(key string, value any) (string, bool) {
	name := strings.ToLower(key)
	if name != "time" && name != "timestamp" && !strings.HasSuffix(name, "_at") &&
		!strings.HasSuffix(name, "_time") && !strings.HasSuffix(name, "_timestamp") {
		return "", false
	}
	ms, ok := value.(float64)
	// Only contemporary integral epoch milliseconds on timestamp-like
	// fields. Keep the unmodified source value alongside the derived UTC.
	if !ok || ms < 100000000000 || ms >= 10000000000000 || ms != float64(int64(ms)) {
		return "", false
	}
	return time.UnixMilli(int64(ms)).UTC().Format(time.RFC3339Nano), true
}

func compactGenericJSONItem(m map[string]any, requestedFields map[string]bool) map[string]any {
	if len(requestedFields) > 0 {
		return selectJSONFields(m, requestedFields, "")
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if v == nil || isBoilerplateAuxiliaryURLField(k, v) {
			continue
		}
		switch tv := v.(type) {
		case string:
			if strings.Contains(tv, "{/") || strings.Contains(tv, "{?") {
				continue
			}
			if len(tv) > 400 {
				out[k] = tv[:400] + "..."
			} else {
				out[k] = tv
			}
		case map[string]any:
			// Keep compact identity fields from nested objects (e.g. owner/author/license) instead of 15+ auxiliary *_url links.
			sub := make(map[string]any)
			for _, sk := range []string{"login", "name", "id", "full_name", "title", "type", "html_url", "spdx_id", "key"} {
				if sv, ok := tv[sk]; ok && sv != nil {
					sub[sk] = sv
				}
			}
			if len(sub) > 0 {
				out[k] = sub
			}
		case []any:
			if len(tv) <= 12 {
				out[k] = tv
			} else {
				out[k] = tv[:12]
			}
		default:
			out[k] = v
		}
	}
	return out
}

func findPrimaryJSONObjectSlice(parsed any) (arrayKey string, items []map[string]any, totalCount int, wrapper map[string]any) {
	switch root := parsed.(type) {
	case []any:
		// Some paged APIs return [metadata, records] instead of a named
		// collection. Keep the envelope and index the records.
		if len(root) == 2 {
			metadata, hasMetadata := root[0].(map[string]any)
			records, hasRecords := root[1].([]any)
			if hasMetadata && hasRecords {
				var objects []map[string]any
				for _, value := range records {
					if object, ok := value.(map[string]any); ok {
						objects = append(objects, object)
					}
				}
				if len(objects) == len(records) {
					return "", objects, len(objects), metadata
				}
			}
		}
		for _, el := range root {
			if obj, ok := el.(map[string]any); ok {
				items = append(items, obj)
			}
		}
		return "", items, len(items), nil
	case map[string]any:
		// Detect generic numeric total-count metadata if present.
		for _, ck := range []string{"total_count", "total", "totalResults", "nbHits", "count"} {
			if raw, ok := root[ck]; ok {
				if f, ok := raw.(float64); ok && f >= 0 {
					totalCount = int(f)
					break
				}
			}
		}
		// Find the largest slice of JSON objects structurally (deterministic tie-break by key name).
		keys := make([]string, 0, len(root))
		for k := range root {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		bestKey := ""
		var bestItems []map[string]any
		for _, k := range keys {
			arr, ok := root[k].([]any)
			if !ok || len(arr) == 0 {
				continue
			}
			var objs []map[string]any
			for _, el := range arr {
				if obj, ok := el.(map[string]any); ok {
					objs = append(objs, obj)
				}
			}
			if len(objs) > len(bestItems) {
				bestKey = k
				bestItems = objs
			}
		}
		return bestKey, bestItems, totalCount, root
	default:
		return "", nil, 0, nil
	}
}

func compactStructuredJSONPayload(bodyStr string, maxBudget, offset, maxItems int, fields []string) (rendered string, meta FetchWebMetadata, ok bool) {
	var parsed any
	if err := json.Unmarshal([]byte(bodyStr), &parsed); err != nil {
		return "", meta, false
	}
	meta.JSONStructured = true
	meta.RawBytes = len(bodyStr)
	meta.Offset = offset

	arrayKey, allItems, totalCount, wrapper := findPrimaryJSONObjectSlice(parsed)
	itemPrefix := strings.ToLower(arrayKey)
	if wrapper != nil && arrayKey == "" {
		itemPrefix = "1"
	}
	reqFields := make(map[string]bool, len(fields))
	for _, f := range fields {
		if tf := strings.ToLower(strings.TrimSpace(f)); tf != "" {
			// Accept both item-relative paths and paths rooted at the
			// selected collection. Strip exactly one matching prefix.
			if itemPrefix != "" {
				if relative, prefixed := strings.CutPrefix(tf, itemPrefix+"."); prefixed {
					// A collection selector can include an explicit per-item marker.
					tf = strings.TrimPrefix(relative, "#.")
				} else if arrayKey == "" {
					tf = strings.TrimPrefix(tf, "[1].")
				}
			}
			reqFields[tf] = true
		}
	}

	meta.JSONArrayKey = arrayKey
	meta.JSONTotalCount = totalCount
	meta.ItemsReceived = len(allItems)

	if len(allItems) == 0 {
		// Valid JSON without an object collection (e.g., single repo/package/object response).
		if obj, isObj := parsed.(map[string]any); isObj {
			rec := extractGenericStructuredRecord(obj)
			if rec.Identity != "" || rec.URL != "" {
				meta.ItemsReceived = 1
				meta.ItemsDelivered = 1
				meta.ExtractedRecords = []FetchStructuredRecord{rec}
			}
			if len(bodyStr) > maxBudget || len(reqFields) > 0 {
				compacted := compactGenericJSONItem(obj, reqFields)
				if b, err := json.MarshalIndent(compacted, "", "  "); err == nil {
					meta.Compacted = true
					s := string(b)
					if len(s) > maxBudget {
						s = truncateUTF8BytesWeb(s, maxBudget) + "\n...[Content truncated to optimize token budget]..."
						meta.Truncated = true
					}
					meta.DeliveredBytes = len(s)
					return s, meta, true
				}
			}
		}
		s := bodyStr
		if len(s) > maxBudget {
			s = truncateUTF8BytesWeb(s, maxBudget) + "\n...[Content truncated to optimize token budget]..."
			meta.Truncated = true
		}
		meta.DeliveredBytes = len(s)
		return s, meta, true
	}

	if offset < 0 {
		offset = 0
	}
	if offset > len(allItems) {
		offset = len(allItems)
	}
	if maxItems <= 0 {
		maxItems = 20
	}
	if maxItems > 50 {
		maxItems = 50
	}
	end := offset + maxItems
	if end > len(allItems) {
		end = len(allItems)
	}
	sliceItems := allItems[offset:end]

	// Determine whether compaction is needed (raw payload exceeds budget, explicit fields, or explicit pagination).
	needsCompaction := len(bodyStr) > maxBudget || len(reqFields) > 0 || offset > 0 || end < len(allItems)
	compactedItems := make([]map[string]any, 0, len(sliceItems))
	extracted := make([]FetchStructuredRecord, 0, len(sliceItems))

	// Serialize strictly on complete item boundaries so NO structured record is ever sliced mid-object.
	budgetForItems := maxBudget - 512
	if budgetForItems < 2048 {
		budgetForItems = maxBudget
	}
	runningBytes := 0
	for _, item := range sliceItems {
		cand := item
		if needsCompaction {
			cand = compactGenericJSONItem(item, reqFields)
		}
		encoded, err := json.MarshalIndent(cand, "    ", "  ")
		if err != nil {
			continue
		}
		if len(compactedItems) > 0 && runningBytes+len(encoded)+8 > budgetForItems {
			meta.Truncated = true
			break
		}
		compactedItems = append(compactedItems, cand)
		runningBytes += len(encoded) + 8
		rec := extractGenericStructuredRecord(item)
		if rec.Identity != "" || rec.URL != "" {
			extracted = append(extracted, rec)
		}
	}

	buildOutObj := func(items []map[string]any) any {
		if wrapper != nil {
			if arrayKey == "" {
				metadata := wrapper
				if needsCompaction {
					metadata = compactGenericJSONItem(wrapper, nil)
				}
				return []any{metadata, items}
			}
			envelope := make(map[string]any, 6)
			for k, v := range wrapper {
				if k == arrayKey {
					continue
				}
				switch v.(type) {
				case string, float64, bool:
					envelope[k] = v
				}
			}
			envelope[arrayKey] = items
			return envelope
		}
		return items
	}

	b, err := json.MarshalIndent(buildOutObj(compactedItems), "", "  ")
	if err != nil {
		return "", meta, false
	}
	// Guarantee exact item-boundary fit under maxBudget without mid-object slicing.
	for len(b) > maxBudget && len(compactedItems) > 1 {
		compactedItems = compactedItems[:len(compactedItems)-1]
		if len(extracted) > len(compactedItems) {
			extracted = extracted[:len(compactedItems)]
		}
		meta.Truncated = true
		if nextB, err := json.MarshalIndent(buildOutObj(compactedItems), "", "  "); err == nil {
			b = nextB
		} else {
			break
		}
	}

	meta.Compacted = needsCompaction
	meta.ItemsDelivered = len(compactedItems)
	meta.ExtractedRecords = extracted
	if offset+meta.ItemsDelivered < len(allItems) {
		meta.NextOffset = offset + meta.ItemsDelivered
		if meta.ItemsDelivered < len(sliceItems) {
			meta.Truncated = true
		}
	}

	s := string(b)
	if len(s) > maxBudget {
		s = truncateUTF8BytesWeb(s, maxBudget) + "\n...[Content truncated to optimize token budget]..."
		meta.Truncated = true
	}
	meta.DeliveredBytes = len(s)
	return s, meta, true
}

// --- fetch_web_request.go ---
// RegisterHTTPRequestTool đăng ký công cụ cào web / tải nội dung thông qua HTTP Request thông thường (nhanh, nhẹ)
// [RegisterHTTPRequestTool] Tác dụng: Đăng ký năng lực / công cụ http request công cụ (Tool Call) | Gọi tới: m.Register, validateBrowserURL, safeLocalWebClient, http.NewRequestWithContext, Set, client.Do, Close, io.ReadAll, stripHTML.
func RegisterHTTPRequestTool(m *capabilities.Manager, workspaceRoot ...string) {
	fallbackRoot := ""
	if len(workspaceRoot) > 0 {
		fallbackRoot = strings.TrimSpace(workspaceRoot[0])
	}
	m.Register(httpReadTool(fallbackRoot))
}

func httpReadTool(fallbackRoot string) capabilities.Tool {
	return capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "fetch_web_request",
			Description:  "Fetch a public URL via read-only HTTP GET (supports JSON APIs with item-boundary compaction and pagination, XML/RSS, plain text, and HTML with strict SSRF and redirect validation). If a site returns an access challenge, report it or use another authorized source. Respect restrictions on browser use.",
			Category:     "web",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":         map[string]any{"type": "string", "minLength": 1, "description": "Target public URL to fetch (must start with http:// or https://)"},
					"timeout":     map[string]any{"type": "integer", "minimum": 1, "maximum": 30, "description": "Maximum request timeout in seconds (optional, default: 15, max: 30)"},
					"max_items":   map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "For JSON collections, maximum items to return on clean item boundaries (optional, default: 20, max: 50)"},
					"offset":      map[string]any{"type": "integer", "minimum": 0, "description": "For JSON collections, zero-based item offset for pagination (optional, default: 0)"},
					"json_fields": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Fields to keep per item as dotted paths, e.g. properties.score. Collection-prefixed paths such as items.properties.score or items.#.properties.score are also accepted. Include the identifier and comparison fields. Supported Unix-millisecond timestamp fields include a host-derived *_utc value."},
				},
				"required": []string{"url"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			rawURL, ok := args["url"].(string)
			if !ok || rawURL == "" {
				return "", fmt.Errorf("missing parameter 'url'")
			}
			if err := validateBrowserURL(ctx, rawURL); err != nil {
				return "", err
			}

			timeoutSec := 15
			if t, ok := args["timeout"].(float64); ok && t > 0 {
				timeoutSec = int(t)
			}
			if timeoutSec > 30 {
				timeoutSec = 30
			}
			maxItems := 20
			if mi, ok := args["max_items"].(float64); ok && mi > 0 {
				maxItems = int(mi)
			}
			offset := 0
			if off, ok := args["offset"].(float64); ok && off > 0 {
				offset = int(off)
			}
			var jsonFields []string
			if rawFields, ok := args["json_fields"].([]any); ok {
				for _, rf := range rawFields {
					if s, ok := rf.(string); ok && strings.TrimSpace(s) != "" {
						jsonFields = append(jsonFields, strings.TrimSpace(s))
					}
				}
			}

			client := safeLocalWebClient(time.Duration(timeoutSec) * time.Second)

			req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
			if err != nil {
				return "", fmt.Errorf("failed to create HTTP request: %w", err)
			}

			req.Header.Set("User-Agent", "TTG-IDE-Assistant/1.0")
			req.Header.Set("Accept", "application/json, text/html, application/xhtml+xml, application/xml;q=0.9, text/plain;q=0.8, */*;q=0.5")
			req.Header.Set("Accept-Language", "en-US,en;q=0.9")

			resp, err := client.Do(req)
			if err != nil {
				return "", fmt.Errorf("connection error sending request to %s: %w", rawURL, err)
			}
			defer resp.Body.Close()

			const maxFetchBodyBytes = 2 << 20 // 2 MiB hard response cap
			bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBodyBytes+1))
			if err != nil {
				return "", fmt.Errorf("failed to read response data: %w", err)
			}
			bodyClipped := len(bodyBytes) > maxFetchBodyBytes
			if bodyClipped {
				bodyBytes = bodyBytes[:maxFetchBodyBytes]
			}
			bodyStr := string(bodyBytes)
			contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
			lowerCT := strings.ToLower(contentType)
			finalURL := rawURL
			if resp.Request != nil && resp.Request.URL != nil {
				finalURL = resp.Request.URL.String()
			}

			isJSONPayload := strings.Contains(lowerCT, "application/json") || strings.Contains(lowerCT, "+json")
			retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After"))
			rateLimit := resp.StatusCode == http.StatusTooManyRequests ||
				resp.StatusCode == http.StatusForbidden &&
					(retryAfter != "" || resp.Header.Get("X-RateLimit-Remaining") == "0")
			if rateLimit {
				if retryAfter != "" {
					return "", fmt.Errorf("REQUEST_BLOCKED: RATE_LIMITED (Status %d, Retry-After=%q). Wait for the source's quota before retrying", resp.StatusCode, retryAfter)
				}
				return "", fmt.Errorf("REQUEST_BLOCKED: RATE_LIMITED (Status %d). Use another authorized source or wait for the quota reset", resp.StatusCode)
			}
			if resp.StatusCode == http.StatusForbidden && !isJSONPayload {
				return "", fmt.Errorf("REQUEST_BLOCKED (Status %d): Website refused raw HTTP access", resp.StatusCode)
			}
			if resp.StatusCode >= 400 {
				return "", fmt.Errorf("HTTP_ERROR (Status %d) fetching %s", resp.StatusCode, finalURL)
			}

			isFeed := isFeedResponse(lowerCT, bodyStr)
			isImage := strings.HasPrefix(lowerCT, "image/")
			isStructuredPayload := isJSONPayload || isFeed || isImage ||
				strings.Contains(lowerCT, "text/plain") ||
				strings.Contains(lowerCT, "application/xml") ||
				strings.Contains(lowerCT, "application/rss+xml") ||
				strings.Contains(lowerCT, "application/atom+xml")

			// 2. Check JavaScript required or anti-bot shield for HTML pages only
			if !isStructuredPayload && isWebAccessChallenge(resp.Header, bodyStr) {
				return "", fmt.Errorf("REQUEST_BLOCKED: ACCESS_CHALLENGE (Status %d): the site returned a verification page instead of the requested content", resp.StatusCode)
			}

			const maxCleanBudget = 12000
			fetchMeta := FetchWebMetadata{
				FinalURL:    finalURL,
				StatusCode:  resp.StatusCode,
				ContentType: contentType,
				RawBytes:    len(bodyBytes),
				Truncated:   bodyClipped,
			}

			cleanText := bodyStr
			var pageImages []string
			if isFeed {
				entries := feedPreviews(finalURL, bodyStr)
				start := min(max(offset, 0), len(entries))
				end := start
				for end < len(entries) && end-start < min(maxItems, 20) &&
					len(compactFeed(entries[start:end+1])) <= maxCleanBudget {
					end++
				}
				fetchMeta.Compacted = true
				fetchMeta.ItemsReceived = len(entries)
				fetchMeta.ItemsDelivered = end - start
				fetchMeta.Offset = start
				if end < len(entries) {
					fetchMeta.NextOffset = end
				}
				fetchMeta.SourcePreviews = entries[start:end]
				cleanText = "Feed entries:\n" + compactFeed(fetchMeta.SourcePreviews)
				fetchMeta.DeliveredBytes = len(cleanText)
			} else if isImage {
				cleanText = "The source returned an image response."
				if sourceImageMIME(bodyBytes) != "" {
					if source := previewURL(&url.URL{}, finalURL, true); source != "" {
						fetchMeta.SourcePreviews = []SourcePreview{{Title: "Ảnh nguồn", URL: source, ImageURL: source}}
					}
				}
				fetchMeta.Compacted = true
				fetchMeta.DeliveredBytes = len(cleanText)
			} else if isJSONPayload {
				if compactedText, jsonMeta, ok := compactStructuredJSONPayload(bodyStr, maxCleanBudget, offset, maxItems, jsonFields); ok {
					cleanText = compactedText
					jsonMeta.FinalURL = finalURL
					jsonMeta.StatusCode = resp.StatusCode
					jsonMeta.ContentType = contentType
					if bodyClipped {
						jsonMeta.Truncated = true
					}
					fetchMeta = jsonMeta
				} else {
					if len(cleanText) > maxCleanBudget {
						cleanText = truncateUTF8BytesWeb(cleanText, maxCleanBudget) + "\n\n...[Content truncated to optimize token budget]..."
						fetchMeta.Truncated = true
					}
					fetchMeta.DeliveredBytes = len(cleanText)
				}
			} else {
				if !isStructuredPayload {
					cleanText = stripHTML(bodyStr)
					if source := previewURL(&url.URL{}, finalURL, false); source != "" {
						pageImages = pageImageURLs(source, bodyStr)
						for _, image := range pageImages {
							fetchMeta.SourcePreviews = append(fetchMeta.SourcePreviews, SourcePreview{
								Title: "Ảnh từ " + resp.Request.URL.Hostname(), URL: source, ImageURL: image,
							})
						}
					}
				}
				if len(cleanText) > maxCleanBudget {
					cleanText = truncateUTF8BytesWeb(cleanText, maxCleanBudget) + "\n\n...[Content truncated to optimize token budget]..."
					fetchMeta.Truncated = true
				}
				fetchMeta.DeliveredBytes = len(cleanText)
			}

			if fetchMeta.Truncated || (fetchMeta.Compacted && len(bodyBytes) > maxCleanBudget) {
				if artPath, artBytes, artSHA := spillFetchArtifact(ctx, fallbackRoot, contentType, bodyBytes); artPath != "" {
					fetchMeta.ArtifactPath = artPath
					fetchMeta.ArtifactBytes = artBytes
					fetchMeta.ArtifactSHA256 = artSHA
				}
			}

			metaJSON, _ := json.Marshal(fetchMeta)
			header := fmt.Sprintf(
				"=== HTTP FETCH: %s ===\nstatus_code=%d | content_type=%s | final_url=%s | truncated=%v | compacted=%v | items_received=%d | items_delivered=%d\n<fetch_web_metadata_json>\n%s\n</fetch_web_metadata_json>\n",
				rawURL, resp.StatusCode, contentType, finalURL, fetchMeta.Truncated, fetchMeta.Compacted, fetchMeta.ItemsReceived, fetchMeta.ItemsDelivered, string(metaJSON),
			)
			if isStructuredPayload {
				return header + cleanText, nil
			}
			return header + cleanText + pageImageReferences(finalURL, pageImages), nil
		},
	}
}

var webPageTitle = regexp.MustCompile(`(?is)<title\b[^>]*>([^<]{1,240})</title\s*>`)

func isWebAccessChallenge(headers http.Header, body string) bool {
	if strings.EqualFold(strings.TrimSpace(headers.Get("Cf-Mitigated")), "challenge") {
		return true
	}
	verificationTitle := false
	if title := webPageTitle.FindStringSubmatch(body); title != nil {
		normalized := strings.ToLower(strings.Join(strings.Fields(html.UnescapeString(title[1])), " "))
		switch normalized {
		case "challenge validation", "checking your browser", "just a moment...", "verify you are human":
			return true
		}
		verificationTitle = strings.Contains(normalized, "verification")
	}
	// A bare app shell can return only a short JavaScript notice. Mentions
	// in article text or script bundles do not make a page a challenge.
	notice := strings.ToLower(strings.Join(strings.Fields(html.UnescapeString(stripHTML(body))), " "))
	if verificationTitle && strings.Contains(notice, "to continue, please complete the verification test below") {
		return true
	}
	switch strings.TrimRight(notice, ".!") {
	case "enable javascript to run this app", "you need to enable javascript to run this app", "please enable javascript", "checking your browser":
		return true
	}
	return false
}

// stripHTML làm sạch các thẻ HTML và giữ lại văn bản hữu ích
// [stripHTML] Tác dụng: Xử lý nghiệp vụ strip html | Gọi tới: regexp.MustCompile, reScript.ReplaceAllString, reStyle.ReplaceAllString, reTag.ReplaceAllString.
func stripHTML(htmlStr string) string {
	// Xóa thẻ script và style
	reScript := regexp.MustCompile(`(?is)<script.*?>.*?</script>`)
	htmlStr = reScript.ReplaceAllString(htmlStr, "")
	reStyle := regexp.MustCompile(`(?is)<style.*?>.*?</style>`)
	htmlStr = reStyle.ReplaceAllString(htmlStr, "")

	// Xóa các thẻ HTML còn lại
	reTag := regexp.MustCompile(`<[^>]*>`)
	text := reTag.ReplaceAllString(htmlStr, " ")

	// Chuẩn hóa khoảng trắng và dòng trống
	lines := strings.Split(text, "\n")
	var cleanedLines []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			cleanedLines = append(cleanedLines, trimmed)
		}
	}
	return strings.Join(cleanedLines, "\n")
}

// --- fetch_web_browser.go ---
// RegisterBrowserTool đăng ký công cụ cào web nâng cao bằng trình duyệt thật (Headless Browser)
// Được kích hoạt khi HTTP request thông thường bị chặn (403/429/Cloudflare) hoặc trang web cần chạy JavaScript
// [RegisterBrowserTool] Tác dụng: Đăng ký năng lực / công cụ trình duyệt tự động công cụ (Tool Call) | Gọi tới: m.Register, validateBrowserURL, findBrowserExecutable, context.WithTimeout, cancel, exec.CommandContext, capabilities.HideWindow, cmd.Run, stdout.String, stripHTML, result.WriteString, result.String.
func RegisterBrowserTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "fetch_web_browser",
			Description:  "Set mode=http for static read-only HTTP without launching a browser (no JS, no screenshots). Otherwise launch a headless browser (Chrome/Edge) to load and render web pages with full JavaScript execution, SPA hydration, and anti-bot/Cloudflare handling.",
			Category:     "web",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":             map[string]any{"type": "string", "minLength": 1, "description": "Target URL to navigate to (must start with http:// or https://)"},
					"mode":            map[string]any{"type": "string", "enum": []string{"http", "render"}},
					"wait_seconds":    map[string]any{"type": "integer", "minimum": 1, "description": "Seconds to wait for JavaScript execution and DOM rendering (optional, default: 5)"},
					"take_screenshot": map[string]any{"type": "boolean", "description": "Whether to take a page screenshot and save to the workspace (optional)"},
				},
				"required": []string{"url"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			if mode, _ := args["mode"].(string); mode == "http" {
				if snap, _ := args["take_screenshot"].(bool); snap {
					return "", fmt.Errorf("HTTP mode cannot take screenshots")
				}
				body, err := httpReadTool(workspaceRoot).Handler(ctx, map[string]any{"url": args["url"]})
				if err != nil {
					return "", err
				}
				return "Static HTTP only (no rendered DOM or JavaScript)\n" + body, nil
			} else if mode != "" && mode != "render" {
				return "", fmt.Errorf("unsupported browser mode")
			}
			rawURL, ok := args["url"].(string)
			if !ok || rawURL == "" {
				return "", fmt.Errorf("missing parameter 'url'")
			}
			if err := validateBrowserURL(ctx, rawURL); err != nil {
				return "", err
			}

			waitSeconds := 5
			if w, ok := args["wait_seconds"].(float64); ok && w > 0 {
				waitSeconds = int(w)
			}

			takeScreenshot, _ := args["take_screenshot"].(bool)

			// 1. Find browser executable (Edge, Chrome, Chromium)
			browserPath := findBrowserExecutable()
			if browserPath == "" {
				return "", fmt.Errorf("no supported browser found (Microsoft Edge or Google Chrome) for browser automation")
			}

			// 2. Thiết lập thời gian timeout cho tiến trình headless browser
			execCtx, cancel := context.WithTimeout(ctx, time.Duration(waitSeconds+15)*time.Second)
			defer cancel()

			cmdArgs := []string{
				"--headless=new",
				"--disable-gpu",
				"--no-sandbox",
				"--disable-dev-shm-usage",
				fmt.Sprintf("--virtual-time-budget=%d", waitSeconds*1000), // Cho phép chạy JS trong waitSeconds
				"--dump-dom", // Kết xuất mã nguồn DOM đầy đủ sau khi thực thi JavaScript
				"--user-agent=Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36",
			}

			// Tùy chọn chụp ảnh màn hình nếu được yêu cầu
			screenshotPath := ""
			if takeScreenshot {
				screenshotFileName := fmt.Sprintf("screenshot_%d.png", time.Now().UnixMilli())
				screenshotPath = filepath.Join(workspaceRoot, screenshotFileName)
				cmdArgs = append(cmdArgs, fmt.Sprintf("--screenshot=%s", screenshotPath))
			}

			cmdArgs = append(cmdArgs, rawURL)

			cmd := exec.CommandContext(execCtx, browserPath, cmdArgs...)
			capabilities.HideWindow(cmd)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			err := cmd.Run()
			domOutput := stdout.String()

			if err != nil && len(domOutput) == 0 {
				return "", fmt.Errorf("headless browser error navigating to %s: %w\nStderr: %s", rawURL, err, stderr.String())
			}

			cleanText := stripHTML(domOutput)
			if len(cleanText) > 12000 {
				cleanText = truncateUTF8BytesWeb(cleanText, 12000) + "\n\n...[DOM text content truncated]..."
			}

			var result strings.Builder
			result.WriteString(fmt.Sprintf("=== BROWSER FETCH (HEADLESS): %s ===\n", rawURL))
			result.WriteString(fmt.Sprintf("Browser: %s\n", filepath.Base(browserPath)))
			if screenshotPath != "" {
				result.WriteString(fmt.Sprintf("Screenshot saved to: %s\n", screenshotPath))
			}
			result.WriteString("\n[EXTRACTED TEXT CONTENT]:\n")
			result.WriteString(cleanText)

			return result.String(), nil
		},
	})
}

// findBrowserExecutable tìm file thực thi của Edge hoặc Chrome trên hệ điều hành Windows/Linux/macOS
// [findBrowserExecutable] Tác dụng: Dò tìm phần tử trình duyệt tự động executable | Gọi tới: os.Getenv, os.Stat, exec.LookPath.
func findBrowserExecutable() string {
	if runtime.GOOS == "windows" {
		// CDP requires Chromium. Resolve supported browser executables from
		// the current Windows installation instead of assuming a drive.
		for _, name := range []string{"chrome.exe", "msedge.exe", "chromium.exe"} {
			if path, err := desktop.ResolveDesktopLaunchTarget(name); err == nil {
				return path
			}
		}
	} else if runtime.GOOS == "darwin" {
		candidates := []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
		for _, path := range candidates {
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
	} else {
		// Linux
		candidates := []string{"google-chrome", "chromium-browser", "chromium", "microsoft-edge"}
		for _, name := range candidates {
			if path, err := exec.LookPath(name); err == nil {
				return path
			}
		}
	}

	return ""
}

// --- search_web.go ---
var (
	reUddgURL    = regexp.MustCompile(`uddg=([^&"]+)`)
	reHrefURL    = regexp.MustCompile(`href="(https?://[^"]+)"`)
	reSnippet    = regexp.MustCompile(`(?s)<a class="result__snippet"[^>]*>(.*?)</a>`)
	reResultLink = regexp.MustCompile(`(?s)<a rel="nofollow" class="result__a"[^>]*>(.*?)</a>`)
	reHTMLTags   = regexp.MustCompile(`<[^>]+>`)
	reTitle      = regexp.MustCompile(`(?s)<a class="result__url"[^>]*>(.*?)</a>`)
	reRSSItem    = regexp.MustCompile(`(?s)<item>(.*?)</item>`)
	reRSSTitle   = regexp.MustCompile(`(?s)<title>(?:<!\[CDATA\[)?(.*?)(?:\]\]>)?</title>`)
	reRSSLink    = regexp.MustCompile(`(?s)<link>(.*?)</link>`)
	reRSSPubDate = regexp.MustCompile(`(?s)<pubDate>(.*?)</pubDate>`)
	reRSSSource  = regexp.MustCompile(`(?s)<source(?:\s+url="([^"]*)")?[^>]*>(.*?)</source>`)
	reRSSDesc    = regexp.MustCompile(`(?s)<description>(?:<!\[CDATA\[)?(.*?)(?:\]\]>)?</description>`)
)

// searchWebClock allows deterministic offline time-window testing.
var searchWebClock = time.Now

// RegisterSearchWebTool đăng ký công cụ tìm kiếm trên Internet có cấu trúc & kiểm chứng độ mới.
func RegisterSearchWebTool(m *capabilities.Manager) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "search_web",
			Description: "Structured web search returning canonical URLs, source provenance, result types, distinct timestamps (published/created/updated), freshness verification status, and explicit retrieved_count vs verified_matched_count vs unverified_count. Distinguishes today (calendar day) from 24h (rolling 24 hours), fails closed on invalid timezone or backend HTTP errors, and never silently pads with stale or off-type news RSS items.",
			Category:    "web",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":               map[string]any{"type": "string", "minLength": 1, "description": "Search query or keywords"},
					"num_results":         map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "description": "Requested number of results (optional, default: 5, max: 10)"},
					"time_range":          map[string]any{"type": "string", "enum": []string{"any", "today", "24h", "day", "week", "month", "year"}, "description": "Optional recency filter window: today (calendar day since 00:00 in timezone), 24h (rolling last 24 hours), week, month, year, or any"},
					"date_field":          map[string]any{"type": "string", "enum": []string{"any", "published", "created", "updated"}, "description": "Optional timestamp semantic to verify: published, created, updated, or any (default: any)"},
					"timezone":            map[string]any{"type": "string", "description": "Optional valid IANA timezone (e.g. Asia/Ho_Chi_Minh, UTC) for calendar-day window calculation; invalid timezones fail closed instead of silently falling back"},
					"result_type":         map[string]any{"type": "string", "enum": []string{"any", "webpage", "repository", "documentation", "news_article"}, "description": "Optional expected result type filter (default: any)"},
					"allow_news_fallback": map[string]any{"type": "boolean", "description": "Allow time-filtered Google News RSS fallback when primary search returns fewer items (default: false; never pads with stale or wrong-type items)"},
				},
				"required": []string{"query"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			query, _ := args["query"].(string)
			if query == "" {
				if q, ok := args["q"].(string); ok && q != "" {
					query = q
				} else if s, ok := args["search"].(string); ok && s != "" {
					query = s
				} else if u, ok := args["url"].(string); ok && u != "" {
					return m.Execute(ctx, "fetch_web_request", map[string]any{"url": u})
				}
			}

			query = strings.TrimSpace(query)
			if query == "" {
				return "", fmt.Errorf("missing parameter 'query'")
			}

			numResults := 5
			if n, ok := args["num_results"].(float64); ok && n > 0 {
				numResults = int(n)
			} else if n, ok := args["num_results"].(int); ok && n > 0 {
				numResults = n
			}
			if numResults > 10 {
				numResults = 10
			}

			rawTimeRange := ""
			if args["time_range"] != nil {
				rawTimeRange = fmt.Sprint(args["time_range"])
			}
			rawDateField := ""
			if args["date_field"] != nil {
				rawDateField = fmt.Sprint(args["date_field"])
			}
			rawTZ := ""
			if args["timezone"] != nil {
				rawTZ = strings.TrimSpace(fmt.Sprint(args["timezone"]))
			}
			rawType := ""
			if args["result_type"] != nil {
				rawType = fmt.Sprint(args["result_type"])
			}

			opts := SearchWebOptions{
				TimeRange:         normalizeSearchTimeRange(rawTimeRange),
				DateField:         normalizeSearchDateField(rawDateField),
				Timezone:          rawTZ,
				ExpectedType:      normalizeExpectedResultType(rawType),
				AllowNewsFallback: false,
			}
			if allow, ok := args["allow_news_fallback"].(bool); ok {
				opts.AllowNewsFallback = allow
			}
			if opts.ExpectedType == "news_article" {
				opts.AllowNewsFallback = true
			}

			report, err := executeStructuredWebSearch(ctx, query, numResults, opts)
			if err != nil {
				return "", fmt.Errorf("web search error: %w", err)
			}

			return formatSearchWebReport(report), nil
		},
	})
}

// SearchWebOptions configures structured web search filtering and provenance controls.
type SearchWebOptions struct {
	TimeRange         string
	DateField         string
	Timezone          string
	ExpectedType      string
	AllowNewsFallback bool
}

// SearchResultItem holds a single structured, provenance-attributed search result.
type SearchResultItem struct {
	Title                string `json:"title"`
	URL                  string `json:"url"`
	CanonicalURL         string `json:"canonical_url"`
	URLResolved          bool   `json:"url_resolved"`
	SourceBackend        string `json:"source_backend"`
	ResultType           string `json:"result_type"`
	PublishedAt          string `json:"published_at,omitempty"`
	CreatedAt            string `json:"created_at,omitempty"`
	UpdatedAt            string `json:"updated_at,omitempty"`
	VerifiedTimestampRef string `json:"verified_timestamp_field,omitempty"`
	FreshnessStatus      string `json:"freshness_status"`
	Snippet              string `json:"snippet,omitempty"`
}

// SearchWebReport is the structured, machine-verifiable envelope returned by search_web.
// It strictly separates retrieved_count from verified_matched_count and unverified_count so
// timestamp_unknown items are NEVER counted as time-verified matches.
type SearchWebReport struct {
	Query                       string             `json:"query"`
	TimeRange                   string             `json:"time_range"`
	DateField                   string             `json:"date_field"`
	Timezone                    string             `json:"timezone"`
	CutoffISO                   string             `json:"cutoff_iso,omitempty"`
	RequestedCount              int                `json:"requested_count"`
	RetrievedCount              int                `json:"retrieved_count"`
	VerifiedMatchedCount        int                `json:"verified_matched_count"`
	UnverifiedCount             int                `json:"unverified_count"`
	ActualMatchedCount          int                `json:"actual_matched_count"`
	DeduplicatedCount           int                `json:"deduplicated_count"`
	ExcludedStaleCount          int                `json:"excluded_stale_count"`
	ExcludedWrongTypeCount      int                `json:"excluded_wrong_type_count"`
	PartialResult               bool               `json:"partial_result"`
	FallbackUsed                bool               `json:"fallback_used"`
	FallbackStatus              string             `json:"fallback_status"`
	FreshnessVerificationStatus string             `json:"freshness_verification_status"`
	BackendsQueried             []string           `json:"backends_queried"`
	BackendErrors               []string           `json:"backend_errors,omitempty"`
	LimitationNote              string             `json:"limitation_note,omitempty"`
	Results                     []SearchResultItem `json:"results"`
}

func normalizeSearchTimeRange(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "today", "day", "d":
		return "today"
	case "24h", "last_24h", "24hours":
		return "24h"
	case "week", "7d", "w":
		return "week"
	case "month", "30d", "m":
		return "month"
	case "year", "365d", "y":
		return "year"
	default:
		return "any"
	}
}

func normalizeSearchDateField(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "published", "published_at":
		return "published"
	case "created", "created_at":
		return "created"
	case "updated", "updated_at":
		return "updated"
	default:
		return "any"
	}
}

func normalizeExpectedResultType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "webpage", "repository", "documentation", "news_article":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "any"
	}
}

func resolveSearchTimezoneAndCutoff(timeRange, tzName string, now time.Time) (*time.Location, string, time.Time, string, error) {
	loc := time.Local
	if tzName != "" {
		loaded, err := time.LoadLocation(tzName)
		if err != nil || loaded == nil {
			return nil, "", time.Time{}, "", fmt.Errorf("invalid timezone %q: %w", tzName, err)
		}
		loc = loaded
	}
	localNow := now.In(loc)
	resolvedTZ := localNow.Location().String()
	if resolvedTZ == "" || resolvedTZ == "Local" {
		resolvedTZ = localNow.Format("-07:00")
	}
	var cutoff time.Time
	switch timeRange {
	case "today":
		// Calendar day start (00:00:00 in resolved timezone).
		cutoff = time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	case "24h":
		// Rolling last 24 hours from current instant.
		cutoff = localNow.Add(-24 * time.Hour)
	case "week":
		cutoff = localNow.AddDate(0, 0, -7)
	case "month":
		cutoff = localNow.AddDate(0, -1, 0)
	case "year":
		cutoff = localNow.AddDate(-1, 0, 0)
	}
	cutoffISO := ""
	if !cutoff.IsZero() {
		cutoffISO = cutoff.Format(time.RFC3339)
	}
	return loc, resolvedTZ, cutoff, cutoffISO, nil
}

func duckDuckGoDateFilterParam(timeRange string) string {
	switch timeRange {
	case "today", "24h":
		return "d"
	case "week":
		return "w"
	case "month":
		return "m"
	case "year":
		return "y"
	default:
		return ""
	}
}

// selectTimestampForDateField returns the exact timestamp string and field name matching
// the caller's requested date_field semantic without conflating published_at with created_at/updated_at.
func selectTimestampForDateField(item SearchResultItem, dateField string) (tsStr string, fieldName string) {
	switch dateField {
	case "created":
		return strings.TrimSpace(item.CreatedAt), "created_at"
	case "updated":
		return strings.TrimSpace(item.UpdatedAt), "updated_at"
	case "published":
		return strings.TrimSpace(item.PublishedAt), "published_at"
	default:
		if s := strings.TrimSpace(item.CreatedAt); s != "" {
			return s, "created_at"
		}
		if s := strings.TrimSpace(item.UpdatedAt); s != "" {
			return s, "updated_at"
		}
		if s := strings.TrimSpace(item.PublishedAt); s != "" {
			return s, "published_at"
		}
		return "", ""
	}
}

// canonicalizeSearchURL strips tracking parameters and fragments to produce a stable dedup key.
func canonicalizeSearchURL(raw string) (canonical string, resolved bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw, false
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	if u.Host == "news.google.com" && strings.Contains(u.Path, "/rss/articles/") {
		return u.String(), false
	}
	q := u.Query()
	for key := range q {
		lk := strings.ToLower(key)
		if strings.HasPrefix(lk, "utm_") || lk == "fbclid" || lk == "gclid" || lk == "ref" || lk == "ref_src" {
			q.Del(key)
		}
	}
	u.RawQuery = q.Encode()
	if len(u.Path) > 1 {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String(), true
}

// classifySearchResultType classifies a search hit using generic URL structure and source provenance.
func classifySearchResultType(rawURL, sourceBackend, title string) string {
	if sourceBackend == "google_news_rss" {
		return "news_article"
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "webpage"
	}
	host := strings.ToLower(u.Hostname())
	segs := make([]string, 0, 4)
	for _, s := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	if strings.HasPrefix(host, "docs.") || (len(segs) > 0 && (strings.EqualFold(segs[0], "docs") || strings.EqualFold(segs[0], "documentation") || strings.EqualFold(segs[0], "wiki"))) {
		return "documentation"
	}
	if host == "github.com" || host == "gitlab.com" || host == "codeberg.org" || host == "bitbucket.org" {
		if len(segs) == 0 {
			return "listing_or_topic"
		}
		firstLower := strings.ToLower(segs[0])
		switch firstLower {
		case "trending", "topics", "explore", "collections", "search", "marketplace", "sponsors", "features", "orgs":
			return "listing_or_topic"
		}
		if len(segs) >= 3 {
			thirdLower := strings.ToLower(segs[2])
			if thirdLower == "issues" || thirdLower == "pull" || thirdLower == "pulls" || thirdLower == "merge_requests" || thirdLower == "discussions" {
				return "issue_or_pr"
			}
		}
		if len(segs) == 2 {
			return "repository"
		}
	}
	if strings.Contains(strings.ToLower(title), "trending") && len(segs) <= 1 {
		return "listing_or_topic"
	}
	return "webpage"
}

func parseRSSPubDate(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC1123Z,
		time.RFC1123,
		time.RFC822Z,
		time.RFC822,
		time.RFC3339,
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 2 Jan 2006 15:04:05 -0700",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

// executeWebSearch preserves the legacy slice signature for internal callers by delegating
// to executeStructuredWebSearch with safe default options.
func executeWebSearch(ctx context.Context, query string, maxResults int) ([]SearchResultItem, error) {
	report, err := executeStructuredWebSearch(ctx, query, maxResults, SearchWebOptions{TimeRange: "any", DateField: "any", ExpectedType: "any"})
	if err != nil {
		return nil, err
	}
	return report.Results, nil
}

// executeStructuredWebSearch runs primary search (DuckDuckGo HTML with optional df recency param),
// deduplicates canonical URLs, classifies result types and timestamp provenance, fails closed on
// invalid timezone or backend HTTP errors, and NEVER counts timestamp_unknown results as
// time-verified matches or silently pads with stale Google News RSS articles.
func executeStructuredWebSearch(ctx context.Context, query string, maxResults int, opts SearchWebOptions) (SearchWebReport, error) {
	if opts.TimeRange == "" {
		opts.TimeRange = "any"
	}
	if opts.DateField == "" {
		opts.DateField = "any"
	}
	now := searchWebClock()
	zone := opts.Timezone
	if zone == "" {
		requestZone := capabilities.RequestTimeZone(ctx)
		if requestZone != time.Local {
			zone = requestZone.String()
		}
	}
	loc, tzLabel, cutoff, cutoffISO, tzErr := resolveSearchTimezoneAndCutoff(opts.TimeRange, zone, now)
	if tzErr != nil {
		return SearchWebReport{}, tzErr
	}
	if opts.TimeRange == "today" {
		if err := validateSearchTodayQuery(query, opts.DateField, now.In(loc)); err != nil {
			return SearchWebReport{}, err
		}
	}

	report := SearchWebReport{
		Query:           query,
		TimeRange:       opts.TimeRange,
		DateField:       opts.DateField,
		Timezone:        tzLabel,
		CutoffISO:       cutoffISO,
		RequestedCount:  maxResults,
		FallbackStatus:  "none",
		BackendsQueried: []string{"duckduckgo_html"},
		Results:         make([]SearchResultItem, 0, maxResults),
	}

	client := &http.Client{
		Timeout: 15 * time.Second,
	}

	seenCanonical := make(map[string]bool)
	primarySucceeded := false

	searchURL := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	if df := duckDuckGoDateFilterParam(opts.TimeRange); df != "" {
		searchURL += "&df=" + df
	}
	req, reqErr := http.NewRequestWithContext(ctx, "GET", searchURL, nil)
	if reqErr != nil {
		report.BackendErrors = append(report.BackendErrors, fmt.Sprintf("duckduckgo_html: build request failed: %v", reqErr))
	} else {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "vi-VN,vi;q=0.9,en-US;q=0.8,en;q=0.7")

		resp, doErr := client.Do(req)
		if doErr != nil {
			report.BackendErrors = append(report.BackendErrors, fmt.Sprintf("duckduckgo_html: transport error: %v", doErr))
		} else {
			bodyBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			resp.Body.Close()
			if readErr != nil {
				report.BackendErrors = append(report.BackendErrors, fmt.Sprintf("duckduckgo_html: read error: %v", readErr))
			} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				report.BackendErrors = append(report.BackendErrors, fmt.Sprintf("duckduckgo_html: HTTP %d", resp.StatusCode))
			} else {
				primarySucceeded = true
				htmlContent := string(bodyBytes)

				snippetMatches := reSnippet.FindAllStringSubmatch(htmlContent, maxResults*3)
				linkMatches := reResultLink.FindAllStringSubmatch(htmlContent, maxResults*3)

				for idx, m := range snippetMatches {
					if len(m) < 2 {
						continue
					}
					rawSnippet := m[1]
					cleanSnippet := strings.TrimSpace(reHTMLTags.ReplaceAllString(rawSnippet, ""))
					cleanSnippet = html.UnescapeString(cleanSnippet)

					fullMatch := m[0]
					targetURL := extractDuckDuckGoTargetURL(fullMatch)
					title := ""
					if idx < len(linkMatches) && len(linkMatches[idx]) >= 2 {
						if targetURL == "" {
							targetURL = extractDuckDuckGoTargetURL(linkMatches[idx][0])
						}
						title = strings.TrimSpace(html.UnescapeString(reHTMLTags.ReplaceAllString(linkMatches[idx][1], "")))
					}

					if targetURL == "" || strings.Contains(targetURL, "duckduckgo.com/y.js") || strings.Contains(targetURL, "bing.com/aclick") {
						continue
					}
					canonURL, urlResolved := canonicalizeSearchURL(targetURL)
					if canonURL == "" {
						continue
					}
					if seenCanonical[canonURL] {
						report.DeduplicatedCount++
						continue
					}

					if title == "" {
						title = targetURL
						if parsed, err := url.Parse(targetURL); err == nil {
							title = strings.TrimPrefix(parsed.Path, "/")
							if title == "" {
								title = parsed.Host
							} else {
								title = parsed.Host + " - " + title
							}
						}
					}

					resType := classifySearchResultType(canonURL, "duckduckgo_html", title)
					if opts.ExpectedType != "" && opts.ExpectedType != "any" && resType != opts.ExpectedType {
						report.ExcludedWrongTypeCount++
						continue
					}

					seenCanonical[canonURL] = true
					report.Results = append(report.Results, SearchResultItem{
						Title:           title,
						URL:             targetURL,
						CanonicalURL:    canonURL,
						URLResolved:     urlResolved,
						SourceBackend:   "duckduckgo_html",
						ResultType:      resType,
						PublishedAt:     "",
						CreatedAt:       "",
						UpdatedAt:       "",
						FreshnessStatus: "timestamp_unknown",
						Snippet:         cleanSnippet,
					})
					if len(report.Results) >= maxResults {
						break
					}
				}
			}
		}
	}

	// Fallback policy: NEVER silently backfill with Google News RSS for non-news queries or
	// unverified/stale historical articles. Only query Google News RSS when explicitly opted in
	// (allow_news_fallback=true or result_type=news_article), and enforce strict time-range + date_field filtering.
	fallbackSucceeded := false
	if len(report.Results) < maxResults {
		if !opts.AllowNewsFallback {
			report.FallbackStatus = "skipped_news_rss_not_requested"
		} else {
			report.BackendsQueried = append(report.BackendsQueried, "google_news_rss")
			rssItems, rssErrs, rssOK := searchGoogleNewsRSSWithStatus(ctx, client, query, (maxResults-len(report.Results))*2)
			fallbackSucceeded = rssOK
			report.BackendErrors = append(report.BackendErrors, rssErrs...)
			addedFromRSS := 0
			for _, rssItem := range rssItems {
				if opts.ExpectedType != "" && opts.ExpectedType != "any" && opts.ExpectedType != "news_article" {
					report.ExcludedWrongTypeCount++
					continue
				}
				canonURL, urlResolved := canonicalizeSearchURL(rssItem.URL)
				if canonURL == "" {
					continue
				}
				if seenCanonical[canonURL] {
					report.DeduplicatedCount++
					continue
				}
				tsStr, tsField := selectTimestampForDateField(rssItem, opts.DateField)
				if !cutoff.IsZero() {
					if tsStr == "" {
						// Missing requested date_field (e.g. caller asked for created_at but RSS only has published_at):
						// NEVER count as time-verified; if published_at exists and is stale, exclude as stale!
						if opts.DateField != "any" && rssItem.PublishedAt != "" {
							if pTS, err := time.Parse(time.RFC3339, rssItem.PublishedAt); err == nil && pTS.In(loc).Before(cutoff) {
								report.ExcludedStaleCount++
								continue
							}
						}
						if opts.DateField == "any" {
							report.ExcludedStaleCount++
							continue
						}
						rssItem.FreshnessStatus = "timestamp_unknown"
					} else {
						parsedTS, err := time.Parse(time.RFC3339, tsStr)
						if err != nil || parsedTS.In(loc).Before(cutoff) {
							report.ExcludedStaleCount++
							continue
						}
						rssItem.FreshnessStatus = "within_time_range"
						rssItem.VerifiedTimestampRef = tsField
					}
				} else if tsStr != "" {
					rssItem.FreshnessStatus = "within_time_range"
					rssItem.VerifiedTimestampRef = tsField
				} else {
					rssItem.FreshnessStatus = "timestamp_unknown"
				}
				rssItem.CanonicalURL = canonURL
				rssItem.URLResolved = urlResolved
				seenCanonical[canonURL] = true
				report.Results = append(report.Results, rssItem)
				addedFromRSS++
				if len(report.Results) >= maxResults {
					break
				}
			}
			if addedFromRSS > 0 {
				report.FallbackUsed = true
				report.FallbackStatus = "google_news_rss_time_filtered"
			} else if !rssOK {
				report.FallbackStatus = "google_news_rss_backend_error"
			} else {
				report.FallbackStatus = "google_news_rss_no_fresh_matches"
			}
		}
	}

	// Never silently convert HTTP/network failures into "0 results found"!
	if !primarySucceeded && !fallbackSucceeded && len(report.Results) == 0 && len(report.BackendErrors) > 0 {
		return report, fmt.Errorf("all search backends failed (%s)", strings.Join(report.BackendErrors, "; "))
	}

	report.RetrievedCount = len(report.Results)
	verifiedCount := 0
	unverifiedCount := 0
	requiresDateVerification := !cutoff.IsZero() || opts.DateField != "any"
	for _, item := range report.Results {
		if item.FreshnessStatus == "within_time_range" {
			verifiedCount++
		} else {
			unverifiedCount++
		}
	}
	if requiresDateVerification {
		// NEVER count timestamp_unknown items toward verified_matched_count or actual_matched_count!
		report.VerifiedMatchedCount = verifiedCount
		report.UnverifiedCount = unverifiedCount
		report.ActualMatchedCount = verifiedCount
	} else {
		report.VerifiedMatchedCount = verifiedCount
		report.UnverifiedCount = unverifiedCount
		report.ActualMatchedCount = report.RetrievedCount
	}
	report.PartialResult = report.ActualMatchedCount < report.RequestedCount || (requiresDateVerification && report.UnverifiedCount > 0)

	switch {
	case report.RetrievedCount == 0:
		report.FreshnessVerificationStatus = "no_matching_fresh_results"
	case verifiedCount == report.RetrievedCount:
		report.FreshnessVerificationStatus = "verified_within_window"
	case verifiedCount > 0:
		report.FreshnessVerificationStatus = "partially_verified"
	default:
		report.FreshnessVerificationStatus = "unverified_source_timestamps"
	}

	var notes []string
	if report.PartialResult {
		notes = append(notes, fmt.Sprintf("verified_matched=%d/%d (retrieved=%d, unverified=%d, excluded_stale=%d, excluded_wrong_type=%d, deduplicated=%d)",
			report.VerifiedMatchedCount, report.RequestedCount, report.RetrievedCount, report.UnverifiedCount,
			report.ExcludedStaleCount, report.ExcludedWrongTypeCount, report.DeduplicatedCount))
	}
	if unverifiedCount > 0 {
		notes = append(notes, "items with timestamp_unknown are NOT counted as verified_matched_count; do not infer or extrapolate exact created/updated/published dates—use an authorized structured source (such as fetch_web_request or an authorized MCP tool) when exact timestamps are required")
	}
	if len(report.BackendErrors) > 0 {
		notes = append(notes, "partial backend errors: "+strings.Join(report.BackendErrors, "; "))
	}
	report.LimitationNote = strings.Join(notes, "; ")
	return report, nil
}

func formatSearchWebReport(report SearchWebReport) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("### Search Results for: %q\n", report.Query))
	sb.WriteString(fmt.Sprintf("verified_matched=%d/%d | retrieved=%d | unverified=%d | time_range=%s | date_field=%s | timezone=%s | freshness=%s | partial=%v | fallback=%s | excluded_stale=%d | excluded_wrong_type=%d | deduplicated=%d\n",
		report.VerifiedMatchedCount, report.RequestedCount, report.RetrievedCount, report.UnverifiedCount,
		report.TimeRange, report.DateField, report.Timezone,
		report.FreshnessVerificationStatus, report.PartialResult, report.FallbackStatus,
		report.ExcludedStaleCount, report.ExcludedWrongTypeCount, report.DeduplicatedCount))
	if report.CutoffISO != "" {
		sb.WriteString(fmt.Sprintf("cutoff=%s\n", report.CutoffISO))
	}
	if report.LimitationNote != "" {
		sb.WriteString("note=" + report.LimitationNote + "\n")
	}
	sb.WriteString("\n")
	if len(report.Results) == 0 {
		sb.WriteString("No verified matching results found for the requested constraints.\n\n")
	} else {
		for i, r := range report.Results {
			sb.WriteString(fmt.Sprintf("%d. **[%s](%s)**\n", i+1, r.Title, r.CanonicalURL))
			sb.WriteString(fmt.Sprintf("   - source=%s | type=%s | url_resolved=%v | freshness=%s | published_at=%s | created_at=%s | updated_at=%s\n",
				r.SourceBackend, r.ResultType, r.URLResolved, r.FreshnessStatus,
				nonEmptyOrUnknown(r.PublishedAt), nonEmptyOrUnknown(r.CreatedAt), nonEmptyOrUnknown(r.UpdatedAt)))
			if r.Snippet != "" {
				sb.WriteString(fmt.Sprintf("   > %s\n\n", r.Snippet))
			} else {
				sb.WriteString("\n")
			}
		}
	}
	if metaJSON, err := json.Marshal(report); err == nil {
		sb.WriteString("<search_web_metadata_json>\n")
		sb.Write(metaJSON)
		sb.WriteString("\n</search_web_metadata_json>")
	}
	return sb.String()
}

func nonEmptyOrUnknown(v string) string {
	if strings.TrimSpace(v) == "" {
		return "unknown"
	}
	return v
}

// [extractDuckDuckGoTargetURL] Tác dụng: Trích xuất thông tin duck duck go target url | Gọi tới: reUddgURL.FindStringSubmatch, url.QueryUnescape, reHrefURL.FindStringSubmatch, html.UnescapeString.
func extractDuckDuckGoTargetURL(tag string) string {
	if urlMatch := reUddgURL.FindStringSubmatch(tag); len(urlMatch) > 1 {
		if decoded, err := url.QueryUnescape(urlMatch[1]); err == nil {
			return decoded
		}
	}
	if hrefMatch := reHrefURL.FindStringSubmatch(tag); len(hrefMatch) > 1 {
		return html.UnescapeString(hrefMatch[1])
	}
	return ""
}

// [searchGoogleNewsRSS] Tác dụng: Tìm kiếm và truy vấn google news rss | Gọi tới: url.QueryEscape, http.NewRequestWithContext, Set, client.Do, io.ReadAll, Close, reRSSItem.FindAllStringSubmatch, reRSSTitle.FindStringSubmatch, reRSSLink.FindStringSubmatch, reRSSPubDate.FindStringSubmatch, reRSSSource.FindStringSubmatch, reRSSDesc.FindStringSubmatch.
func searchGoogleNewsRSS(ctx context.Context, client *http.Client, query string, maxResults int) []SearchResultItem {
	items, _, _ := searchGoogleNewsRSSWithStatus(ctx, client, query, maxResults)
	return items
}

func searchGoogleNewsRSSWithStatus(ctx context.Context, client *http.Client, query string, maxResults int) ([]SearchResultItem, []string, bool) {
	if maxResults <= 0 {
		return nil, nil, true
	}
	endpoints := []string{
		"https://news.google.com/rss/search?q=" + url.QueryEscape(query) + "&hl=vi&gl=VN&ceid=VN:vi",
		"https://news.google.com/rss/search?q=" + url.QueryEscape(query) + "&hl=en-US&gl=US&ceid=US:en",
	}
	var out []SearchResultItem
	var errs []string
	anySucceeded := false
	seen := make(map[string]bool)
	for _, ep := range endpoints {
		req, err := http.NewRequestWithContext(ctx, "GET", ep, nil)
		if err != nil {
			errs = append(errs, fmt.Sprintf("google_news_rss: build request failed: %v", err))
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
		resp, err := client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Sprintf("google_news_rss: transport error: %v", err))
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		resp.Body.Close()
		if readErr != nil {
			errs = append(errs, fmt.Sprintf("google_news_rss: read error: %v", readErr))
			continue
		}
		if resp.StatusCode != http.StatusOK {
			errs = append(errs, fmt.Sprintf("google_news_rss: HTTP %d", resp.StatusCode))
			continue
		}
		anySucceeded = true
		matches := reRSSItem.FindAllStringSubmatch(string(body), maxResults*2)
		for _, m := range matches {
			if len(m) < 2 {
				continue
			}
			itemXML := m[1]
			var title, link, pubDate, sourceName, sourceURL, desc string
			if tm := reRSSTitle.FindStringSubmatch(itemXML); len(tm) > 1 {
				title = strings.TrimSpace(html.UnescapeString(tm[1]))
			}
			if lm := reRSSLink.FindStringSubmatch(itemXML); len(lm) > 1 {
				link = strings.TrimSpace(html.UnescapeString(lm[1]))
			}
			if pm := reRSSPubDate.FindStringSubmatch(itemXML); len(pm) > 1 {
				pubDate = strings.TrimSpace(pm[1])
			}
			if sm := reRSSSource.FindStringSubmatch(itemXML); len(sm) > 2 {
				sourceURL = strings.TrimSpace(sm[1])
				sourceName = strings.TrimSpace(html.UnescapeString(sm[2]))
			}
			if dm := reRSSDesc.FindStringSubmatch(itemXML); len(dm) > 1 {
				desc = strings.TrimSpace(html.UnescapeString(reHTMLTags.ReplaceAllString(html.UnescapeString(dm[1]), " ")))
			}
			targetURL := link
			if sourceURL != "" && strings.Contains(link, "news.google.com") {
				// Giữ cả link bài báo và tên miền gốc trong snippet
			}
			if title == "" || targetURL == "" || seen[title] {
				continue
			}
			seen[title] = true
			publishedISO := ""
			if parsedTS, ok := parseRSSPubDate(pubDate); ok {
				publishedISO = parsedTS.UTC().Format(time.RFC3339)
			}
			var snippetParts []string
			if sourceName != "" {
				if sourceURL != "" {
					snippetParts = append(snippetParts, fmt.Sprintf("Nguồn: %s (%s)", sourceName, sourceURL))
				} else {
					snippetParts = append(snippetParts, fmt.Sprintf("Nguồn: %s", sourceName))
				}
			}
			if pubDate != "" {
				snippetParts = append(snippetParts, fmt.Sprintf("Published: %s", pubDate))
			}
			if desc != "" && desc != title {
				snippetParts = append(snippetParts, desc)
			}
			canonURL, urlResolved := canonicalizeSearchURL(targetURL)
			out = append(out, SearchResultItem{
				Title:           title,
				URL:             targetURL,
				CanonicalURL:    canonURL,
				URLResolved:     urlResolved,
				SourceBackend:   "google_news_rss",
				ResultType:      "news_article",
				PublishedAt:     publishedISO,
				CreatedAt:       "",
				UpdatedAt:       "",
				FreshnessStatus: "timestamp_unknown",
				Snippet:         strings.Join(snippetParts, " | "),
			})
			if len(out) >= maxResults {
				return out, errs, anySucceeded
			}
		}
	}
	return out, errs, anySucceeded
}

// --- generate_image.go ---
// ImageRoute is resolved from operator settings, never model-supplied credentials.
// [ImageRoute] Cấu trúc dữ liệu (struct) biểu diễn hình ảnh route (internal/capabilities/tools/web/web_tools.go).
type ImageRoute struct {
	BaseURL   string
	APIKey    string
	Model     string
	LocalOnly bool
	Guard     func(ctx context.Context, endpoint string, payloadBytes int) (func(statusCode int, reqErr error), error)
}
type ImageRouteResolver func() (ImageRoute, error)

// [RegisterGenerateImageTool] Tác dụng: Đăng ký năng lực / công cụ generate hình ảnh công cụ (Tool Call) | Gọi tới: RegisterGenerateImageToolWithRoute.
func RegisterGenerateImageTool(manager *capabilities.Manager, root string) {
	RegisterGenerateImageToolWithRoute(manager, root, nil)
}

// [RegisterGenerateImageToolWithRoute] Tác dụng: Đăng ký năng lực / công cụ generate hình ảnh công cụ (Tool Call) with route | Gọi tới: manager.Register, resolve, generateImage, json.Marshal.
func RegisterGenerateImageToolWithRoute(manager *capabilities.Manager, root string, resolve ImageRouteResolver) {
	manager.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{Name: "generate_image", Category: "web", Description: "Generate a real image using the operator-configured image-model endpoint. Returns a verified local media artifact. If not configured, connect an image model in Assistant settings or use a connected media MCP tool. Never creates a placeholder.", Parameters: map[string]any{"type": "object", "properties": map[string]any{"prompt": map[string]any{"type": "string"}, "image_name": map[string]any{"type": "string"}, "aspect_ratio": map[string]any{"type": "string", "enum": []string{"1:1", "16:9", "9:16", "4:3", "3:2"}}}, "required": []string{"prompt"}}}, Handler: func(ctx context.Context, args map[string]any) (string, error) {
		if resolve == nil {
			return "", fmt.Errorf("chưa kết nối model tạo ảnh thật; chọn model ảnh trong TTG Assistant hoặc kết nối MCP media")
		}
		route, err := resolve()
		if err != nil {
			return "", err
		}
		prompt, _ := args["prompt"].(string)
		if prompt == "" {
			prompt, _ = args["Prompt"].(string)
		}
		if strings.TrimSpace(prompt) == "" || len(prompt) > 32000 {
			return "", fmt.Errorf("prompt ảnh trống hoặc quá dài")
		}
		name, _ := args["image_name"].(string)
		if name == "" {
			name, _ = args["ImageName"].(string)
		}
		aspect, _ := args["aspect_ratio"].(string)
		if aspect == "" {
			aspect, _ = args["AspectRatio"].(string)
		}
		path, err := generateImage(ctx, root, route, prompt, name, aspect)
		if err != nil {
			return "", err
		}
		if ver, vErr := capabilities.FileVersion(path); vErr == nil && ver != "" && ver != "MISSING" {
			capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{
				WorkspaceRoot: root,
				Files:         map[string]string{path: ver},
			})
		}
		data, _ := json.Marshal(map[string]any{"path": path, "model": route.Model, "status": "succeeded"})
		return string(data), nil
	}})
}

// [generateImage] Tác dụng: Xử lý nghiệp vụ generate hình ảnh | Gọi tới: url.Parse, json.Marshal, context.WithTimeout, cancel, http.NewRequestWithContext, Set, client.Do, Close, io.ReadAll, json.Unmarshal, DecodeString, http.DetectContentType, ReplaceAllString, os.MkdirAll, os.CreateTemp, file.Name, file.Write, file.Close, os.Remove.
func generateImage(ctx context.Context, root string, route ImageRoute, prompt, name, aspect string) (string, error) {
	u, err := url.Parse(route.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || route.Model == "" {
		return "", fmt.Errorf("cấu hình endpoint/model ảnh không hợp lệ")
	}
	isLoopbackHost := func(h string) bool {
		clean := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
		if clean == "localhost" || clean == "127.0.0.1" || clean == "::1" {
			return true
		}
		if ip := net.ParseIP(clean); ip != nil && ip.IsLoopback() {
			return true
		}
		return false
	}
	if route.LocalOnly && !isLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("LOCAL_ONLY_BLOCKED: non-local image model host %q is forbidden", u.Hostname())
	}
	size := "1024x1024"
	if aspect == "9:16" {
		size = "1024x1536"
	} else if aspect != "" && aspect != "1:1" {
		size = "1536x1024"
	}
	body, _ := json.Marshal(map[string]any{"model": route.Model, "prompt": prompt, "n": 1, "size": size})
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	genEndpoint := strings.TrimRight(route.BaseURL, "/") + "/images/generations"
	var finishGuard func(int, error)
	if route.Guard != nil {
		finishGuard, err = route.Guard(ctx, genEndpoint, len(body))
		if err != nil {
			return "", err
		}
		defer func() {
			if finishGuard != nil {
				finishGuard(0, nil)
			}
		}()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, genEndpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if route.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+route.APIKey)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		if finishGuard != nil {
			finishGuard(0, err)
			finishGuard = nil
		}
		return "", fmt.Errorf("chưa nhận kết quả tạo ảnh; kiểm tra trạng thái dịch vụ trước khi gửi lại: %w", err)
	}
	defer func() {
		_ = response.Body.Close()
		if finishGuard != nil {
			finishGuard(response.StatusCode, nil)
			finishGuard = nil
		}
	}()
	data, err := io.ReadAll(io.LimitReader(response.Body, 48<<20+1))
	if err != nil {
		return "", err
	}
	if len(data) > 48<<20 {
		return "", fmt.Errorf("phản hồi ảnh vượt 48 MiB")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("endpoint ảnh trả HTTP %d; chưa tạo artifact", response.StatusCode)
	}
	var out struct {
		Data []struct {
			Base64 string `json:"b64_json"`
			URL    string `json:"url"`
		} `json:"data"`
	}
	if err = json.Unmarshal(data, &out); err != nil || len(out.Data) == 0 {
		return "", fmt.Errorf("endpoint không trả dữ liệu ảnh hợp lệ")
	}
	var content []byte
	if out.Data[0].Base64 != "" {
		content, err = base64.StdEncoding.DecodeString(out.Data[0].Base64)
	} else {
		downloadURL, parseErr := url.Parse(out.Data[0].URL)
		if parseErr != nil || downloadURL.Host == "" || (downloadURL.Scheme != "https" && downloadURL.Scheme != "http") {
			return "", fmt.Errorf("URL ảnh trả về không hợp lệ")
		}
		if route.LocalOnly && !isLoopbackHost(downloadURL.Hostname()) {
			return "", fmt.Errorf("LOCAL_ONLY_BLOCKED: non-local image artifact URL %q is forbidden", downloadURL.Hostname())
		}
		download, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL.String(), nil)
		if requestErr != nil {
			return "", requestErr
		}
		// A media CDN never receives the provider's API key.
		resp, requestErr := client.Do(download)
		if requestErr != nil {
			return "", requestErr
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return "", fmt.Errorf("tải ảnh HTTP %d", resp.StatusCode)
		}
		content, err = io.ReadAll(io.LimitReader(resp.Body, 32<<20+1))
	}
	if err != nil || len(content) == 0 || len(content) > 32<<20 {
		return "", fmt.Errorf("dữ liệu ảnh trống, lỗi hoặc quá 32 MiB")
	}
	mime := http.DetectContentType(content)
	ext := ""
	switch mime {
	case "image/png":
		ext = ".png"
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	default:
		return "", fmt.Errorf("dịch vụ không trả ảnh raster: %s", mime)
	}
	name = regexp.MustCompile(`[^a-zA-Z0-9_-]`).ReplaceAllString(name, "_")
	if len(name) > 40 {
		name = name[:40]
	}
	if name == "" {
		name = "image"
	}
	dir := filepath.Join(root, ".ttgide", "artifacts")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, name+"-*"+ext)
	if err != nil {
		return "", err
	}
	path := file.Name()
	if _, err = file.Write(content); err != nil {
		file.Close()
		os.Remove(path)
		return "", err
	}
	if err = file.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

// --- vision_analyze.go ---
// maxVisionAnalyzeBytes caps the image handed to the vision model. It matches
// the agent-side auxiliary limit so a path is never accepted here and refused
// one layer down.
const maxVisionAnalyzeBytes = 16 << 20

// VisionDescribeFunc runs one auxiliary vision call against an image source.
// The app wires it to AgentRuntime.DescribeImage, so this tool does not import
// the agent package.
type VisionDescribeFunc func(ctx context.Context, source, prompt string) (string, error)

const visionAnalyzeDefaultPrompt = "Describe everything visible in this image in thorough detail. " +
	"Include any text, code, UI, data, objects, people, layout, colors, " +
	"and any other notable visual information."

// resolveVisionImageSource accepts a data URI, a workspace-relative or
// absolute local path, and an http(s) URL. Local paths are confined to the
// workspace; URLs go through the SSRF-checked client.
// [resolveVisionImageSource] Tác dụng: Phân giải và đối chiếu năng lực xử lý ảnh (Vision) hình ảnh source | Gọi tới: url.Parse, fetchVisionImage, filepath.IsAbs, filepath.FromSlash, filepath.EvalSymlinks, filepath.Rel, os.Stat, IsRegular, info.Size, os.ReadFile, EncodeToString.
func resolveVisionImageSource(ctx context.Context, workspaceRoot, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("image_url is required")
	}
	if strings.HasPrefix(raw, "data:") {
		if !strings.HasPrefix(raw, "data:image/") {
			return "", fmt.Errorf("image_url data URI must be an image type")
		}
		if len(raw) > maxVisionAnalyzeBytes {
			return "", fmt.Errorf("image payload exceeds the %d MiB limit", maxVisionAnalyzeBytes>>20)
		}
		return raw, nil
	}
	if parsed, err := url.Parse(raw); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
		return fetchVisionImage(ctx, raw)
	}
	path := strings.TrimPrefix(strings.TrimPrefix(raw, "file://"), "file:")
	if !filepath.IsAbs(path) {
		if strings.TrimSpace(workspaceRoot) == "" {
			return "", fmt.Errorf("relative image path needs a workspace")
		}
		path = filepath.Join(workspaceRoot, filepath.FromSlash(path))
	}
	root, err := filepath.EvalSymlinks(workspaceRoot)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("image path is not readable: %w", err)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("image path resolves outside the workspace")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxVisionAnalyzeBytes {
		return "", fmt.Errorf("image file is not a readable regular file under the size limit")
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", fmt.Errorf("read image: %w", err)
	}
	mimeType := strings.TrimPrefix(strings.ToLower(filepath.Ext(resolved)), ".")
	switch mimeType {
	case "png", "gif", "webp", "jpg", "jpeg":
	default:
		mimeType = "jpeg"
	}
	return "data:image/" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// fetchVisionImage downloads an http(s) image through the SSRF-checked client
// and returns it as a data URI, so the vision model never dials the URL.
// [fetchVisionImage] Tác dụng: Tải dữ liệu từ nguồn năng lực xử lý ảnh (Vision) hình ảnh | Gọi tới: http.NewRequestWithContext, Do, safeWebClient, Close, io.ReadAll, http.DetectContentType, EncodeToString.
func fetchVisionImage(ctx context.Context, raw string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}
	response, err := safeWebClient(30 * time.Second).Do(request)
	if err != nil {
		return "", fmt.Errorf("download image: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf("image download returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxVisionAnalyzeBytes+1))
	if err != nil {
		return "", fmt.Errorf("read image download: %w", err)
	}
	if len(data) == 0 || len(data) > maxVisionAnalyzeBytes {
		return "", fmt.Errorf("downloaded image is empty or exceeds the %d MiB limit", maxVisionAnalyzeBytes>>20)
	}
	mimeType := strings.TrimSpace(strings.SplitN(response.Header.Get("Content-Type"), ";", 2)[0])
	if !strings.HasPrefix(mimeType, "image/") {
		mimeType = http.DetectContentType(data)
	}
	if !strings.HasPrefix(mimeType, "image/") {
		return "", fmt.Errorf("downloaded content is not an image")
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// RegisterVisionAnalyzeTool exposes vision_analyze to the agent. When describe
// is nil the tool is not registered at all: a tool that cannot answer is worse
// than an absent one, because the model would keep calling it.
// [RegisterVisionAnalyzeTool] Tác dụng: Đăng ký năng lực / công cụ năng lực xử lý ảnh (Vision) analyze công cụ (Tool Call) | Gọi tới: m.Register, resolveVisionImageSource, describe.
func RegisterVisionAnalyzeTool(m *capabilities.Manager, workspaceRoot string, describe VisionDescribeFunc) {
	if m == nil || describe == nil {
		return
	}
	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "vision_analyze", Category: "vision",
		Description: "Describe an image the main model cannot see: local path (workspace-relative or absolute), http(s) URL, or data URI. Returns a detailed description produced by the configured vision model. Use it to look closer at an attached image or to inspect an image produced by a tool.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"image_url":   map[string]any{"type": "string", "description": "Image source: path, http(s) URL, or data URI"},
			"user_prompt": map[string]any{"type": "string", "description": "What to ask about the image"},
			"question":    map[string]any{"type": "string", "description": "Alias for user_prompt"},
		}, "required": []string{"image_url"}},
	}, Handler: func(ctx context.Context, args map[string]any) (string, error) {
		prompt, _ := args["user_prompt"].(string)
		if strings.TrimSpace(prompt) == "" {
			prompt, _ = args["question"].(string)
		}
		if strings.TrimSpace(prompt) == "" {
			prompt = visionAnalyzeDefaultPrompt
		}
		source, _ := args["image_url"].(string)
		resolved, err := resolveVisionImageSource(ctx, workspaceRoot, source)
		if err != nil {
			return "", err
		}
		analysis, err := describe(ctx, resolved, strings.TrimSpace(prompt))
		if err != nil {
			return "", fmt.Errorf("vision analysis failed: %w", err)
		}
		if strings.TrimSpace(analysis) == "" {
			return "", fmt.Errorf("vision model returned an empty description")
		}
		return analysis, nil
	}})
}

// --- url_policy.go ---
var nonPublicRanges = func() []*net.IPNet {
	var ranges []*net.IPNet
	for _, cidr := range []string{"192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32"} {
		_, network, err := net.ParseCIDR(cidr)
		if err == nil {
			ranges = append(ranges, network)
		}
	}
	return ranges
}()

// [validatePublicURL] Tác dụng: Xác thực dữ liệu public url | Gọi tới: url.Parse, u.Hostname, LookupIPAddr, isPublicIP.
func validatePublicURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("only public http/https URLs are allowed")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("local network URLs are blocked")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("could not resolve the URL host")
	}
	for _, resolved := range ips {
		if !isPublicIP(resolved.IP) {
			return fmt.Errorf("URLs resolving to private or reserved network addresses are blocked")
		}
	}
	return nil
}

// validateBrowserURL is intentionally permissive for the interactive browser
// tool. The user explicitly opted into controlling Chrome, so Chrome decides
// whether the target is reachable instead of the HTTP SSRF policy below.
// [validateBrowserURL] Tác dụng: Xác thực dữ liệu trình duyệt tự động url | Gọi tới: url.Parse, u.Hostname.
func validateBrowserURL(_ context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("only http/https URLs are allowed")
	}
	return nil
}

// [isPublicIP] Tác dụng: Kiểm tra điều kiện public ip | Gọi tới: ip.IsGlobalUnicast, ip.IsPrivate, ip.IsLoopback, ip.IsLinkLocalUnicast, ip.IsLinkLocalMulticast, ip.IsMulticast, ip.IsUnspecified, ip.To4.
func isPublicIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if ipv4 := ip.To4(); ipv4 != nil && ipv4[0] == 100 && ipv4[1] >= 64 && ipv4[1] <= 127 {
		return false // Carrier-grade NAT is not a public destination.
	}
	for _, network := range nonPublicRanges {
		if network.Contains(ip) {
			return false
		}
	}
	return true
}

// [safePublicDialContext] Tác dụng: Xử lý nghiệp vụ safe public dial ngữ cảnh hội thoại | Gọi tới: net.SplitHostPort, LookupIPAddr, isPublicIP, dialer.DialContext, net.JoinHostPort.
func safePublicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, resolved := range ips {
		if !isPublicIP(resolved.IP) {
			return nil, fmt.Errorf("connection to a private or reserved network address is blocked")
		}
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(resolved.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("URL host did not resolve to a public IP address")
	}
	return nil, lastErr
}

// safeLocalDialContext is used by development tooling that must reach a local
// Vite/Wails server. It permits loopback only for localhost names and keeps
// the public URL policy for every other host, including private LAN ranges.
// [safeLocalDialContext] Tác dụng: Xử lý nghiệp vụ safe local dial ngữ cảnh hội thoại | Gọi tới: net.SplitHostPort, net.ParseIP, ip.IsLoopback, LookupIPAddr, IsLoopback, isPublicIP, dialer.DialContext.
func safeLocalDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	loopbackName := host == "localhost" || strings.HasSuffix(host, ".localhost")
	if ip := net.ParseIP(host); ip != nil {
		loopbackName = ip.IsLoopback()
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var lastErr error
	for _, resolved := range ips {
		allowed := resolved.IP.IsLoopback()
		if !loopbackName {
			allowed = isPublicIP(resolved.IP)
		}
		if !allowed {
			return nil, fmt.Errorf("connection to a private or reserved network address is blocked")
		}
		conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(resolved.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("URL host did not resolve to an allowed IP address")
	}
	return nil, lastErr
}

// [safeWebClient] Tác dụng: Xử lý nghiệp vụ safe web client | Gọi tới: validatePublicURL, req.Context, String.
func safeWebClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: safePublicDialContext,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			return validatePublicURL(req.Context(), req.URL.String())
		},
	}
}

// [safeLocalWebClient] Tác dụng: Xử lý nghiệp vụ safe local web client | Gọi tới: validatePublicURL, req.Context, String.
func safeLocalWebClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{DialContext: safeLocalDialContext},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			// Keep the HTTP tool's redirect policy separate from unrestricted Chrome.
			return validatePublicURL(req.Context(), req.URL.String())
		},
	}
}
