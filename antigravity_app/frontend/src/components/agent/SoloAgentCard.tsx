// ============================================================================
// TỆP: frontend/src/components/agent/SoloAgentCard.tsx
// MỤC ĐÍCH: Thẻ hiển thị thông tin và trạng thái làm việc của subagent độc lập được giao việc riêng biệt.
// LIÊN KẾT: Nhận sự kiện từ Go runtime khi có subagent chạy ngầm theo cơ chế ủy quyền.
// ============================================================================

import React from 'react';
import {
  Check,
  Copy,
  Undo2,
} from 'lucide-react';
import { UnifiedMessage, ToolCall } from '../../types';
import { MarkdownMessage } from './MarkdownMessage';
import { TrajectoryStream, WorkingIndicator } from './TrajectoryStream';

// [SoloAgentCardProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho solo Agent tự hành card props | Liên kết: frontend/src/components/agent/SoloAgentCard.tsx.
export interface SoloAgentCardProps {
  message?: UnifiedMessage;
  selectedModel?: string;
  onOpenFile?: (path: string) => void;
  onSelectFile?: (file: string) => void;
  onAcceptAll?: () => void;
  onRejectAll?: () => void;
  onCloseDiffCard?: () => void;
  onUndo?: (msg: UnifiedMessage) => void;
  copiedId?: string | null;
  onCopyText?: (text: string, id: string) => void;
  // Live running turn props
  isLive?: boolean;
  liveStatus?: string | null;
  liveSeconds?: number;
  liveAnswer?: string | null;
  liveTrajectory?: any[];
  liveToolCalls?: ToolCall[];
  liveThinking?: string | null;
}

export const SoloAgentCard: React.FC<SoloAgentCardProps> = ({
  message,
  selectedModel = 'deepseek-v4-pro',
  onOpenFile,
  onSelectFile,
  onAcceptAll,
  onRejectAll,
  onCloseDiffCard,
  onUndo,
  copiedId,
  onCopyText,
  isLive = false,
  liveStatus = null,
  liveSeconds = 1,
  liveAnswer = null,
  liveTrajectory = [],
  liveToolCalls = [],
  liveThinking = null,
}) => {
  // Tìm model được chọn từ Multi-Model Arena nếu tin nhắn này bắt nguồn từ Arena
  const selectedArenaItem: any = message?.multiArena?.models?.find(
    (m: any) => m.id === message?.multiArena?.selectedModelId || m.model === message?.multiArena?.selectedModelId
  );

  const effectiveText = isLive ? (liveAnswer || '') : (message?.text || selectedArenaItem?.output || '');
  const effectiveToolCalls = isLive ? liveToolCalls : (message?.toolCalls || selectedArenaItem?.toolCalls || []);
  const effectiveThinking = isLive ? liveThinking : (message?.thinking || selectedArenaItem?.thinking);
  const effectiveTrajectory = isLive ? liveTrajectory : (message?.trajectory || []);

  const hasInlineTextInTrajectory = Boolean(effectiveTrajectory && effectiveTrajectory.some((t: any) => t.type === 'text'));

  return (
    <div
      id={message?.id ? `vibe-solo-msg-${message.id}` : 'vibe-solo-msg-live'}
      className="ttg-solo-turn"
      style={{
        background: 'transparent',
        border: 'none',
        display: 'flex',
        flexDirection: 'column',
        width: '100%',
        boxShadow: 'none',
        marginBottom: '6px',
        position: 'relative',
      }}
    >
      {/* 1. Trajectory Stream (Thinking & Tools execution) - Không viền khung */}
      {(effectiveTrajectory.length > 0 || effectiveToolCalls.length > 0 || effectiveThinking) && (
        <div style={{ marginBottom: '4px' }}>
          <TrajectoryStream
            trajectory={effectiveTrajectory}
            toolCalls={effectiveToolCalls}
            thinking={effectiveThinking}
            thinkingSeconds={message?.workedTime?.match(/\(([\d\.]+)s\)/)?.[1] || liveSeconds || 7}
            isLive={isLive}
            hideWorkingIndicator={false}
            liveStatus={liveStatus}
            onOpenFile={onOpenFile || onSelectFile}
            onAcceptAll={() => {
              onAcceptAll?.();
              onCloseDiffCard?.();
            }}
            onRejectAll={onRejectAll}
          />
        </div>
      )}

      {/* 2. Main Markdown Text - Để lại chữ thuần túy, không viền, không khung */}
      {effectiveText && !hasInlineTextInTrajectory && (
        <div
          style={{
            padding: '2px 0 4px 0',
            fontSize: '14.5px',
            lineHeight: 1.65,
            color: '#f4f4f5',
          }}
        >
          <MarkdownMessage
            content={effectiveText}
            sender="agent"
            onOpenFile={onOpenFile || onSelectFile}
          />
        </div>
      )}

      {/* 3. Live Working Indicator if streaming without text */}
      {message?.providerFailure && (
        <details className="ttg-assistant-error">
          <summary>Chi tiết kỹ thuật</summary>
          <pre>{[
            message.providerFailure.provider,
            message.providerFailure.httpStatus ? `HTTP ${message.providerFailure.httpStatus}` : '',
            message.providerFailure.reason,
            message.providerFailure.stopReason,
            message.providerFailure.message,
          ].filter(Boolean).join('\n')}</pre>
        </details>
      )}

      {isLive && !effectiveText && effectiveTrajectory.length === 0 && (
        <div style={{ padding: '4px 0' }}>
          <WorkingIndicator />
        </div>
      )}

      {/* 4. Minimal Action Row (Copy & Undo) - Không khung hộp, nhỏ gọn tinh tế dưới chân tin nhắn */}
      {!isLive && effectiveText && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: '8px',
            marginTop: '2px',
            opacity: 0.65,
            transition: 'opacity 0.15s ease',
          }}
          className="hover:opacity-100"
        >
          <button
            type="button"
            onClick={() => onCopyText?.(effectiveText, message?.id || '')}
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: '4px',
              background: 'none',
              border: 'none',
              color: copiedId === message?.id ? '#10b981' : '#71717a',
              fontSize: '11px',
              cursor: 'pointer',
              padding: '2px 4px',
            }}
            className="hover:text-zinc-200"
            title={copiedId === message?.id ? 'Đã sao chép' : 'Sao chép nội dung'}
          >
            {copiedId === message?.id ? <Check size={12} /> : <Copy size={12} />}
            <span>{copiedId === message?.id ? 'Đã sao chép' : 'Sao chép'}</span>
          </button>

          {onUndo && message && (
            <button
              type="button"
              onClick={() => onUndo(message)}
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: '4px',
                background: 'none',
                border: 'none',
                color: '#71717a',
                fontSize: '11px',
                cursor: 'pointer',
                padding: '2px 4px',
              }}
              className="hover:text-zinc-200"
              title="Thu hồi và chỉnh sửa lại tin nhắn này (Undo)"
            >
              <Undo2 size={12} />
              <span>Undo</span>
            </button>
          )}
        </div>
      )}

      {/* 5. Status Note if any */}
      {message?.statusNote && (
        <div
          style={{
            color: '#38bdf8',
            fontSize: '11px',
            padding: '2px 0',
            fontWeight: 500,
          }}
        >
          {message.statusNote}
        </div>
      )}
    </div>
  );
};
