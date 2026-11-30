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
	"strings"
	"time"
	"ttgide/internal/capabilities"
)

// --- web_tools.go ---
// RegisterWebTools dieu phoi dang ky toan bo 2 cong cu Web:
// 1. fetch_web_request.go -> fetch_web_request (HTTP request nhanh, nhe)
// 2. fetch_web_browser.go -> fetch_web_browser (Headless Chrome/Edge chay JS)
// [RegisterWebTools] Tác dụng: Đăng ký năng lực / công cụ web danh sách công cụ (Tools) | Gọi tới: RegisterHTTPRequestTool, RegisterBrowserTool, RegisterBrowserControlTool, RegisterGenerateImageTool, RegisterSearchWebTool, m.RegisterAlias.
func RegisterWebTools(m *capabilities.Manager, workspaceRoot string, controllers ...*ChromeController) {
	RegisterHTTPRequestTool(m)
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

// --- fetch_web_request.go ---
// RegisterHTTPRequestTool đăng ký công cụ cào web / tải nội dung thông qua HTTP Request thông thường (nhanh, nhẹ)
// [RegisterHTTPRequestTool] Tác dụng: Đăng ký năng lực / công cụ http request công cụ (Tool Call) | Gọi tới: m.Register, validateBrowserURL, safeLocalWebClient, http.NewRequestWithContext, Set, client.Do, Close, io.ReadAll, stripHTML.
func RegisterHTTPRequestTool(m *capabilities.Manager) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "fetch_web_request",
			Description:  "Fetch and extract text/markdown content from a URL via fast HTTP request. Suggests switching to fetch_web_browser if blocked.",
			Category:     "web",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":     map[string]any{"type": "string", "minLength": 1, "description": "Target URL to fetch (must start with http:// or https://)"},
					"timeout": map[string]any{"type": "integer", "minimum": 1, "description": "Maximum request timeout in seconds (optional, default: 15)"},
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

			client := safeLocalWebClient(time.Duration(timeoutSec) * time.Second)

			req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
			if err != nil {
				return "", fmt.Errorf("failed to create HTTP request: %w", err)
			}

			req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
			req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
			req.Header.Set("Accept-Language", "en-US,en;q=0.9")

			resp, err := client.Do(req)
			if err != nil {
				return "", fmt.Errorf("connection error sending request to %s: %w", rawURL, err)
			}
			defer resp.Body.Close()

			bodyBytes, err := io.ReadAll(resp.Body)
			if err != nil {
				return "", fmt.Errorf("failed to read response data: %w", err)
			}
			bodyStr := string(bodyBytes)

			// 1. Check HTTP response status
			if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
				return "", fmt.Errorf("REQUEST_BLOCKED (Status %d): Website blocks raw HTTP requests. Use tool 'fetch_web_browser' instead", resp.StatusCode)
			}

			// 2. Check JavaScript required or anti-bot shield
			lowerBody := strings.ToLower(bodyStr)
			isAntiBot := strings.Contains(lowerBody, "cloudflare") ||
				strings.Contains(lowerBody, "checking your browser") ||
				strings.Contains(lowerBody, "enable javascript to run this app") ||
				strings.Contains(lowerBody, "please enable javascript") ||
				strings.Contains(lowerBody, "just a moment...") ||
				strings.Contains(lowerBody, "captcha")

			if isAntiBot {
				return "", fmt.Errorf("REQUEST_BLOCKED: Website requires JavaScript execution or triggered anti-bot protection. Use tool 'fetch_web_browser' instead")
			}

			cleanText := stripHTML(bodyStr)
			if len(cleanText) > 10000 {
				cleanText = cleanText[:10000] + "\n\n...[Content truncated to optimize token budget]..."
			}

			return fmt.Sprintf("=== HTTP FETCH: %s ===\n%s", rawURL, cleanText)+pageImageReferences(resp.Request.URL.String(),bodyStr), nil
		},
	})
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
			Description:  "Launch a headless browser (Chrome/Edge) to load and render web pages with full JavaScript execution, SPA hydration, and anti-bot/Cloudflare handling.",
			Category:     "web",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":             map[string]any{"type": "string", "minLength": 1, "description": "Target URL to navigate to (must start with http:// or https://)"},
					"wait_seconds":    map[string]any{"type": "integer", "minimum": 1, "description": "Seconds to wait for JavaScript execution and DOM rendering (optional, default: 5)"},
					"take_screenshot": map[string]any{"type": "boolean", "description": "Whether to take a page screenshot and save to the workspace (optional)"},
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
				cleanText = cleanText[:12000] + "\n\n...[DOM text content truncated]..."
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
		candidates := []string{
			// Prefer Chrome for browser control; Edge remains a supported fallback.
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			os.Getenv("LOCALAPPDATA") + `\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
			os.Getenv("LOCALAPPDATA") + `\Microsoft\Edge\Application\msedge.exe`,
		}
		for _, path := range candidates {
			if _, err := os.Stat(path); err == nil {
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

// RegisterSearchWebTool đăng ký công cụ tìm kiếm trên Internet (Google/DuckDuckGo Engine)
// [RegisterSearchWebTool] Tác dụng: Đăng ký năng lực / công cụ search web công cụ (Tool Call) | Gọi tới: m.Register, m.Execute, executeWebSearch, sb.WriteString, sb.String.
func RegisterSearchWebTool(m *capabilities.Manager) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "search_web",
			Description: "Search the web for technical documentation, libraries, source code, and solutions. Returns titles, URLs, and snippets.",
			Category:    "web",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":       map[string]any{"type": "string", "minLength": 1, "description": "Search query or keywords"},
					"num_results": map[string]any{"type": "integer", "minimum": 1, "maximum": 10, "description": "Number of results to return (optional, default: 5, max: 10)"},
				},
				"required": []string{"query"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			query, _ := args["query"].(string)
			if query == "" {
				// Fallback nếu model dùng tham số 'q' hoặc 'search' hoặc 'url'
				if q, ok := args["q"].(string); ok && q != "" {
					query = q
				} else if s, ok := args["search"].(string); ok && s != "" {
					query = s
				} else if u, ok := args["url"].(string); ok && u != "" {
					// Nếu truyền nhầm URL, điều hướng sang fetch_web_request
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
			}
			if numResults > 10 {
				numResults = 10
			}

			results, err := executeWebSearch(ctx, query, numResults)
			if err != nil {
				return "", fmt.Errorf("web search error: %w", err)
			}

			if len(results) == 0 {
				return fmt.Sprintf("No relevant search results found for: %q. Try refining the query.", query), nil
			}

			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("### Search Results for: %q\n\n", query))
			for i, r := range results {
				sb.WriteString(fmt.Sprintf("%d. **[%s](%s)**\n", i+1, r.Title, r.URL))
				if r.Snippet != "" {
					sb.WriteString(fmt.Sprintf("   > %s\n\n", r.Snippet))
				} else {
					sb.WriteString("\n")
				}
			}

			return sb.String(), nil
		},
	})
}

// [SearchResultItem] Cấu trúc dữ liệu (struct) biểu diễn search result item (internal/capabilities/tools/web/web_tools.go).
type SearchResultItem struct {
	Title   string
	URL     string
	Snippet string
}

// [executeWebSearch] Tác dụng: Thực thi tác vụ web search | Gọi tới: url.QueryEscape, http.NewRequestWithContext, Set, client.Do, io.ReadAll, Close, reSnippet.FindAllStringSubmatch, reResultLink.FindAllStringSubmatch, html.UnescapeString, extractDuckDuckGoTargetURL, url.Parse, searchGoogleNewsRSS.
func executeWebSearch(ctx context.Context, query string, maxResults int) ([]SearchResultItem, error) {
	client := &http.Client{
		Timeout: 15 * time.Second,
	}

	var items []SearchResultItem
	seen := make(map[string]bool)

	searchURL := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	if req, err := http.NewRequestWithContext(ctx, "GET", searchURL, nil); err == nil {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "vi-VN,vi;q=0.9,en-US;q=0.8,en;q=0.7")

		if resp, err := client.Do(req); err == nil {
			bodyBytes, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			htmlContent := string(bodyBytes)

			snippetMatches := reSnippet.FindAllStringSubmatch(htmlContent, maxResults*2)
			linkMatches := reResultLink.FindAllStringSubmatch(htmlContent, maxResults*2)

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

				if targetURL == "" || strings.Contains(targetURL, "duckduckgo.com/y.js") || strings.Contains(targetURL, "bing.com/aclick") || seen[targetURL] {
					continue
				}
				seen[targetURL] = true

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

				items = append(items, SearchResultItem{
					Title:   title,
					URL:     targetURL,
					Snippet: cleanSnippet,
				})
				if len(items) >= maxResults {
					break
				}
			}
		}
	}

	if len(items) < maxResults {
		for _, rssItem := range searchGoogleNewsRSS(ctx, client, query, maxResults-len(items)) {
			if !seen[rssItem.URL] {
				seen[rssItem.URL] = true
				items = append(items, rssItem)
				if len(items) >= maxResults {
					break
				}
			}
		}
	}

	return items, nil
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
	if maxResults <= 0 {
		return nil
	}
	endpoints := []string{
		"https://news.google.com/rss/search?q=" + url.QueryEscape(query) + "&hl=vi&gl=VN&ceid=VN:vi",
		"https://news.google.com/rss/search?q=" + url.QueryEscape(query) + "&hl=en-US&gl=US&ceid=US:en",
	}
	var out []SearchResultItem
	seen := make(map[string]bool)
	for _, ep := range endpoints {
		req, err := http.NewRequestWithContext(ctx, "GET", ep, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36")
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			continue
		}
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
			var snippetParts []string
			if sourceName != "" {
				if sourceURL != "" {
					snippetParts = append(snippetParts, fmt.Sprintf("Nguồn: %s (%s)", sourceName, sourceURL))
				} else {
					snippetParts = append(snippetParts, fmt.Sprintf("Nguồn: %s", sourceName))
				}
			}
			if pubDate != "" {
				snippetParts = append(snippetParts, fmt.Sprintf("Thời gian: %s", pubDate))
			}
			if desc != "" && desc != title {
				snippetParts = append(snippetParts, desc)
			}
			out = append(out, SearchResultItem{
				Title:   title,
				URL:     targetURL,
				Snippet: strings.Join(snippetParts, " | "),
			})
			if len(out) >= maxResults {
				return out
			}
		}
	}
	return out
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
