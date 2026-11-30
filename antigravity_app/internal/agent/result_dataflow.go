package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"ttgide/internal/agent/ertb"
	"ttgide/internal/capabilities"
)

const (
	maxDataflowResultBytes  = 4 << 20
	maxDataflowDependencies = 32
)

// ResultHandle owns one decoded result. Its values and authorization state are
// private and process-local. A deserialized receipt cannot restore a handle.
type ResultHandle struct {
	source       *PreparedOperation
	lease        *DomainAttempt
	fields       map[string]any
	digest       string
	output       string
	outputDigest string
}

// ResultBinding selects an exact field. Only the host supplies bindings;
// literals and tool output are never parsed for reference directives.
type ResultBinding struct {
	Result *ResultHandle
	Field  string
}

func (tc ToolCall) ResultHandle() *ResultHandle { return tc.hostResult }

func isReadOnlyDataflowTool(def capabilities.ToolDefinition, effects []EffectKind) bool {
	// Require an explicit static read declaration, not a dynamic effect
	// classification or an approval that may no longer apply to reuse.
	return !def.RequiresAuth && len(def.Effects) == 1 && def.Effects[0] == EffectRead &&
		len(effects) == 1 && effects[0] == EffectRead
}

func (r *ResultHandle) authorize(ctx context.Context, owner *AgentRuntime, session string, manager *capabilities.Manager) error {
	request, _ := ctx.Value(requestIDContextKey{}).(string)
	lease, _ := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt)
	if r == nil || r.source == nil || r.source.owner != owner || r.source.manager != manager ||
		r.source.session != session || request == "" || r.source.contract.Identity.RequestID != request || r.lease != lease {
		return fmt.Errorf("DATAFLOW_STALE_REFERENCE")
	}
	if err := r.source.validateLocal(ctx, true); err != nil {
		return fmt.Errorf("DATAFLOW_SOURCE_UNAVAILABLE")
	}
	return nil
}

func (h *AgentRuntime) MaterializeResult(ctx context.Context, session string, r *ResultHandle) (map[string]any, error) {
	if h.capManager == nil {
		return nil, fmt.Errorf("DATAFLOW_STALE_REFERENCE")
	}
	revision := h.capManager.Revision()
	if err := r.authorize(ctx, h, session, h.capManager); err != nil {
		return nil, err
	}
	for _, dep := range r.source.dependencies {
		if err := dep.authorize(ctx, h, session, h.capManager); err != nil {
			return nil, err
		}
	}
	value, err := snapshotToolArguments(r.fields)
	if h.capManager.Revision() != revision {
		return nil, fmt.Errorf("DATAFLOW_SOURCE_UNAVAILABLE")
	}
	return value, err
}

func (h *AgentRuntime) resolveResultBindings(ctx context.Context, session string, manager *capabilities.Manager, definition capabilities.ToolDefinition, literals map[string]any, bindings map[string]ResultBinding) (map[string]any, []*ResultHandle, error) {
	if len(bindings) > maxDataflowDependencies {
		return nil, nil, fmt.Errorf("DATAFLOW_BINDING_LIMIT")
	}
	args := make(map[string]any, len(literals)+len(bindings))
	maps.Copy(args, literals)
	props, _ := definition.Parameters["properties"].(map[string]any)
	seen := make(map[*ResultHandle]bool)
	var deps []*ResultHandle
	for _, arg := range slices.Sorted(maps.Keys(bindings)) {
		b := bindings[arg]
		if _, exists := args[arg]; exists {
			return nil, nil, fmt.Errorf("DATAFLOW_BINDING_CONFLICT")
		}
		if b.Result == nil || b.Result.source == nil {
			return nil, nil, fmt.Errorf("DATAFLOW_STALE_REFERENCE")
		}
		for _, dep := range append([]*ResultHandle{b.Result}, b.Result.source.dependencies...) {
			if seen[dep] {
				continue
			}
			if len(deps) == maxDataflowDependencies {
				return nil, nil, fmt.Errorf("DATAFLOW_DEPENDENCY_LIMIT")
			}
			if err := dep.authorize(ctx, h, session, manager); err != nil {
				return nil, nil, err
			}
			seen[dep] = true
			deps = append(deps, dep)
		}
		value, present := b.Result.fields[b.Field]
		schema, _ := props[arg].(map[string]any)
		want, _ := schema["type"].(string)
		if !present || !matchesDataflowType(want, value) {
			return nil, nil, fmt.Errorf("DATAFLOW_BINDING_TYPE_MISMATCH")
		}
		args[arg] = value
	}
	return args, deps, nil
}

func matchesDataflowType(want string, value any) bool {
	switch want {
	case "integer":
		number, ok := value.(float64)
		return ok && number == math.Trunc(number) && math.Abs(number) <= 9007199254740991
	case "number", "string", "boolean", "object", "array", "null":
		return jsonArgumentKind(value) == want
	default:
		return false
	}
}

func appendDependency(deps []*ResultHandle, added *ResultHandle) []*ResultHandle {
	if slices.Contains(deps, added) {
		return deps
	}
	return append(deps, added)
}

func dependencyDigest(deps []*ResultHandle, bindings map[string]ResultBinding) string {
	type selection struct{ Argument, Field, Source string }
	edges := make([]selection, 0, len(bindings))
	for _, arg := range slices.Sorted(maps.Keys(bindings)) {
		b := bindings[arg]
		edges = append(edges, selection{arg, b.Field, b.Result.digest})
	}
	closure := make([]string, 0, len(deps))
	for _, dep := range deps {
		closure = append(closure, dep.digest)
	}
	return capabilities.ExecutionDigest(struct {
		Edges   []selection
		Closure []string
	}{edges, closure})
}

func (p *PreparedOperation) resultHandle(ctx context.Context, output string) (*ResultHandle, error) {
	if len(p.resultFields) == 0 {
		return nil, nil
	}
	if len(output) > maxDataflowResultBytes {
		return nil, fmt.Errorf("DATAFLOW_RESULT_LIMIT")
	}
	fields, err := decodeSealedResult(output, p.resultFields)
	if err != nil || len(fields) != len(p.resultFields) {
		return nil, fmt.Errorf("DATAFLOW_RESULT_SCHEMA_MISMATCH")
	}
	for field, want := range p.resultFields {
		value, ok := fields[field]
		if !ok || !matchesDataflowType(want, value) {
			return nil, fmt.Errorf("DATAFLOW_RESULT_SCHEMA_MISMATCH")
		}
	}
	lease, _ := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt)
	outputDigest := capabilities.TaskDigest(output)
	digest := capabilities.ExecutionDigest(struct {
		Identity                     capabilities.OperationExecutionMeta
		Schema, Source, Dependencies string
	}{p.contract.Identity, p.contract.ResultSchemaSHA256, outputDigest, p.contract.DependencySHA256})
	return &ResultHandle{source: p, lease: lease, fields: fields, digest: digest, output: output, outputDigest: outputDigest}, nil
}

// A closed object with one unescaped string can borrow its immutable value
// directly from the handler's output. Anything outside that exact shape uses
// the ordinary strict decoder, including escaped strings and duplicate keys.
func decodeSealedResult(output string, schema map[string]string) (map[string]any, error) {
	if len(schema) == 1 {
		for name, kind := range schema {
			if kind != "string" {
				break
			}
			key, _ := json.Marshal(name)
			value, ok := strings.CutPrefix(output, "{"+string(key)+":\"")
			if !ok {
				break
			}
			value, ok = strings.CutSuffix(value, "\"}")
			if !ok || strings.IndexAny(value, "\"\\") >= 0 || !utf8.ValidString(value) {
				break
			}
			for i := range len(value) {
				if value[i] < 0x20 {
					return nil, fmt.Errorf("unescaped control byte in sealed result")
				}
			}
			return map[string]any{name: value}, nil
		}
	}
	return ertb.DecodeToolArgumentObject(output)
}

// The receipt keeps dependency identities for audit across checkpoint/replay.
// Rehydrating runtime authority from this observation is intentionally unsupported.
func (p *PreparedOperation) resultProvenance() string {
	type source struct {
		OperationID  string `json:"operation_id"`
		ResultSHA256 string `json:"result_sha256"`
		SchemaSHA256 string `json:"schema_sha256"`
	}
	closure := make([]source, 0, len(p.dependencies))
	for _, dep := range p.dependencies {
		closure = append(closure, source{dep.source.contract.Identity.OperationID, dep.digest, dep.source.contract.ResultSchemaSHA256})
	}
	raw, _ := json.Marshal(closure)
	return string(raw)
}

func (p *PreparedOperation) displayCall() ToolCall {
	call := p.call
	if len(p.dependencies) > 0 {
		// Normalization may copy bound values into additional argument aliases.
		call.Arguments = nil
	} else {
		// Events and receipts must not share the private input snapshot.
		call.Arguments, _ = snapshotToolArguments(call.Arguments)
	}
	return call
}
