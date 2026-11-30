package ertb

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

// DecodeToolArgumentObject rejects ambiguous duplicate keys instead of executing
// the last value silently. It never repairs JSON or decodes string payloads again.
func DecodeToolArgumentObject(raw string) (map[string]any, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("invalid UTF-8 in tool arguments")
	}
	if err := validateArgumentUnicodeEscapes(raw); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := validateArgumentValue(dec, 0); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing content in tool arguments")
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, err
	}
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

func validateArgumentValue(dec *json.Decoder, depth int) error {
	if depth > 128 {
		return fmt.Errorf("tool arguments exceed maximum nesting depth")
	}
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if number, ok := token.(json.Number); ok {
		value, err := number.Float64()
		if err != nil {
			return fmt.Errorf("unrepresentable tool argument number")
		}
		if math.Trunc(value) == value && math.Abs(value) > 9007199254740991 {
			if len(number.String()) > 1024 {
				return fmt.Errorf("numeric argument is too long to validate exactly")
			}
			exact, ok := new(big.Rat).SetString(number.String())
			actual := new(big.Rat).SetFloat64(value)
			if !ok || actual == nil || exact.Cmp(actual) != 0 {
				return fmt.Errorf("integer tool argument cannot be represented exactly by the host; use a string when the tool schema permits it")
			}
		}
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if seen[name] {
				return fmt.Errorf("duplicate tool argument key %q", name)
			}
			seen[name] = true
			if err := validateArgumentValue(dec, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := validateArgumentValue(dec, depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
	_, err = dec.Token()
	return err
}
