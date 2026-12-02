package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var geminiFunctionName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.:-]{0,63}$`)
var geminiDeclarationErrorPath = regexp.MustCompile(`(?i)tools\[0\]\.function_?declarations\[([0-9]+)\]\.parameters(?:\.|\[|['":])`)

// prepareGeminiParameters preserves the canonical schema. Gemini's Schema
// protobuf only has string enums. Exact numeric bounds are equivalent for a
// singleton. Other valid schemas that cannot be expressed without loss use
// the separate FunctionDeclaration.parametersJsonSchema field.
func prepareGeminiParameters(parameters any) (canonical map[string]any, wire any, useJSON, lowered bool, err error) {
	raw, err := json.Marshal(parameters)
	if err != nil {
		return nil, nil, false, false, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&canonical); err != nil || canonical == nil {
		return nil, nil, false, false, fmt.Errorf("parameters must be an object schema")
	}
	if _, ok := canonical["type"]; !ok {
		canonical["type"] = "object"
	}
	if canonical["type"] != "object" {
		return nil, nil, false, false, fmt.Errorf("function parameters must have object type")
	}
	if err := checkGeminiSchema(canonical, "$", 0, &useJSON, &lowered); err != nil {
		return nil, nil, false, false, err
	}
	if useJSON {
		return canonical, nil, true, false, nil
	}
	return canonical, sanitizeGeminiSchema(canonical), false, lowered, nil
}

func checkGeminiSchema(value any, path string, depth int, useJSON, lowered *bool) error {
	if depth > 64 {
		return fmt.Errorf("%s: schema nesting exceeds 64 levels", path)
	}
	node, ok := value.(map[string]any)
	if !ok {
		if _, ok := value.(bool); ok {
			*useJSON = true
			return nil
		}
		return fmt.Errorf("%s: expected a schema object", path)
	}
	kind, _ := node["type"].(string)
	if t, hasType := node["type"]; hasType {
		switch t := t.(type) {
		case string:
			if !validGeminiJSONType(t) {
				return fmt.Errorf("%s.type: invalid type", path)
			}
		case []any:
			if len(t) == 0 {
				return fmt.Errorf("%s.type: empty type union", path)
			}
			for _, member := range t {
				if name, ok := member.(string); !ok || !validGeminiJSONType(name) {
					return fmt.Errorf("%s.type: invalid type union", path)
				}
			}
			*useJSON = true
		default:
			return fmt.Errorf("%s.type: expected a type name or union", path)
		}
	} else {
		*useJSON = true
	}
	if kind == "null" {
		*useJSON = true
	}

	var minimum, maximum *big.Rat
	for key, child := range node {
		subpath := path + "." + key
		switch key {
		case "type", "default":
		case "title", "description", "format", "pattern":
			if _, ok := child.(string); !ok {
				return fmt.Errorf("%s: expected string", subpath)
			}
		case "nullable":
			if _, ok := child.(bool); !ok {
				return fmt.Errorf("%s: expected boolean", subpath)
			}
		case "$ref", "$dynamicRef":
			if ref, ok := child.(string); !ok || !strings.HasPrefix(ref, "#") {
				return fmt.Errorf("%s: only local references are supported", subpath)
			}
			*useJSON = true
		case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
			properties, ok := child.(map[string]any)
			if !ok {
				return fmt.Errorf("%s: expected property map", subpath)
			}
			if key != "properties" {
				*useJSON = true
			}
			for name, property := range properties {
				if err := checkGeminiSchema(property, subpath+"."+name, depth+1, useJSON, lowered); err != nil {
					return err
				}
			}
		case "required", "propertyOrdering":
			names, ok := child.([]any)
			if !ok {
				return fmt.Errorf("%s: expected array of property names", subpath)
			}
			properties, _ := node["properties"].(map[string]any)
			for _, name := range names {
				field, ok := name.(string)
				if !ok || field == "" {
					return fmt.Errorf("%s: invalid property name", subpath)
				}
				if _, ok := properties[field]; !ok {
					// JSON schemas may require a property defined in another branch.
					*useJSON = true
				}
			}
		case "items", "additionalProperties", "not", "contains", "if", "then", "else", "propertyNames", "unevaluatedProperties":
			if key != "items" {
				*useJSON = true
			}
			if err := checkGeminiSchema(child, subpath, depth+1, useJSON, lowered); err != nil {
				return err
			}
		case "anyOf", "oneOf", "allOf", "prefixItems":
			children, ok := child.([]any)
			if !ok || len(children) == 0 {
				return fmt.Errorf("%s: expected nonempty schema array", subpath)
			}
			if key != "anyOf" {
				*useJSON = true
			}
			for i, item := range children {
				if err := checkGeminiSchema(item, fmt.Sprintf("%s[%d]", subpath, i), depth+1, useJSON, lowered); err != nil {
					return err
				}
			}
		case "minimum", "maximum", "minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties":
			bound := geminiSchemaNumber(child)
			if bound == nil || (key != "minimum" && key != "maximum" && (!bound.IsInt() || bound.Sign() < 0)) {
				return fmt.Errorf("%s: invalid bound", subpath)
			}
			if key == "minimum" {
				minimum = bound
			} else if key == "maximum" {
				maximum = bound
			}
		case "enum":
			// Validated below once all numeric bounds are known.
		default:
			// Keep unfamiliar JSON Schema constraints in the canonical form,
			// rather than silently weakening them in the protobuf projection.
			*useJSON = true
		}
	}
	if minimum != nil && maximum != nil && minimum.Cmp(maximum) > 0 {
		return fmt.Errorf("%s: minimum exceeds maximum", path)
	}
	if raw, exists := node["enum"]; exists {
		values, ok := raw.([]any)
		if !ok || len(values) == 0 {
			return fmt.Errorf("%s.enum: expected nonempty array", path)
		}
		if kind == "string" {
			for _, v := range values {
				if _, ok := v.(string); !ok {
					*useJSON = true
				}
			}
		} else if (kind == "integer" || kind == "number") && len(values) == 1 {
			n := geminiSchemaNumber(values[0])
			if n == nil || (kind == "integer" && !n.IsInt()) ||
				(minimum != nil && n.Cmp(minimum) < 0) || (maximum != nil && n.Cmp(maximum) > 0) {
				return fmt.Errorf("%s.enum: singleton is incompatible with the declared numeric type or bounds", path)
			}
			// Keep the JSON form for values that cannot round-trip in a protobuf double.
			if _, exact := n.Float64(); exact {
				*lowered = true
			} else {
				*useJSON = true
			}
		} else {
			*useJSON = true
		}
	}
	return nil
}

func validGeminiJSONType(name string) bool {
	switch name {
	case "object", "array", "string", "integer", "number", "boolean", "null":
		return true
	default:
		return false
	}
}

func geminiSchemaNumber(value any) *big.Rat {
	number, ok := value.(json.Number)
	if !ok || len(number) > 100 {
		return nil
	}
	if _, err := number.Float64(); err != nil {
		return nil
	}
	// An enormous negative exponent can underflow to zero as a float and
	// still be impractical to expand into an exact rational.
	if i := strings.IndexAny(string(number), "eE"); i >= 0 {
		exponent, err := strconv.Atoi(string(number)[i+1:])
		if err != nil || exponent < -400 || exponent > 400 {
			return nil
		}
	}
	n, _ := new(big.Rat).SetString(string(number))
	return n
}

func geminiSchemaRejection(err *ProviderError) []string {
	if err == nil || err.HTTPStatus != http.StatusBadRequest || !strings.EqualFold(err.ProviderStatus, "INVALID_ARGUMENT") {
		return nil
	}
	return geminiDeclarationErrorPath.FindStringSubmatch(err.Message)
}

// recoverGeminiDeclaration changes only the rejected declaration, and only
// when the original projection lowered an exact singleton numeric enum.
func recoverGeminiDeclaration(body map[string]any, tools []map[string]any, rejection *ProviderError) bool {
	match := geminiSchemaRejection(rejection)
	if len(match) != 2 {
		return false
	}
	index, err := strconv.Atoi(match[1])
	groups, _ := body["tools"].([]any)
	if err != nil || index >= len(tools) || len(groups) != 1 {
		return false
	}
	group, _ := groups[0].(map[string]any)
	declarations, _ := group["functionDeclarations"].([]map[string]any)
	if index >= len(declarations) || declarations[index]["parameters"] == nil {
		return false
	}
	fn, _ := tools[index]["function"].(map[string]any)
	canonical, _, useJSON, lowered, err := prepareGeminiParameters(fn["parameters"])
	if err != nil || useJSON || !lowered {
		return false
	}
	delete(declarations[index], "parameters")
	declarations[index]["parametersJsonSchema"] = canonical
	return true
}
