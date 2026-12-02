// ============================================================================
// TỆP: frontend/src/components/conversation/ConversationHeader.tsx
// MỤC ĐÍCH: Single Halyard session header (V3 Section 5):
//           CHỈ GIỮ MỘT icon Activity duy nhất bên phải (không có nhãn chữ "Hoạt động"),
//           có tooltip tiếng Việt, trạng thái active và chấm chỉ báo khi AI đang chạy.
// ============================================================================

import React, { memo } from 'react';
import { Activity } from 'lucide-react';
import { VI } from '../../services/i18n';

interface ConversationHeaderProps {
  title: string;
  badge?: string;
  context?: React.ReactNode;
  actions?: React.ReactNode;
  detailsOpen?: boolean;
  isRunning?: boolean;
  onToggleTimeline?: () => void;
}

export const ConversationHeader: React.FC<ConversationHeaderProps> = memo(({
  title,
  badge,
  context,
  actions,
  detailsOpen = false,
  isRunning = false,
  onToggleTimeline,
}) => {
  return (
    <header className="ttg-conv-header ttg-liquid-glass" data-testid="conversation-header">
      <div className="ttg-conv-header-title-row">
        {badge && <span className="ttg-badge ttg-badge-accent">{badge}</span>}
        <h2 className="ttg-conv-header-title" title={title}>
          {title}
        </h2>
      </div>
      {context && <div className="ttg-conv-header-context">{context}</div>}
      <div className="ttg-conv-header-actions">
        {actions}
        {onToggleTimeline && (
          <button
            type="button"
            data-testid="header-activity-btn"
            className={`ttg-sidebar-icon-btn ttg-activity-icon-btn${detailsOpen ? ' is-pinned' : ''}`}
            aria-pressed={detailsOpen}
            onClick={onToggleTimeline}
            title={detailsOpen ? 'Ẩn bảng hoạt động' : VI.timeline.title}
            aria-label={detailsOpen ? 'Ẩn bảng hoạt động' : VI.timeline.title}
          >
            <Activity size={16} strokeWidth={1.75} />
            {isRunning && <span className="ttg-activity-live-dot" aria-hidden="true" />}
          </button>
        )}
      </div>
    </header>
  );
});

ConversationHeader.displayName = 'ConversationHeader';
