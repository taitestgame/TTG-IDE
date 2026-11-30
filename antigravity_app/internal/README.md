> Bản đồ agent hiện hành: [agent/README.md](agent/README.md). Lệnh, xử lý ảnh và idle stream đã tách thành package con. Các mô tả “10 module” bên dưới là bản phân nhóm cũ, không phải số tệp hiện tại.

# TTG IDE — Kiến Trúc Hệ Thống & Cấu Trúc Mã Nguồn `internal/`

Tài liệu này tổng hợp cấu trúc thư mục, chức năng của từng module mã nguồn trong `internal/` nhằm giúp lập trình viên dễ dàng đọc, tra cứu và bảo trì hệ thống **TTG IDE**.

---

## 1. Bản Đồ Tổng Quan Thư Mục `internal/`

```text
internal/
├── agent/            # Nhân xử lý AI Agent (Đã tinh gọn thành 10 module mạch lạc)
├── bridge/           # Cầu nối mạng Sing-box proxy (:2080), OpenCode (:4096), Go bridge (:5050)
├── capabilities/     # Bộ công cụ (Tools) và quyền hạn thực thi của Agent
│   └── tools/        # 8 nhóm công cụ chuyên biệt (agent, fs, git, mcp, search, skills, terminal, web)
├── checkpoint/       # Cơ chế lưu snapshot và rollback trạng thái workspace (Undo/Redo)
├── context/          # Bộ quản lý context bộ nhớ (Memory Engine, Threat Scanner, Memory Redaction)
├── extensions/       # Hệ thống quản lý Extension / Plugin mở rộng tính năng
├── logger/           # Hệ thống ghi log tập trung phục vụ debug và hiển thị
├── modelrouter/      # Định tuyến model đa phân khúc (Fast, Coding, Reasoning)
├── skills/           # Trình tải và quản lý Kỹ năng (Skills Curator & Loader)
└── storage/          # Cơ sở dữ liệu SQLite lưu trữ cấu hình, lịch sử phiên, task
    └── sqlite/       # Triển khai tầng truy cập SQLite
```

---

## 2. Chi Tiết Thư Mục `internal/agent/` (10 Modules Chuẩn Hóa)

Toàn bộ 49 file vụn trước đây đã được sắp xếp và gộp thành **10 module mạch lạc**, mỗi module phụ trách trọn vẹn một mảng chức năng, loại bỏ hoàn toàn sự phân mảnh:

| Module | File | Chức năng chính |
| :--- | :--- | :--- |
| **1. Runtime Core** | `runtime.go` | Nhân điều phối `AgentRuntime`, vòng lặp thực thi `Execute`, hooks vòng đời, executor, turn budget, phát hiện loop, và safety gate. |
| **2. Model Client** | `model_client.go` | HTTP Client kết nối tới máy chủ AI, bóc tách thinking tokens `<think>`, xử lý streaming SSE, rate limit headers, và OpenAI tool schemas. |
| **3. AI Providers** | `providers.go` | Đăng ký và quản lý các adapter OpenAI, Anthropic Claude, Gemini, cache catalog models.dev, và cơ chế tự động phục hồi/chuyển model fallback. |
| **4. Vision (Orca)** | `vision.go` | Xử lý ảnh đính kèm theo chuẩn Orca (gửi native trực tiếp tới endpoint, phân giải capability `supportsVision`, auxiliary text pass). |
| **5. Tool Broker** | `tools.go` | Định tuyến lời gọi tool, manifest công cụ kích hoạt, phân quyền authorization, kiểm tra JSON schema, output guard, và bóc tách XML/DSML tool call. |
| **6. Planning** | `planning.go` | Sinh kế hoạch từng bước (`Plan`), gửi kế hoạch lên UI để duyệt, checklist to-do, completion criteria, verification test runner, và background review. |
| **7. Subagent** | `subagent.go` | Khởi tạo và quản lý vòng đời subagent, background batch jobs, steering message queue, và Git worktree độc lập. |
| **8. Session** | `session.go` | Quản lý phiên làm việc, phê duyệt tool approval, snapshot/restore trạng thái, context window compaction/pruning, và transcript logging. |
| **9. Kernel Sandbox**| `kernel.go`<br>*(kèm `kernel_job_windows.go` & `kernel_job_other.go`)* | Môi trường sandbox thực thi mã Go với Yaegi interpreter, quản lý subprocess, RPC tool bridge và Windows Job Object limits. |
| **10. Types & Config** | `types.go` | Định nghĩa toàn bộ kiểu dữ liệu cốt lõi (`Message`, `Plan`, `ToolCall`, `Checkpoint`, `AgentEvent`, `AgentRuntimeConfig`, `MultiAIConfig`, `MultiAIArena`). |

---

## 3. Chi Tiết Thư Mục `internal/capabilities/`

Chứa toàn bộ các công cụ (Tools) mà AI Agent có thể sử dụng:
- **`manager.go`**: Quản lý đăng ký tool (`Register`), tìm kiếm tool, và lấy định nghĩa tool (`GetDefinitions`).
- **`sysproc_windows.go` / `sysproc_other.go`**: Thiết lập cờ hệ thống để ẩn cửa sổ console khi chạy lệnh ngầm trên Windows.
- **`types.go`**: Kiểu `Tool`, `ToolDefinition`, `ToolHandler`.

### 8 nhóm công cụ trong `internal/capabilities/tools/`:
1. **`tools/fs/`** (11 files): Thao tác tệp tin an toàn (`read_file`, `write_file`, `edit_file`, `delete_file`, `move_file`, `list_dir`, `list_files`, `path_safety`).
2. **`tools/git/`** (5 files): Quản lý phiên bản Git (`git_status`, `git_diff`, `git_commit`, `git_action`, `git_tools`).
3. **`tools/terminal/`** (10 files): Chạy lệnh shell & tiến trình nền (`run_command`, `manage_task`, `schedule`, `cron`).
4. **`tools/search/`** (6 files): Tìm kiếm mã nguồn và cấu trúc code (`grep_search`, `find_files`, `search_code`, `extract_symbols`).
5. **`tools/web/`** (11 files): Trình duyệt & Web (`fetch_web_request`, `browser_control`, `chrome_cdp`, `search_web`, `generate_image`, `vision_analyze`).
6. **`tools/agent/`** (12 files): Công cụ giao tiếp Agent (`spawn_subagent`, `manage_subagent`, `ask_question`, `attempt_completion`, `remember_lesson`, `todo_list`, `session_search`).
7. **`tools/mcp/`** (10 files): Giao thức Model Context Protocol (MCP client, OAuth, SSE, schema cache, supervisor).
8. **`tools/skills/`** (1 file): Đăng ký và gọi kỹ năng mở rộng.

---

## 4. Quy Chuẩn Xử Lý Thị Giác (Orca Multimodal Standard)

Hệ thống tuân thủ nghiêm ngặt nguyên lý **Orca**:
1. **Không âm thầm đổi luồng (Zero Covert Degradation)**: Ở chế độ `Auto` và `Native`, ảnh được gửi nguyên bản (`image_url`) trực tiếp tới endpoint được cấu hình. IDE không tự ý gọi model phụ để chuyển ảnh thành chữ.
2. **Minh bạch lỗi từ endpoint**: Nếu máy chủ AI phản hồi từ chối ảnh (HTTP 400/422), thông báo lỗi thật sẽ được trình bày trực tiếp cho người dùng, tuyệt đối không giấu lỗi hay giả vờ model đã xem ảnh.
