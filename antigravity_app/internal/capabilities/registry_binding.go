package capabilities

import (
	"context"
	"errors"
	"maps"
	"reflect"
)

var ErrStaleRegistryBinding = errors.New("APPROVAL_BINDING_STALE: capability registry changed before dispatch")

// RegistryBinding is a process-local snapshot identity. Only the manager can
// issue one. Register replaces the revision even when the schemas are identical.
type RegistryBinding struct {
	manager             *Manager
	revision            uint64
	original, canonical string
	handlerRevision     uint64
}

func (m *Manager) BindTool(name string) (RegistryBinding, ToolDefinition, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	canonical := m.canonicalToolNameLocked(name)
	tool, ok := m.tools[canonical]
	return RegistryBinding{m, m.revision, name, canonical, m.toolRevisions[canonical]}, cloneToolDefinition(tool.Definition), ok && tool.Handler != nil
}

func (b RegistryBinding) Revision() uint64 { return b.revision }

func (m *Manager) Revision() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.revision
}

func (m *Manager) RegistryBindingCurrent(b RegistryBinding) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.registryBindingCurrentLocked(b)
}

func (m *Manager) registryBindingCurrentLocked(b RegistryBinding) bool {
	return b.manager == m && b.revision == m.revision && m.tools[b.canonical].Handler != nil &&
		!m.disabled[b.original] && !m.disabled[b.canonical]
}

// ResultBindingCurrent allows unrelated registrations without granting
// access to a result from an old handler or a disabled source.
func (m *Manager) ResultBindingCurrent(b RegistryBinding) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return b.manager == m && b.handlerRevision != 0 && b.handlerRevision == m.toolRevisions[b.canonical] &&
		m.canonicalToolNameLocked(b.original) == b.canonical && !m.disabled[b.original] && !m.disabled[b.canonical]
}

func (m *Manager) ExecuteBound(ctx context.Context, name string, args map[string]any, b RegistryBinding) (string, bool, error) {
	if b.manager != m {
		return "", false, ErrStaleRegistryBinding
	}
	var admitted bool
	result, err := m.execute(ctx, name, args, false, b, &admitted)
	return result, admitted, err
}

func cloneToolDefinition(d ToolDefinition) ToolDefinition {
	if d.Parameters != nil {
		d.Parameters = cloneSchemaValue(reflect.ValueOf(d.Parameters)).Interface().(map[string]any)
	}
	d.ResultFields = maps.Clone(d.ResultFields)
	d.Effects = append([]EffectKind(nil), d.Effects...)
	return d
}

// Tool schemas contain JSON-shaped maps and slices. Preserve their Go types
// because legacy catalog consumers also accept typed required/properties lists.
func cloneSchemaValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			return cloneSchemaValue(v.Elem())
		}
	case reflect.Map:
		if !v.IsNil() {
			out := reflect.MakeMapWithSize(v.Type(), v.Len())
			it := v.MapRange()
			for it.Next() {
				out.SetMapIndex(it.Key(), cloneSchemaValue(it.Value()))
			}
			return out
		}
	case reflect.Slice:
		if !v.IsNil() {
			out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
			for i := 0; i < v.Len(); i++ {
				out.Index(i).Set(cloneSchemaValue(v.Index(i)))
			}
			return out
		}
	}
	return v
}
