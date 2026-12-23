package nextharness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// Plugins contribute session-scoped handlers. Only the host supplies the authorization gate.
type Tool struct {
	Definition Message
	Run        func(context.Context, string, Call) (string, error)
}
type Plugin struct {
	Name     string
	Requires []string
	Start    func(context.Context) ([]Tool, func(), error)
	// Open acquires resources only when an authorized call needs this plugin.
	Open func(context.Context) (func(), error)
}
type Registry struct {
	mu         sync.RWMutex
	activation sync.Mutex
	tools      map[string]Tool
	authorize  func(context.Context, string, Call) error
	close      []func()
	open       map[string]func() error
}

func guard(f func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("plugin panic")
		}
	}()
	return f()
}

// Activate takes enabled plugins in dependency order. Failed owners publish no tools.
func Activate(ctx context.Context, authorize func(context.Context, string, Call) error, enabled []Plugin) (*Registry, map[string]error) {
	r := &Registry{tools: map[string]Tool{}, authorize: authorize, open: map[string]func() error{}}
	failed := map[string]error{}
	active := map[string]func() error{}
	for _, p := range enabled {
		err := guard(func() error {
			if p.Name == "" || active[p.Name] != nil || failed[p.Name] != nil {
				return errors.New("invalid or duplicate plugin")
			}
			for _, d := range p.Requires {
				if active[d] == nil {
					return fmt.Errorf("missing dependency %s", d)
				}
			}
			tools, close, err := p.Start(ctx)
			committed := false
			defer func() {
				if !committed && close != nil {
					close()
				}
			}()
			if err != nil {
				return err
			}
			staged := map[string]Tool{}
			for _, t := range tools {
				var def struct {
					Type     string
					Function struct{ Name string }
				}
				if json.Unmarshal(t.Definition, &def) != nil || def.Type != "function" || def.Function.Name == "" || t.Run == nil {
					return errors.New("invalid function")
				}
				n := def.Function.Name
				if staged[n].Run != nil || r.tools[n].Run != nil {
					return fmt.Errorf("duplicate tool %s", n)
				}
				t.Definition = append(Message(nil), t.Definition...)
				staged[n] = t
			}
			deps := make([]func() error, 0, len(p.Requires))
			for _, dep := range p.Requires {
				deps = append(deps, active[dep])
			}
			open := sync.OnceValue(func() error {
				for _, activate := range deps {
					if err := activate(); err != nil {
						return err
					}
				}
				if p.Open == nil {
					return nil
				}
				return guard(func() error {
					release, err := p.Open(ctx)
					if release != nil {
						if err != nil {
							release()
						} else {
							r.close = append(r.close, release)
						}
					}
					return err
				})
			})
			active[p.Name] = open
			for n, t := range staged {
				r.open[n] = open
				r.tools[n] = t
			}
			if close != nil {
				r.close = append(r.close, close)
			}
			committed = true
			return nil
		})
		if err != nil {
			failed[p.Name] = err
		}
	}
	return r, failed
}
func (r *Registry) Registered(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.tools[name]
	return ok
}

// Publish adds a host-admitted tool for this turn without replacing a plugin.
func (r *Registry) Publish(tool Tool) bool {
	var def struct {
		Type     string
		Function struct{ Name string }
	}
	if json.Unmarshal(tool.Definition, &def) != nil || def.Type != "function" || def.Function.Name == "" || tool.Run == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tools == nil || r.tools[def.Function.Name].Run != nil {
		return false
	}
	tool.Definition = append(Message(nil), tool.Definition...)
	r.tools[def.Function.Name] = tool
	r.open[def.Function.Name] = func() error { return nil }
	return true
}

func (r *Registry) Definitions() []Message {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	var defs []Message
	for _, n := range names {
		defs = append(defs, append(Message(nil), r.tools[n].Definition...))
	}
	return defs
}
func (r *Registry) Execute(ctx context.Context, s string, c Call) (result string, err error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[c.Function.Name]
	if !ok {
		return "Tool unavailable in the current permission scope.", nil
	}
	if r.authorize == nil {
		return "", errors.New("tool unavailable")
	}
	if err = r.authorize(ctx, s, c); err != nil {
		return "", err
	}
	r.activation.Lock()
	err = r.open[c.Function.Name]()
	r.activation.Unlock()
	if err != nil {
		return "Plugin unavailable: " + err.Error(), nil
	}
	err = guard(func() error { var e error; result, e = t.Run(ctx, s, c); return e })
	return
}

// Close releases session resources after Turn returns.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var err error
	r.tools = nil
	r.open = nil
	for i := len(r.close) - 1; i >= 0; i-- {
		err = errors.Join(err, guard(func() error { r.close[i](); return nil }))
	}
	r.close = nil
	return err
}
