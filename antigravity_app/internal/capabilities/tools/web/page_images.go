package web

import (
	"fmt"
	xhtml "golang.org/x/net/html"
	"io"
	"net"
	"net/url"
	"strings"
)

// These are references published by the page, not verified venue photos.
// No image is fetched and no generated image is substituted for a real photo.
func pageImageReferences(pageURL, body string) string {
	base, err := url.Parse(pageURL)
	if err != nil {
		return ""
	}
	z := xhtml.NewTokenizer(io.LimitReader(strings.NewReader(body), 2<<20))
	seen := map[string]bool{}
	var refs []string
	for len(refs) < 3 {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			break
		}
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			continue
		}
		tag := z.Token()
		if tag.Data != "meta" {
			continue
		}
		attrs := map[string]string{}
		for _, a := range tag.Attr {
			attrs[strings.ToLower(a.Key)] = a.Val
		}
		key := strings.ToLower(attrs["property"])
		if key == "" {
			key = strings.ToLower(attrs["name"])
		}
		if key != "og:image" && key != "twitter:image" {
			continue
		}
		raw := attrs["content"]
		if len(raw) > 2048 {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || raw == "" {
			continue
		}
		u = base.ResolveReference(u)
		host := strings.ToLower(u.Hostname())
		ip := net.ParseIP(host)
		if u.Scheme != "https" || u.User != nil || host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast())) {
			continue
		}
		value := u.String()
		if seen[value] {
			continue
		}
		seen[value] = true
		refs = append(refs, value)
	}
	if len(refs) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nPage-published image references (association with the requested dish/place is NOT verified; source: %s):\n%s", pageURL, strings.Join(refs, "\n"))
}
