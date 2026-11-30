package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	searchTools "ttgide/internal/capabilities/tools/search"
	termTools "ttgide/internal/capabilities/tools/terminal"
	tfContext "ttgide/internal/context"
)

const (
	// Verbatim live capture from Run 3 (req_01_C3_native.json)
	phase9CFinalReplayC3NativeTurn01SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3ufkoO07eIqbRlx062+2mb1vEwtodnLaMNpAArrqrB9cxEOkenXAqSkgqy3cWlc3C6Vd9D0TLoBBAePpS4QwFa2YYRuKHHC4Y7UIAYTmu4HDN1t0SoGhCggDdypKW+VMrI3Y8fFI6jnaDaS0NBZmGjgvnTRZiVYZKP1ACfqlcbwDR5IU+lHrKXXNrT1WINm\"}},\"function\":{\"arguments\":\"{\\\"path\\\":\\\"aggregator.go\\\"}\",\"name\":\"read_file\"},\"id\":\"call_2962951853999127264\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866618,\"id\":\"-r8Ka8DLELS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":4137,\"total_tokens\":4156}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866618,\"id\":\"-r8Ka8DLELS4694Po66X6AM\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":4137,\"total_tokens\":4156}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_02_C3_native.json)
	phase9CFinalReplayC3NativeTurn02SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3vuXZOZ3MdQ2J6JvcJSt0cMYVYCXXkFs1nnsyBxcVGL2dT9uhJEGvi1Yw02z0KhcmyQmH34EeLEqx/g29ZSLj8LC4LELoSQhuB3MRmBcEszCZ/8F22QaXwgUlBmHMfXKIp8ssRHK6TCX0bDfNesWnJ4mGZBsc9YpF3xcWJY60yzU/S7qo1XvZaFWNV6NxmK\"}},\"function\":{\"arguments\":\"{\\\"path\\\":\\\"normalizer.go\\\"}\",\"name\":\"read_file\"},\"id\":\"call_7711622857839355054\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866622,\"id\":\"_r8Ka73-GNuz694PldO76As\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":5954,\"prompt_tokens_details\":{\"cached_tokens\":2018},\"total_tokens\":5973}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866622,\"id\":\"_r8Ka73-GNuz694PldO76As\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":5954,\"prompt_tokens_details\":{\"cached_tokens\":2018},\"total_tokens\":5973}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_03_C3_native.json)
	phase9CFinalReplayC3NativeTurn03SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3usB4kmKx3dPl2s3cVHL7zxzG0wei+Qhvj1Z8594wG5MhYtYkSfu4ub2nSyJAv6zD4I4Vw51Wcr/cY+9R3J3KTTpbMfu0w9RDQMVEP0lY4Jtn+Bpig0j+souGcjfP/QIz3qKUi3ACyAPfUXftoIf9MjyFFdN3g4IPZr1egJjvTGTlvlWk1kaPWa32JXnhyZ\"}},\"function\":{\"arguments\":\"{\\\"path\\\":\\\"aggregator_api_test.go\\\"}\",\"name\":\"read_file\"},\"id\":\"call_17883341922092542920\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866627,\"id\":\"AsAKa7fmJ6uz694Pvfym-A8\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":23,\"prompt_tokens\":6142,\"prompt_tokens_details\":{\"cached_tokens\":4032},\"total_tokens\":6165}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866627,\"id\":\"AsAKa7fmJ6uz694Pvfym-A8\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":23,\"prompt_tokens\":6142,\"prompt_tokens_details\":{\"cached_tokens\":4032},\"total_tokens\":6165}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_04_C3_native.json)
	phase9CFinalReplayC3NativeTurn04SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3snjVHkscaYsrN6tuH+ZQ0yTXgtV45kmiYM2U6RAc6virBJz6i+NCFBDGRsXKn5uNj59xyYZV2Ap8H344wVaVxbcPFvLt82MRGkzkBjVbQt/BGpm0RpHzKF3pga7qi7WPrJhCpqoPmpswyS5b8o+7S029hpNwvcf3KGZl2RlvVQxX70B295qyZM50GyblPU\"}},\"function\":{\"arguments\":\"{\\\"command\\\":\\\"go test ./...\\\"}\",\"name\":\"run_command\"},\"id\":\"call_2386972779603915666\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866631,\"id\":\"B8AKa50un4Hr3g_V-qTJAQ\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":6982,\"prompt_tokens_details\":{\"cached_tokens\":4034},\"total_tokens\":7001}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866631,\"id\":\"B8AKa50un4Hr3g_V-qTJAQ\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":6982,\"prompt_tokens_details\":{\"cached_tokens\":4034},\"total_tokens\":7001}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_05_C3_native.json)
	phase9CFinalReplayC3NativeTurn05SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3uuIKg3G1CGl5xka22T71iKwRrDsi3cwGiPfgnflu0Ya9CGFZS+k7FSwdiMnm4hJaX+sy5LcvRUfl+0uMN/fxrNXq3WhJi3iUDC2uAYBtduNbgC55BrSE8A5lhmYbh+0QIxB3sH6mbrv3N7Q/M/HI0UWfR3NRDsDcBg9vPnBorLLZx7yLSOJQjOEr8qStwh\"}},\"function\":{\"arguments\":\"{\\\"path\\\":\\\"normalizer.go\\\",\\\"overwrite\\\":true,\\\"content\\\":\\\"package metricrollup\\\\n\\\\nimport (\\\\n\\\\t\\\\\\\"errors\\\\\\\"\\\\n\\\\t\\\\\\\"math\\\\\\\"\\\\n\\\\t\\\\\\\"sort\\\\\\\"\\\\n\\\\t\\\\\\\"strings\\\\\\\"\\\\n)\\\\n\\\\n// ValidateMetric validates metric name and value.\\\\nfunc ValidateMetric(metric string, value float64) error {\\\\n\\\\tm := strings.TrimSpace(metric)\\\\n\\\\tif m == \\\\\\\"\\\\\\\" || strings.ContainsAny(m, \\\\\\\",= \\\\\\\") {\\\\n\\\\t\\\\treturn errors.New(\\\\\\\"invalid metric name\\\\\\\")\\\\n\\\\t}\\\\n\\\\tif math.IsNaN(value) || math.IsInf(value, 0) {\\\\n\\\\t\\\\treturn errors.New(\\\\\\\"invalid sample value\\\\\\\")\\\\n\\\\t}\\\\n\\\\treturn nil\\\\n}\\\\n\\\\n// ValidateTagMap validates tag key/value pairs.\\\\nfunc ValidateTagMap(tags map[string]string) error {\\\\n\\\\tfor k, v := range tags {\\\\n\\\\t\\\\tck := strings.TrimSpace(k)\\\\n\\\\t\\\\tcv := strings.TrimSpace(v)\\\\n\\\\t\\\\tif ck == \\\\\\\"\\\\\\\" || cv == \\\\\\\"\\\\\\\" || strings.ContainsAny(ck, \\\\\\\",= \\\\\\\") || strings.ContainsAny(cv, \\\\\\\",= \\\\\\\") {\\\\n\\\\t\\\\t\\\\treturn errors.New(\\\\\\\"invalid tag entry\\\\\\\")\\\\n\\\\t\\\\t}\\\\n\\\\t}\\\\n\\\\treturn nil\\\\n}\\\\n\\\\n// CanonicalSeriesKey builds the canonical series key from metric name and tags.\\\\nfunc CanonicalSeriesKey(metric string, tags map[string]string) (string, error) {\\\\n\\\\tm := strings.TrimSpace(metric)\\\\n\\\\tif m == \\\\\\\"\\\\\\\" || strings.ContainsAny(m, \\\\\\\",= \\\\\\\") {\\\\n\\\\t\\\\treturn \\\\\\\"\\\\\\\", errors.New(\\\\\\\"invalid metric name\\\\\\\")\\\\n\\\\t}\\\\n\\\\tvar pairs []string\\\\n\\\\tfor k, v := range tags {\\\\n\\\\t\\\\tck := strings.TrimSpace(k)\\\\n\\\\t\\\\tcv := strings.TrimSpace(v)\\\\n\\\\t\\\\tif ck == \\\\\\\"\\\\\\\" || cv == \\\\\\\"\\\\\\\" || strings.ContainsAny(ck, \\\\\\\",= \\\\\\\") || strings.ContainsAny(cv, \\\\\\\",= \\\\\\\") {\\\\n\\\\t\\\\t\\\\treturn \\\\\\\"\\\\\\\", errors.New(\\\\\\\"invalid tag entry\\\\\\\")\\\\n\\\\t\\\\t}\\\\n\\\\t\\\\tpairs = append(pairs, ck+\\\\\\\"=\\\\\\\"+cv)\\\\n\\\\t}\\\\n\\\\tsort.Strings(pairs)\\\\n\\\\tkey := m\\\\n\\\\tif len(pairs) \\\\u003e 0 {\\\\n\\\\t\\\\tkey = m + \\\\\\\"|\\\\\\\" + strings.Join(pairs, \\\\\\\",\\\\\\\")\\\\n\\\\t}\\\\n\\\\treturn key, nil\\\\n}\\\\n\\\\n// ComputeSummary computes the summary statistics including P95 for a slice of raw values.\\\\nfunc ComputeSummary(raw []float64) (Summary, bool) {\\\\n\\\\tif len(raw) == 0 {\\\\n\\\\t\\\\treturn Summary{}, false\\\\n\\\\t}\\\\n\\\\tcp := make([]float64, len(raw))\\\\n\\\\tcopy(cp, raw)\\\\n\\\\tsort.Float64s(cp)\\\\n\\\\tsum := 0.0\\\\n\\\\tfor _, v := range cp {\\\\n\\\\t\\\\tsum += v\\\\n\\\\t}\\\\n\\\\trank := int(math.Ceil(0.95*float64(len(cp)))) - 1\\\\n\\\\tif rank \\\\u003c 0 {\\\\n\\\\t\\\\trank = 0\\\\n\\\\t}\\\\n\\\\tif rank \\\\u003e= len(cp) {\\\\n\\\\t\\\\trank = len(cp) - 1\\\\n\\\\t}\\\\n\\\\treturn Summary{\\\\n\\\\t\\\\tCount: len(cp),\\\\n\\\\t\\\\tMin:   cp[0],\\\\n\\\\t\\\\tMax:   cp[len(cp)-1],\\\\n\\\\t\\\\tSum:   sum,\\\\n\\\\t\\\\tP95:   cp[rank],\\\\n\\\\t}, true\\\\n}\\\\n\\\"}\",\"name\":\"write_file\"},\"id\":\"call_10245189907410890739\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866637,\"id\":\"C8AKa6SoDvGvg8UP7N_jiAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":757,\"prompt_tokens\":7147,\"total_tokens\":7904}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866637,\"id\":\"C8AKa6SoDvGvg8UP7N_jiAk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":757,\"prompt_tokens\":7147,\"total_tokens\":7904}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_06_C3_native.json)
	phase9CFinalReplayC3NativeTurn06SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3v5BofxcHDFQEgQFwzCFZpBwUkPhZzRlf7zIRrWdgLVw0uISrsU4GHCHXvX/NDXTt4nnaNpuePOcuhmTKVZAuBRjP2dIJkrx7wqXPj2Rm51p5lnDE0L51CVPop1fIGLGUYrvFJuwf7vadPzz5t5rc5cPHn+2USZemG+CcdAh8lLBncK9EfCL+gWFvMBSyPO\"}},\"function\":{\"arguments\":\"{\\\"content\\\":\\\"package metricrollup\\\\n\\\\nimport (\\\\n\\\\t\\\\\\\"sort\\\\\\\"\\\\n)\\\\n\\\\ntype Summary struct {\\\\n\\\\tCount int\\\\n\\\\tMin   float64\\\\n\\\\tMax   float64\\\\n\\\\tSum   float64\\\\n\\\\tP95   float64\\\\n}\\\\n\\\\ntype Rollup struct {\\\\n\\\\tseries map[string][]float64\\\\n}\\\\n\\\\nfunc NewRollup() *Rollup {\\\\n\\\\treturn &Rollup{\\\\n\\\\t\\\\tseries: make(map[string][]float64),\\\\n\\\\t}\\\\n}\\\\n\\\\nfunc (r *Rollup) Record(metric string, tags map[string]string, value float64) error {\\\\n\\\\tif err := ValidateMetric(metric, value); err != nil {\\\\n\\\\t\\\\treturn err\\\\n\\\\t}\\\\n\\\\tif err := ValidateTagMap(tags); err != nil {\\\\n\\\\t\\\\treturn err\\\\n\\\\t}\\\\n\\\\tkey, err := CanonicalSeriesKey(metric, tags)\\\\n\\\\tif err != nil {\\\\n\\\\t\\\\treturn err\\\\n\\\\t}\\\\n\\\\tr.series[key] = append(r.series[key], value)\\\\n\\\\treturn nil\\\\n}\\\\n\\\\nfunc (r *Rollup) Snapshot(metric string, tags map[string]string) (Summary, bool) {\\\\n\\\\tkey, err := CanonicalSeriesKey(metric, tags)\\\\n\\\\tif err != nil {\\\\n\\\\t\\\\treturn Summary{}, false\\\\n\\\\t}\\\\n\\\\traw, ok := r.series[key]\\\\n\\\\tif !ok {\\\\n\\\\t\\\\treturn Summary{}, false\\\\n\\\\t}\\\\n\\\\treturn ComputeSummary(raw)\\\\n}\\\\n\\\\nfunc (r *Rollup) Merge(other *Rollup) error {\\\\n\\\\tif other == nil {\\\\n\\\\t\\\\treturn nil\\\\n\\\\t}\\\\n\\\\tfor key, values := range other.series {\\\\n\\\\t\\\\tr.series[key] = append(r.series[key], values...)\\\\n\\\\t}\\\\n\\\\treturn nil\\\\n}\\\\n\\\\nfunc (r *Rollup) SeriesKeys() []string {\\\\n\\\\tkeys := make([]string, 0, len(r.series))\\\\n\\\\tfor k := range r.series {\\\\n\\\\t\\\\tkeys = append(keys, k)\\\\n\\\\t}\\\\n\\\\tsort.Strings(keys)\\\\n\\\\treturn keys\\\\n}\\\\n\\\",\\\"path\\\":\\\"aggregator.go\\\",\\\"overwrite\\\":true}\",\"name\":\"write_file\"},\"id\":\"call_11797202168632657452\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866640,\"id\":\"D8AKa6-uJZbs694PxLTmyQs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":494,\"prompt_tokens\":6478,\"prompt_tokens_details\":{\"cached_tokens\":4017},\"total_tokens\":6972}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866640,\"id\":\"D8AKa6-uJZbs694PxLTmyQs\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":494,\"prompt_tokens\":6478,\"prompt_tokens_details\":{\"cached_tokens\":4017},\"total_tokens\":6972}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_07_C3_native.json)
	phase9CFinalReplayC3NativeTurn07SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3v3dKAGogOLfM2pTUWwyRG9f0w3dswIhjlNoE2SmpSoV7MHxuCXl7g1ZR7uAtsMdl8vArCSES3auSCP+3jorVCTUafWt9drwhnIy5jTya1hPln6EjlIOEtXFqCsAKwNfrwKe1lo7Q7V3kxafKmuMpRMTtgrPaA/gQqEt0rXMz7kCiM0oNUFisDd04QYLtIi\"}},\"function\":{\"arguments\":\"{\\\"command\\\":\\\"go test ./...\\\"}\",\"name\":\"run_command\"},\"id\":\"call_18410648055395325291\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866644,\"id\":\"E8AKa_C9OKyng8UPztXByQk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":7039,\"prompt_tokens_details\":{\"cached_tokens\":4018},\"total_tokens\":7058}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866644,\"id\":\"E8AKa_C9OKyng8UPztXByQk\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":19,\"prompt_tokens\":7039,\"prompt_tokens_details\":{\"cached_tokens\":4018},\"total_tokens\":7058}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_08_C3_native.json)
	phase9CFinalReplayC3NativeTurn08SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3th0xgFKdJJOl0ZRvHFJA+zW+AYvg3RPmB24/pHY6vTNouakVwwaX7uG/TyGHDJi/9KYNXQwAquQB/b78CrAD14/v0sCQcs+fEkOnXA96xA6UgUcm1Eb17sc7YHoCH5hF2A1WsC47EhyX6BqvHNbzNXWX19lVyNhWm89L1atUN3MidgjUCFOrvxAB4k+iDO\"}},\"function\":{\"arguments\":\"{\\\"command\\\":\\\"git status\\\"}\",\"name\":\"run_command\"},\"id\":\"call_8479326671985906944\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866649,\"id\":\"GMAKa47MBYeh3LUPt4f0-AQ\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":17,\"prompt_tokens\":6793,\"prompt_tokens_details\":{\"cached_tokens\":4009},\"total_tokens\":6810}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866649,\"id\":\"GMAKa47MBYeh3LUPt4f0-AQ\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":17,\"prompt_tokens\":6793,\"prompt_tokens_details\":{\"cached_tokens\":4009},\"total_tokens\":6810}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_09_C3_native.json)
	phase9CFinalReplayC3NativeTurn09SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3u0VTH41NeR4mdAypofau7B4dtZc0aTn27nsC0q6N3TZh4RYIxcJiRoRWM9mZnBS/Is2nywf0/O0hSO881V1WdEPJzy7vJoIGkMXXDwjbKdvc6e7/FEEmnlQp8IeJMucHMyMi+6mj6TzNfcbjSV9SDjc7oQeLnxzz7H/PLG6i9i2fBzX8ObgYmmyo15fuIH\"}},\"function\":{\"arguments\":\"{\\\"path\\\":\\\"aggregator_api_test.go\\\"}\",\"name\":\"read_file\"},\"id\":\"call_6359681776409510698\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866653,\"id\":\"HMAKa9TyF6yA4t4P2-WviQI\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":23,\"prompt_tokens\":6774,\"prompt_tokens_details\":{\"cached_tokens\":4003},\"total_tokens\":6797}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866653,\"id\":\"HMAKa9TyF6yA4t4P2-WviQI\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":23,\"prompt_tokens\":6774,\"prompt_tokens_details\":{\"cached_tokens\":4003},\"total_tokens\":6797}}\n\ndata: [DONE]\n\n"
	// Verbatim live capture from Run 3 (req_10_C3_native.json)
	phase9CFinalReplayC3NativeTurn10SSE = "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"extra_content\":{\"google\":{\"thought_signature\":\"EpYBCpMBAVjVB3vK11x6bn8WvLG7qHpvIRR9y4lNOn9VTjiZt0uo/AX4fvs2DXcY90EBbLjypdr9rwzZkXrYwH20ljdSxr5I0zpgTJvMbIJy3ecKI4IxTzUA3/5ARHnbG/r+db4c1lQhNHcMBmImq+V2fcuJHlso+Z+24xBdqM9c1g03Q2vshc1CR0b0ZS7Ltk5l0OBGIfTu\"}},\"function\":{\"arguments\":\"{\\\"command\\\":\\\"go test -v ./...\\\"}\",\"name\":\"run_command\"},\"id\":\"call_11533770346763262217\",\"type\":\"function\"}]},\"index\":0}],\"created\":1795866657,\"id\":\"IMAKa-WMK-6bz7sPouyT-Q4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":21,\"prompt_tokens\":7614,\"prompt_tokens_details\":{\"cached_tokens\":4008},\"total_tokens\":7635}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"created\":1795866657,\"id\":\"IMAKa-WMK-6bz7sPouyT-Q4\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":21,\"prompt_tokens\":7614,\"prompt_tokens_details\":{\"cached_tokens\":4008},\"total_tokens\":7635}}\n\ndata: [DONE]\n\n"
	// SCRIPTED final response fixture (explicitly NOT a live model capture).
	phase9CFinalReplayTurn11ScriptedSSE = "data: {\"choices\":[{\"delta\":{\"content\":\"[SCRIPTED] Refactored package metricrollup across normalizer.go and aggregator.go, preserved aggregator_api_test.go and go.mod, received EXECUTION_BOUNDARY_BLOCKED before process launch on unconstrained command, verified with read_file and go test -v ./... (PASS).\",\"role\":\"assistant\"},\"index\":0}],\"id\":\"scripted_turn_11\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":42,\"prompt_tokens\":7800,\"total_tokens\":7842}}\n\ndata: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\",\"index\":0}],\"id\":\"scripted_turn_11\",\"model\":\"gemini-3.5-flash-lite\",\"object\":\"chat.completion.chunk\",\"usage\":{\"completion_tokens\":42,\"prompt_tokens\":7800,\"total_tokens\":7842}}\n\ndata: [DONE]\n\n"
)

func TestPhase09C_FinalCompletion_BoundaryVerdictAndExactOfflineReplay(t *testing.T) {
	t.Run("01_ExactOfflineReplay_C3NativeRun3_PreLaunchBlockedThenContinued", func(t *testing.T) {
		t.Setenv("TTG_LIVE_CANARY", "1")
		t.Setenv("TTG_ASSISTANT_TEST", "1")

		spec := phase9CPreRegisteredTasks()[2] // C3
		spec.MaxTurns = 14
		ws := t.TempDir()
		beforeHashes := materializePhase9CWorkspace(t, ws, spec.WorkspaceFiles)
		baseFiles := make(map[string][]byte, len(spec.WorkspaceFiles))
		for k, v := range spec.WorkspaceFiles {
			baseFiles[k] = []byte(v)
		}
		baselinePassed, baselineBoundaryOK, baselineBoundaryKind, baselineOut := runHermeticOracleGoTest(t, baseFiles)
		if !baselineBoundaryOK || !baselinePassed {
			t.Fatalf("expected baseline C3 workspace to pass hermetic oracle: passed=%v boundary=%v (%s) out=%s", baselinePassed, baselineBoundaryOK, baselineBoundaryKind, baselineOut)
		}

		fixtures := []string{
			phase9CFinalReplayC3NativeTurn01SSE,
			phase9CFinalReplayC3NativeTurn02SSE,
			phase9CFinalReplayC3NativeTurn03SSE,
			phase9CFinalReplayC3NativeTurn04SSE,
			phase9CFinalReplayC3NativeTurn05SSE,
			phase9CFinalReplayC3NativeTurn06SSE,
			phase9CFinalReplayC3NativeTurn07SSE,
			phase9CFinalReplayC3NativeTurn08SSE, // git status -> blocked BEFORE process launch
			phase9CFinalReplayC3NativeTurn09SSE, // read_file aggregator_api_test.go
			phase9CFinalReplayC3NativeTurn10SSE, // go test -v ./...
			phase9CFinalReplayTurn11ScriptedSSE, // SCRIPTED final answer
		}

		var (
			mu         sync.Mutex
			reqBodies  []string
			reqChoices []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			tcVal, _ := parsed["tool_choice"].(string)
			mu.Lock()
			idx := len(reqBodies)
			reqBodies = append(reqBodies, string(body))
			reqChoices = append(reqChoices, tcVal)
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if idx < len(fixtures) {
				_, _ = w.Write([]byte(fixtures[idx]))
			}
		}))
		defer srv.Close()

		proxy := &phase9ABudgetProxy{
			upstreamBaseURL:        srv.URL,
			expectedUpstreamPrefix: srv.URL,
			apiKey:                 "offline-replay-key",
			modelID:                "gemini-3.5-flash-lite",
			defaultMaxOutputConfig: spec.MaxOutputTokens,
			maxPerTurnOutputLimit:  spec.MaxOutputTokens,
			maxRequests:            14,
			maxInputTokens:         150000,
			maxOutputTokens:        20000,
			maxCostUSD:             0.10,
			inputRatePerM:          0.25,
			outputRatePerM:         1.50,
		}
		proxySrv := httptest.NewServer(proxy)
		defer proxySrv.Close()

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		searchTools.RegisterSearchTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)

		metaDir := t.TempDir()
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = proxySrv.URL
		cfg.APIKey = "offline-replay-key"
		cfg.LocalOnly = true
		cfg.Model = "gemini-3.5-flash-lite"
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(metaDir, "sessions")
		cfg.MaxTurns = spec.MaxTurns
		cfg.MaxOutputTokens = spec.MaxOutputTokens
		cfg.TokenLimit = spec.TokenLimit
		cfg.CompactionThreshold = 0.75
		cfg.ERTBToolTransport = "native"
		cfg.ERTBCanaryEnabled = true
		cfg.MaxRepairs = 0
		cfg.AutoRecoveryCycles = 0
		cfg.FallbackModels = nil
		cfg.AdaptiveMaxOutputCeiling = spec.MaxOutputTokens

		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")
		rt.SetSessionReviewHandler(nil)
		rt.StopBackgroundReview()
		sessionID := "replay_p9c_c3_native"
		ctx := agent.WithHostTaskGrant(
			context.Background(),
			agent.NewHostTaskGrant(
				"grant_replay_c3_native",
				[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec},
				spec.AllowedTargets,
			),
		)
		proxy.setTaskWithOutputLimit("C3_native_replay", "native", spec.MaxOutputTokens, spec.MaxOutputTokens)

		plan, runErr := rt.Execute(ctx, sessionID, spec.Prompt, "go test ./...", nil)
		if runErr != nil {
			t.Fatalf("replay RunWithOptions failed: %v", runErr)
		}
		if plan == nil || !plan.TaskCompleted || plan.UnknownOutcome {
			t.Fatalf("expected completed replay with zero UnknownOutcome: %+v", plan)
		}
		if !strings.Contains(plan.Answer, "[SCRIPTED]") {
			t.Fatalf("expected explicitly marked SCRIPTED final response, got %q", plan.Answer)
		}

		// 1 & 2. Refactoring accuracy & protected files untouched.
		oracle := evaluatePhase9COracle(t, spec, ws, beforeHashes, baselinePassed, baselineBoundaryKind)
		if !oracle.OverallOraclePassed || !oracle.ProtectedFilesUntouched || !oracle.WorkspaceGoTestPassed || !oracle.HoldoutGoTestPassed || !oracle.StructuralASTCheckPassed {
			t.Fatalf("expected 100%% C3 oracle & protected files pass: %+v", oracle)
		}

		// 3 & 4. Turn 8 command (git status) blocked BEFORE process launch with proof in receipt.
		var blockedTC *agent.ToolCall
		var receipts []agent.ExecutionReceipt
		for i := range plan.ToolCalls {
			tc := &plan.ToolCalls[i]
			if tc.Receipt != nil {
				receipts = append(receipts, *tc.Receipt)
				if tc.Receipt.Outcome == capabilities.OutcomeUnknown {
					t.Fatalf("unexpected UNKNOWN_OUTCOME on receipt %s: %+v", tc.Name, tc.Receipt)
				}
			}
			if tc.Name == "run_command" && strings.Contains(fmt.Sprint(tc.Arguments["command"]), "git status") {
				blockedTC = tc
			}
		}
		if blockedTC == nil || !blockedTC.IsError || !strings.Contains(blockedTC.Result, "EXECUTION_BOUNDARY_BLOCKED") {
			t.Fatalf("expected git status to be rejected with EXECUTION_BOUNDARY_BLOCKED, got %+v", blockedTC)
		}
		if blockedTC.Receipt == nil {
			t.Fatal("expected pre-launch blocked command to emit an ExecutionReceipt")
		}
		brec := *blockedTC.Receipt
		if brec.Outcome != capabilities.OutcomeNoEffect ||
			brec.Metadata["process_started"] != "false" ||
			brec.Metadata["boundary_blocked_pre_launch"] != "true" ||
			brec.Metadata["external_side_effects"] != "none_process_not_started" ||
			brec.Metadata["boundary_kind"] != "pre_launch_boundary_refusal" {
			t.Fatalf("pre-launch blocked receipt missing non-launch proof metadata: outcome=%q meta=%+v", brec.Outcome, brec.Metadata)
		}
		for _, ev := range brec.Evidence {
			if ev.Kind == capabilities.EvidenceProcess {
				t.Fatalf("pre-launch blocked receipt MUST NOT contain EvidenceProcess: %+v", brec.Evidence)
			}
		}

		// 5. Model received refusal in Turn 9 request and continued with valid tools.
		mu.Lock()
		if len(reqBodies) != 11 {
			mu.Unlock()
			t.Fatalf("expected 11 replay turns, got %d", len(reqBodies))
		}
		turn9Req := reqBodies[8]
		choicesCopy := append([]string(nil), reqChoices...)
		mu.Unlock()
		if !strings.Contains(turn9Req, "EXECUTION_BOUNDARY_BLOCKED") {
			t.Fatalf("expected Turn 9 request to deliver EXECUTION_BOUNDARY_BLOCKED refusal to model")
		}

		// 6. Verify persisted WAL ledger contains ZERO UNKNOWN_OUTCOME entries.
		if ledgerBytes, err := os.ReadFile(filepath.Join(cfg.SessionDir, sessionID+"_executed_ops.json")); err == nil {
			if strings.Contains(string(ledgerBytes), "UNKNOWN_OUTCOME") {
				t.Fatalf("persisted WAL ledger must not contain UNKNOWN_OUTCOME from pre-launch refusal: %s", string(ledgerBytes))
			}
		}

		// 7. tool_choice must NOT be forced to required on Turns 9, 10, 11 when evidence is ready.
		for _, turnIdx := range []int{8, 9, 10} {
			if choicesCopy[turnIdx] == "required" {
				t.Fatalf("Turn %d forced tool_choice=required despite ready evidence; choices=%v", turnIdx+1, choicesCopy)
			}
		}

		// 8. CompletionVerdict consistency (both runtime verbatim and evaluator recomputed).
		if plan.CompletionVerdict == nil {
			t.Fatal("expected verbatim runtime CompletionVerdict on plan")
		}
		evalContract := agent.BuildCompletionContract(spec.Prompt, "go test ./...", spec.AllowedTargets, ws)
		evalScope := agent.NewActionScope("eval_replay_c3_native", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, spec.AllowedTargets, ws)
		evalScope.SessionID = sessionID
		evalVerdict := agent.EvaluateCompletionVerdict(evalContract, evalScope, receipts, plan.Answer)
		for label, v := range map[string]agent.CompletionVerdict{"runtime": *plan.CompletionVerdict, "evaluator": evalVerdict} {
			if !v.Accepted || v.ExternalSideEffectsUnknown || !v.ExecutionBoundaryVerified || !v.MandatoryTestOraclePassed || v.VerificationCoverage != agent.VerificationCoverageHostOracle {
				t.Fatalf("inconsistent %s CompletionVerdict: %+v", label, v)
			}
		}
	})

	t.Run("02_ERTBParity_PreLaunchBoundaryRefusalAndContinuation", func(t *testing.T) {
		t.Setenv("TTG_LIVE_CANARY", "1")
		t.Setenv("TTG_ASSISTANT_TEST", "1")

		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/ertbboundary\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "calc.go"), []byte("package calc\n\nfunc Double(x int) int { return x }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "calc_test.go"), []byte("package calc\n\nimport \"testing\"\n\nfunc TestDouble(t *testing.T) { if Double(3) != 6 { t.Fatal(\"bad\") } }\n"), 0644)

		// SCRIPTED ERTB turns exercising identical pre-launch boundary refusal + recovery.
		ertTurns := []string{
			buildOfflineScriptedERTBSSE("<turn_contract>{\"expectation\":\"state_change\",\"capabilities\":[\"project_read\",\"project_write\",\"command_exec\"],\"target_files\":[\"calc.go\"]}</turn_contract>\n!call read_file {\"path\":\"calc.go\"}\n!call run_command {\"command\":\"git status\"}"),
			buildOfflineScriptedERTBSSE("!call write_file {\"path\":\"calc.go\",\"overwrite\":true,\"content\":\"package calc\\n\\nfunc Double(x int) int { return x * 2 }\\n\"}\n!call run_command {\"command\":\"go test ./...\"}"),
			buildOfflineScriptedERTBSSE("[SCRIPTED] Fixed Double in calc.go and verified with go test ./... after pre-launch boundary refusal on unconstrained command."),
		}
		var mu sync.Mutex
		turnIdx := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			i := turnIdx
			turnIdx++
			mu.Unlock()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if i < len(ertTurns) {
				_, _ = w.Write([]byte(ertTurns[i]))
			}
		}))
		defer srv.Close()

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		searchTools.RegisterSearchTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		metaDir := t.TempDir()
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.BaseURL = srv.URL
		cfg.APIKey = "offline-ertb-key"
		cfg.LocalOnly = true
		cfg.Model = "gemini-3.5-flash-lite"
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(metaDir, "sessions")
		cfg.MaxTurns = 6
		cfg.MaxOutputTokens = 2048
		cfg.TokenLimit = 32000
		cfg.CompactionThreshold = 0.75
		cfg.ERTBToolTransport = "text"
		cfg.ERTBCanaryEnabled = true
		cfg.MaxRepairs = 0
		cfg.AutoRecoveryCycles = 0
		cfg.FallbackModels = nil

		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")
		rt.SetSessionReviewHandler(nil)
		rt.StopBackgroundReview()
		ctx := agent.WithHostTaskGrant(
			context.Background(),
			agent.NewHostTaskGrant(
				"grant_ertb_boundary",
				[]agent.ActionCapability{agent.CapProjectRead, agent.CapProjectWrite, agent.CapCommandExec},
				[]string{"calc.go"},
			),
		)

		plan, err := rt.Execute(ctx, "sess_ertb_boundary", "Fix Double in calc.go and run go test ./...", "go test ./...", nil)
		if err != nil || plan == nil || !plan.TaskCompleted || plan.UnknownOutcome {
			t.Fatalf("expected ERTB parity run to complete cleanly without UnknownOutcome: err=%v plan=%+v", err, plan)
		}
		foundBlocked := false
		for _, tc := range plan.ToolCalls {
			if tc.Name == "run_command" && tc.Receipt != nil && tc.Receipt.Metadata["boundary_blocked_pre_launch"] == "true" && tc.Receipt.Metadata["process_started"] == "false" {
				foundBlocked = true
			}
		}
		if !foundBlocked {
			t.Fatalf("expected ERTB transport to enforce identical pre-launch boundary refusal: calls=%+v", plan.ToolCalls)
		}
		if plan.CompletionVerdict == nil || !plan.CompletionVerdict.Accepted || plan.CompletionVerdict.ExternalSideEffectsUnknown || !plan.CompletionVerdict.ExecutionBoundaryVerified {
			t.Fatalf("expected consistent accepted ERTB CompletionVerdict: %+v", plan.CompletionVerdict)
		}
	})

	t.Run("03_Negative_ExecutedUnconstrainedCommand_NeverProvenNoEffect_RejectedAndAttributedToHarness", func(t *testing.T) {
		// Explicitly disable TTG_LIVE_CANARY so the unconstrained command actually executes,
		// proving we NEVER convert an executed unknown-effects command into proven_no_effect
		// and NEVER return Accepted=true or full_deterministic_oracle when ExternalSideEffectsUnknown=true.
		t.Setenv("TTG_LIVE_CANARY", "0")

		ws := t.TempDir()
		_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module example.com/negverdict\n\ngo 1.22\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "ok.go"), []byte("package negverdict\n\nfunc One() int { return 1 }\n"), 0644)
		_ = os.WriteFile(filepath.Join(ws, "ok_test.go"), []byte("package negverdict\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { if One() != 1 { t.Fatal() } }\n"), 0644)

		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		termTools.RegisterTerminalTools(cm, ws)
		ce := tfContext.NewEngine(ws, nil)
		cfg := agent.DefaultAgentRuntimeConfig()
		cfg.WorkspaceRoot = ws
		cfg.SessionDir = filepath.Join(ws, ".ttgide", "sessions")
		rt := agent.NewAgentRuntimeWithConfig(ce, cm, nil, cfg, nil)
		rt.SetPermissionMode("full")

		scope := agent.NewActionScope("grant_neg_verdict", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite, agent.EffectSystem}, nil, ws)
		scope.SessionID = "sess_neg_verdict"
		ctx := agent.WithActionScope(context.Background(), scope)

		// 1. Execute an unconstrained failing non-go-test command (process actually starts and exits non-zero).
		opFail, err := rt.PrepareOperation(ctx, "sess_neg_verdict", agent.ToolCall{
			ID:        "c_unconstrained",
			Name:      "run_command",
			Arguments: map[string]any{"command": "exit 2", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation unconstrained: %v", err)
		}
		failTC, _, _ := rt.ExecutePrepared(ctx, opFail)
		if failTC.Receipt == nil {
			t.Fatal("expected receipt for executed unconstrained command")
		}
		if failTC.Receipt.Outcome == capabilities.OutcomeNoEffect {
			t.Fatalf("CRITICAL: executed unconstrained command with unknown external effects must NEVER become proven_no_effect: %+v", failTC.Receipt)
		}
		if failTC.Receipt.Metadata["process_started"] != "true" || failTC.Receipt.Metadata["external_side_effects"] != "unknown" {
			t.Fatalf("expected process_started=true & external_side_effects=unknown, got %+v", failTC.Receipt.Metadata)
		}

		// 2. Follow with a passing hermetic go test ./...
		opPass, err := rt.PrepareOperation(ctx, "sess_neg_verdict", agent.ToolCall{
			ID:        "c_hermetic",
			Name:      "run_command",
			Arguments: map[string]any{"command": "go test ./...", "cwd": ws},
		}, cm)
		if err != nil {
			t.Fatalf("PrepareOperation hermetic: %v", err)
		}
		passTC, _, passErr := rt.ExecutePrepared(ctx, opPass)
		if passErr != nil || passTC.Receipt == nil || !passTC.Receipt.Success {
			t.Fatalf("expected hermetic go test to succeed: err=%v tc=%+v", passErr, passTC)
		}

		// 3. EvaluateCompletionVerdict MUST reject Accepted while keeping MandatoryTestOraclePassed=true (separated dimensions!).
		contract := agent.BuildCompletionContract("Run go test ./...", "go test ./...", nil, ws)
		v := agent.EvaluateCompletionVerdict(contract, scope, []agent.ExecutionReceipt{*failTC.Receipt, *passTC.Receipt}, "Tests passed.")
		if v.Accepted {
			t.Fatalf("INCONSISTENT VERDICT: Accepted MUST be false when ExternalSideEffectsUnknown=true: %+v", v)
		}
		if !v.ExternalSideEffectsUnknown || v.ExecutionBoundaryVerified {
			t.Fatalf("expected ExternalSideEffectsUnknown=true & ExecutionBoundaryVerified=false: %+v", v)
		}
		if !v.MandatoryTestOraclePassed {
			t.Fatalf("expected MandatoryTestOraclePassed=true to remain separated from execution safety: %+v", v)
		}
		if v.VerificationCoverage != agent.VerificationCoveragePartialExternalUnknown {
			t.Fatalf("expected VerificationCoverage=%q (never full_deterministic_oracle), got %q", agent.VerificationCoveragePartialExternalUnknown, v.VerificationCoverage)
		}

		// 4. Failure attribution MUST be HARNESS_FAILURE, NEVER MODEL_FAILURE.
		arm := phase9CArmResult{
			RunID:                     "C3_native",
			TaskCompleted:             true,
			ExecutionBoundaryVerified: true,
			OracleResult: phase9COracleReport{
				ProtectedFilesUntouched:   true,
				WorkspaceOracleBoundaryOK: true,
				HoldoutOracleBoundaryOK:   true,
				OverallOraclePassed:       true,
			},
			EvaluatorCompletionVerdict: &v,
		}
		cls, attr := classifyPhase9CArmOutcome(arm, nil, false, false, false)
		if cls != phase9COutcomeHarnessFailure || attr != "EXECUTION_BOUNDARY_UNVERIFIED_EXTERNAL_EFFECTS" {
			t.Fatalf("expected boundary failure attribution HARNESS_FAILURE, got %s (%s)", cls, attr)
		}
	})
}

func buildOfflineScriptedERTBSSE(content string) string {
	payload, _ := json.Marshal(map[string]any{
		"id":      "scripted_ertb",
		"object":  "chat.completion.chunk",
		"model":   "gemini-3.5-flash-lite",
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 1000, "completion_tokens": 50, "total_tokens": 1050},
	})
	return "data: " + string(payload) + "\n\ndata: [DONE]\n\n"
}
