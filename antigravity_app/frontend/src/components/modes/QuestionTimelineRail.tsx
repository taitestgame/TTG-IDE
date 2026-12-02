// ============================================================================
// TỆP: frontend/src/components/modes/QuestionTimelineRail.tsx
// MỤC ĐÍCH: Thanh dòng thời gian bên cạnh khung chat, liệt kê các câu hỏi của người dùng để nhảy nhanh tới từng lượt.
// LIÊN KẾT: Được VibeMode.tsx import; nhận UnifiedMessage và render qua createPortal.
// ============================================================================

import React, { useState, useEffect, useMemo } from 'react';
import { createPortal } from 'react-dom';
import { Clock } from 'lucide-react';
import { UnifiedMessage } from '../../types';

// [QuestionTimelineRailProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho question timeline rail props | Liên kết: frontend/src/components/modes/QuestionTimelineRail.tsx.
interface QuestionTimelineRailProps {
  messages: UnifiedMessage[];
  scrollContainerRef: React.RefObject<HTMLDivElement>;
}

export const QuestionTimelineRail: React.FC<QuestionTimelineRailProps> = ({
  messages,
  scrollContainerRef,
}) => {
  const [hoveredIdx, setHoveredIdx] = useState<number | null>(null);
  const [activeMsgId, setActiveMsgId] = useState<string | null>(null);
  const [tooltipPos, setTooltipPos] = useState<{ top: number; left: number } | null>(null);

  // Extract all user questions in chronological order
  const userQuestions = useMemo(() => {
    return messages
      .filter((m) => m.sender === 'user')
      .map((m, idx) => {
        const raw = (m as any).content || m.text || '';
        // Loại bỏ markdown code fence và html tags để lấy trích đoạn sạch sẽ
        const clean = raw
          .replace(/```[\s\S]*?```/g, '')
          .replace(/<[^>]+>/g, '')
          .replace(/\s+/g, ' ')
          .trim();
        return {
          index: idx + 1,
          id: m.id,
          text: clean || (m.images?.length ? '(Đính kèm hình ảnh)' : m.files?.length ? '(Đính kèm tệp tin)' : '(Câu hỏi)'),
          timestamp: m.timestamp || '',
        };
      });
  }, [messages]);

  // Scroll-spy: track which question is currently visible near the top of viewport
  useEffect(() => {
    const container = scrollContainerRef.current;
    if (!container || userQuestions.length === 0) return;

    const handleScroll = () => {
      const containerTop = container.getBoundingClientRect().top;
      let currentActive = userQuestions[0]?.id || null;

      for (let i = 0; i < userQuestions.length; i++) {
        const q = userQuestions[i];
        const el = document.getElementById(`vibe-msg-${q.id}`);
        if (el) {
          const rect = el.getBoundingClientRect();
          if (rect.top - containerTop <= 160) {
            currentActive = q.id;
          } else {
            break;
          }
        }
      }
      setActiveMsgId(currentActive);
    };

    container.addEventListener('scroll', handleScroll, { passive: true });
    handleScroll();

    return () => {
      container.removeEventListener('scroll', handleScroll);
    };
  }, [userQuestions, scrollContainerRef]);

  const scrollToQuestion = (msgId: string) => {
    setActiveMsgId(msgId);
    const el = document.getElementById(`vibe-msg-${msgId}`);
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' });
      el.classList.remove('ttg-highlight-target');
      void el.offsetWidth;
      el.classList.add('ttg-highlight-target');
      window.setTimeout(() => el.classList.remove('ttg-highlight-target'), 1600);
    }
  };

  const handleMouseEnter = (e: React.SyntheticEvent<HTMLButtonElement>, idx: number) => {
    const rect = e.currentTarget.getBoundingClientRect();
    setTooltipPos({
      top: rect.top + rect.height / 2,
      left: rect.left - 8,
    });
    setHoveredIdx(idx);
  };

  if (userQuestions.length < 3) return null;

  return (
    <>
      <div
        className="hide-scrollbar"
        style={{
          position: 'relative',
          flex: '0 0 28px',
          alignSelf: 'center',
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          gap: '2px',
          padding: '2px 0',
          zIndex: 25,
          userSelect: 'none',
          pointerEvents: 'auto',
          maxHeight: '65vh',
          overflowY: 'auto',
          scrollbarWidth: 'none',
          msOverflowStyle: 'none',
        }}
        title="Dải mốc lịch sử câu hỏi (Di chuột để xem trước, click vạch để cuộn nhanh)"
      >
        {/* Vertical Notches / Ticks Rail */}
        <div
          style={{
            display: 'flex',
            flexDirection: 'column',
            alignItems: 'center',
            gap: '2px',
          }}
        >
          {userQuestions.map((q, idx) => {
            const isActive = activeMsgId === q.id || (!activeMsgId && idx === 0);
            const isHovered = hoveredIdx === idx;

            return (
              <button
                type="button"
                key={q.id}
                onMouseEnter={(e) => handleMouseEnter(e, idx)}
                onMouseLeave={() => setHoveredIdx(null)}
                onFocus={(e) => handleMouseEnter(e, idx)}
                onBlur={() => setHoveredIdx(null)}
                onClick={() => scrollToQuestion(q.id)}
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  width: '28px',
                  height: '14px',
                  cursor: 'pointer',
                  border: 0,
                  background: 'none',
                  padding: '2px 0',
                }}
                aria-label={`Cuộn đến câu hỏi #${q.index}`}
              >
                {/* Notch Line */}
                <div
                  style={{
                    width: isActive ? '18px' : isHovered ? '14px' : '9px',
                    height: isActive ? '3px' : '2px',
                    background: isActive ? 'var(--ag-blue)' : isHovered ? 'var(--ag-text-secondary)' : 'var(--ag-border-strong)',
                    borderRadius: '2px',
                    transition: 'all 0.15s ease',
                    boxShadow: 'none',
                  }}
                />
              </button>
            );
          })}
        </div>
      </div>

      {/* Floating Tooltip positioned via createPortal directly into document.body (Free from any ancestor CSS transform) */}
      {hoveredIdx !== null && tooltipPos && tooltipPos.left >= 100 && userQuestions[hoveredIdx] && createPortal(
        <div
          style={{
            position: 'fixed',
            left: `${tooltipPos.left}px`,
            top: `${tooltipPos.top}px`,
            transform: 'translate(-100%, -50%)',
            width: 'max-content',
            maxWidth: `min(280px, ${tooltipPos.left - 8}px)`,
            background: 'var(--ttg-bg-elevated)',
            border: '1px solid var(--ttg-border-default)',
            borderRadius: '8px',
            padding: '7px 11px',
            boxShadow: 'var(--ttg-shadow-lg)',
            zIndex: 999999,
            pointerEvents: 'none',
            display: 'flex',
            flexDirection: 'column',
            gap: '3px',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
            <span style={{ fontSize: '10px', fontWeight: 700, color: 'var(--ttg-text-secondary)', letterSpacing: '0.5px' }}>
              CÂU HỎI #{userQuestions[hoveredIdx].index}
            </span>
            {userQuestions[hoveredIdx].timestamp && (
              <span style={{ fontSize: '9.5px', color: 'var(--ttg-text-muted)', display: 'flex', alignItems: 'center', gap: '3px' }}>
                <Clock size={9} />
                {(() => {
                  try {
                    const d = new Date(userQuestions[hoveredIdx].timestamp);
                    if (!isNaN(d.getTime())) {
                      return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
                    }
                  } catch {}
                  return userQuestions[hoveredIdx].timestamp;
                })()}
              </span>
            )}
          </div>
          <div
            style={{
              fontSize: '11.5px',
              color: 'var(--ttg-text-primary)',
              lineHeight: 1.35,
              maxHeight: '52px',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              display: '-webkit-box',
              WebkitLineClamp: 2,
              WebkitBoxOrient: 'vertical',
              wordBreak: 'break-word',
            }}
          >
            {userQuestions[hoveredIdx].text}
          </div>
        </div>,
        document.body
      )}
    </>
  );
};
