package capabilities

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const browserObservationLimit = 12000

// Compatibility for text projections sent as evaluate by older model sessions.
// Only the numeric limit is retained. The original script is never executed
// on the read-only route.
var (
	browserTextProjection = regexp.MustCompile(`^document\.body\.innerText\.replace\(/\\n\{2,\}/g,'\\n'\)\.slice\(0,([0-9]{1,5})\)$`)
	browserPageProjection = regexp.MustCompile(`^\(function\(\)\{var t=document\.body\?document\.body\.innerText:'';return JSON\.stringify\(\{url:location\.href,title:document\.title,len:t\.length,text:t\.replace\(/\\s\+\\n/g,'\\n'\)\.slice\(0,([0-9]{1,5})\)\}\)\}\)\(\)$`)
)

// BrowserObservationScript supplies host-owned code for an isolated page read.
// An empty result keeps the call on the ordinary browser action path.
func BrowserObservationScript(action, expression string) string {
	const pageText = `const text = document.body ? document.body.innerText : "";`
	switch action {
	case "snapshot":
		return fmt.Sprintf(`(() => { %s return JSON.stringify({title: document.title, url: location.href, text: text.slice(0, %d)}); })()`, pageText, browserObservationLimit)
	case "get_text":
		return fmt.Sprintf(`(() => { %s return text.slice(0, %d); })()`, pageText, browserObservationLimit)
	case "evaluate":
		expression = strings.TrimSpace(expression)
		if match := browserTextProjection.FindStringSubmatch(expression); match != nil {
			limit, _ := strconv.Atoi(match[1])
			return fmt.Sprintf(`(() => { %s return text.replace(/\n{2,}/g, "\n").slice(0, %d); })()`, pageText, min(limit, browserObservationLimit))
		}
		if match := browserPageProjection.FindStringSubmatch(expression); match != nil {
			limit, _ := strconv.Atoi(match[1])
			return fmt.Sprintf(`(() => { %s return JSON.stringify({url: location.href, title: document.title, len: text.length, text: text.replace(/\s+\n/g, "\n").slice(0, %d)}); })()`, pageText, min(limit, browserObservationLimit))
		}
	}
	return ""
}
