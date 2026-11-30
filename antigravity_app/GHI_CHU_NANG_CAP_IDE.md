# GHI CHÚ NÂNG CẤP TTG-IDE (CODING AGENT & TRỢ LÝ ASSISTANT)

Tài liệu này tóm tắt rõ ràng **những gì đã được dọn dẹp, những nâng cấp nào từ nghiên cứu ERTB-Ultra Unified đã được gắn trực tiếp vào TTG-IDE (`ttgide.exe`)**, và cách bạn kiểm tra trực tiếp trên IDE.

---

## 1. Đã tách bạch hoàn toàn Project Nghiên Cứu và Project IDE chính

1. **Thư mục Nghiên Cứu Độc Lập (`c:\python\anchuyennganh\TTG-IDE\ertb_research_project\`)**:
   - Đóng gói riêng thành 1 Go module độc lập (`ertb_research_project`), không dính vào quá trình build của IDE.
   - Chia rõ 2 phiên bản:
     - `01_khong_nang_cap_harness_legacy/` — **Bản 1 (Không nâng cấp Harness)**: Chỉ dùng ERTB làm giao thức truyền tải siêu gọn (`!delta`, `!patch`, `!graph`), biên dịch về lệnh `edit_file` của Harness cũ kèm khóa đĩa nguyên tử.
     - `02_co_nang_cap_harness_2.0/` — **Bản 2 (Có nâng cấp Harness 2.0)**: Bộ điều phối DAG thế hệ mới (`!graph` song song, `!verify` rollback bộ nhớ Staging, `fd://` Smart Recall, Yield/Resume, Pre-Exec Sandbox, Dual-Copy CRC32 Disk WAL).
     - `benchmarks_and_tests/` — Chứa toàn bộ bài test `T1`–`T40` và bộ nghiệm thu 8/8 `TestERTBProductionAcceptanceSuite`.

2. **Thư mục IDE chính (`c:\python\anchuyennganh\TTG-IDE\antigravity_app\`)**:
   - Đã dọn sạch toàn bộ thư mục/file rác nghiên cứu (`backup_ertb_unified`, `hanesstool2.0`, `test/` nghiên cứu, `baocao.md` ở root).
   - Giữ lại và tích hợp sâu **Bản 1 (`hanesstool`) + Lõi `internal/agent/ertb`** vào cả **Coding Agent** lẫn **Trợ lý (OmniCore Assistant)**.

---

## 2. Sơ đồ các file đã nâng cấp trong TTG-IDE (`antigravity_app`)

| File trong `antigravity_app` | Vai trò & Nâng cấp đã áp dụng |
| :--- | :--- |
| `internal/agent/ertb/core.go` | **Lõi Giao thức ERTB-Ultra Unified**: Phân tích cú pháp `!delta <file>::<symbol>` (định vị hàm bằng Go AST `go/parser` + tiền điều kiện `EXPECT`), `!patch <file> @L<a>..L<b>#<hash>` (kiểm tra mã băm 12-hex), và `!graph` đa bước. Chặn Path Traversal (`..`) và Intent Isolation (không chạy lệnh nằm trong câu "Ví dụ:"). |
| `hanesstool/ertb_legacy.go` | **Bộ Thực Thi Đĩa Nguyên Tử (P0-A Hardened)**: <br>1. Chống thoát Symlink/Junction ra ngoài Workspace (`filepath.EvalSymlinks`).<br>2. Ghi qua file tạm duy nhất (`.ertb.<pid>.<ts>.<seq>.tmp`) + `fsync` + `os.Rename`.<br>3. Khóa liên tiến trình `<file>.ertb.lock` có Heartbeat 50ms & `owner_token` chống PID reuse.<br>4. Kiểm tra lại SHA-256 sát lúc `Rename` và kiểm tra mã băm ERTB trước khi Rollback để **không bao giờ ghi đè chỉnh sửa mới của người dùng trên VS Code / Notepad**. |
| `internal/agent/ertb_canary_bridge.go` | **Cầu nối Canary Production (P0-C & P1)**: <br>- Bóc tách khối lệnh ERTB (`ExtractCleanERTBWireBlock`), nạp cả file ở thư mục gốc lẫn thư mục con (`internal/...`, `frontend/...`).<br>- Máy trạng thái 3 pha chống chạy lặp (`NO_SIDE_EFFECT` / `ROLLED_BACK` / `UNKNOWN`).<br>- Công tắc ngắt khẩn cấp `SetERTBCanaryKillSwitch` (`ERTB_CANARY_KILL_SWITCH=true`). |
| `internal/agent/types.go` | **Bật sẵn mặc định cho IDE (`DefaultAgentRuntimeConfig`)**: Bật `ERTBShadowEnabled: true` và `ERTBCanaryEnabled: true` mặc định để khi mở `ttgide.exe`, cả Coding Agent và Trợ lý đều sử dụng được ngay. |
| `internal/agent/runtime.go` | **Gắn trực tiếp vào vòng lặp ReAct (`AgentRuntime.Run`)**: Dùng chung cho cả **Coding Agent (Code/Vibe)** và **Trợ lý (Assistant Desktop & Telegram)**. Khi AI phản hồi bằng chỉ thị `!delta`, `!patch`, hoặc `!graph`, Runtime tự động thực thi nguyên tử qua `TryExecuteERTBLegacyCanary`, bắn sự kiện `tool_start`/`tool_end` lên giao diện và lưu lịch sử phiên. |
| `internal/assistant/prompt/system_prompt.go` | **Cập nhật System Prompt của Trợ lý (TTG Assistant)**: Bổ sung hướng dẫn năng lực số 5 về giao thức sửa file nguyên tử ERTB-Ultra Unified (`hanesstool`). |

---

## 3. Cách kiểm tra (Test) trực tiếp trên TTG-IDE

1. **Chạy file thực thi đã build**:
   - Mở `c:\python\anchuyennganh\TTG-IDE\antigravity_app\ttgide.exe` (hoặc `c:\python\anchuyennganh\TTG-IDE\ttgide.exe`).
2. **Test trên Coding Agent hoặc Trợ lý (Assistant)**:
   - Bạn có thể giao việc sửa code bình thường (Agent dùng Native Tool Call kèm Shadow Telemetry ghi log kiểm chứng), **hoặc** yêu cầu trực tiếp Agent/Trợ lý:
     > *"Hãy sửa hàm X trong file Y bằng cú pháp ERTB `!delta` (hoặc `!patch`)"*
   - Hệ thống sẽ tự động chạy `TryExecuteERTBLegacyCanary`, kiểm tra AST `EXPECT` + khóa `.ertb.lock`, ghi đĩa nguyên tử và hiển thị kết quả `[ERTB-Ultra Unified Atomic Commit]` ngay trên khung chat!

