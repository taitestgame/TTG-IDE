// Command harness-probe checks native tool continuity against the authorized free route.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	_ "modernc.org/sqlite"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	h "ttgide/internal/nextharness"
)

const model = "deepseek/deepseek-v4.1-flash-1017-free"
const base = "https://api.tokenrouter.com/v1"

type adapter struct {
	key      string
	requests int
}

func (a *adapter) Complete(ctx context.Context, m, t []h.Message) (h.Message, string, error) {
	if a.requests > 0 {
		select {
		case <-time.After(10 * time.Second):
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	a.requests++
	b, err := json.Marshal(map[string]any{"model": model, "messages": m, "tools": t, "max_tokens": 1024})
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, "", fmt.Errorf("provider HTTP %d", resp.StatusCode)
	}
	var out struct {
		Model   string
		Choices []struct {
			Message h.Message
			Reason  string `json:"finish_reason"`
		}
		Usage json.RawMessage
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if err != nil || (out.Model != model && out.Model != "deepseek-v4.1-flash") || len(out.Choices) != 1 {
		return nil, "", fmt.Errorf("provider response: model=%q choices=%d decode=%v", out.Model, len(out.Choices), err)
	}
	fmt.Println("request", a.requests, "usage", string(out.Usage))
	return out.Choices[0].Message, out.Choices[0].Reason, nil
}

type fixture struct {
	code  string
	calls int
}

func (*fixture) Definitions() []h.Message {
	return []h.Message{h.Message(`{"type":"function","function":{"name":"read_label","description":"Read the label on the test parcel.","parameters":{"type":"object","properties":{},"additionalProperties":false}}}`)}
}
func (f *fixture) Execute(ctx context.Context, s string, c h.Call) (string, error) {
	var args map[string]any
	if c.Function.Name != "read_label" || json.Unmarshal([]byte(c.Function.Arguments), &args) != nil || args == nil || len(args) != 0 {
		return "", errors.New("invalid fixture call")
	}
	f.calls++
	return f.code, nil
}
func run() error {
	raw, err := os.ReadFile(filepath.Join(os.Getenv("APPDATA"), "TaitestgameIDE", "models.json"))
	if err != nil {
		return err
	}
	var cfg []struct{ Model, BaseURL, APIKey string }
	if err = json.Unmarshal(bytes.TrimPrefix(raw, []byte{239, 187, 191}), &cfg); err != nil {
		return err
	}
	a := new(adapter)
	for _, m := range cfg {
		if m.Model == model && m.BaseURL == base {
			a.key = m.APIKey
			break
		}
	}
	if a.key == "" {
		return errors.New("free route credential missing")
	}
	var seed [16]byte
	if _, err = rand.Read(seed[:]); err != nil {
		return err
	}
	f := fixture{code: hex.EncodeToString(seed[:])}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	core, err := h.Open(ctx, db)
	if err != nil {
		return err
	}
	registry, failed := h.Activate(ctx, func(ctx context.Context, session string, c h.Call) error {
		if session != "probe" || c.Function.Name != "read_label" {
			return errors.New("permission denied")
		}
		return ctx.Err()
	}, []h.Plugin{{Name: "parcel", Start: func(context.Context) ([]h.Tool, func(), error) {
		return []h.Tool{{Definition: f.Definitions()[0], Run: f.Execute}}, nil, nil
	}}})
	defer registry.Close()
	if len(failed) > 0 {
		return errors.New("fixture plugin failed")
	}
	answer, err := core.Turn(ctx, "probe", "Read the test parcel label and return its exact contents alone.", a, registry, 3)
	if err != nil {
		return err
	}
	if strings.TrimSpace(answer) != f.code || f.calls != 1 {
		return errors.New("parcel label check failed")
	}
	fmt.Println("VERIFIED random parcel label, one tool execution")
	return nil
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
