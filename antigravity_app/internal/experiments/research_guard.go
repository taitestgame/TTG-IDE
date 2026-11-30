package experiments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"ttgide/internal/capabilities"
)

type researchGuard struct {
	m                              *Manager
	id, stage, candidate, endpoint string
	mu                             sync.Mutex
	pending                        string
	cancel                         context.CancelFunc
}

func (g *researchGuard) BeforeModelHTTP(ctx context.Context, req *http.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if req.Method != "POST" || req.URL.Scheme != "http" || req.URL.Host != g.endpoint || req.URL.Path != "/v1/chat/completions" {
		return fmt.Errorf("RESEARCH_PROVIDER_SCOPE_REJECTED")
	}
	if req.GetBody == nil {
		return fmt.Errorf("research request must be replay-inspectable")
	}
	body, err := req.GetBody()
	if err != nil {
		return err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 2<<20+1))
	if err != nil || len(raw) > 2<<20 {
		return fmt.Errorf("request body budget exceeded")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.m.mu.Lock()
	defer g.m.mu.Unlock()
	e := g.m.experiments[g.id]
	if e == nil || e.Canceled || e.Archived || e.Status == "BLOCKED" || e.Research == nil {
		return fmt.Errorf("research unavailable")
	}
	s := e.Research
	b := s.Budget
	if len(s.Requests) >= b.MaxModelRequests || s.InputBytesReserved+len(raw) > b.MaxInputTokens || s.OutputTokensReserved+4096 > b.MaxOutputTokens || time.Now().After(s.Deadline) {
		s.Error = "RESEARCH_BUDGET_EXHAUSTED"
		_ = g.m.persistLocked(e)
		return fmt.Errorf("RESEARCH_BUDGET_EXHAUSTED")
	}
	// Bytes are reserved as a conservative textual token bound, including schemas
	// and SSE framing. Provider claims are recorded separately, never trusted cost.
	request := ResearchRequest{ID: nonce("request_"), Stage: g.stage, Candidate: g.candidate, Status: "PENDING", InputBytes: len(raw), OutputReservation: 4096, InputDigest: capabilities.ExecutionDigest(string(raw)), SyntheticUsage: true, StartedAt: time.Now().UTC()}
	s.Requests = append(s.Requests, request)
	s.InputBytesReserved += len(raw)
	s.OutputTokensReserved += 4096
	dir := filepath.Join(g.m.root, g.id, "model_requests")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(dir, request.ID+".json"), raw, 0600); err != nil {
		return err
	}
	if err = g.m.persistLocked(e); err != nil {
		s.Requests[len(s.Requests)-1].Status = "REJECTED_BEFORE_DISPATCH"
		s.Requests[len(s.Requests)-1].Error = err.Error()
		e.Status = "BLOCKED"
		s.Status = "BLOCKED"
		s.Error = "MODEL_REQUEST_INTENT_PERSIST_FAILED: " + err.Error()
		g.cancel()
		return err
	}
	g.pending = request.ID
	return nil
}
func (g *researchGuard) ObserveModelHTTP(ctx context.Context, response *http.Response, err error) {
	g.mu.Lock()
	id := g.pending
	g.pending = ""
	g.mu.Unlock()
	if id == "" {
		return
	}
	if err != nil || response == nil {
		g.finish(id, nil, "transport outcome unknown; no automatic replay")
		g.cancel()
		return
	}
	response.Body = &researchResponseBody{ReadCloser: response.Body, guard: g, id: id, max: 4096, status: response.StatusCode}
}
func (g *researchGuard) finish(id string, raw []byte, failure string) {
	g.m.mu.Lock()
	defer g.m.mu.Unlock()
	e := g.m.experiments[g.id]
	if e == nil {
		return
	}
	for i := range e.Research.Requests {
		r := &e.Research.Requests[i]
		if r.ID != id {
			continue
		}
		r.DurationMS = time.Since(r.StartedAt).Milliseconds()
		r.OutputBytes = len(raw)
		r.ResponseDigest = capabilities.ExecutionDigest(string(raw))
		r.Error = failure
		r.Status = "COMPLETED"
		if failure != "" {
			if e.Canceled {
				r.Status = "CANCELED"
			} else {
				r.Status = "UNKNOWN_OUTCOME"
				e.Status = "BLOCKED"
				e.Research.Status = "BLOCKED"
				e.Research.Error = failure
			}
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var frame struct {
				Usage struct {
					Prompt     int `json:"prompt_tokens"`
					Completion int `json:"completion_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame) == nil {
				r.ProviderPromptTokens += frame.Usage.Prompt
				r.ProviderCompletionTokens += frame.Usage.Completion
			}
		}
		if writeErr := os.WriteFile(filepath.Join(g.m.root, g.id, "model_requests", id+".response.log"), raw, 0600); writeErr != nil {
			e.Status = "BLOCKED"
			e.Research.Status = "BLOCKED"
			e.Research.Error = "MODEL_RESPONSE_EVIDENCE_WRITE_FAILED: " + writeErr.Error()
			r.Status = "UNKNOWN_OUTCOME"
			r.Error = e.Research.Error
			g.cancel()
		}
		if persistErr := g.m.persistLocked(e); persistErr != nil {
			e.Status = "BLOCKED"
			e.Research.Status = "BLOCKED"
			e.Research.Error = "MODEL_EVIDENCE_STATE_PERSIST_FAILED: " + persistErr.Error()
			r.Status = "UNKNOWN_OUTCOME"
			r.Error = e.Research.Error
			g.cancel()
		}
		break
	}
}

type researchResponseBody struct {
	io.ReadCloser
	guard       *researchGuard
	id          string
	buffer      bytes.Buffer
	max, status int
	once        sync.Once
	eof         bool
}

func (b *researchResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.buffer.Len()+n > b.max {
		b.once.Do(func() {
			b.guard.finish(b.id, b.buffer.Bytes(), "response exceeded reserved output budget")
			b.guard.cancel()
		})
		return 0, fmt.Errorf("RESEARCH_OUTPUT_BUDGET_EXCEEDED")
	}
	b.buffer.Write(p[:n])
	if err == io.EOF {
		b.eof = true
		b.once.Do(func() {
			failure := ""
			if b.status != 200 {
				failure = fmt.Sprintf("HTTP %d; retries/recovery quarantined", b.status)
			}
			b.guard.finish(b.id, b.buffer.Bytes(), failure)
		})
	}
	return n, err
}
func (b *researchResponseBody) Close() error {
	b.once.Do(func() {
		failure := ""
		if !b.eof && !bytes.Contains(b.buffer.Bytes(), []byte("data: [DONE]")) {
			failure = "response interrupted before complete read; no replay"
		}
		b.guard.finish(b.id, b.buffer.Bytes(), failure)
	})
	return b.ReadCloser.Close()
}
