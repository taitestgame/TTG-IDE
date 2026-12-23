package mcp

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type waitingClientContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *waitingClientContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}
func TestSharedConnectionCancellation(t *testing.T) {
	for _, scenario := range []string{"owner", "waiter", "backend"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			observed := &waitingClientContext{Context: ctx, waiting: make(chan struct{})}
			pending := &mcpConnectCall{done: make(chan struct{})}
			m := &Manager{servers: map[string]MCPServerConfig{"test": {Name: "test"}}, connecting: map[string]*mcpConnectCall{"test": pending}, clients: make(map[string]*Client)}
			result := make(chan error, 1)
			ready := &Client{}
			go func() {
				c, err := m.GetClient(observed, "TEST")
				if err == nil && c != ready {
					err = errors.New("incorrect shared client")
				}
				result <- err
			}()
			select {
			case <-observed.waiting:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if scenario == "waiter" {
				cancel()
				if !errors.Is(<-result, context.Canceled) {
					t.Fatal("waiter did not cancel")
				}
				return
			}
			backend := errors.New("temporary error")
			m.mu.Lock()
			delete(m.connecting, "test")
			pending.err = backend
			if scenario == "owner" {
				pending.ownerCanceled = true
				pending.err = context.Canceled
				m.clients["test"] = ready
			}
			close(pending.done)
			m.mu.Unlock()
			err := <-result
			if scenario == "owner" && err != nil || scenario == "backend" && !errors.Is(err, backend) {
				t.Fatalf("unexpected result %v", err)
			}
		})
	}
}
