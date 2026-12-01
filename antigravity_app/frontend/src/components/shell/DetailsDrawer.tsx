// ============================================================================
// TỆP: frontend/src/components/shell/DetailsDrawer.tsx
// MỤC ĐÍCH: Inspector ngữ cảnh bên phải (Halyard pattern) — mặc định đóng khi không có nội dung,
//           hỗ trợ Ghim (Pin/Unpin), Đóng, Mở rộng, quản lý theo mode & session (BUG-UI-02).
// ============================================================================

import React, { memo } from 'react';
import {
  Activity,
  GitCompare,
  Pin,
  PinOff,
  Terminal,
  Wrench,
  X,
} from 'lucide-react';
import { VI } from '../../services/i18n';
import { StandardFileIcon } from '../common/StandardFileIcon';

export interface DetailsDrawerPayload {
  kind: 'tool' | 'diff' | 'file' | 'trajectory' | 'evidence';
  title: string;
  subtitle?: string;
  content?: string;
  meta?: Record<string, string | number | boolean | undefined>;
  sessionId?: string;
}

interface DetailsDrawerProps {
  payload: DetailsDrawerPayload | null;
  pinned?: boolean;
  onTogglePin?: () => void;
  onClose: () => void;
  children?: React.ReactNode;
}

export const DetailsDrawer: React.FC<DetailsDrawerProps> = memo(({
  payload,
  pinned = false,
  onTogglePin,
  onClose,
  children,
}) => {
  if (!payload && !children) {
    return <div className="ttg-details-drawer" data-testid="details-drawer-empty" aria-hidden="true" />;
  }

  const kindLabel =
    payload?.kind === 'diff'
      ? VI.inspector.diff
      : payload?.kind === 'file'
      ? VI.inspector.file
      : payload?.kind === 'evidence'
      ? VI.inspector.evidence
      : payload?.kind === 'trajectory'
      ? VI.inspector.trajectory
      : VI.inspector.toolCall;

  const icon =
    payload?.kind === 'diff' ? (
      <GitCompare size={14} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
    ) : payload?.kind === 'file' ? (
      <StandardFileIcon filename={payload.title} size={17} />
    ) : payload?.kind === 'evidence' ? (
      <Terminal size={14} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
    ) : payload?.kind === 'trajectory' ? (
      <Activity size={14} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
    ) : (
      <Wrench size={14} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
    );

  return (
    <div className="ttg-details-drawer ttg-animate-panel" data-testid="details-drawer" data-pinned={pinned ? 'true' : 'false'}>
      <header className="ttg-details-header">
        <div className="ttg-details-title">
          {icon}
          <div className="ttg-details-heading">
            <div className="ttg-details-kicker">{kindLabel}</div>
            <strong title={payload?.title}>{payload?.title || VI.inspector.title}</strong>
            {payload?.subtitle && payload.kind !== 'file' && (
              <div className="ttg-details-subtitle" title={payload.subtitle}>{payload.subtitle}</div>
            )}
          </div>
        </div>
        <div className="ttg-details-actions">
          {onTogglePin && (
            <button
              type="button"
              className={`ttg-sidebar-icon-btn${pinned ? ' is-pinned' : ''}`}
              onClick={onTogglePin}
              aria-pressed={pinned}
              title={pinned ? VI.actions.unpin : VI.actions.pin}
              aria-label={pinned ? VI.actions.unpin : VI.actions.pin}
            >
              {pinned ? <PinOff size={14} /> : <Pin size={14} />}
            </button>
          )}
          <button
            type="button"
            className="ttg-sidebar-icon-btn"
            onClick={onClose}
            title={VI.actions.hideDetails}
            aria-label={VI.actions.hideDetails}
          >
            <X size={15} />
          </button>
        </div>
      </header>
      <div className="ttg-details-body">
        {children}
        {payload?.kind === 'file' && payload.subtitle && (
          <div className="ttg-details-file-location">
            <span>Đường dẫn</span>
            <div>{payload.subtitle}</div>
          </div>
        )}
        {payload?.meta && Object.keys(payload.meta).length > 0 && (
          <div className="ttg-details-meta-grid">
            {Object.entries(payload.meta).map(([k, v]) =>
              v !== undefined ? (
                <span key={k} className="ttg-badge">
                  <span>{k}:</span> <strong>{String(v)}</strong>
                </span>
              ) : null
            )}
          </div>
        )}
        {payload?.content !== undefined && (
          <pre className="ttg-details-pre">{payload.content || VI.inspector.noOutput}</pre>
        )}
      </div>
    </div>
  );
});

DetailsDrawer.displayName = 'DetailsDrawer';
