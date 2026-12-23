// ============================================================================
// TỆP: internal/capabilities/types.go
// MỤC ĐÍCH: Khai báo kiểu dùng chung: SubagentTask, ToolDefinition, ToolHandler và Tool.
// LIÊN KẾT: Được capabilities.Manager và mọi gói công cụ (mcp, extensions...) sử dụng.
// ============================================================================

package capabilities

import "context"

// [SubagentTask] Cấu trúc dữ liệu (struct) biểu diễn Agent nhánh (Subagent) task (internal/capabilities/types.go).
type SubagentTask struct {
	Task, Instructions string
}

// EffectKind phân loại tác động thực tế của một công cụ trong Capability Registry (Harness 2.0).
type EffectKind string

const (
	EffectRead      EffectKind = "read"
	EffectFileWrite EffectKind = "file_write"
	EffectSchedule  EffectKind = "schedule"
	EffectExternal  EffectKind = "external_mutation"
	EffectSystem    EffectKind = "system_control"
)

// ToolDescriptor mô tả khả năng và loại tác động của công cụ được đăng ký trong Registry của Harness 2.0.
type ToolDescriptor struct {
	ID               string       `json:"id"`
	Effects          []EffectKind `json:"effects"`
	RequiresApproval bool         `json:"requiresApproval"`
}

// ToolDefinition mô tả định nghĩa và schema của một công cụ dành cho AI Agent
// [ToolDefinition] Cấu trúc dữ liệu (struct) biểu diễn công cụ (Tool Call) definition (internal/capabilities/types.go).
type ToolDefinition struct {
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	Category          string            `json:"category"` // Phân loại: "fs", "terminal", "search", "git", "browser", "mcp"
	Parameters        map[string]any    `json:"parameters"`
	ResultFields      map[string]string `json:"-"`            // Optional host-only closed object schema for read-only results.
	RequiresAuth      bool              `json:"requiresAuth"` // Các tác vụ can thiệp sâu đòi hỏi xác nhận từ người dùng
	Deferred          bool              `json:"deferred,omitempty"`
	Effects           []EffectKind      `json:"effects,omitempty"`
	LocalAgentDesktop bool              `json:"-"` // Set by the host for the built-in CLI adapter only.
}

// ToolHandler là hàm thực thi logic cho từng công cụ
type ToolHandler func(ctx context.Context, args map[string]any) (string, error)

// ToolReconciler kiểm tra trạng thái thực tế của một thao tác bị gián đoạn giữa chừng (UNKNOWN_OUTCOME) sau khi crash.
// Trả về (committed=true, resultSummary, nil) nếu thao tác thực sự đã hoàn tất trước khi crash;
// trả về (committed=false, "", nil) nếu xác nhận chắc chắn thao tác chưa diễn ra;
// trả về error nếu không thể xác định trạng thái (khi đó Runtime giữ nguyên UNKNOWN_OUTCOME và tuyệt đối không chạy lại).
type ToolReconciler func(ctx context.Context, operationID string, args map[string]any) (committed bool, resultSummary string, err error)

// Tool đại diện cho một công cụ đã được đăng ký vào hệ thống
// [Tool] Cấu trúc dữ liệu (struct) biểu diễn công cụ (Tool Call) (internal/capabilities/types.go).
type Tool struct {
	Definition ToolDefinition
	Handler    ToolHandler
	Reconciler ToolReconciler
}

type operationMetaContextKey struct{}

// OperationExecutionMeta truyền định danh thực thi (RequestID, OperationID, AttemptID) qua context.Context
// xuống Executor/Handler mà KHÔNG làm bẩn map tham số JSON của công cụ.
type OperationExecutionMeta struct {
	TaskID      string `json:"taskId,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Epoch       uint64 `json:"epoch,omitempty"`
	Revision    uint64 `json:"revision,omitempty"`
	RequestID   string `json:"requestId"`
	OperationID string `json:"operationId"`
	AttemptID   string `json:"attemptId"`
}

// WithOperationExecutionMeta gắn thông tin định danh thực thi vào context.Context.
func WithOperationExecutionMeta(ctx context.Context, meta OperationExecutionMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, operationMetaContextKey{}, meta)
}

// OperationMetaFromContext trích xuất OperationExecutionMeta từ context.Context (nếu có).
func OperationMetaFromContext(ctx context.Context) (OperationExecutionMeta, bool) {
	if ctx == nil {
		return OperationExecutionMeta{}, false
	}
	meta, ok := ctx.Value(operationMetaContextKey{}).(OperationExecutionMeta)
	return meta, ok
}
