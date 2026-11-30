// ============================================================================
// TỆP: frontend/src/services/i18n.ts
// MỤC ĐÍCH: Từ điển Việt hóa thống nhất cho toàn bộ giao diện TTG IDE.
//           Giữ nguyên tên model, đường dẫn tệp, code, API và enum nội bộ backend.
// ============================================================================

export const VI = {
  // Điều hướng chính
  nav: {
    vibe: 'Vibe',
    ide: 'Lập trình',
    assistant: 'Trợ lý',
    research: 'Phòng nghiên cứu',
    multiAi: 'Đa mô hình',
    newConversation: 'Cuộc hội thoại mới',
    searchPlaceholder: 'Tìm cuộc hội thoại…',
    commandPalette: 'Bảng lệnh',
    workspace: 'Không gian làm việc',
    recentSessions: 'Lịch sử phiên',
    settings: 'Cài đặt',
    focusMode: 'Chế độ tập trung',
    exitFocusMode: 'Thoát chế độ tập trung',
    collapseSidebar: 'Thu gọn thanh bên',
    expandSidebar: 'Mở rộng thanh bên',
    openFolder: 'Mở thư mục dự án',
    noProject: 'Chưa mở dự án',
    notchShow: 'Thanh nổi: Đang bật',
    notchHide: 'Thanh nổi: Đang ẩn',
  },

  // Chủ đề giao diện
  theme: {
    dark: 'Giao diện: Tối',
    light: 'Giao diện: Sáng',
    system: 'Giao diện: Hệ thống',
  },

  // Trạng thái chung
  status: {
    idle: 'Sẵn sàng',
    running: 'Đang thực hiện',
    completed: 'Hoàn thành',
    failed: 'Thất bại',
    canceled: 'Đã hủy',
    blocked: 'Bị chặn',
    pendingApproval: 'Chờ phê duyệt',
    saving: 'Đang lưu…',
    saved: 'Đã lưu',
  },

  // Hành động chung
  actions: {
    save: 'Lưu',
    cancel: 'Hủy',
    retry: 'Thử lại',
    close: 'Đóng',
    copy: 'Sao chép',
    copied: 'Đã sao chép',
    delete: 'Xóa',
    clear: 'Làm sạch',
    apply: 'Áp dụng',
    stop: 'Dừng lại',
    pin: 'Ghim bảng chi tiết',
    unpin: 'Bỏ ghim bảng chi tiết',
    expand: 'Mở rộng',
    collapse: 'Thu gọn',
    backToLatest: 'Về tin nhắn mới nhất',
    inspectDetails: 'Xem chi tiết',
    hideDetails: 'Ẩn bảng chi tiết',
    openDetails: 'Mở bảng chi tiết',
  },

  // Bảng chi tiết (Inspector)
  inspector: {
    title: 'Bảng chi tiết',
    empty: 'Chưa có nội dung cần kiểm tra.',
    toolCall: 'Gọi công cụ',
    diff: 'So sánh thay đổi',
    file: 'Xem tệp',
    trajectory: 'Dòng thời gian hoạt động',
    evidence: 'Bằng chứng thực thi',
    noOutput: '(Không có dữ liệu đầu ra)',
  },

  // Dòng thời gian hoạt động (Activity Timeline)
  timeline: {
    title: 'Dòng thời gian hoạt động',
    all: 'Tất cả',
    analyze: 'Phân tích',
    read: 'Đọc tệp',
    search: 'Tìm kiếm',
    edit: 'Sửa tệp',
    command: 'Chạy lệnh',
    tool: 'Gọi công cụ',
    test: 'Kiểm thử',
    approval: 'Phê duyệt',
    error: 'Lỗi',
    done: 'Hoàn thành',
    empty: 'Chưa có hoạt động nào trong phiên này.',
    jumpTo: 'Cuộn tới vị trí trong hội thoại',
  },

  // Phòng nghiên cứu (Research Lab)
  research: {
    title: 'Phòng nghiên cứu',
    subtitle: 'Kiểm chứng giả thuyết, phân tích tác động mã nguồn và bằng chứng thực thi có kiểm soát.',
    labs: {
      overview: 'Tổng quan',
      impact: 'Phân tích tác động',
      experiments: 'Phòng thử nghiệm',
      causal: 'Phân tích nguyên nhân lỗi',
      living: 'Tri thức mã nguồn',
      verifiedCoding: 'Lập trình kiểm chứng',
      resumable: 'Khôi phục tác vụ',
      learning: 'Học từ kết quả kiểm chứng',
    },
    generationModes: {
      DETERMINISTIC_FIXTURE: 'Bộ dữ liệu thử nghiệm cố định',
      SCRIPTED_MODEL: 'Mô hình kịch bản cục bộ (Loopback)',
      GENERATION_FIXTURE: 'Bộ sinh dữ liệu tổng hợp (Không gọi API)',
      LIVE_MODEL_GENERATION: 'Sinh mã bằng mô hình trực tiếp (Cần cấp phép)',
      LIVE_MODEL: 'Nghiên cứu trực tiếp cô lập (Cần worker)',
    } as Record<string, string>,
    fixtures: {
      bugfix: 'Sửa lỗi biên (Boundary bugfix)',
      performance: 'Tối ưu hiệu năng (Hàm tính tổng)',
      no_winner: 'Đối chứng không có nhánh thắng (Mã nguồn giống nhau)',
      cancellation: 'Kiểm thử hủy tác vụ chậm',
    } as Record<string, string>,
    transports: {
      native: 'Gọi công cụ gốc (Native)',
      text: 'Giao thức văn bản ERTB',
    } as Record<string, string>,
    managedOutputTitle: 'Nhật ký thực thi (Chỉ đọc)',
    advancedDetails: 'Chi tiết kỹ thuật nâng cao',
    safetyNotice: 'Mọi thử nghiệm đều chạy trong sandbox có kiểm soát, giữ nguyên hợp đồng an toàn và không tự động hợp nhất vào mã nguồn chính.',
  },

  // Đa mô hình (Multi-AI)
  multiAi: {
    title: 'Đa mô hình',
    subtitle: 'So sánh phản hồi, thời gian xử lý và thay đổi mã nguồn song song giữa các mô hình.',
    sharedPromptLabel: 'Câu hỏi chung cho tất cả mô hình',
    sharedPromptPlaceholder: 'Nhập yêu cầu hoặc câu hỏi cần đối chiếu song song giữa các mô hình…',
    addModel: 'Thêm mô hình',
    maxModelsToast: 'Đã đạt giới hạn tối đa 4 mô hình so sánh song song.',
    minModelsToast: 'Cần giữ lại ít nhất 1 mô hình để đối chiếu.',
    runAll: 'Chạy đối chiếu',
    runningCount: 'Đang đối chiếu',
    attachActiveFile: 'Kèm tệp đang mở',
    emptyColumnTitle: 'Chưa có phản hồi',
    emptyColumnHint: 'Nhập câu hỏi chung bên dưới và nhấn Chạy đối chiếu.',
    thinkingLabel: 'Quá trình suy luận',
    applyToEditor: 'Áp dụng vào trình soạn thảo',
    applySandbox: 'Áp dụng thay đổi từ sandbox (có checkpoint)',
    rerunSingle: 'Chạy lại riêng mô hình này',
    removeColumn: 'Xóa mô hình này',
  },
} as const;

export function humanizeGenerationMode(raw: string): string {
  return VI.research.generationModes[raw] || raw;
}

export function humanizeFixtureKind(raw: string): string {
  return VI.research.fixtures[raw] || raw;
}

export function humanizeExperimentStatus(raw: string): string {
  const map: Record<string, string> = {
    CREATED: 'Đã khởi tạo',
    RUNNING: 'Đang thực hiện',
    FINISHED: 'Hoàn thành',
    COMPLETED: 'Hoàn thành',
    FAILED: 'Thất bại',
    CANCELED: 'Đã hủy',
    CANCELLED: 'Đã hủy',
    BLOCKED: 'Bị chặn',
    REVIEWED: 'Đã thẩm định',
    ARCHIVED: 'Đã lưu trữ',
    NO_WINNER: 'Không có nhánh thắng',
    WINNER: 'Có nhánh thắng',
  };
  return map[raw?.toUpperCase()] || raw;
}
