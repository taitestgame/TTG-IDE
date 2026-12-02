package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const maxDiagnosticBodyBytes = 256 * 1024

// BuildRevision may be supplied by the release linker when Wails disables
// Go's automatic VCS stamping.
var BuildRevision string

func diagnosticBuildRevision() string {
	if BuildRevision != "" {
		return BuildRevision
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "unstamped"
}

func appendForensicDiagnostic(workspace, session, event string, data any) {
	if currentWireLogMode() != WireLogModeDiagnostic || strings.TrimSpace(workspace) == "" {
		return
	}
	entry, err := json.Marshal(map[string]any{
		"timestamp": time.Now().UTC(), "session_id": session, "diagnostic_event": event,
		"build_revision": diagnosticBuildRevision(), "data": data,
	})
	if err != nil || len(entry) > 2*maxDiagnosticBodyBytes {
		return
	}
	aiWireLogMu.Lock()
	defer aiWireLogMu.Unlock()
	path := resolvePrimaryWireLogPath(workspace)
	rotateWireLogIfNeeded(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(entry, '\n'))
}

func diagnosticJSON(data []byte, credential string) (any, bool) {
	if len(data) > maxDiagnosticBodyBytes {
		return nil, false
	}
	if !json.Valid(data) {
		return nil, false
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	return redactDiagnosticValue(value, credential), true
}

func redactDiagnosticValue(value any, credential string) any {
	switch node := value.(type) {
	case map[string]any:
		for key, item := range node {
			k := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(key))
			switch k {
			case "authorization", "proxyauthorization", "cookie", "setcookie", "apikey", "xgoogapikey", "xapikey",
				"password", "secret", "accesstoken", "refreshtoken", "credentials",
				"thoughtsignature", "thought", "thinking", "reasoning", "reasoningcontent", "inlinedata", "imagedata", "imageurl":
				node[key] = "[REDACTED]"
			default:
				if node["type"] == "input_image" && key == "url" {
					node[key] = "[REDACTED]"
				} else {
					node[key] = redactDiagnosticValue(item, credential)
				}
			}
		}
	case []any:
		for i := range node {
			node[i] = redactDiagnosticValue(node[i], credential)
		}
	case string:
		if credential != "" {
			node = strings.ReplaceAll(node, credential, "[REDACTED_CREDENTIAL]")
		}
		return redactWireSecrets(node)
	}
	return value
}

type diagnosticResponseBody struct {
	mu       sync.Mutex
	data     []byte
	tooLarge bool
}

func (d *diagnosticResponseBody) record(p []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tooLarge {
		return
	}
	if len(d.data)+len(p) > maxDiagnosticBodyBytes {
		d.data = nil
		d.tooLarge = true
		return
	}
	d.data = append(d.data, p...)
}

func (d *diagnosticResponseBody) snapshot(credential string) any {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tooLarge {
		return "[OMITTED: body exceeds capture limit]"
	}
	if body, ok := diagnosticJSON(d.data, credential); ok {
		return body
	}
	var events []any
	for _, line := range bytes.Split(d.data, []byte("\n")) {
		payload, data := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
		if data {
			if event, ok := diagnosticJSON(bytes.TrimSpace(payload), credential); ok {
				events = append(events, event)
			}
		}
	}
	if len(events) == 0 {
		return "[OMITTED: no structured JSON body or SSE data]"
	}
	return events
}
