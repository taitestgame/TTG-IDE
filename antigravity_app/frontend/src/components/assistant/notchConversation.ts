// ============================================================================
// TỆP: frontend/src/components/assistant/notchConversation.ts
// MỤC ĐÍCH: Hàm tiện ích xử lý định dạng tin nhắn và đồng bộ lịch sử hội thoại cho thanh Notch nổi.
// LIÊN KẾT: Gọi từ NotchChat.tsx để chuẩn hóa dữ liệu tin nhắn trao đổi giữa Notch và IDE.
// ============================================================================

// The floating preview follows the newest question; the saved session remains complete.
// [latestNotchTurn] Tác dụng: Component/Hàm giao diện xử lý latest thanh trợ lý nổi (Notch) turn | Liên kết: frontend/src/components/assistant/notchConversation.ts.
export function latestNotchTurn<T extends { sender: string }>(rows: T[]): T[] {
  for (let i = rows.length - 1; i >= 0; i--) if (rows[i].sender === 'user') return rows.slice(i);
  return rows.slice(-1);
}

export function sameAssistantResult(a: string, b: string): boolean {
  const normalize = (value: string) => value.trim().replace(/^(?:(?:Lỗi|Error|Tác vụ dừng|Tác vụ chưa hoàn tất):\s*)+/i, '').trim();
  return !!normalize(a) && normalize(a) === normalize(b);
}
