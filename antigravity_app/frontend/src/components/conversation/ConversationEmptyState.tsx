// ============================================================================
// TỆP: frontend/src/components/conversation/ConversationEmptyState.tsx
// MỤC ĐÍCH: Clean Halyard EmptyHero (brand mark, headline, workspace pill — no 3-card clutter).
// ============================================================================

import React from 'react';
import { FolderOpen, Terminal } from 'lucide-react';

interface ConversationEmptyStateProps {
  headline?: string;
  subtitle?: string;
  workspaceName?: string;
  onOpenFolder?: () => void;
  extraMeta?: React.ReactNode;
}

export const ConversationEmptyState: React.FC<ConversationEmptyStateProps> = ({
  headline = 'TTG IDE',
  subtitle = 'Mô tả tác vụ bạn muốn thực hiện trong workspace. Dùng @ để đính kèm tệp hoặc / để mở lệnh nhanh.',
  workspaceName,
  onOpenFolder,
  extraMeta,
}) => {
  return (
    <div className="ttg-conv-empty" data-testid="conversation-empty-hero">
      <div className="ttg-conv-empty-mark">
        <Terminal size={20} />
      </div>
      <h1>{headline}</h1>
      <p>{subtitle}</p>
      <div className="ttg-conv-empty-meta">
        {workspaceName && (
          <button
            type="button"
            className="ttg-btn"
            onClick={onOpenFolder}
            title="Chọn thư mục workspace"
          >
            <FolderOpen size={13} style={{ color: 'var(--ttg-accent)' }} />
            <span>{workspaceName}</span>
          </button>
        )}
        {extraMeta}
      </div>
    </div>
  );
};
