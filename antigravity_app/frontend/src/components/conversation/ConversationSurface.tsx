// ============================================================================
// TỆP: frontend/src/components/conversation/ConversationSurface.tsx
// MỤC ĐÍCH: Shared Halyard ConversationRoot layout used across Vibe, IDE, and Assistant.
// ============================================================================

import React from 'react';
import './Conversation.css';

interface ConversationSurfaceProps {
  compact?: boolean;
  header?: React.ReactNode;
  banner?: React.ReactNode;
  transcriptRef?: React.RefObject<HTMLDivElement>;
  isEmpty?: boolean;
  emptyState?: React.ReactNode;
  children?: React.ReactNode;
  dock?: React.ReactNode;
  composer?: React.ReactNode;
  testId?: string;
}

export const ConversationSurface: React.FC<ConversationSurfaceProps> = ({
  compact = false,
  header,
  banner,
  transcriptRef,
  isEmpty = false,
  emptyState,
  children,
  dock,
  composer,
  testId = 'conversation-surface',
}) => {
  return (
    <div
      className={`ttg-conv-root${compact ? ' is-compact' : ''}`}
      data-testid={testId}
      data-chat-panel="true"
    >
      {header}
      {banner}
      <div
        ref={transcriptRef}
        className="ttg-conv-transcript"
        style={isEmpty ? { display: 'flex', flexDirection: 'column', justifyContent: 'center' } : undefined}
      >
        {isEmpty && emptyState ? (
          emptyState
        ) : (
          <div className="ttg-conv-transcript-inner">{children}</div>
        )}
      </div>
      {(dock || composer) && (
        <div className="ttg-conv-composer-region">
          <div className="ttg-conv-composer-stack">
            {dock}
            {composer}
          </div>
        </div>
      )}
    </div>
  );
};
