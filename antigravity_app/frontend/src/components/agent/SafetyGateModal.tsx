// ============================================================================
// TỆP: frontend/src/components/agent/SafetyGateModal.tsx
// MỤC ĐÍCH: Cổng an toàn kiểm soát quyền thực thi các lệnh nguy hiểm (xóa tệp hàng loạt, chạy lệnh hệ thống đặc quyền).
// LIÊN KẾT: Bảo vệ môi trường làm việc của người dùng trước các tác vụ rủi ro cao.
// ============================================================================

import React from 'react';
import { Terminal, Check, X, ShieldCheck } from 'lucide-react';

// [SafetyGateModalProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho safety gate hộp thoại (Modal) props | Liên kết: frontend/src/components/agent/SafetyGateModal.tsx.
interface SafetyGateModalProps {
  command: string;
  reason?: string;
  onApprove: () => void;
  onDeny: () => void;
  onApproveAlways?: () => void;
  inline?: boolean;
}

// [cleanCommandText] Tác dụng: Component/Hàm giao diện xử lý clean lệnh thực thi text | Liên kết: frontend/src/components/agent/SafetyGateModal.tsx.
function cleanCommandText(raw: string): string {
  if (!raw) return '';
  const trimmed = raw.trim();
  const firstBrace = trimmed.indexOf('{');
  if (firstBrace >= 0) {
    try {
      const jsonStr = trimmed.slice(firstBrace).trim();
      const parsed = JSON.parse(jsonStr);
      if (parsed.CommandLine && typeof parsed.CommandLine === 'string') {
        return parsed.CommandLine.trim();
      }
      if (parsed.command && typeof parsed.command === 'string') {
        return parsed.command.trim();
      }
      if (parsed.path || parsed.TargetFile || parsed.targetFile) {
        return `${trimmed.slice(0, firstBrace).trim()} ${parsed.path || parsed.TargetFile || parsed.targetFile}`;
      }
    } catch {}
  }
  return trimmed;
}

export const SafetyGateModal: React.FC<SafetyGateModalProps> = ({
  command,
  reason,
  onApprove,
  onDeny,
  onApproveAlways,
  inline = false,
}) => {
  const displayCmd = cleanCommandText(command);

  return (
    <div
      style={{
        margin: inline ? '6px 0 8px 0' : '10px 0',
        padding: '10px 14px',
        borderRadius: '8px',
        background: '#18181b',
        border: '1px solid #27272a',
        boxShadow: '0 4px 16px rgba(0, 0, 0, 0.35)',
        fontFamily: "'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif",
      }}
    >
      {/* Header bar tiêu chuẩn, không hù dọa */}
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '8px', marginBottom: '6px' }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
          <Terminal size={14} color="#a1a1aa" />
          <span
            style={{
              fontSize: '12px',
              fontWeight: 600,
              color: '#f4f4f5',
            }}
          >
            Xác nhận thực thi
          </span>
        </div>
        <span style={{ fontSize: '11px', color: '#71717a' }}>Chờ xác nhận</span>
      </div>

      {reason && !reason.includes('modify files') && !reason.includes('This tool') && (
        <p style={{ fontSize: '11.5px', color: '#a1a1aa', margin: '2px 0 6px 0', lineHeight: '1.4' }}>
          {reason}
        </p>
      )}

      {/* Code box đen than tiêu chuẩn, Cascadia Code */}
      <div
        style={{
          background: '#09090b',
          border: '1px solid rgba(255, 255, 255, 0.08)',
          borderRadius: '5px',
          padding: '6px 10px',
          fontFamily: "'Cascadia Code', 'Fira Code', Consolas, monospace",
          fontSize: '11.5px',
          color: '#e4e4e7',
          marginBottom: '8px',
          wordBreak: 'break-all',
          maxHeight: '90px',
          overflowY: 'auto',
          lineHeight: '1.45',
        }}
      >
        <code>$ {displayCmd}</code>
      </div>

      {/* Action buttons tiêu chuẩn, không màu mè */}
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'flex-end', gap: '6px', flexWrap: 'wrap' }}>
        <button
          type="button"
          onClick={onDeny}
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: '4px',
            padding: '4px 10px',
            borderRadius: '4px',
            background: 'rgba(255, 255, 255, 0.05)',
            border: '1px solid #3f3f46',
            color: '#d4d4d8',
            fontSize: '11.5px',
            fontWeight: 500,
            cursor: 'pointer',
            transition: 'background 0.15s ease',
          }}
          className="hover:bg-zinc-800 hover:text-white"
        >
          <X size={12} />
          <span>Từ chối</span>
        </button>

        {onApproveAlways && (
          <button
            type="button"
            onClick={onApproveAlways}
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: '4px',
              padding: '4px 10px',
              borderRadius: '4px',
              background: 'rgba(56, 189, 248, 0.08)',
              border: '1px solid rgba(56, 189, 248, 0.25)',
              color: '#38bdf8',
              fontSize: '11.5px',
              fontWeight: 500,
              cursor: 'pointer',
              transition: 'background 0.15s ease',
            }}
            className="hover:bg-sky-500/20"
            title="Tự động cho phép và không hỏi lại các lệnh tiếp theo (Chuyển sang chế độ Full)"
          >
            <ShieldCheck size={12} />
            <span>Luôn cho phép</span>
          </button>
        )}

        <button
          type="button"
          onClick={onApprove}
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: '4px',
            padding: '4px 12px',
            borderRadius: '4px',
            background: '#2563eb',
            border: 'none',
            color: '#ffffff',
            fontSize: '11.5px',
            fontWeight: 500,
            cursor: 'pointer',
            transition: 'background 0.15s ease',
          }}
          className="hover:bg-blue-600"
        >
          <Check size={12} />
          <span>Chạy lệnh</span>
        </button>
      </div>
    </div>
  );
};
