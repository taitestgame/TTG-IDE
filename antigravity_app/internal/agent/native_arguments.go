package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

// decodeToolArgumentObject rejects ambiguous duplicate keys instead of executing
// the last value silently. It never repairs JSON or decodes string payloads again.
func decodeToolArgumentObject(raw string) (map[string]any, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("invalid UTF-8 in tool arguments")
	}
	if err := validateArgumentUnicodeEscapes(raw); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	value, err := decodeArgumentValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing content in tool arguments")
	}
	args, _ := value.(map[string]any)
	if args == nil {
		return nil, fmt.Errorf("tool arguments must be a JSON object")
	}
	return args, nil
}

// encoding/json replaces unpaired UTF-16 surrogates with U+FFFD. Tool arguments
// must not be silently repaired: validate escapes before decoding keys or values.
func validateArgumentUnicodeEscapes(raw string) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) || raw[i] != 'u' {
			continue // The JSON decoder validates other escapes and syntax.
		}
		if i+4 >= len(raw) {
			return fmt.Errorf("incomplete Unicode escape in tool arguments")
		}
		unit, err := strconv.ParseUint(raw[i+1:i+5], 16, 16)
		if err != nil {
			return fmt.Errorf("invalid Unicode escape in tool arguments")
		}
		i += 4
		if unit >= 0xDC00 && unit <= 0xDFFF {
			return fmt.Errorf("unpaired low surrogate in tool arguments")
		}
		if unit < 0xD800 || unit > 0xDBFF {
			continue
		}
		if i+6 >= len(raw) || raw[i+1:i+3] != `\u` {
			return fmt.Errorf("unpaired high surrogate in tool arguments")
		}
		low, err := strconv.ParseUint(raw[i+3:i+7], 16, 16)
		if err != nil || low < 0xDC00 || low > 0xDFFF {
			return fmt.Errorf("invalid surrogate pair in tool arguments")
		}
		i += 6
	}
	return nil
}

// Decode values during the duplicate-key and precision checks, so validation
// does not build a second token stream or unmarshal the object a second time.
func decodeArgumentValue(dec *json.Decoder, depth int) (any, error) {
	if depth > 128 {
		return nil, fmt.Errorf("tool arguments exceed maximum nesting depth")
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch value := token.(type) {
	case json.Number:
		num, err := value.Float64()
		if err != nil {
			return nil, fmt.Errorf("unrepresentable tool argument number")
		}
		if math.Trunc(num) == num && math.Abs(num) > 9007199254740991 {
			if len(value.String()) > 1024 {
				return nil, fmt.Errorf("numeric argument is too long to validate exactly")
			}
			exact, ok := new(big.Rat).SetString(value.String())
			actual := new(big.Rat).SetFloat64(num)
			if !ok || actual == nil || exact.Cmp(actual) != 0 {
				return nil, fmt.Errorf("integer tool argument cannot be represented exactly by the host; use a string when the tool schema permits it")
			}
		}
		return num, nil
	case json.Delim:
		switch value {
		case '{':
			obj := map[string]any{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return nil, err
				}
				name, ok := key.(string)
				if !ok {
					return nil, fmt.Errorf("invalid object key")
				}
				if _, exists := obj[name]; exists {
					return nil, fmt.Errorf("duplicate tool argument key %q", name)
				}
				child, err := decodeArgumentValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				obj[name] = child
			}
			_, err := dec.Token()
			return obj, err
		case '[':
			list := []any{}
			for dec.More() {
				child, err := decodeArgumentValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, child)
			}
			_, err := dec.Token()
			return list, err
		default:
			return nil, fmt.Errorf("unexpected JSON delimiter")
		}
	default:
		return token, nil
	}
}
