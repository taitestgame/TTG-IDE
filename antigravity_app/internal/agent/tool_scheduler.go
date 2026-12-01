// ============================================================================
// TỆP: internal/agent/tool_scheduler.go
// MỤC ĐÍCH: Bộ lập lịch thực thi công cụ (Tool Scheduler), tự động gom nhóm các
//           lệnh chỉ đọc để chạy song song và tách các lệnh ghi chạy tuần tự.
// ============================================================================

package agent

import (
	"context"
	"strings"
	"sync"
)

// ToolBatchKind defines whether a segment runs concurrently or sequentially.
type ToolBatchKind string

const (
	BatchKindParallel   ToolBatchKind = "parallel"
	BatchKindSequential ToolBatchKind = "sequential"
)

// ToolBatchSegment represents an ordered group of tool calls.
// [ToolBatchSegment] Cấu trúc dữ liệu (struct) biểu diễn công cụ (Tool Call) batch segment (internal/agent/tool_scheduler.go).
type ToolBatchSegment struct {
	Kind  ToolBatchKind `json:"kind"`
	Calls []ToolCall    `json:"calls"`
}

var neverParallelTools = map[string]bool{
	"ask_question":        true,
	"attempt_completion":  true,
	"spawn_subagent":      true,
	"manage_subagent":     true,
	"remember_preference": true,
	"remember_lesson":     true,
}

var parallelSafeTools = map[string]bool{
	"read_file":         true,
	"list_dir":          true,
	"list_files":        true,
	"grep_search":       true,
	"find_files":        true,
	"search_code":       true,
	"extract_symbols":   true,
	"web_search":        true,
	"fetch_web_request": true,
	"fetch_web_browser": true,
	"vision_analyze":    true,
	"skill_view":        true,
	"skills_list":       true,
	"session_search":    true,
	"diagnose_session":  true,
	"tool_search":       true,
	"tool_describe":     true,
}

// PlanToolBatchSegments partitions model tool calls into maximal parallel runs
// and safe sequential barriers.
// [PlanToolBatchSegments] Tác dụng: Xử lý nghiệp vụ kế hoạch thực thi (Plan) công cụ (Tool Call) batch segments | Gọi tới: extendSequential, closeParallel.
func PlanToolBatchSegments(calls []ToolCall, _ string) []ToolBatchSegment {
	if len(calls) == 0 {
		return nil
	}
	if len(calls) == 1 {
		return []ToolBatchSegment{{Kind: BatchKindSequential, Calls: calls}}
	}

	var segments []ToolBatchSegment
	var current []ToolCall

	extendSequential := func(c ToolCall) {
		if len(segments) > 0 && segments[len(segments)-1].Kind == BatchKindSequential {
			segments[len(segments)-1].Calls = append(segments[len(segments)-1].Calls, c)
		} else {
			segments = append(segments, ToolBatchSegment{Kind: BatchKindSequential, Calls: []ToolCall{c}})
		}
	}

	closeParallel := func() {
		if len(current) >= 2 {
			segments = append(segments, ToolBatchSegment{Kind: BatchKindParallel, Calls: current})
		} else if len(current) == 1 {
			extendSequential(current[0])
		}
		current = nil
	}

	for _, tc := range calls {
		name := strings.TrimSpace(tc.Name)
		if neverParallelTools[name] || !parallelSafeTools[name] {
			closeParallel()
			extendSequential(tc)
			continue
		}
		current = append(current, tc)
	}

	closeParallel()
	return segments
}

// ExecuteToolSegments runs the planned segments: parallel segments run concurrently
// up to maxConcurrency (default 8) while sequential segments run step-by-step.
// Emission ordering of the original calls is preserved 100%.
// [ExecuteToolSegments] Tác dụng: Thực thi tác vụ công cụ (Tool Call) segments | Gọi tới: ctx.Err, Error, execFunc, wg.Wait.
func ExecuteToolSegments(
	ctx context.Context,
	segments []ToolBatchSegment,
	execFunc func(ctx context.Context, tc ToolCall) ToolCall,
	maxConcurrency int,
) []ToolCall {
	if maxConcurrency <= 0 {
		maxConcurrency = 8
	}

	totalCalls := 0
	for _, seg := range segments {
		totalCalls += len(seg.Calls)
	}
	results := make([]ToolCall, 0, totalCalls)

	for _, seg := range segments {
		if seg.Kind == BatchKindSequential || len(seg.Calls) <= 1 {
			for _, tc := range seg.Calls {
				if ctx.Err() != nil {
					tc.IsError = true
					tc.Result = "Tool execution cancelled: " + ctx.Err().Error()
					results = append(results, tc)
					continue
				}
				results = append(results, execFunc(ctx, tc))
			}
			continue
		}

		segResults := make([]ToolCall, len(seg.Calls))
		sem := make(chan struct{}, maxConcurrency)
		var wg sync.WaitGroup

		for i, tc := range seg.Calls {
			wg.Add(1)
			go func(idx int, call ToolCall) {
				defer wg.Done()
				if ctx.Err() != nil {
					call.IsError = true
					call.Result = "Tool execution cancelled: " + ctx.Err().Error()
					segResults[idx] = call
					return
				}
				select {
				case <-ctx.Done():
					call.IsError = true
					call.Result = "Tool execution cancelled: " + ctx.Err().Error()
					segResults[idx] = call
					return
				case sem <- struct{}{}:
					defer func() { <-sem }()
				}
				if ctx.Err() != nil {
					call.IsError = true
					call.Result = "Tool execution cancelled: " + ctx.Err().Error()
					segResults[idx] = call
					return
				}
				segResults[idx] = execFunc(ctx, call)
			}(i, tc)
		}
		wg.Wait()
		results = append(results, segResults...)
	}

	return results
}
