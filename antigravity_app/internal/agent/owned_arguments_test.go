package agent

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"ttgide/internal/agent/ertb"
)

func TestOwnedArgumentsIsolationAndJSONCompatibility(t *testing.T) {
	input := map[string]any{"source": "Hải đăng\r\n\\\"", "nested": []any{map[string]any{"$ref": "ordinary", "ref": map[string]any{"call": float64(3)}}}, "hostInt": 7, "hostSlice": []string{"a", "b"}, "nilMap": map[string]any(nil), "nilSlice": []any(nil)}
	wire, _ := json.Marshal(input)
	var baseline map[string]any
	if err := json.Unmarshal(wire, &baseline); err != nil {
		t.Fatal(err)
	}
	owned, err := snapshotToolArguments(input)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(owned, baseline) {
		t.Fatalf("changed established JSON normalization: %#v", owned)
	}
	input["nested"].([]any)[0].(map[string]any)["$ref"] = "changed"
	input["hostSlice"].([]string)[0] = "changed"
	if !reflect.DeepEqual(owned, baseline) {
		t.Fatal("source mutation leaked")
	}
	owned["nested"].([]any)[0].(map[string]any)["ref"].(map[string]any)["call"] = float64(9)
	if input["nested"].([]any)[0].(map[string]any)["ref"].(map[string]any)["call"] != float64(3) {
		t.Fatal("snapshot mutation leaked")
	}
	if owned["source"] != "Hải đăng\r\n\\\"" {
		t.Fatal("lossy string transport")
	}
}

func TestOwnedArgumentsRejectsUnsafeValuesWithoutPayloadDisclosure(t *testing.T) {
	cycle := map[string]any{}
	cycle["cycle"] = cycle
	for _, input := range []map[string]any{{"private": string([]byte{0xff})}, {"private": math.NaN()}, {"private": math.Inf(1)}, cycle} {
		if _, err := snapshotToolArguments(input); err == nil {
			t.Fatal("unsafe value accepted")
		}
	}
	if v, err := snapshotToolArguments(nil); err != nil || v != nil {
		t.Fatal(v, err)
	}
}

func BenchmarkOwnedArguments(b *testing.B) {
	for _, size := range []int{8, 65536, 1048576, 4194304} {
		input := map[string]any{"text": strings.Repeat("x", size), "nested": []any{map[string]any{"$ref": "ordinary"}}}
		for _, kind := range []string{"json_roundtrip", "owned_snapshot"} {
			b.Run(fmtSize(size)+"/"+kind, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					if kind == "owned_snapshot" {
						if _, e := snapshotToolArguments(input); e != nil {
							b.Fatal(e)
						}
					} else {
						wire, e := json.Marshal(input)
						if e != nil {
							b.Fatal(e)
						}
						var detached map[string]any
						if e = json.Unmarshal(wire, &detached); e != nil {
							b.Fatal(e)
						}
					}
				}
			})
		}
	}
}

func fmtSize(n int) string {
	switch n {
	case 8:
		return "8B"
	case 65536:
		return "64KiB"
	case 1048576:
		return "1MiB"
	default:
		return "4MiB"
	}
}

func FuzzOwnedArgumentsCanonicalJSON(f *testing.F) {
	f.Add(`{"text":"Hải đăng\r\n","nested":[{"$ref":"ordinary"}],"value":1.25}`)
	f.Add(`{"nullable":null,"list":[],"object":{}}`)
	f.Fuzz(func(t *testing.T, wire string) {
		if len(wire) > 65536 {
			return
		}
		input, err := ertb.DecodeToolArgumentObject(wire)
		if err != nil {
			return
		}
		owned, err := snapshotToolArguments(input)
		if err != nil {
			t.Fatal(err)
		}
		before, _ := json.Marshal(input)
		after, _ := json.Marshal(owned)
		if string(before) != string(after) {
			t.Fatal("snapshot changed canonical JSON")
		}
	})
}
