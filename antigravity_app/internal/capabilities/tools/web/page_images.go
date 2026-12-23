package web

import (
	"fmt"
	xhtml "golang.org/x/net/html"
	"io"
	"net/url"
	"strings"
)

// These are references published by the page, not verified venue photos.
// No image is fetched and no generated image is substituted for a real photo.
func pageImageURLs(pageURL, body string) []string {
	base, err := url.Parse(pageURL)
	if err != nil || base.Host == "" {
		return nil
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
		value := previewURL(base, attrs["content"], true)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		refs = append(refs, value)
	}
	return refs
}

func pageImageReferences(pageURL string, refs []string) string {
	if len(refs) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nPage-published image references (association with the requested dish/place is NOT verified; source: %s):\n%s", pageURL, strings.Join(refs, "\n"))
}
