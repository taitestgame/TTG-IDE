package agent

import (
	"strings"
	"ttgide/internal/agent/ertb"
)

func annotateArgumentFailure(e *ertb.ERTBProtocolError, argument, expected, actual string) {
	switch expected {
	case "string", "number", "integer", "boolean", "object", "array", "null", "required declared value", "nonempty string":
	default:
		expected = "declared schema"
	}
	e.ArgumentPath = "/arguments"
	if len(argument) <= 128 {
		e.ArgumentPath += "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(argument)
	}
	e.ExpectedType, e.ActualType = expected, actual
}

func jsonArgumentKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64, float32, int, int32, int64, uint, uint32, uint64:
		return "number"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	default:
		return "non_json_value"
	}
}
