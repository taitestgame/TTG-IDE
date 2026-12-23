// ============================================================================
// TỆP: frontend/src/types/index.ts
// MỤC ĐÍCH: Khai báo kiểu TypeScript dùng chung: AppMode, Plan, ToolCall, Checkpoint, Skill, MultiAI*, AgentEvent...
// LIÊN KẾT: Được import khắp frontend (App.tsx, wailsBridge.ts, các component modes/agent).
// ============================================================================

export type AppMode = 'ide' | 'vibe' | 'multi-ai' | 'assistant' | 'settings';

export type AgentStatus =
  | 'idle'
  | 'planning'
  | 'executing'
  | 'verifying'
  | 'repairing'
  | 'awaiting_approval'
  | 'success'
  | 'failed'
  | 'rolled_back';

export type MultiAIStrategy =
  | 'sequential'
  | 'parallel'
  | 'pipeline'
  | 'consensus'
  | 'implement_fix';

export type MultiAIRole =
  | 'planner'
  | 'implementer'
  | 'reviewer'
  | 'verifier'
  | 'synthesizer'
  | 'custom';

// [MultiAINode] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho multi ai node | Liên kết: frontend/src/types/index.ts.
export interface MultiAINode {
  id: string;
  name: string;
  role: MultiAIRole;
  provider: string;
  model: string;
  systemInstruction?: string;
  contextSource?: 'shared' | 'previous' | 'custom';
  customContext?: string;
  dependencies?: string[];
  status: 'idle' | 'waiting' | 'running' | 'completed' | 'failed' | 'skipped';
  output?: string;
  thinking?: string;
  error?: string;
  durationMs?: number;
  tokensEstimated?: number;
  enabled: boolean;
}

// [MultiAIRunRecord] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho multi ai run record | Liên kết: frontend/src/types/index.ts.
export interface MultiAIRunRecord {
  id: string;
  prompt: string;
  strategy: MultiAIStrategy;
  nodes: MultiAINode[];
  synthesis?: string;
  createdAt: string;
}

// [PlanStep] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho kế hoạch thực thi (Plan) step | Liên kết: frontend/src/types/index.ts.
export interface PlanStep {
  id: number;
  title?: string;
  description: string;
  files?: string[];
  verification?: string;
  status: AgentStatus;
  tool?: string;
  toolAction?: string;
  toolSummary?: string;
  input?: any;
  result?: string;
  error?: string;
}

// [Plan] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho kế hoạch thực thi (Plan) | Liên kết: frontend/src/types/index.ts.
export interface Plan {
  id: string;
  goal: string;
  summary?: string;
  assumptions?: string[];
  acceptanceCriteria?: string[];
  steps: PlanStep[];
  currentStep: number;
  checkpointId?: string;
  taskCompleted?: boolean;
  taskStatus?: string;
  stopReason?: string;
  providerFailure?: ProviderFailureDetails;
  answer?: string;
  thinking?: string;
  toolCalls?: ToolCall[];
  createdAt: string;
}

// [ToolCall] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho công cụ (Tool Call) call | Liên kết: frontend/src/types/index.ts.
export interface ToolCall {
  id: string;
  name: string;
  toolAction?: string;
  toolSummary?: string;
  arguments: Record<string, any>;
  result?: string;
  isError?: boolean;
  durationMs?: number;
  receipt?: { outcome?: string; verified?: boolean; metadata?: Record<string, string> };
}

// [ToolDefinition] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho công cụ (Tool Call) definition | Liên kết: frontend/src/types/index.ts.
export interface ToolDefinition {
  name: string;
  description: string;
  domain?: string;
  parameters: any;
  requiresApproval?: boolean;
}

// [Checkpoint] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho điểm sao lưu (Checkpoint) | Liên kết: frontend/src/types/index.ts.
export interface Checkpoint {
  id: string;
  sessionId: string;
  description: string;
  files: string[];
  modifiedFiles?: string[];
  createdFiles?: string[];
  createdAt: string;
}

// [Skill] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho kỹ năng chuyên môn (Skill) | Liên kết: frontend/src/types/index.ts.
export interface Skill {
  name: string;
  description: string;
  content: string;
  path: string;
}

// [MultiAIConfig] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho multi ai cấu hình hệ thống | Liên kết: frontend/src/types/index.ts.
export interface MultiAIConfig {
  id: string;
  name: string;
  baseUrl: string;
  apiKey: string;
  model: string;
  providerId?: string;
  providerName?: string;
  contextWindow?: number;
  maxOutputTokens?: number;
  supportsVision?: boolean;
  toolTransport?: 'native' | 'text';
  localOnly?: boolean;
  assistantPromptProfile?: 'compact';
  timeouts?: {
    headerSeconds?: number;
    firstDataSeconds?: number;
    requestSeconds?: number;
    taskSeconds?: number;
  };
}

// [AIProviderConfig] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho ai nhà cung cấp AI (Provider) cấu hình hệ thống | Liên kết: frontend/src/types/index.ts.
export interface AIProviderConfig {
  id: string;
  name: string;
  baseUrl: string;
  apiKey?: string;
  description?: string;
  isBuiltin?: boolean;
}

// [MultiAIResult] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho multi ai result | Liên kết: frontend/src/types/index.ts.
export interface MultiAIResult {
  modelId: string;
  selectionId?: string;
  modelName: string;
  sandboxDir: string;
  answer: string;
  plan?: Plan;
  diff?: string;
  durationMs: number;
  status: AgentStatus;
  error?: string;
  filesEdited?: string[];
  filesDeleted?: string[];
}

// [MultiAISession] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho multi ai phiên hội thoại (Session) | Liên kết: frontend/src/types/index.ts.
export interface MultiAISession {
  sessionId: string;
  prompt: string;
  verifyCmd?: string;
  createdAt: string;
  results: MultiAIResult[];
  selectedId?: string;
}

// [AgentEvent] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho Agent tự hành sự kiện hệ thống | Liên kết: frontend/src/types/index.ts.
export interface AgentEvent {
  type:
	| 'task_contract'
    | 'status'
    | 'thought'
    | 'plan'
    | 'tool_start'
    | 'tool_end'
    | 'error'
    | 'checkpoint'
    | 'repair'
    | 'question'
    | 'approval_required'
    | 'approval_resolved'
    | 'subagent_background_end'
    | 'timer_fired'
    | 'model_rotated';
  sessionId: string;
  payload: any;
}

// [OpenTab] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho open tab | Liên kết: frontend/src/types/index.ts.
export interface OpenTab {
  path: string;
  title: string;
  content: string;
  isDirty?: boolean;
}

// [FileItem] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho tệp tin item | Liên kết: frontend/src/types/index.ts.
export interface FileItem {
  name: string;
  path: string;
  isDir: boolean;
  children?: FileItem[];
}

export type TrajectoryItem =
  | { type: 'thought'; id: string; text: string; seconds?: number; turn?: number; attemptId?: string }
  | { type: 'progress'; id: string; text: string }
  | { type: 'tool'; toolCall: ToolCall }
  | { type: 'text'; id: string; text: string; turn?: number; attemptId?: string };

// [UnifiedMessage] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho unified tin nhắn hội thoại | Liên kết: frontend/src/types/index.ts.
export interface ProviderFailureDetails {
  provider: string;
  httpStatus?: number;
  reason?: string;
  message: string;
  stopReason: string;
}

export interface UnifiedMessage {
  id: string;
  sender: 'user' | 'agent';
  text: string;
  images?: string[];
  files?: string[];
  thinking?: string;
  workedTime?: string;
  statusNote?: string;
  providerFailure?: ProviderFailureDetails;
  runtimeError?: string;
  plan?: Plan;
  toolCalls?: ToolCall[];
  trajectory?: TrajectoryItem[];
  timestamp?: string;
  multiArena?: {
    conversationId?: string;
    sessionId?: string;
    models: {
      id: string;
      name: string;
      model: string;
      arenaSessionId?: string;
      selectionId?: string;
      filesEdited?: string[];
      filesDeleted?: string[];
      progress?: string;
      toolCalls?: ToolCall[];
      status: 'idle' | 'running' | 'completed' | 'failed';
      output?: string;
      thinking?: string;
      error?: string;
      durationMs?: number;
      durationSeconds?: number;
      plan?: Plan | null;
      trajectory?: TrajectoryItem[];
      liveOutput?: string;
      pendingQuestion?: any;
      messages?: { role: 'user' | 'assistant'; content: string; thinking?: string }[];
      answeredQuestions?: { question: string; answer: string; options?: string[]; timestamp?: number }[];
    }[];
    selectedModelId?: string;
  };
}

// [ChatMessage] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho chat tin nhắn hội thoại | Liên kết: frontend/src/types/index.ts.
export interface ChatMessage {
  id: string;
  sessionId?: string;
  sender: 'user' | 'agent' | 'system' | 'tool';
  content: string;
  thinking?: string;
  toolCalls?: ToolCall[];
  timestamp: string;
}

// [SessionRecord] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho phiên hội thoại (Session) record | Liên kết: frontend/src/types/index.ts.
export interface SessionRecord {
  id: string;
  title: string;
  workspace: string;
  createdAt: string;
  updatedAt: string;
}

// [QuestionPrompt] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho question câu lệnh Prompt | Liên kết: frontend/src/types/index.ts.
export interface QuestionPrompt {
  question: string;
  options?: string[];
  isMultiSelect?: boolean;
}

// [HarnessActivity] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho harness activity | Liên kết: frontend/src/types/index.ts.
export interface HarnessActivity {
  id: number;
  sessionId: string;
  kind: string;
  name: string;
  success: boolean;
  durationMs: number;
  count: number;
  createdAt: string;
}

// [HarnessOverview] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho harness overview | Liên kết: frontend/src/types/index.ts.
export interface HarnessOverview {
  activeContexts: { sessionId: string; workingDirectory: string; telegramChatId: number }[];
  excludedMemories: string[];
  workspace: string;
  capturedAt: string;
  desktopInstalled: boolean;
  model: string;
  maxTurns: number;
  compactionThreshold: number;
  permission: string;
  toolCount: number;
  mcpToolCount: number;
  availableSkills: number;
  activeRuns: string[];
  lessons: string[];
  preferences: string[];
  rules: string[];
  learning: { lastCuration: string; skills: { name: string; managed: boolean; useCount: number; state: string; pinned: boolean; lastActivity: string; createdAt: string }[] };
  activity: HarnessActivity[];
  warnings: string[];
}

// [DesktopHealth] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho desktop health | Liên kết: frontend/src/types/index.ts.
export interface DesktopHealth {
  installed: boolean;
  ready: boolean;
  version: string;
  platform: string;
  accessibility: string;
  error?: string;
}

// [IDEExtensionManifest] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho ide extension manifest | Liên kết: frontend/src/types/index.ts.
export interface IDEExtensionManifest {
  name: string; title?: string; description?: string; repo: string; sha: string; version?: string;
}
// [IDEExtensions] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho ide extensions | Liên kết: frontend/src/types/index.ts.
export interface IDEExtensions {
  workspace: string;
  catalog: IDEExtensionManifest[];
  installed: { manifest: IDEExtensionManifest; enabled: boolean; skills?: string[]; servers?: string[]; warnings?: string[] }[];
}

