// ============================================================================
// TỆP: frontend/src/components/conversation/ToolNode.tsx
// MỤC ĐÍCH: Compact Halyard tool-call summary row; clicking opens DetailsDrawer.
// ============================================================================

import React from 'react';
import { AlertCircle, CheckCircle2, ChevronRight, Loader2, Wrench } from 'lucide-react';
import { DetailsDrawerPayload } from '../shell/DetailsDrawer';

interface ToolNodeProps {
  name: string;
  summary?: string;
  status?: 'running' | 'success' | 'error';
  durationMs?: number;
  args?: Record<string, any>;
  result?: string;
  onInspect?: (payload: DetailsDrawerPayload) => void;
}

export const ToolNode: React.FC<ToolNodeProps> = ({
  name,
  summary,
  status = 'success',
  durationMs,
  args,
  result,
  onInspect,
}) => {
  const statusIcon =
    status === 'running' ? (
      <Loader2 size={13} className="animate-spin" style={{ color: 'var(--ttg-accent)' }} />
    ) : status === 'error' ? (
      <AlertCircle size={13} style={{ color: 'var(--ttg-danger)' }} />
    ) : (
      <CheckCircle2 size={13} style={{ color: 'var(--ttg-success)' }} />
    );

  const handleClick = () => {
    if (!onInspect) return;
    const sections: string[] = [];
    if (args && Object.keys(args).length > 0) {
      sections.push(`// Arguments\n${JSON.stringify(args, null, 2)}`);
    }
    if (result) {
      sections.push(`// Output\n${result}`);
    }
    onInspect({
      kind: 'tool',
      title: name,
      subtitle: summary || status,
      meta: {
        status,
        duration: durationMs ? `${durationMs} ms` : undefined,
      },
      content: sections.join('\n\n') || '(Chưa có kết quả)',
    });
  };

  return (
    <button type="button" className="ttg-tool-node" onClick={handleClick} data-testid="tool-node">
      <span className="ttg-tool-node-left">
        {statusIcon}
        <Wrench size={12} style={{ color: 'var(--ttg-text-tertiary)', flexShrink: 0 }} />
        <span className="ttg-tool-node-name">{name}</span>
        {summary && <span className="ttg-tool-node-summary">{summary}</span>}
      </span>
      <span className="ttg-tool-node-right">
        {durationMs !== undefined && durationMs > 0 && <span>{durationMs} ms</span>}
        <span>Chi tiết</span>
        <ChevronRight size={13} />
      </span>
    </button>
  );
};
