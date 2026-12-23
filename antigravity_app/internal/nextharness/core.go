// Package nextharness executes native chat turns against an append-only session log.
package nextharness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrSynthesisOnly = errors.New("provider requires a tool-free final request")

var ErrBudget = errors.New("model request budget exhausted")
var ErrFinalToolCall = errors.New("provider requested tools during final synthesis")

type Message = json.RawMessage
type Model interface {
	// Complete returns the provider's assistant message and native finish reason.
	Complete(context.Context, []Message, []Message) (Message, string, error)
}
type Call struct {
	ID           string `json:"id"`
	Type         string `json:"type"`
	ExtraContent any    `json:"extra_content,omitempty"`
	Function     struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Host owns mandatory permission checks, registry bindings and durable operation receipts.
// An error means execution cannot safely continue (including an unknown outcome).
type Host interface {
	Definitions() []Message
	Execute(context.Context, string, Call) (string, error)
}

// Checkpoint supplies the host-owned durable checkpoint boundary after a complete tool batch.
type Checkpoint struct {
	ResumeSeq  int
	AfterBatch func(seq, turn int) error
}
type Core struct {
	db         *sql.DB
	Checkpoint Checkpoint
	Steering   func() []string
}

func Open(ctx context.Context, db *sql.DB) (*Core, error) {
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS next_harness_events (
 session TEXT NOT NULL, seq INTEGER NOT NULL, kind TEXT NOT NULL, payload BLOB NOT NULL,
 PRIMARY KEY(session,seq))`)
	if err != nil {
		return nil, err
	}
	return &Core{db: db}, nil
}
func (c *Core) append(ctx context.Context, s string, seq int, k string, p Message) error {
	_, err := c.db.ExecContext(ctx, "INSERT INTO next_harness_events(session,seq,kind,payload) VALUES(?,?,?,?)", s, seq, k, []byte(p))
	return err
}
func wire(v map[string]string) Message { b, _ := json.Marshal(v); return b }

// Turn reserves a turn with a unique sequence number before contacting a model.
// The host reconciles durable operations independently of the conversation.
func (c *Core) Turn(ctx context.Context, session, input string, model Model, host Host, maxRequests int) (string, error) {
	if session == "" || maxRequests < 1 || model == nil || host == nil {
		return "", errors.New("invalid turn configuration")
	}
	rows, err := c.db.QueryContext(ctx, "SELECT seq,kind,payload FROM next_harness_events WHERE session=? ORDER BY seq", session)
	if err != nil {
		return "", err
	}
	var history []Message
	var batch []Message
	var pending map[string]bool
	var batchCalls []Call
	discardBatch := func() {
		if len(batch) > 0 {
			// Replay only outcomes the host recorded. Placeholders complete the
			// provider's tool-call contract without replaying any operation.
			history = append(history, batch...)
			for _, call := range batchCalls {
				if pending[call.ID] {
					history = append(history, wire(map[string]string{
						"role": "tool", "tool_call_id": call.ID,
						"content": "Host recovery: no recorded result. Outcome is unconfirmed. Do not assume success or repeat a mutation without reconciliation.",
					}))
				}
			}
		}
		batch, pending, batchCalls = nil, nil, nil
	}
	var seq, batchEnd int
	checkpointTail := false
	last := ""
	for rows.Next() {
		var p []byte
		if err = rows.Scan(&seq, &last, &p); err != nil {
			rows.Close()
			return "", err
		}
		switch last {
		case "assistant":
			checkpointTail = false
			discardBatch()
			var message struct {
				Calls []Call `json:"tool_calls"`
			}
			if err = json.Unmarshal(p, &message); err != nil {
				rows.Close()
				return "", err
			}
			batchCalls = message.Calls
			pending = make(map[string]bool, len(batchCalls))
			for _, call := range message.Calls {
				pending[call.ID] = true
			}
			batch = append(batch, p)
		case "tool":
			var result struct {
				ID string `json:"tool_call_id"`
			}
			if json.Unmarshal(p, &result) != nil || !pending[result.ID] {
				checkpointTail = false
				discardBatch()
				continue
			}
			batch = append(batch, p)
			delete(pending, result.ID)
			if len(pending) == 0 {
				history = append(history, batch...)
				batch = nil
				batchEnd = seq
				checkpointTail = true
			}
		case "interrupted":
			discardBatch()
		case "resume":
		default:
			checkpointTail = false
			discardBatch()
			history = append(history, p)
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	if c.Checkpoint.ResumeSeq > 0 {
		// A failed resume can add another resume/interrupted pair while
		// leaving the same durable tool boundary valid. A lone resume
		// marker may belong to a still-running turn.
		if c.Checkpoint.ResumeSeq != batchEnd || !checkpointTail || seq != batchEnd && last != "interrupted" {
			return "", errors.New("stale checkpoint or incomplete tool batch")
		}
	} else {
		discardBatch()
	}
	record := func(writeCtx context.Context, k string, p Message) error {
		if err := c.append(writeCtx, session, seq+1, k, p); err != nil {
			return err
		}
		seq++
		history = append(history, p)
		return nil
	}
	if c.Checkpoint.ResumeSeq > 0 {
		if err = c.append(ctx, session, seq+1, "resume", Message("null")); err != nil {
			return "", err
		}
		seq++
	} else if err = record(ctx, "user", wire(map[string]string{"role": "user", "content": input})); err != nil {
		return "", err
	}

	interrupt := func(cause error) (string, error) {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := c.append(save, session, seq+1, "interrupted", Message("null")); err != nil {
			return "", errors.Join(cause, err)
		}
		return "", cause
	}
	completedBatch := c.Checkpoint.ResumeSeq > 0
	finalOnly := false
	for attempt := 0; attempt < maxRequests; attempt++ {
		if err = ctx.Err(); err != nil {
			return interrupt(err)
		}
		if c.Steering != nil {
			for _, message := range c.Steering() {
				if err := record(ctx, "steer", wire(map[string]string{"role": "user", "content": "Operator steering for the current task:\n" + message})); err != nil {
					return "", err
				}
			}
		}
		defs := host.Definitions()
		outgoing := history
		synthesis := finalOnly || attempt == maxRequests-1
		if budget, ok := model.(interface{ RemainingRequests(context.Context) int }); ok {
			switch budget.RemainingRequests(ctx) {
			case 0:
				return interrupt(ErrBudget)
			case 1:
				synthesis = true
			}
		}
		if synthesis {
			defs = nil
			outgoing = append([]Message{wire(map[string]string{"role": "system", "content": "This is the final response. Summarize the available evidence, identify unfinished work, and do not request tools."})}, history...)
		}
		p, reason, err := model.Complete(ctx, outgoing, defs)
		if err != nil {
			if completedBatch && errors.Is(err, ErrSynthesisOnly) {
				if synthesis {
					return interrupt(ErrFinalToolCall)
				}
				finalOnly = true
				continue
			}
			// The previous tool batch was fully recorded before contacting the model.
			// A new user turn can continue even when this provider response was truncated.
			return interrupt(err)
		}
		var answer struct {
			Role    string
			Content string
			Calls   []Call `json:"tool_calls"`
		}
		if json.Unmarshal(p, &answer) != nil || answer.Role != "assistant" {
			return interrupt(errors.New("invalid assistant message"))
		}
		if reason == "stop" && len(answer.Calls) == 0 && strings.TrimSpace(answer.Content) != "" {
			if err = record(ctx, "final", p); err != nil {
				return "", err
			}
			return answer.Content, nil
		}
		if synthesis && len(answer.Calls) > 0 {
			return interrupt(ErrFinalToolCall)
		}
		if reason != "tool_calls" || len(answer.Calls) == 0 {
			return interrupt(fmt.Errorf("incomplete provider turn (%s)", reason))
		}
		ids := map[string]bool{}
		for _, call := range answer.Calls {
			if call.ID == "" || ids[call.ID] || call.Type != "function" || call.Function.Name == "" || !json.Valid([]byte(call.Function.Arguments)) {
				return interrupt(errors.New("invalid tool call batch"))
			}
			ids[call.ID] = true
		}
		if err = record(ctx, "assistant", p); err != nil {
			return "", err
		}
		for _, call := range answer.Calls {
			if err = ctx.Err(); err != nil {
				return "", err
			}
			result, err := host.Execute(ctx, session, call)
			if err != nil {
				return interrupt(err)
			}
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = record(save, "tool", wire(map[string]string{"role": "tool", "tool_call_id": call.ID, "content": result}))
			cancel()
			if err != nil {
				return "", err
			}
		}
		completedBatch = true
		if save := c.Checkpoint.AfterBatch; save != nil {
			if err = save(seq, attempt+1); err != nil {
				return "", err
			}
		}

	}
	return interrupt(ErrBudget)
}
