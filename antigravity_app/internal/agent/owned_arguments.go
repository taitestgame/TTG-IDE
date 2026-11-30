package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"unicode/utf8"
)

// snapshotToolArguments detaches JSON containers at the existing PreparedOperation
// boundary. Immutable strings are shared; map/slice storage is never shared.
// It is a value helper, not a result store, reference resolver or authority owner.
func snapshotToolArguments(args map[string]any) (map[string]any, error) {
	v, err := snapshotArgumentValue(args, 0)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	return v.(map[string]any), nil
}

func snapshotArgumentValue(value any, depth int) (any, error) {
	if depth > 128 {
		return nil, fmt.Errorf("ARGUMENT_NESTING_LIMIT")
	}
	switch v := value.(type) {
	case nil, bool:
		return v, nil
	case string:
		if !utf8.ValidString(v) {
			return nil, fmt.Errorf("ARGUMENT_INVALID_UTF8")
		}
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("ARGUMENT_NONFINITE_NUMBER")
		}
		return v, nil
	case map[string]any:
		if v == nil {
			return nil, nil
		}
		out := make(map[string]any, len(v))
		for key, item := range v {
			if !utf8.ValidString(key) {
				return nil, fmt.Errorf("ARGUMENT_INVALID_UTF8")
			}
			copy, err := snapshotArgumentValue(item, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = copy
		}
		return out, nil
	case []any:
		if v == nil {
			return nil, nil
		}
		out := make([]any, len(v))
		for i, item := range v {
			copy, err := snapshotArgumentValue(item, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = copy
		}
		return out, nil
	default:
		// Preserve the established JSON normalization for host-only Go values
		// (e.g. int, []string, map[string]string, structs). Model JSON already
		// uses the fast-path variants above. Do not reinterpret reserved keys.
		encoded, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		var normalized any
		if err = json.Unmarshal(encoded, &normalized); err != nil {
			return nil, err
		}
		return snapshotArgumentValue(normalized, depth+1)
	}
}
