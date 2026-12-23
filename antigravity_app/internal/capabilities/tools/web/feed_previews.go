package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"
)

// SourcePreview pairs an image published by a source with that source's
// document. It does not claim that the model generated or verified the image.
type SourcePreview struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	ImageURL    string `json:"imageUrl,omitempty"`
	PublishedAt string `json:"publishedAt,omitempty"`
}

type feedLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}

type feedImage struct {
	URL  string `xml:"url,attr"`
	Type string `xml:"type,attr"`
}

type feedEntry struct {
	Title       string      `xml:"title"`
	Links       []feedLink  `xml:"link"`
	Published   string      `xml:"pubDate"`
	Updated     string      `xml:"updated"`
	Description string      `xml:"description"`
	Summary     string      `xml:"summary"`
	Thumbnails  []feedImage `xml:"thumbnail"`
	Media       []feedImage `xml:"content"`
	Enclosures  []feedImage `xml:"enclosure"`
}

func previewURL(base *url.URL, raw string, image bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "[]\r\n\t") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u = base.ResolveReference(u)
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if u.User != nil || host == "" || (u.Scheme != "https" && (image || u.Scheme != "http")) ||
		host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && !isPublicIP(ip) {
		return ""
	}
	return u.String()
}

func (entry feedEntry) preview(base *url.URL) SourcePreview {
	p := SourcePreview{
		Title:       truncateUTF8BytesWeb(strings.Join(strings.Fields(entry.Title), " "), 250),
		PublishedAt: truncateUTF8BytesWeb(strings.TrimSpace(entry.Published), 80),
	}
	if p.PublishedAt == "" {
		p.PublishedAt = truncateUTF8BytesWeb(strings.TrimSpace(entry.Updated), 80)
	}
	for _, link := range entry.Links {
		if p.URL == "" && (link.Rel == "" || link.Rel == "alternate") {
			p.URL = previewURL(base, link.Href, false)
			if p.URL == "" {
				p.URL = previewURL(base, link.Text, false)
			}
		}
		if p.ImageURL == "" && link.Rel == "enclosure" && strings.HasPrefix(link.Type, "image/") {
			p.ImageURL = previewURL(base, link.Href, true)
		}
	}
	for _, image := range entry.Thumbnails {
		if p.ImageURL == "" {
			p.ImageURL = previewURL(base, image.URL, true)
		}
	}
	for _, image := range append(entry.Enclosures, entry.Media...) {
		if p.ImageURL == "" && strings.HasPrefix(image.Type, "image/") {
			p.ImageURL = previewURL(base, image.URL, true)
		}
	}
	if p.ImageURL == "" {
		z := xhtml.NewTokenizer(strings.NewReader(entry.Description + entry.Summary))
		for tt := z.Next(); tt != xhtml.ErrorToken && p.ImageURL == ""; tt = z.Next() {
			if tt == xhtml.StartTagToken || tt == xhtml.SelfClosingTagToken {
				tag := z.Token()
				if tag.Data == "img" {
					for _, attr := range tag.Attr {
						if attr.Key == "src" {
							p.ImageURL = previewURL(base, attr.Val, true)
							break
						}
					}
				}
			}
		}
	}
	return p
}

// feedPreviews retains complete entries even when an older receipt contains a
// clipped feed. Channel logos and unfinished entries never become thumbnails.
func feedPreviews(baseURL, body string) []SourcePreview {
	base, err := url.Parse(baseURL)
	if err != nil || base.Host == "" {
		return nil
	}
	body = strings.TrimSpace(body)
	decoder := xml.NewDecoder(io.LimitReader(strings.NewReader(body), 2<<20))
	var entries []SourcePreview
	for len(entries) < 100 {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		start, ok := token.(xml.StartElement)
		if !ok || (start.Name.Local != "item" && start.Name.Local != "entry") {
			continue
		}
		var entry feedEntry
		if decoder.DecodeElement(&entry, &start) != nil {
			break
		}
		if p := entry.preview(base); p.URL != "" && p.Title != "" {
			entries = append(entries, p)
		}
	}
	return entries
}

func compactFeed(entries []SourcePreview) string {
	var out strings.Builder
	for i, entry := range entries {
		fmt.Fprintf(&out, "%d. %s\n   Article: %s\n", i+1, entry.Title, entry.URL)
		if entry.PublishedAt != "" {
			fmt.Fprintf(&out, "   Published: %s\n", entry.PublishedAt)
		}
		if entry.ImageURL != "" {
			fmt.Fprintf(&out, "   Source image: %s\n", entry.ImageURL)
		}
	}
	return out.String()
}

func FetchSourcePreviews(result string) []SourcePreview {
	result = strings.ReplaceAll(result, "\r\n", "\n")
	const open = "<fetch_web_metadata_json>\n"
	const close = "\n</fetch_web_metadata_json>\n"
	_, rest, ok := strings.Cut(result, open)
	if !ok {
		return nil
	}
	raw, body, ok := strings.Cut(rest, close)
	if !ok {
		return nil
	}
	var meta FetchWebMetadata
	if json.Unmarshal([]byte(raw), &meta) != nil || meta.StatusCode < 200 || meta.StatusCode >= 300 {
		return nil
	}
	if len(meta.SourcePreviews) > 0 {
		return meta.SourcePreviews
	}
	if isFeedResponse(meta.ContentType, body) {
		return feedPreviews(meta.FinalURL, body)
	}
	return nil
}

func isFeedResponse(contentType, body string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "rss+xml") || strings.Contains(ct, "atom+xml") {
		return true
	}
	head := strings.ToLower(body[:min(768, len(body))])
	if strings.Contains(ct, "xml") || strings.Contains(ct, "text/plain") || strings.HasPrefix(strings.TrimSpace(head), "<?xml") {
		return strings.Contains(head, "<rss") || strings.Contains(head, "<feed")
	}
	return false
}

func sourceImageMIME(content []byte) string {
	switch mime := http.DetectContentType(content); mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return mime
	default:
		return ""
	}
}

// ReadPublicSourceImage reuses the web fetcher's public-only network transport.
// The desktop requests the bytes from an authorized receipt, not arbitrary markup.
func ReadPublicSourceImage(ctx context.Context, source string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if previewURL(&url.URL{}, source, true) == "" {
		return "", fmt.Errorf("liên kết ảnh nguồn không hợp lệ")
	}
	if err := validatePublicURL(ctx, source); err != nil {
		return "", err
	}
	client := safeWebClient(7 * time.Second)
	defer client.CloseIdleConnections()
	redirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("chuyển hướng ảnh phải dùng HTTPS")
		}
		return redirect(req, via)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "image/png,image/jpeg,image/webp,image/gif")
	req.Header.Set("User-Agent", "TTG-IDE-Assistant/1.0")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("nguồn ảnh trả HTTP %d", res.StatusCode)
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return "", err
	}
	if len(data) > limit {
		return "", fmt.Errorf("ảnh nguồn vượt giới hạn xem trước")
	}
	mime := sourceImageMIME(data)
	if mime == "" {
		return "", fmt.Errorf("nguồn không trả PNG, JPEG, WebP hoặc GIF")
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}
