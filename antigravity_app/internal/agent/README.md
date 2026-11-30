# Kiến trúc `internal/agent` & `internal/assistant` (TTG OmniCore)

## 1. `internal/agent` (Lõi Thực Thi Agent & Các Gói Con)
### Tệp gốc (`internal/agent/`)
- `runtime.go`: Bộ điều phối chính (`AgentRuntime`), vòng lặp ReAct, quản lý trạng thái và phát sự kiện.
- `types.go`: Các kiểu dữ liệu cốt lõi (`Mode`, `AgentStatus`, `Plan`, `ToolCall`, `AgentRuntimeConfig`) và cầu nối các gói con.
- `tools.go`: Bộ điều phối công cụ (`ToolBroker`), lọc công cụ tối giản (`scopeToolsForGoal`) và phát hiện lỗi lặp.
- `tool_scheduler.go`: Lập lịch chạy công cụ song song (ReadOnly) và tuần tự (Write).
- `model_client.go`: Giao tiếp HTTP/SSE với mô hình AI và tách luồng suy nghĩ (`ThinkingTokenIsolator`).
- `providers.go`: Bộ chuyển đổi giao thức OpenAI, Anthropic Claude và Google Gemini Native.
- `session.go`: Quản lý phiên làm việc, lịch sử ngữ cảnh (`ContextHistory`) và nén token (`Compaction`).
- `planning.go`: Bộ lập kế hoạch (`Planner`), danh sách việc cần làm (`Todo`) và tự kiểm chứng (`Verifier`).
- `subagent.go`: Quản lý tác tử con chạy nền và cô lập không gian làm việc bằng Git Worktree.
- `vision.go`: Xử lý ảnh chụp màn hình và đa phương thức (Multimodal Vision).
- `http_transport.go`: Quản lý kết nối HTTP Pool và tự động kiểm tra/vượt qua Proxy lỗi.
- `kernel.go`, `kernel_job_windows.go`, `kernel_job_other.go`: Hộp cát thực thi mã Go/Python qua RPC.

### Các gói con (`internal/agent/*`)
- `billing/` (`usage.go`): Bộ đếm thống kê token theo phiên và theo model (`UsageAccumulator`).
- `catalog/` (`models_dev.go`): Tra cứu năng lực model và hỗ trợ đọc ảnh (`LookupVision`, `CachedVision`).
- `commands/` (`tasks.go`): Mở rộng các lệnh tắt (`/plan`, `/goal`, `/test`, `/review`).
- `credentials/` (`pool.go`, `store.go`): Xoay vòng nhiều tài khoản API (`CredentialPool`) và lưu trữ khóa.
- `effort/` (`effort.go`): Cấu hình mức độ suy luận (`ReasoningSettings`) cho từng họ model.
- `media/` (`images.go`): Chuẩn hóa và thu nhỏ hình ảnh đính kèm trước khi gửi lên LLM.
- `safety/` (`gate.go`, `budget.go`): Cổng kiểm duyệt an toàn 3 lớp (`SafetyGate`) và ngân sách vòng lặp (`IterationBudget`).
- `sanitizer/` (`sanitizer.go`): Làm sạch các thẻ suy nghĩ nội bộ/tool-tag trước khi hiển thị (`CleanScratchpadAnswer`).
- `stream/` (`idle.go`): Bộ canh thời gian chờ (idle watchdog) khi đọc luồng SSE streaming.

## 2. `internal/assistant` (Mô-đun Trợ Lý Cá Nhân TTG OmniCore)
- `prompt/` (`system_prompt.go`): System prompt của Trợ lý TTG OmniCore, bộ nhận diện lời chào và gắn múi giờ Việt Nam.
- `disclosure/` (`deferred_tools.go`): Cơ chế ẩn/hiện công cụ thông minh theo ngữ cảnh (`DeferredTools`) để tối ưu token.
- `artifacts/` (`delivery.go`): Sao lưu tệp đính kèm ngoài workspace, tự động thu thập tệp xuất ra và mở trực tiếp tệp trên Windows (`OpenArtifact`, `ResolveArtifactPath`).
- `idebridge/` (`bridge.go`): Schema công cụ `ide_control` kết nối Trợ lý với Coding Agent và giao diện IDE.
- `notch/` (`notch.go`): Cấu hình, trạng thái hiển thị và xử lý ảnh dán cho thanh nổi Dynamic Island.
- `quickbar/` (`window.go`, `window_windows.go`, `window_other.go`): Cửa sổ nổi Win32 + WebView2 (Dynamic Island 60fps) trên Desktop.
- `hotkey/` (`hotkey_windows.go`, `hotkey_other.go`): Đăng ký phím tắt toàn hệ thống `Ctrl+Space` và kiểm tra tiến trình.
- `cron/` (`workspace.go`): Kiểm tra thư mục làm việc và nạp tệp chỉ thị cho lịch hẹn giờ (Cron Jobs).
- `lock/` (`telegram_lock.go`): Khóa tiến trình đơn nhất (Single Instance Lock) cho Telegram Bot.
