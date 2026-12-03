// ============================================================================
// TỆP: internal/agent/types.go
// MỤC ĐÍCH: Định nghĩa các kiểu dữ liệu cốt lõi (Mode, AgentStatus, Plan,
//           ToolCall, AgentRuntimeConfig, MultiAIConfig) và các alias kết nối
//           tới các gói con (credentials, billing, effort).
// ============================================================================

package agent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"ttgide/internal/agent/billing"
	"ttgide/internal/agent/credentials"
	"ttgide/internal/agent/effort"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	gitTool "ttgide/internal/capabilities/tools/git"
	searchTool "ttgide/internal/capabilities/tools/search"
	termTool "ttgide/internal/capabilities/tools/terminal"
	webTool "ttgide/internal/capabilities/tools/web"
	tfContext "ttgide/internal/context"
)

// =============================================================================
// CORE TYPES, RUNTIME CONFIG & MULTI-AI DEFINITIONS
// =============================================================================

// -----------------------------------------------------------------------------
// Section: types.go
// -----------------------------------------------------------------------------

// Mode đại diện cho chế độ hoạt động của TTG IDE
type Mode string

const (
	ModeIDE     Mode = "ide" // Chế độ IDE truyền thống cho lập trình viên
	ModeVibe    Mode = "vibe"
	ModeMultiAI Mode = "multi_ai" // Chế độ Vibe Coding tự nhiên cho người mới
)

// AgentStatus thể hiện trạng thái trong vòng lặp thực thi của AI Agent
type AgentStatus string

const (
	StatusIdle             AgentStatus = "idle"              // Trạng thái nghỉ / chờ lệnh
	StatusPlanning         AgentStatus = "planning"          // Đang phân tích và lập kế hoạch
	StatusExecuting        AgentStatus = "executing"         // Đang chạy các công cụ / viết code
	StatusVerifying        AgentStatus = "verifying"         // Đang chạy kiểm thử / build
	StatusRepairing        AgentStatus = "repairing"         // Đang tự sửa lỗi sau khi test fail (Self-Healing)
	StatusAwaitingApproval AgentStatus = "awaiting_approval" // Chờ người dùng duyệt lệnh nguy hiểm (Safety Gate)
	StatusHaltedUncertain  AgentStatus = "halted_uncertain"  // Dừng an toàn do thao tác trước bị ngắt ở trạng thái UNKNOWN_OUTCOME
	StatusSuccess          AgentStatus = "success"           // Hoàn thành xuất sắc
	StatusFailed           AgentStatus = "failed"            // Thực thi thất bại
	StatusRolledBack       AgentStatus = "rolled_back"       // Đã rollback khôi phục lại mã nguồn
)

// Message đại diện cho một tin nhắn hội thoại giữa Người dùng và Agent
// [Message] Cấu trúc dữ liệu (struct) biểu diễn tin nhắn hội thoại (internal/agent/types.go).
type Message struct {
	ID        string     `json:"id"`
	SessionID string     `json:"sessionId"`
	Sender    string     `json:"sender"` // "user", "agent", "system", "tool"
	Content   string     `json:"content"`
	ToolCalls []ToolCall `json:"toolCalls,omitempty"`
	Timestamp time.Time  `json:"timestamp"`
}

const (
	PlanApprovalDraft     = "draft"
	PlanApprovalApproved  = "approved"
	PlanApprovalCompleted = "completed"
)

// Plan đại diện cho kế hoạch thực thi tổng thể do Planner lập ra
// [Plan] Cấu trúc dữ liệu (struct) biểu diễn kế hoạch thực thi (Plan) (internal/agent/types.go).
type Plan struct {
	ID                        string                        `json:"id"`
	Goal                      string                        `json:"goal"`
	Summary                   string                        `json:"summary,omitempty"`
	Assumptions               []string                      `json:"assumptions,omitempty"`
	AcceptanceCriteria        []string                      `json:"acceptanceCriteria,omitempty"`
	Steps                     []PlanStep                    `json:"steps"`
	CurrentStep               int                           `json:"currentStep"`
	ApprovalStatus            string                        `json:"approvalStatus,omitempty"`
	ApprovedAt                time.Time                     `json:"approvedAt,omitempty"`
	CheckpointID              string                        `json:"checkpointId,omitempty"`
	Answer                    string                        `json:"answer,omitempty"`
	Thinking                  string                        `json:"thinking,omitempty"`
	ToolCalls                 []ToolCall                    `json:"toolCalls,omitempty"`
	TaskStatus                string                        `json:"taskStatus,omitempty"`
	StopReason                ExecutionStopReason           `json:"stopReason,omitempty"`
	TaskCompleted             bool                          `json:"taskCompleted"`
	ProviderFailure           *ProviderFailureDetails       `json:"providerFailure,omitempty"`
	ExecutionEvidenceVerified bool                          `json:"executionEvidenceVerified,omitempty"`
	SemanticQuality           string                        `json:"semanticQuality,omitempty"`
	VerificationCoverage      string                        `json:"verificationCoverage,omitempty"`
	UnknownOutcome            bool                          `json:"unknownOutcome,omitempty"`
	CompletionContract        *CompletionContract           `json:"completionContract,omitempty"`
	CompletionVerdict         *CompletionVerdict            `json:"completionVerdict,omitempty"`
	GoalLedger                *GoalLedger                   `json:"goalLedger,omitempty"`
	AuthoritativeReport       *HostAuthoritativeReport      `json:"authoritativeReport,omitempty"`
	StructuredEvidence        *HostStructuredEvidenceLedger `json:"structuredEvidence,omitempty"`
	ReasoningTelemetry        map[string]any                `json:"reasoningTelemetry,omitempty"`
	// Artifacts are files written by a mutating tool during this run only.
	// Callers send these outward; nothing else is inferred from answer text.
	Artifacts []string  `json:"artifacts,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

type ProviderFailureDetails struct {
	Provider   string `json:"provider"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Message    string `json:"message"`
	StopReason string `json:"stopReason"`
}

// IsApproved reports whether the host/user explicitly approved this structured plan for execution.
func (p *Plan) IsApproved() bool {
	return p != nil && len(p.Steps) > 0 && strings.EqualFold(strings.TrimSpace(p.ApprovalStatus), PlanApprovalApproved)
}

// PlanStep là một bước hành động nguyên tử trong Kế hoạch
// [PlanStep] Cấu trúc dữ liệu (struct) biểu diễn kế hoạch thực thi (Plan) step (internal/agent/types.go).
type PlanStep struct {
	ID           int         `json:"id"`
	Title        string      `json:"title,omitempty"`
	Description  string      `json:"description"`
	Files        []string    `json:"files,omitempty"`
	Verification string      `json:"verification,omitempty"`
	Status       AgentStatus `json:"status"` // pending, executing, success, failed
	Tool         string      `json:"tool,omitempty"`
	Input        any         `json:"input,omitempty"`
	Result       string      `json:"result,omitempty"`
	Error        string      `json:"error,omitempty"`
}

// EffectKind và ToolDescriptor ánh xạ trực tiếp từ Capability Registry của Harness 2.0.
type EffectKind = capabilities.EffectKind
type ToolDescriptor = capabilities.ToolDescriptor

const (
	EffectRead      = capabilities.EffectRead
	EffectFileWrite = capabilities.EffectFileWrite
	EffectSchedule  = capabilities.EffectSchedule
	EffectExternal  = capabilities.EffectExternal
	EffectSystem    = capabilities.EffectSystem
)

// ExecutionReceipt là biên nhận thực thi có cấu trúc do ResearchHarness20 / Capability Executor cấp sau khi chạy Tool.
// Completion Verifier sử dụng ExecutionReceipt để đối chiếu kết quả thực tế với CompletionContract, không dò từ khóa cảm tính.
type ExecutionReceipt struct {
	Outcome               capabilities.EffectOutcome                  `json:"outcome,omitempty"`
	Operation             *capabilities.OperationExecutionMeta        `json:"operation,omitempty"`
	Evidence              []capabilities.EvidenceRecord               `json:"evidence,omitempty"`
	CallID                string                                      `json:"callId"`
	ToolID                string                                      `json:"toolId"`
	CanonicalID           string                                      `json:"canonicalId"`
	Effects               []EffectKind                                `json:"effects"`
	Arguments             map[string]any                              `json:"arguments,omitempty"`
	Success               bool                                        `json:"success"`
	Verified              bool                                        `json:"verified"`
	TargetObject          string                                      `json:"targetObject,omitempty"`
	WorkspaceRoot         string                                      `json:"workspaceRoot,omitempty"`
	CanonicalTarget       string                                      `json:"canonicalTarget,omitempty"`
	ArtifactDomain        string                                      `json:"artifactDomain,omitempty"`
	SessionID             string                                      `json:"sessionId,omitempty"`
	RootTaskID            string                                      `json:"rootTaskId,omitempty"`
	ChildTaskID           string                                      `json:"childTaskId,omitempty"`
	OperationID           string                                      `json:"operationId,omitempty"`
	PostimageSHA256       string                                      `json:"postimageSha256,omitempty"`
	AuthoritativeVerdicts []capabilities.AuthoritativeVerdictEvidence `json:"authoritativeVerdicts,omitempty"`
	Metadata              map[string]string                           `json:"metadata,omitempty"`
	Error                 string                                      `json:"error,omitempty"`
}

// ToolCall đại diện cho một yêu cầu kích hoạt công cụ của AI Agent
// [ToolCall] Cấu trúc dữ liệu (struct) biểu diễn công cụ (Tool Call) call (internal/agent/types.go).
type ToolCall struct {
	hostResult         *ResultHandle // Process-local result authority, excluded from JSON.
	hostExecution      *capabilities.OperationExecutionMeta
	hostHandlerSuccess bool
	hostOutcome        capabilities.EffectOutcome
	hostReconciled     bool
	hostEvidence       *capabilities.ToolEvidence // host-only provenance, never model JSON
	hostCmdDimensions  *commandReconciliationResult
	hostWorkspaceRoot  string
	hostScratchDir     string
	hostResolvedTarget string
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	ToolAction         string            `json:"toolAction,omitempty"`
	ToolSummary        string            `json:"toolSummary,omitempty"`
	Arguments          map[string]any    `json:"arguments"`
	ExtraContent       any               `json:"extra_content,omitempty"`
	Result             string            `json:"result,omitempty"`
	IsError            bool              `json:"isError,omitempty"`
	DurationMs         int               `json:"durationMs,omitempty"`
	Receipt            *ExecutionReceipt `json:"receipt,omitempty"`
}

// Checkpoint đại diện cho một điểm sao lưu mã nguồn an toàn trước khi chỉnh sửa
// [Checkpoint] Cấu trúc dữ liệu (struct) biểu diễn điểm sao lưu (Checkpoint) (internal/agent/types.go).
type Checkpoint struct {
	ID            string    `json:"id"`
	SessionID     string    `json:"sessionId"`
	Description   string    `json:"description"`
	Files         []string  `json:"files"`
	ModifiedFiles []string  `json:"modifiedFiles,omitempty"`
	CreatedFiles  []string  `json:"createdFiles,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
}

// AgentEvent đại diện cho sự kiện thời gian thực được stream lên giao diện người dùng
// [AgentEvent] Cấu trúc dữ liệu (struct) biểu diễn Agent tự hành sự kiện hệ thống (internal/agent/types.go).
type AgentEvent struct {
	WorkspaceRoot string `json:"workspaceRoot,omitempty"`
	Type          string `json:"type"` // "status", "thought", "plan", "tool_start", "tool_end", "error", "checkpoint", "repair"
	SessionID     string `json:"sessionId"`
	Payload       any    `json:"payload"`
}

// AgentRuntimeSnapshot is an immutable copy of the conversation state used by
// the Go runtime. Active execution is informational and is never restored.
// [AgentRuntimeSnapshot] Cấu trúc dữ liệu (struct) biểu diễn Agent tự hành bộ thực thi AgentRuntime snapshot (internal/agent/types.go).
type AgentRuntimeSnapshot struct {
	SessionID    string           `json:"sessionId"`
	Messages     []map[string]any `json:"messages"`
	TouchedFiles []string         `json:"touchedFiles,omitempty"`
	Plan         *Plan            `json:"plan,omitempty"`
	Running      bool             `json:"running"`
}

// -----------------------------------------------------------------------------
// Section: config.go
// -----------------------------------------------------------------------------

// CheckpointProvider định nghĩa giao diện tương tác với cơ chế Checkpoint & Rollback
// [CheckpointProvider] Giao diện (interface) định nghĩa hợp đồng phương thức cho điểm sao lưu (Checkpoint) nhà cung cấp AI (Provider) (internal/agent/types.go).
type CheckpointProvider interface {
	CreateCheckpoint(sessionID, desc string, filePaths []string) (*Checkpoint, error)
	ExtendCheckpoint(checkpointID string, filePaths []string) (*Checkpoint, error)
	Rollback(checkpointID string) error
}

// Optional additive checkpoint port. Only independently read-back writes may
// become the expected postimage for rollback; legacy providers remain usable.
type CheckpointCommitRecorder interface {
	RecordCommittedFiles(checkpointID string, hashes map[string]string) error
}

// StoredSessionMessage is the persistence-neutral shape consumed by the agent core.
// [StoredSessionMessage] Cấu trúc dữ liệu (struct) biểu diễn stored phiên hội thoại (Session) tin nhắn hội thoại (internal/agent/types.go).
type StoredSessionMessage struct {
	ID            string
	Sender        string
	Content       string
	ToolCallsJSON string
}

// SessionStore lets a host provide durable conversation history without coupling
// the agent runtime to a database or desktop framework.
// [SessionStore] Giao diện (interface) định nghĩa hợp đồng phương thức cho phiên hội thoại (Session) store (internal/agent/types.go).
type SessionStore interface {
	LoadSessionMessages(sessionID string) ([]StoredSessionMessage, error)
}

// SessionCompactionStore is an optional extension of SessionStore for persisting
// structured CompactionState across application restarts independently of messages[0].
type SessionCompactionStore interface {
	LoadSessionCompaction(sessionID string) (string, error)
	SaveSessionCompaction(sessionID, stateJSON string) error
}

// SessionCompactionCASStore extends SessionCompactionStore with optimistic CAS revision control
// so stale snapshots can never overwrite newer compactions or fact revocations.
type SessionCompactionCASStore interface {
	SessionCompactionStore
	LoadSessionCompactionWithRevision(sessionID string) (stateJSON string, revision int64, err error)
	SaveSessionCompactionCAS(sessionID, stateJSON string, expectedRevision int64) (newRevision int64, err error)
}

// [SessionInterruptionWriter] Giao diện (interface) định nghĩa hợp đồng phương thức cho phiên hội thoại (Session) interruption writer (internal/agent/types.go).
type SessionInterruptionWriter interface {
	SaveSessionInterruption(sessionID, workspace string) error
}

// [StoredSessionHistoryMessage] Cấu trúc dữ liệu (struct) biểu diễn stored phiên hội thoại (Session) lịch sử ngữ cảnh tin nhắn hội thoại (internal/agent/types.go).
type StoredSessionHistoryMessage struct {
	Sender        string
	Content       string
	ToolCallsJSON string
}

// [SessionHistoryWriter] Giao diện (interface) định nghĩa hợp đồng phương thức cho phiên hội thoại (Session) lịch sử ngữ cảnh writer (internal/agent/types.go).
type SessionHistoryWriter interface {
	SaveSessionHistory(sessionID, parentSessionID, title string, messages []StoredSessionHistoryMessage) error
}

// [DefaultOutputTokenLimit] Tác dụng: Xử lý nghiệp vụ default output Token giới hạn | Tệp: internal/agent/types.go.
func DefaultOutputTokenLimit(baseURL string) int {
	lower := strings.ToLower(baseURL)
	if strings.Contains(lower, "api.groq.com") {
		return 768
	}
	if strings.Contains(lower, "generativelanguage.googleapis.com") || strings.Contains(lower, "aiplatform.googleapis.com") {
		return 8192
	}
	return 4096
}

// AgentRuntimeConfig contains model, safety, context and session runtime settings.
// [AgentRuntimeConfig] Cấu trúc dữ liệu (struct) biểu diễn Agent tự hành bộ thực thi AgentRuntime cấu hình hệ thống (internal/agent/types.go).
type AgentRuntimeConfig struct {
	HarnessProfile           HarnessProfile       `json:"harnessProfile,omitempty"`
	CompactFailureCapsules   bool                 `json:"compactFailureCapsules,omitempty"` // research opt-in; no authority or parser change
	LocalOnly                bool                 `json:"localOnly,omitempty"`
	AllowedRedirectHosts     []string             `json:"allowedRedirectHosts,omitempty"`
	QuotaGroup               string               `json:"quotaGroup,omitempty"`
	QuotaScopeMode           string               `json:"quotaScopeMode,omitempty"`
	Timeouts                 RuntimeTimeoutPolicy `json:"timeouts,omitempty"`
	Model                    string               `json:"model"`
	ModelConfigID            string               `json:"modelConfigId,omitempty"`
	ProviderID               string               `json:"providerId,omitempty"`
	ProviderName             string               `json:"providerName,omitempty"`
	ImageInputMode           string               `json:"imageInputMode,omitempty"`
	MaxTurns                 int                  `json:"maxTurns"`
	MaxRepairs               int                  `json:"maxRepairs"`
	SafetyMode               string               `json:"safetyMode"` // "strict", "balanced", "yolo"
	TokenLimit               int                  `json:"tokenLimit"`
	CompactionThreshold      float64              `json:"compactionThreshold"`
	MaxOutputTokens          int                  `json:"maxOutputTokens"`
	AdaptiveMaxOutputCeiling int                  `json:"adaptiveMaxOutputCeiling,omitempty"`
	ReasoningEffort          string               `json:"reasoningEffort,omitempty"`
	AutoRecoveryCycles       int                  `json:"autoRecoveryCycles"`
	BaseURL                  string               `json:"baseUrl"`
	APIKey                   string               `json:"apiKey"`
	ProxyURL                 string               `json:"proxyUrl"`
	SessionDir               string               `json:"sessionDir"`
	ToolSearchDefer          []string             `json:"toolSearchDefer,omitempty"`
	WorkspaceRoot            string               `json:"-"`
	SupportsVision           *bool                `json:"supportsVision,omitempty"`
	FallbackModels           []MultiAIConfig      `json:"fallbackModels,omitempty"`
	SubagentModel            *MultiAIConfig       `json:"subagentModel,omitempty"`
	EscalationModel          *MultiAIConfig       `json:"escalationModel,omitempty"`
	// VisionModel is the auxiliary route that describes attached images when
	// the main model cannot see them. Nil keeps the main route.
	VisionModel               *MultiAIConfig `json:"visionModel,omitempty"`
	SubagentWorktreeIsolation bool           `json:"subagentWorktreeIsolation,omitempty"`
	// UseLegacyOrchestrator is an orchestration compatibility/rollback switch that disables
	// DiagnosticPivotEngine multi-strategy pivoting (falling back to bounded legacy continuation)
	// while keeping shared safety foundations (PromptProjector, GoalLedger, ToolBroker,
	// Unified CompletionEvaluator, and the single ERTB Next execution engine) active.
	UseLegacyOrchestrator bool `json:"useLegacyOrchestrator,omitempty"`
	// ShadowReplayMode executes OrchestratorV2 strictly offline from ShadowReplayRecording
	// (recorded model outputs, tool results, and receipts), blocking ALL live model API calls,
	// network tools, MCP dispatch, mutations, and duplicate side effects (0 outbound requests).
	ShadowReplayMode      bool                   `json:"shadowReplayMode,omitempty"`
	ShadowReplayRecording *ShadowReplayRecording `json:"shadowReplayRecording,omitempty"`
	// ERTBShadowEnabled controls Phase 1 passive ERTB Hybrid Shadow Mode observation (default false).
	ERTBShadowEnabled bool `json:"ertbShadowEnabled,omitempty"`
	// ERTBCanaryEnabled controls Phase 2 Canary execution of ERTB-Ultra Unified via hanesstool Legacy Adapter (default false).
	ERTBCanaryEnabled bool `json:"ertbCanaryEnabled,omitempty"`
	// Native transport keeps ERTB execution/authorization while removing model-authored text framing.
	ERTBToolTransport      string                      `json:"ertbToolTransport,omitempty"`
	AssistantPromptProfile string                      `json:"assistantPromptProfile,omitempty"`
	AssistantPersonality   *AssistantPersonalityConfig `json:"assistantPersonality,omitempty"`
	ImageBackendConfigured bool                        `json:"imageBackendConfigured,omitempty"`
	SchedulerConfigured    bool                        `json:"schedulerConfigured,omitempty"`
}

// DefaultAgentRuntimeConfig returns the default AI bridge configuration.
// [DefaultAgentRuntimeConfig] Tác dụng: Xử lý nghiệp vụ default Agent tự hành bộ thực thi AgentRuntime cấu hình hệ thống | Gọi tới: os.Getenv, os.LookupEnv, DefaultOutputTokenLimit.
func DefaultAgentRuntimeConfig() AgentRuntimeConfig {
	model := os.Getenv("AI_MODEL")
	if model == "" {
		model = "glm-5.3-flash-free"
	}

	apiKey := os.Getenv("OPENAI_API_KEY")
	if apiKey == "" {
		apiKey = os.Getenv("AI_API_KEY")
	}

	baseURL := os.Getenv("AI_BASE_URL")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:5050/v1"
	}
	if apiKey == "" && (strings.Contains(baseURL, "127.0.0.1") || strings.Contains(baseURL, "localhost")) {
		apiKey = "free"
	}

	proxyURL := os.Getenv("AI_PROXY_URL")
	if proxyURL == "" {
		proxyURL = "http://127.0.0.1:2080"
	}

	maxTurns := 500 // TTG IDE default: long-running tool work is bounded by the caller context, not 25 turns.
	if raw := strings.TrimSpace(os.Getenv("TTGIDE_AGENT_MAX_TURNS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			maxTurns = parsed
		}
	}
	autoRecoveryCycles := 5
	if raw := strings.TrimSpace(os.Getenv("TTGIDE_AUTO_RECOVERY_CYCLES")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 && parsed <= 20 {
			autoRecoveryCycles = parsed
		}
	}
	var toolSearchDefer []string
	if raw, ok := os.LookupEnv("TTGIDE_TOOL_SEARCH_DEFER"); ok {
		toolSearchDefer = []string{}
		for _, name := range strings.Split(raw, ",") {
			if name = strings.TrimSpace(name); name != "" && !slices.Contains(toolSearchDefer, name) {
				toolSearchDefer = append(toolSearchDefer, name)
			}
		}
	}

	return AgentRuntimeConfig{
		Model:               model,
		ImageInputMode:      "auto",
		MaxTurns:            maxTurns,
		MaxRepairs:          3,
		SafetyMode:          "balanced",
		TokenLimit:          24000,
		CompactionThreshold: 0.75,
		MaxOutputTokens:     DefaultOutputTokenLimit(baseURL),
		AutoRecoveryCycles:  autoRecoveryCycles,
		BaseURL:             baseURL,
		APIKey:              apiKey,
		ProxyURL:            proxyURL,
		SessionDir:          filepath.Join(".ttgide", "sessions"),
		ToolSearchDefer:     toolSearchDefer,
		// Native-First Stabilization: ERTB Shadow, Canary, and text transport are DISABLED by default
		// in production Assistant and Vibe Code. Re-enabling requires explicit opt-in via feature flags
		// (`ERTB_CANARY_ENABLED=true`, `ERTB_SHADOW_ENABLED=true`, `ERTB_TOOL_TRANSPORT=text`).
		ERTBShadowEnabled: isTruthyEnvFlag("ERTB_SHADOW_ENABLED"),
		ERTBCanaryEnabled: isTruthyEnvFlag("ERTB_CANARY_ENABLED"),
		ERTBToolTransport: resolveDefaultToolTransport(),
	}
}

func isTruthyEnvFlag(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes"
}

func resolveDefaultToolTransport() string {
	if isTruthyEnvFlag("ERTB_CANARY_ENABLED") && !IsERTBCanaryKillSwitchTripped() {
		if t := strings.ToLower(strings.TrimSpace(os.Getenv("ERTB_TOOL_TRANSPORT"))); t == "text" {
			return "text"
		}
	}
	return "native"
}

// -----------------------------------------------------------------------------
// Section: multi_ai.go
// -----------------------------------------------------------------------------

// MultiAIConfig cau hinh cho mot AI tham gia dau truong so sanh
// [MultiAIConfig] Cấu trúc dữ liệu (struct) biểu diễn multi ai cấu hình hệ thống (internal/agent/types.go).
type MultiAIConfig struct {
	ID                     string                `json:"id"`                     // Vi du: "deepseek-v4.1-flash-free"
	Name                   string                `json:"name"`                   // Vi du: "DeepSeek V4.1 Flash"
	BaseURL                string                `json:"baseUrl"`                // Vi du: "http://127.0.0.1:5050/v1"
	APIKey                 string                `json:"apiKey"`                 // Vi du: "dummy"
	Model                  string                `json:"model"`                  // Vi du: "deepseek-v4.1-flash-free"
	ProviderID             string                `json:"providerId,omitempty"`   // Vi du: "local-bridge-5050"
	ProviderName           string                `json:"providerName,omitempty"` // Vi du: "OpenCode Free Bridge"
	ContextWindow          int                   `json:"contextWindow,omitempty"`
	MaxOutputTokens        int                   `json:"maxOutputTokens,omitempty"`
	SupportsVision         *bool                 `json:"supportsVision,omitempty"`
	Timeouts               *RuntimeTimeoutPolicy `json:"timeouts,omitempty"`
	ToolTransport          string                `json:"toolTransport,omitempty"`
	LocalOnly              bool                  `json:"localOnly,omitempty"`
	AllowedRedirectHosts   []string              `json:"allowedRedirectHosts,omitempty"`
	QuotaGroup             string                `json:"quotaGroup,omitempty"`
	QuotaScopeMode         string                `json:"quotaScopeMode,omitempty"`
	AssistantPromptProfile string                `json:"assistantPromptProfile,omitempty"`
}

// MultiAIResult ket qua thuc thi doc lap cua mot AI trong sandbox rieng
// [MultiAIResult] Cấu trúc dữ liệu (struct) biểu diễn multi ai result (internal/agent/types.go).
type MultiAIResult struct {
	ModelID      string      `json:"modelId"`
	SelectionID  string      `json:"selectionId"`
	ModelName    string      `json:"modelName"`
	SandboxDir   string      `json:"sandboxDir"`
	Answer       string      `json:"answer"`
	Plan         *Plan       `json:"plan,omitempty"`
	Diff         string      `json:"diff,omitempty"`
	DurationMs   int64       `json:"durationMs"`
	Status       AgentStatus `json:"status"` // success, failed
	Error        string      `json:"error,omitempty"`
	FilesEdited  []string    `json:"filesEdited,omitempty"`
	FilesDeleted []string    `json:"filesDeleted,omitempty"`
}

// MultiAISession phien so sanh da AI
// [MultiAISession] Cấu trúc dữ liệu (struct) biểu diễn multi ai phiên hội thoại (Session) (internal/agent/types.go).
type MultiAISession struct {
	SessionID  string          `json:"sessionId"`
	Prompt     string          `json:"prompt"`
	VerifyCmd  string          `json:"verifyCmd,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	Results    []MultiAIResult `json:"results"`
	SelectedID string          `json:"selectedId,omitempty"`
}

// MultiAIArena quan ly dau truong so sanh da AI voi Sandbox co lap tuyet doi
// [MultiAIArena] Cấu trúc dữ liệu (struct) biểu diễn multi ai arena (internal/agent/types.go).
type MultiAIArena struct {
	toolPreferences  func() []string
	workspaceRoot    string
	contextEngine    *tfContext.Engine
	cpProvider       CheckpointProvider
	onEvent          func(evt AgentEvent)
	activeSessions   map[string]*MultiAISession
	activeCancels    map[string]context.CancelFunc
	activeAgents     map[string][]*AgentRuntime
	permissionMode   string
	reviewHandler    SessionReviewHandler
	usageAccumulator *UsageAccumulator
	accountPools     map[string]*CredentialPool
	mu               sync.RWMutex
}

// [MultiAIArena.SetUsageAccumulator] Tác dụng: Thiết lập bộ thống kê token/ngân sách dùng chung cho toàn bộ worker trong Arena.
func (a *MultiAIArena) SetUsageAccumulator(acc *UsageAccumulator) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.usageAccumulator = acc
	a.mu.Unlock()
}

// [MultiAIArena.SetAccountPool] Tác dụng: Thiết lập nhóm tài khoản xoay vòng (CredentialPool) cho các worker trong Arena.
func (a *MultiAIArena) SetAccountPool(provider string, pool *CredentialPool) {
	if a == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(provider))
	if key == "" {
		return
	}
	a.mu.Lock()
	if a.accountPools == nil {
		a.accountPools = make(map[string]*CredentialPool)
	}
	a.accountPools[key] = pool
	a.mu.Unlock()
}

// [MultiAIArena.SetToolPreferencesProvider] Tác dụng: Thiết lập cấu hình / giá trị cho công cụ (Tool Call) preferences nhà cung cấp AI (Provider) | Tệp: internal/agent/types.go.
func (a *MultiAIArena) SetToolPreferencesProvider(provider func() []string) {
	a.mu.Lock()
	a.toolPreferences = provider
	a.mu.Unlock()
}

// [MultiAIArena.SetSessionReviewHandler] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) review handler | Tệp: internal/agent/types.go.
func (a *MultiAIArena) SetSessionReviewHandler(handler SessionReviewHandler) {
	a.mu.Lock()
	a.reviewHandler = handler
	a.mu.Unlock()
}

// NewMultiAIArena khoi tao dau truong da AI
// [NewMultiAIArena] Tác dụng: Khởi tạo đối tượng mới cho multi ai arena | Tệp: internal/agent/types.go.
func NewMultiAIArena(
	workspaceRoot string,
	ctxEng *tfContext.Engine,
	cpProvider CheckpointProvider,
	onEvent func(evt AgentEvent),
) *MultiAIArena {
	return &MultiAIArena{
		workspaceRoot:  workspaceRoot,
		contextEngine:  ctxEng,
		cpProvider:     cpProvider,
		onEvent:        onEvent,
		activeSessions: make(map[string]*MultiAISession),
		activeCancels:  make(map[string]context.CancelFunc),
		activeAgents:   make(map[string][]*AgentRuntime),
		permissionMode: "ask",
	}
}

// [MultiAIArena.SetPermissionMode] Tác dụng: Thiết lập cấu hình / giá trị cho chế độ quyền hạn mode | Tệp: internal/agent/types.go.
func (a *MultiAIArena) SetPermissionMode(mode string) {
	if mode != "full" && mode != "ask" && mode != "plan" {
		mode = "ask"
	}
	a.mu.Lock()
	a.permissionMode = mode
	a.mu.Unlock()
}

// [MultiAIArena.ResolveToolApproval] Tác dụng: Phân giải và đối chiếu công cụ (Tool Call) yêu cầu phê duyệt quyền | Gọi tới: agent.ResolveToolApproval.
func (a *MultiAIArena) ResolveToolApproval(requestID string, approved bool) bool {
	a.mu.RLock()
	agents := make([]*AgentRuntime, 0)
	for _, active := range a.activeAgents {
		agents = append(agents, active...)
	}
	a.mu.RUnlock()
	for _, agent := range agents {
		if agent.ResolveToolApproval(requestID, approved) {
			return true
		}
	}
	return false
}

// [MultiAIArena.AnswerQuestion] Tác dụng: Xử lý nghiệp vụ answer question | Gọi tới: agent.AnswerQuestion.
func (a *MultiAIArena) AnswerQuestion(sessionID, answer string) {
	a.mu.RLock()
	agents := append([]*AgentRuntime(nil), a.activeAgents[sessionID]...)
	a.mu.RUnlock()
	for _, agent := range agents {
		agent.AnswerQuestion(answer)
	}
}

// CancelSession stops all model runs and background commands owned by an arena session.
// [MultiAIArena.CancelSession] Tác dụng: Hủy bỏ tác vụ đang chạy phiên hội thoại (Session) | Gọi tới: cancel, termTool.CancelSessionTasksWithPrefix.
func (a *MultiAIArena) CancelSession(sessionID string) {
	a.mu.RLock()
	cancel := a.activeCancels[sessionID]
	a.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
	termTool.CancelSessionTasksWithPrefix(sessionID)
	for i := 0; i < 4; i++ {
		termTool.CancelSessionTasksWithPrefix(fmt.Sprintf("%s_model_%d", sessionID, i))
	}
}

// RunArena kich hoat chay dong thoi 2 den 4 AI tren cung 1 cau hoi trong cac sandbox rieng biet
// [MultiAIArena.RunArena] Tác dụng: Chạy luồng xử lý arena | Gọi tới: context.Background, context.WithCancel, previous, cancel, a.emit, os.MkdirAll, wg.Wait.
func (a *MultiAIArena) RunArena(
	ctx context.Context,
	db *sql.DB,
	sessionID string,
	prompt string,
	verifyCmd string,
	models []MultiAIConfig,
) (*MultiAISession, error) {
	if len(models) < 1 {
		return nil, fmt.Errorf("can it nhat 1 model de chay (de xuat 2-4 model)")
	}
	if len(models) > 4 {
		return nil, fmt.Errorf("multi-ai supports at most 4 models per run")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if previous := a.activeCancels[sessionID]; previous != nil {
		previous()
	}
	a.activeCancels[sessionID] = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		delete(a.activeCancels, sessionID)
		for id := range a.activeAgents {
			if strings.HasPrefix(id, sessionID+"_model_") {
				delete(a.activeAgents, id)
			}
		}
		a.mu.Unlock()
	}()

	arenaSession := &MultiAISession{
		SessionID: sessionID,
		Prompt:    prompt,
		VerifyCmd: verifyCmd,
		CreatedAt: time.Now(),
		Results:   make([]MultiAIResult, len(models)),
	}

	a.mu.Lock()
	a.activeSessions[sessionID] = arenaSession
	a.mu.Unlock()

	publicModels := append([]MultiAIConfig(nil), models...)
	for i := range publicModels {
		publicModels[i].APIKey = ""
	}
	a.emit("multi_ai:start", sessionID, map[string]any{
		"modelCount": len(models),
		"models":     publicModels,
		"prompt":     prompt,
	})

	var wg sync.WaitGroup
	sandboxesBase := filepath.Join(a.workspaceRoot, ".ttgide", "sandboxes")
	if err := os.MkdirAll(sandboxesBase, 0755); err != nil {
		return nil, fmt.Errorf("cannot create Multi Arena sandbox root: %w", err)
	}

	for i, m := range models {
		wg.Add(1)
		go func(idx int, cfg MultiAIConfig) {
			defer wg.Done()
			tStart := time.Now()

			// Each model receives a unique private snapshot and session namespace.
			sbDir, err := os.MkdirTemp(sandboxesBase, fmt.Sprintf("sb_%s_%d_", sanitizeID(cfg.ID), idx))
			if err != nil {
				arenaSession.Results[idx] = MultiAIResult{ModelID: cfg.ID, SelectionID: fmt.Sprintf("%s#%d", cfg.ID, idx), ModelName: cfg.Name, Status: StatusFailed, Error: fmt.Sprintf("cannot create model sandbox: %v", err), DurationMs: time.Since(tStart).Milliseconds()}
				a.emit("multi_ai:model_completed", sessionID, arenaSession.Results[idx])
				return
			}

			// 2. Clone snapshot ma nguon vao Sandbox
			if err := copyProjectFiles(a.workspaceRoot, sbDir); err != nil {
				arenaSession.Results[idx] = MultiAIResult{
					ModelID:     cfg.ID,
					SelectionID: fmt.Sprintf("%s#%d", cfg.ID, idx),
					ModelName:   cfg.Name,
					SandboxDir:  sbDir,
					Status:      StatusFailed,
					Error:       fmt.Sprintf("Loi khoi tao sandbox: %v", err),
					DurationMs:  time.Since(tStart).Milliseconds(),
				}
				a.emit("multi_ai:model_completed", sessionID, arenaSession.Results[idx])
				return
			}
			if err := initializeSandboxGit(sbDir); err != nil {
				arenaSession.Results[idx] = MultiAIResult{ModelID: cfg.ID, SelectionID: fmt.Sprintf("%s#%d", cfg.ID, idx), ModelName: cfg.Name, SandboxDir: sbDir, Status: StatusFailed, Error: fmt.Sprintf("cannot initialize isolated Git workspace: %v", err), DurationMs: time.Since(tStart).Milliseconds()}
				a.emit("multi_ai:model_completed", sessionID, arenaSession.Results[idx])
				return
			}

			// 3. Khoi tao Capability Manager co lap rieng cho Sandbox nay
			sbCapMgr := capabilities.NewManager()
			fsTool.RegisterFSTools(sbCapMgr, sbDir)
			termTool.RegisterTerminalTools(sbCapMgr, sbDir)
			gitTool.RegisterGitTools(sbCapMgr, sbDir)
			searchTool.RegisterSearchTools(sbCapMgr, sbDir)
			webTool.RegisterWebTools(sbCapMgr, sbDir)
			a.mu.RLock()
			preferences := a.toolPreferences
			a.mu.RUnlock()
			if preferences != nil {
				sbCapMgr.SetDisabledTools(preferences())
			}

			// 4. Khoi tao Checkpoint Manager rieng
			sbCpMgr := newSandboxCheckpoints(sbDir)

			// 5. Khoi tao Context Engine rieng
			var parentMemory *tfContext.MemoryManager
			if a.contextEngine != nil {
				parentMemory = a.contextEngine.GetMemoryManager()
			}
			sbCtxEng := tfContext.NewEngine(sbDir, parentMemory.Fork(sbDir))

			// 6. Khoi tao AgentRuntime rieng voi model nay
			hCfg := DefaultAgentRuntimeConfig()
			hCfg.Model = cfg.Model
			hCfg.ProviderID = cfg.ProviderID
			hCfg.ProviderName = cfg.ProviderName
			hCfg.BaseURL = cfg.BaseURL
			hCfg.APIKey = cfg.APIKey
			hCfg.LocalOnly = cfg.LocalOnly
			hCfg.AllowedRedirectHosts = append([]string(nil), cfg.AllowedRedirectHosts...)
			hCfg.QuotaGroup = cfg.QuotaGroup
			hCfg.QuotaScopeMode = cfg.QuotaScopeMode
			if cfg.ContextWindow > 0 {
				hCfg.TokenLimit = cfg.ContextWindow
			}
			hCfg.MaxOutputTokens = DefaultOutputTokenLimit(cfg.BaseURL)
			if cfg.MaxOutputTokens > 0 {
				hCfg.MaxOutputTokens = cfg.MaxOutputTokens
			}
			// TTG IDE gives delegated workers their own bounded budget (50 turns)
			// instead of the parent's 500-turn budget. Keep the same semantics for
			// Multi-AI workers so complex fixes do not end prematurely.
			hCfg.MaxTurns = 50
			hCfg.SessionDir = filepath.Join(sbDir, ".ttgide", "sessions")

			subSessID := fmt.Sprintf("%s_model_%d", sessionID, idx)
			subAgentRuntime := NewAgentRuntimeWithConfig(sbCtxEng, sbCapMgr, sbCpMgr, hCfg, func(evt AgentEvent) {
				streamPayload := map[string]any{
					"modelId":    cfg.ID,
					"modelIndex": idx,
					"event":      evt,
				}
				// Forward every agent event to the Arena stream so the UI can render
				// thoughts, tool activity, retries, errors and questions in this model's card.
				a.emit(fmt.Sprintf("multi_ai:stream:%s", cfg.ID), sessionID, streamPayload)
				if evt.Type == "approval_required" || evt.Type == "ask_question" {
					a.emit(evt.Type, subSessID, map[string]any{"modelId": cfg.ID, "event": evt})
				}
			})
			a.mu.Lock()
			subAgentRuntime.SetPermissionMode(a.permissionMode)
			subAgentRuntime.SetSessionReviewHandler(a.reviewHandler)
			if a.usageAccumulator != nil {
				subAgentRuntime.SetUsageAccumulator(a.usageAccumulator)
			}
			for prov, pool := range a.accountPools {
				subAgentRuntime.SetAccountPool(prov, pool)
			}
			a.activeAgents[subSessID] = append(a.activeAgents[subSessID], subAgentRuntime)
			a.mu.Unlock()

			// 7. Thuc thi Vibe Loop trong Sandbox
			taskDone := make(chan struct{})
			go func() {
				select {
				case <-ctx.Done():
					termTool.CancelSessionTasksWithPrefix(subSessID)
				case <-taskDone:
				}
			}()
			plan, err := RunNativeSession(ctx, db, subAgentRuntime, subSessID, "", prompt, verifyCmd, nil, hCfg)
			close(taskDone)
			termTool.CancelSessionTasksWithPrefix(subSessID)

			duration := time.Since(tStart).Milliseconds()
			editedFiles, deletedFiles, diffText := computeSandboxDiff(a.workspaceRoot, sbDir)

			status := StatusSuccess
			errMsg := ""
			answerText := ""
			if plan != nil {
				answerText = plan.Answer
			}
			if err != nil {
				status = StatusFailed
				errMsg = err.Error()
				if answerText == "" {
					answerText = fmt.Sprintf("AI %s gặp lỗi: %v", cfg.Name, err)
				}
			} else if plan == nil {
				status = StatusFailed
				errMsg = "agent returned without a result"
				answerText = errMsg
			}

			res := MultiAIResult{
				ModelID:      cfg.ID,
				SelectionID:  fmt.Sprintf("%s#%d", cfg.ID, idx),
				ModelName:    cfg.Name,
				SandboxDir:   sbDir,
				Answer:       answerText,
				Plan:         plan,
				Diff:         diffText,
				DurationMs:   duration,
				Status:       status,
				Error:        errMsg,
				FilesEdited:  editedFiles,
				FilesDeleted: deletedFiles,
			}

			arenaSession.Results[idx] = res
			a.emit("multi_ai:model_completed", sessionID, res)
		}(i, m)
	}

	wg.Wait()

	a.emit("multi_ai:all_completed", sessionID, arenaSession)
	return arenaSession, nil
}

// SelectSolution nguoi dung chon giai phap cua mot AI, he thong se merge code tu Sandbox vao project chinh
// [MultiAIArena.SelectSolution] Tác dụng: Lựa chọn cấu hình solution | Gọi tới: CreateCheckpoint, fsTool.ResolvePath, rejectSymlinkPath, copySingleFile, os.Remove, os.IsNotExist, a.emit, a.cleanupSandboxes.
func (a *MultiAIArena) SelectSolution(sessionID string, selectedModelID string) error {
	a.mu.Lock()
	sess, exists := a.activeSessions[sessionID]
	runActive := a.activeCancels[sessionID] != nil
	a.mu.Unlock()

	if !exists {
		return fmt.Errorf("khong tim thay phien doi dau multi-ai: %s", sessionID)
	}
	if runActive {
		return fmt.Errorf("Multi Arena vẫn đang chạy; đợi tất cả model dừng hoặc hoàn tất rồi mới áp dụng kết quả")
	}

	var targetResult *MultiAIResult
	for i := range sess.Results {
		if sess.Results[i].SelectionID == selectedModelID || sess.Results[i].ModelID == selectedModelID {
			targetResult = &sess.Results[i]
			break
		}
	}

	if targetResult == nil {
		return fmt.Errorf("khong tim thay ket qua cua model: %s", selectedModelID)
	}

	if targetResult.SandboxDir == "" {
		return fmt.Errorf("sandbox cua model %s khong hop le", selectedModelID)
	}

	// 1. Tao checkpoint an toan cho project chinh truoc khi merge
	if a.cpProvider != nil {
		changedFiles := append(append([]string(nil), targetResult.FilesEdited...), targetResult.FilesDeleted...)
		if _, err := a.cpProvider.CreateCheckpoint(sessionID, fmt.Sprintf("Truoc khi merge giai phap cua AI: %s", selectedModelID), changedFiles); err != nil {
			return fmt.Errorf("khong the tao checkpoint truoc khi merge: %w", err)
		}
	}

	// 2. Sao chep cac file da sua/tao moi tu Sandbox sang thu muc project chinh
	for _, relFile := range targetResult.FilesEdited {
		srcPath, err := fsTool.ResolvePath(targetResult.SandboxDir, relFile)
		if err != nil {
			return err
		}
		dstPath, err := fsTool.ResolvePath(a.workspaceRoot, relFile)
		if err != nil {
			return err
		}
		if err := rejectSymlinkPath(a.workspaceRoot, relFile); err != nil {
			return fmt.Errorf("loi khi merge file %s: %w", relFile, err)
		}
		if err := copySingleFile(srcPath, dstPath); err != nil {
			return fmt.Errorf("loi khi merge file %s: %w", relFile, err)
		}
	}
	for _, relFile := range targetResult.FilesDeleted {
		dstPath, err := fsTool.ResolvePath(a.workspaceRoot, relFile)
		if err != nil {
			return err
		}
		if err := rejectSymlinkPath(a.workspaceRoot, relFile); err != nil {
			return err
		}
		if err := os.Remove(dstPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("loi khi xoa file %s: %w", relFile, err)
		}
	}

	sess.SelectedID = selectedModelID
	a.emit("multi_ai:solution_applied", sessionID, map[string]any{
		"modelId":      selectedModelID,
		"filesMerged":  targetResult.FilesEdited,
		"filesDeleted": targetResult.FilesDeleted,
	})

	// 3. Don dep cac sandbox khong dung nua o background
	go a.cleanupSandboxes(sess)

	return nil
}

// [rejectSymlinkPath] Tác dụng: Xử lý nghiệp vụ reject symlink đường dẫn tệp | Gọi tới: filepath.Clean, filepath.IsAbs, os.Lstat, os.IsNotExist, info.Mode.
func rejectSymlinkPath(root, rel string) error {
	clean := filepath.Clean(rel)
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path escapes the workspace")
	}
	current := root
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to merge through a symbolic link")
		}
	}
	return nil
}

// [sandboxCheckpoints] Cấu trúc dữ liệu (struct) biểu diễn sandbox danh sách Checkpoint (internal/agent/types.go).
type sandboxCheckpoints struct {
	root      string
	mu        sync.Mutex
	snapshots map[string]map[string][]byte
	committed map[string]map[string]string
}

// [newSandboxCheckpoints] Tác dụng: Khởi tạo đối tượng mới cho sandbox danh sách Checkpoint | Tệp: internal/agent/types.go.
func newSandboxCheckpoints(root string) *sandboxCheckpoints {
	return &sandboxCheckpoints{root: root, snapshots: make(map[string]map[string][]byte), committed: make(map[string]map[string]string)}
}

// [sandboxCheckpoints.CreateCheckpoint] Tác dụng: Tạo mới điểm sao lưu (Checkpoint) | Gọi tới: UnixNano, p.snapshotPaths.
func (p *sandboxCheckpoints) CreateCheckpoint(sessionID, description string, paths []string) (*Checkpoint, error) {
	id := fmt.Sprintf("arena_%d", time.Now().UnixNano())
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshots[id] = make(map[string][]byte)
	if err := p.snapshotPaths(id, paths); err != nil {
		delete(p.snapshots, id)
		return nil, err
	}
	return &Checkpoint{ID: id, SessionID: sessionID, Description: description, Files: append([]string(nil), paths...), CreatedAt: time.Now()}, nil
}

// [sandboxCheckpoints.ExtendCheckpoint] Tác dụng: Xử lý nghiệp vụ extend điểm sao lưu (Checkpoint) | Gọi tới: p.snapshotPaths.
func (p *sandboxCheckpoints) ExtendCheckpoint(id string, paths []string) (*Checkpoint, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.snapshots[id]; !ok {
		return nil, fmt.Errorf("sandbox checkpoint %q not found", id)
	}
	if err := p.snapshotPaths(id, paths); err != nil {
		return nil, err
	}
	return &Checkpoint{ID: id, Files: append([]string(nil), paths...), CreatedAt: time.Now()}, nil
}

func (p *sandboxCheckpoints) canonicalRel(raw string) (string, string, error) {
	rootAbs, err := filepath.Abs(p.root)
	if err != nil {
		return "", "", err
	}
	if evalRoot, e := filepath.EvalSymlinks(rootAbs); e == nil {
		rootAbs = evalRoot
	}
	path, err := fsTool.ResolvePath(rootAbs, raw)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(rootAbs, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", "", fmt.Errorf("path escapes the workspace")
	}
	if err := rejectSymlinkPath(rootAbs, rel); err != nil {
		return "", "", err
	}
	normRel := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(rel)), "./")
	return path, normRel, nil
}

// [sandboxCheckpoints.snapshotPaths] Tác dụng: Xử lý nghiệp vụ snapshot paths | Gọi tới: fsTool.ResolvePath, rejectSymlinkPath, os.ReadFile, os.IsNotExist.
func (p *sandboxCheckpoints) snapshotPaths(id string, paths []string) error {
	for _, raw := range paths {
		path, rel, err := p.canonicalRel(raw)
		if err != nil {
			return err
		}
		existingKey := rel
		for k := range p.snapshots[id] {
			if (os.PathSeparator == '\\' && strings.EqualFold(k, rel)) || k == rel {
				existingKey = k
				break
			}
		}
		if _, exists := p.snapshots[id][existingKey]; exists {
			continue
		}
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			p.snapshots[id][rel] = nil
			continue
		}
		if err != nil {
			return err
		}
		p.snapshots[id][rel] = data
	}
	return nil
}

// [sandboxCheckpoints.Rollback] Tác dụng: Xử lý nghiệp vụ rollback | Gọi tới: fsTool.ResolvePath, rejectSymlinkPath, os.Remove, os.IsNotExist, os.MkdirAll, os.WriteFile.
func (p *sandboxCheckpoints) Rollback(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	snapshot, ok := p.snapshots[id]
	if !ok {
		return fmt.Errorf("sandbox checkpoint %q not found", id)
	}
	paths := []string{}
	for rel := range snapshot {
		paths = append(paths, filepath.Join(p.root, rel))
	}
	unlock, err := lockWorkspaceTargets(p.root, paths)
	if err != nil {
		return err
	}
	defer unlock()
	for rel, data := range snapshot {
		path, err := fsTool.ResolvePath(p.root, rel)
		if err != nil {
			return err
		}
		if err = rejectSymlinkPath(p.root, rel); err != nil {
			return err
		}
		actual, err := capabilities.FileVersion(path)
		if err != nil {
			return err
		}
		original := "MISSING"
		if data != nil {
			original = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		if actual != original && (p.committed[id][rel] == "" || actual != p.committed[id][rel]) {
			return fmt.Errorf("ROLLBACK_CONFLICT: sandbox file changed externally")
		}
	}
	for rel, data := range snapshot {
		path, err := fsTool.ResolvePath(p.root, rel)
		if err != nil {
			return err
		}
		if err := rejectSymlinkPath(p.root, rel); err != nil {
			return err
		}
		actual, err := capabilities.FileVersion(path)
		if err != nil {
			return err
		}
		original := "MISSING"
		if data != nil {
			original = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		if actual == original {
			continue
		}
		if actual != p.committed[id][rel] {
			return fmt.Errorf("ROLLBACK_INCOMPLETE: sandbox target changed externally")
		}
		if data == nil {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := fsTool.RestoreCheckpointBytes(context.Background(), path, data, actual); err != nil {
			return err
		}
	}
	delete(p.snapshots, id)
	delete(p.committed, id)
	return nil
}

func (p *sandboxCheckpoints) RecordCommittedFiles(id string, hashes map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	snapshot, ok := p.snapshots[id]
	if !ok {
		return fmt.Errorf("checkpoint not found")
	}
	if p.committed[id] == nil {
		p.committed[id] = map[string]string{}
	}
	canonHashes := make(map[string]string, len(hashes))
	for k, v := range hashes {
		if strings.TrimSpace(k) != "" && strings.TrimSpace(v) != "" {
			canonHashes[capabilities.CanonicalFileTarget(k)] = v
		}
	}
	for rel := range snapshot {
		path, _, err := p.canonicalRel(rel)
		if err != nil {
			return err
		}
		wanted := hashes[path]
		if wanted == "" {
			wanted = canonHashes[capabilities.CanonicalFileTarget(path)]
		}
		if wanted != "" {
			actual, err := capabilities.FileVersion(path)
			if err != nil {
				return err
			}
			if actual != wanted {
				return fmt.Errorf("checkpoint postimage changed")
			}
			p.committed[id][rel] = wanted
		}
	}
	return nil
}

// [MultiAIArena.cleanupSandboxes] Tác dụng: Xử lý nghiệp vụ cleanup sandboxes | Gọi tới: os.RemoveAll.
func (a *MultiAIArena) cleanupSandboxes(sess *MultiAISession) {
	for _, r := range sess.Results {
		if r.SandboxDir != "" {
			_ = os.RemoveAll(r.SandboxDir)
		}
	}
}

// CleanupOrphanSandboxes cleans up all leftover sandbox directories from .ttgide/sandboxes.
// [CleanupOrphanSandboxes] Tác dụng: Xử lý nghiệp vụ cleanup orphan sandboxes | Gọi tới: os.ReadDir, e.IsDir, e.Name, os.RemoveAll.
func CleanupOrphanSandboxes(workspaceRoot string) {
	if workspaceRoot == "" {
		return
	}
	sbBase := filepath.Join(workspaceRoot, ".ttgide", "sandboxes")
	entries, err := os.ReadDir(sbBase)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "sb_") {
			_ = os.RemoveAll(filepath.Join(sbBase, e.Name()))
		}
	}
}

// [initializeSandboxGit] Tác dụng: Xử lý nghiệp vụ initialize sandbox quản lý phiên bản Git | Gọi tới: exec.LookPath, exec.Command, capabilities.HideWindow, os.MkdirAll, os.WriteFile, cmd.CombinedOutput.
func initializeSandboxGit(dir string) error {
	git, err := exec.LookPath("git")
	if err != nil {
		return fmt.Errorf("Git is not installed: %w", err)
	}
	commands := [][]string{{"init", "-q"}, {"config", "user.name", "TTG IDE Arena"}, {"config", "user.email", "arena@localhost"}, {"add", "-A"}, {"-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "Arena baseline"}}
	for _, args := range commands {
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		capabilities.HideWindow(cmd)
		if args[0] == "add" {
			gitInfoDir := filepath.Join(dir, ".git", "info")
			if err := os.MkdirAll(gitInfoDir, 0755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(gitInfoDir, "exclude"), []byte(".ttgide/\n"), 0644); err != nil {
				return err
			}
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
		}
	}
	return nil
}

// [MultiAIArena.emit] Tác dụng: Phát sự kiện emit | Gọi tới: a.onEvent.
func (a *MultiAIArena) emit(evtType string, sessionID string, payload any) {
	if a.onEvent != nil {
		a.onEvent(AgentEvent{
			Type:      evtType,
			SessionID: sessionID,
			Payload:   payload,
		})
	}
}

// copyProjectFiles sao chep nhanh cac file du an vao Sandbox (loc bo thu muc rac)
// [copyProjectFiles] Tác dụng: Xử lý nghiệp vụ copy project danh sách tệp tin | Gọi tới: filepath.WalkDir, d.Name, d.IsDir, isIgnoredInSandbox, d.Type, filepath.Rel, os.MkdirAll, copySingleFile.
func copyProjectFiles(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() && isIgnoredInSandbox(name) {
			return filepath.SkipDir
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.IsDir() && isIgnoredInSandbox(name) {
			return nil
		}

		rel, _ := filepath.Rel(srcRoot, p)
		if rel == "." {
			return nil
		}

		targetPath := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(targetPath, 0755)
		}

		return copySingleFile(p, targetPath)
	})
}

// [copySingleFile] Tác dụng: Xử lý nghiệp vụ copy single tệp tin | Gọi tới: os.Lstat, IsRegular, info.Mode, os.MkdirAll, filepath.Dir, os.Open, in.Close, os.OpenFile, out.Close, io.Copy.
func copySingleFile(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source is not a regular file")
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}

// [isIgnoredInSandbox] Tác dụng: Kiểm tra điều kiện ignored in sandbox | Tệp: internal/agent/types.go.
func isIgnoredInSandbox(name string) bool {
	ignored := map[string]bool{
		".git":         true,
		"node_modules": true,
		"vendor":       true,
		".ttgide":      true,
		".idea":        true,
		".vscode":      true,
		"dist":         true,
		"bin":          true,
		".gemini":      true,
		"venv":         true,
		"__pycache__":  true,
	}
	lower := strings.ToLower(name)
	if ignored[name] || lower == ".env" || (strings.HasPrefix(lower, ".env.") && lower != ".env.example" && lower != ".env.sample" && lower != ".env.template") {
		return true
	}
	return false
}

// [sanitizeID] Tác dụng: Làm sạch dữ liệu an toàn id | Tệp: internal/agent/types.go.
func sanitizeID(id string) string {
	s := strings.ReplaceAll(id, "/", "_")
	s = strings.ReplaceAll(s, "\\", "_")
	s = strings.ReplaceAll(s, ":", "_")
	s = strings.ReplaceAll(s, "-", "_")
	return s
}

// computeSandboxDiff so sanh su khac biet giua workspace goc va sandbox
// [computeSandboxDiff] Tác dụng: Xử lý nghiệp vụ compute sandbox khác biệt mã nguồn (Diff) | Gọi tới: filepath.WalkDir, d.IsDir, isIgnoredInSandbox, d.Name, d.Type, filepath.Rel, os.ReadFile, writeFileDiff, diffBuilder.String.
func computeSandboxDiff(origRoot, sbDir string) ([]string, []string, string) {
	var editedFiles []string
	var deletedFiles []string
	var diffBuilder strings.Builder
	seen := make(map[string]bool)

	_ = filepath.WalkDir(sbDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if err == nil && d.IsDir() && isIgnoredInSandbox(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || isIgnoredInSandbox(d.Name()) {
			return nil
		}
		rel, _ := filepath.Rel(sbDir, p)
		seen[rel] = true
		origPath := filepath.Join(origRoot, rel)

		sbData, err := os.ReadFile(p)
		if err != nil {
			return nil
		}

		origData, err := os.ReadFile(origPath)
		if err != nil {
			// File moi tao trong sandbox
			editedFiles = append(editedFiles, rel)
			writeFileDiff(&diffBuilder, rel, nil, sbData)
			return nil
		}

		// So sanh noi dung
		if string(sbData) != string(origData) {
			editedFiles = append(editedFiles, rel)
			writeFileDiff(&diffBuilder, rel, origData, sbData)
		}
		return nil
	})
	_ = filepath.WalkDir(origRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && isIgnoredInSandbox(d.Name()) {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || isIgnoredInSandbox(d.Name()) {
			return nil
		}
		rel, _ := filepath.Rel(origRoot, p)
		if seen[rel] {
			return nil
		}
		deletedFiles = append(deletedFiles, rel)
		diffBuilder.WriteString(fmt.Sprintf("--- a/%s\n+++ /dev/null\n", filepath.ToSlash(rel)))
		return nil
	})

	return editedFiles, deletedFiles, diffBuilder.String()
}

// [writeFileDiff] Tác dụng: Ghi dữ liệu tệp tin khác biệt mã nguồn (Diff) | Gọi tới: out.WriteString, filepath.ToSlash, writeDiffLines.
func writeFileDiff(out *strings.Builder, path string, before, after []byte) {
	out.WriteString(fmt.Sprintf("--- a/%s\n+++ b/%s\n", filepath.ToSlash(path), filepath.ToSlash(path)))
	if len(before) == 0 {
		out.WriteString("@@ new file @@\n")
	} else {
		out.WriteString("@@ changed content @@\n")
	}
	writeDiffLines(out, "-", before)
	writeDiffLines(out, "+", after)
}

// [writeDiffLines] Tác dụng: Ghi dữ liệu khác biệt mã nguồn (Diff) lines | Gọi tới: out.WriteString.
func writeDiffLines(out *strings.Builder, prefix string, data []byte) {
	const maxDiffBytes = 20000
	if len(data) > maxDiffBytes {
		data = data[:maxDiffBytes]
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		out.WriteString(prefix + line + "\n")
	}
	if len(data) == maxDiffBytes {
		out.WriteString("... diff truncated ...\n")
	}
}

// -----------------------------------------------------------------------------
// Section: Subpackage Bridges (credentials, billing, effort, progress)
// -----------------------------------------------------------------------------

type CredentialStatus = credentials.CredentialStatus
type PoolStrategy = credentials.PoolStrategy
type PooledCredential = credentials.PooledCredential
type CredentialPool = credentials.CredentialPool
type AuthStore = credentials.AuthStore

const (
	StatusOK        = credentials.StatusOK
	StatusExhausted = credentials.StatusExhausted
	StatusDead      = credentials.StatusDead

	StrategyFillFirst  = credentials.StrategyFillFirst
	StrategyRoundRobin = credentials.StrategyRoundRobin
	StrategyLeastUsed  = credentials.StrategyLeastUsed
	StrategyRandom     = credentials.StrategyRandom
	StrategyDefaultKey = credentials.StrategyDefaultKey

	FailureReasonBilling           = credentials.FailureReasonBilling
	FailureReasonBillingUnverified = credentials.FailureReasonBillingUnverified
)

var ErrNoAvailableCredential = credentials.ErrNoAvailableCredential

// [ParsePoolStrategy] Tác dụng: Phân tích cú pháp (parse) dữ liệu nhóm tài khoản xoay vòng (Pool) strategy | Gọi tới: credentials.ParsePoolStrategy.
func ParsePoolStrategy(raw string) PoolStrategy {
	return credentials.ParsePoolStrategy(raw)
}

// [NewCredentialPool] Tác dụng: Khởi tạo đối tượng mới cho thông tin xác thực API Key nhóm tài khoản xoay vòng (Pool) | Gọi tới: credentials.NewCredentialPool.
func NewCredentialPool(provider string, strategy PoolStrategy, store *AuthStore) *CredentialPool {
	return credentials.NewCredentialPool(provider, strategy, store)
}

// [OpenAuthStore] Tác dụng: Mở phiên / tài nguyên auth store | Gọi tới: credentials.OpenAuthStore.
func OpenAuthStore(path string) (*AuthStore, error) {
	return credentials.OpenAuthStore(path)
}

type TokenUsage = billing.TokenUsage
type ModelPricing = billing.ModelPricing
type CostTable = billing.CostTable
type UsageTotals = billing.UsageTotals
type UsageRecord = billing.UsageRecord
type TaskBudgetStatus = billing.TaskBudgetStatus
type UsageAccumulator = billing.UsageAccumulator

// [NewCostTable] Tác dụng: Khởi tạo đối tượng mới cho cost table | Gọi tới: billing.NewCostTable.
func NewCostTable(prices map[string]ModelPricing, fallback ModelPricing) *CostTable {
	return billing.NewCostTable(prices, fallback)
}

// [DefaultCostTable] Tác dụng: Xử lý nghiệp vụ default cost table | Gọi tới: billing.DefaultCostTable.
func DefaultCostTable() *CostTable {
	return billing.DefaultCostTable()
}

// [NewUsageAccumulator] Tác dụng: Khởi tạo đối tượng mới cho thống kê mức sử dụng accumulator | Gọi tới: billing.NewUsageAccumulator.
func NewUsageAccumulator(costs *CostTable) *UsageAccumulator {
	return billing.NewUsageAccumulator(costs)
}

type ReasoningSettings = effort.ReasoningSettings

// [SetReasoningSettings] Tác dụng: Thiết lập cấu hình / giá trị cho reasoning bộ cài đặt | Gọi tới: effort.SetReasoningSettings.
func SetReasoningSettings(settings ReasoningSettings) {
	effort.SetReasoningSettings(settings)
}

// [CurrentReasoningSettings] Tác dụng: Xử lý nghiệp vụ current reasoning bộ cài đặt | Gọi tới: effort.CurrentReasoningSettings.
func CurrentReasoningSettings() ReasoningSettings {
	return effort.CurrentReasoningSettings()
}

// [LoadReasoningSettingsFromEnv] Tác dụng: Nạp dữ liệu reasoning bộ cài đặt from env | Gọi tới: effort.LoadReasoningSettingsFromEnv.
func LoadReasoningSettingsFromEnv() ReasoningSettings {
	return effort.LoadReasoningSettingsFromEnv()
}

// [ResolveReasoningEffort] Tác dụng: Phân giải và đối chiếu reasoning effort | Gọi tới: effort.ResolveReasoningEffort.
func ResolveReasoningEffort(model string, global string, overrides map[string]string) string {
	return effort.ResolveReasoningEffort(model, global, overrides)
}

// [ResolveConfiguredEffort] Tác dụng: Phân giải và đối chiếu configured effort | Gọi tới: effort.ResolveConfiguredEffort.
func ResolveConfiguredEffort(model string) string {
	return effort.ResolveConfiguredEffort(model)
}

// [ApplyOpenAIReasoning] Tác dụng: Áp dụng thay đổi cho open ai reasoning | Gọi tới: effort.ApplyOpenAIReasoning.
func ApplyOpenAIReasoning(reqBody map[string]any, model string, level string) {
	effort.ApplyOpenAIReasoning(reqBody, model, level)
}

// [ApplyAnthropicThinking] Tác dụng: Áp dụng thay đổi cho anthropic thinking | Gọi tới: effort.ApplyAnthropicThinking.
func ApplyAnthropicThinking(reqBody map[string]any, model string, level string, maxTokens int) {
	effort.ApplyAnthropicThinking(reqBody, model, level, maxTokens)
}

// [ApplyGeminiThinking] Tác dụng: Áp dụng thay đổi cho gemini thinking | Gọi tới: effort.ApplyGeminiThinking.
func ApplyGeminiThinking(reqBody map[string]any, model string, level string) {
	effort.ApplyGeminiThinking(reqBody, model, level)
}

// [progressReporterKey] Cấu trúc dữ liệu (struct) biểu diễn progress reporter key (internal/agent/types.go).
type progressReporterKey struct{}

// [questionResponderKey] Cấu trúc dữ liệu (struct) biểu diễn question responder key (internal/agent/types.go).
type questionResponderKey struct{}

// [WithQuestionResponder] Tác dụng: Xử lý nghiệp vụ with question responder | Gọi tới: context.WithValue.
func WithQuestionResponder(ctx context.Context, ask func(context.Context, string, []string, bool) (string, error)) context.Context {
	return context.WithValue(ctx, questionResponderKey{}, ask)
}

// WithProgressReporter attaches a cheap, nonblocking phase observer to one run.
// [WithProgressReporter] Tác dụng: Xử lý nghiệp vụ with progress reporter | Gọi tới: context.WithValue.
func WithProgressReporter(ctx context.Context, report func(string)) context.Context {
	return context.WithValue(ctx, progressReporterKey{}, report)
}

// [reportProgress] Tác dụng: Xử lý nghiệp vụ report progress | Gọi tới: ctx.Value, report.
func reportProgress(ctx context.Context, phase string) {
	if report, ok := ctx.Value(progressReporterKey{}).(func(string)); ok && report != nil {
		report(phase)
	}
}
