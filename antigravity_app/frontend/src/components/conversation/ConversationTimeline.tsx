// ============================================================================
// TỆP: frontend/src/components/conversation/ConversationTimeline.tsx
// MỤC ĐÍCH: Dòng thời gian hoạt động dùng chung cho hội thoại (Vibe & Assistant).
//           Nhóm theo turn/hoạt động thực tế, lọc theo loại, nhấn để cuộn tới message/tool
//           và highlight nhẹ (không tạo event bus song song).
// ============================================================================

import React, { memo, useMemo, useState } from 'react';
import {
  Activity,
  AlertCircle,
  ChevronRight,
  CheckCircle2,
  FileCode,
  FileSearch,
  FileText,
  FlaskConical,
  Search,
  ShieldAlert,
  Terminal,
  Wrench,
} from 'lucide-react';
import { ToolCall, UnifiedMessage } from '../../types';
import { VI } from '../../services/i18n';

export type ActivityCategory =
  | 'all'
  | 'analyze'
  | 'read'
  | 'search'
  | 'edit'
  | 'command'
  | 'tool'
  | 'test'
  | 'approval'
  | 'error';

export interface TimelineActivityEntry {
  id: string;
  sessionId: string;
  messageId: string;
  turnIndex: number;
  category: Exclude<ActivityCategory, 'all'>;
  title: string;
  detail?: string;
  status: 'running' | 'done' | 'error' | 'reconciliation';
  durationMs?: number;
  toolCall?: ToolCall;
}

export function classifyToolActivity(call: ToolCall): Exclude<ActivityCategory, 'all'> {
  if (call.isError) return 'error';
  const name = (call.name || '').toLowerCase();
  if (/approve|permission|gate/.test(name)) return 'approval';
  if (/test|pytest|vitest|jest|go_test/.test(name)) return 'test';
  if (/write|edit|modify|replace|create_file|patch/.test(name)) return 'edit';
  if (/read|view|open|cat|list_dir/.test(name)) return 'read';
  if (/search|grep|find|glob|web/.test(name)) return 'search';
  if (/command|terminal|shell|exec|run/.test(name)) return 'command';
  if (/think|plan|analyz/.test(name)) return 'analyze';
  return 'tool';
}

const FILTER_META: { id: ActivityCategory; label: string }[] = [
  { id: 'all', label: VI.timeline.all },
  { id: 'read', label: VI.timeline.read },
  { id: 'search', label: VI.timeline.search },
  { id: 'edit', label: VI.timeline.edit },
  { id: 'command', label: VI.timeline.command },
  { id: 'test', label: VI.timeline.test },
  { id: 'tool', label: VI.timeline.tool },
  { id: 'error', label: VI.timeline.error },
];

export function extractTimelineEntries(
  sessionId: string,
  messages: UnifiedMessage[],
  liveToolCalls: ToolCall[] = []
): TimelineActivityEntry[] {
  const entries: TimelineActivityEntry[] = [];
  const seen = new Set<string>();
  let turnIndex = 0;

  for (const msg of messages) {
    if (msg.sender === 'user') {
      turnIndex += 1;
      continue;
    }
    const calls = msg.toolCalls || [];
    for (let i = 0; i < calls.length; i++) {
      const tc = calls[i];
      const key = tc.id || `${msg.id}_tc_${i}_${tc.name}`;
      if (seen.has(key)) continue;
      seen.add(key);
      entries.push({
        id: key,
        sessionId,
        messageId: msg.id,
        turnIndex: Math.max(1, turnIndex),
        category: classifyToolActivity(tc),
        title: tc.toolSummary || tc.name,
        detail: tc.arguments?.path || tc.arguments?.filePath || tc.arguments?.command || tc.name,
        status: tc.receipt?.outcome === 'unknown_outcome' ? 'reconciliation' : tc.isError ? 'error' : 'done',
        durationMs: tc.durationMs,
        toolCall: tc,
      });
    }
  }

  for (let i = 0; i < liveToolCalls.length; i++) {
    const tc = liveToolCalls[i];
    const key = tc.id || `live_tc_${i}_${tc.name}`;
    if (seen.has(key)) continue;
    seen.add(key);
    entries.push({
      id: key,
      sessionId,
      messageId: 'live',
      turnIndex: Math.max(1, turnIndex),
      category: classifyToolActivity(tc),
      title: tc.toolSummary || tc.name,
      detail: tc.arguments?.path || tc.arguments?.filePath || tc.arguments?.command || tc.name,
      status: tc.receipt?.outcome === 'unknown_outcome' ? 'reconciliation' : tc.isError ? 'error' : tc.result !== undefined ? 'done' : 'running',
      durationMs: tc.durationMs,
      toolCall: tc,
    });
  }

  return entries;
}

interface ConversationTimelineProps {
  sessionId: string;
  messages: UnifiedMessage[];
  liveToolCalls?: ToolCall[];
  onJumpToEntry: (entry: TimelineActivityEntry) => void;
  onInspectEntry?: (entry: TimelineActivityEntry) => void;
}

export const ConversationTimeline: React.FC<ConversationTimelineProps> = memo(({
  sessionId,
  messages,
  liveToolCalls = [],
  onJumpToEntry,
  onInspectEntry,
}) => {
  const [expanded, setExpanded] = useState(false);
  const [filter, setFilter] = useState<ActivityCategory>('all');

  const entries = useMemo(
    () => extractTimelineEntries(sessionId, messages, liveToolCalls),
    [sessionId, messages, liveToolCalls]
  );

  const filtered = useMemo(
    () => (filter === 'all' ? entries : entries.filter((e) => e.category === filter)),
    [entries, filter]
  );

  const iconFor = (cat: Exclude<ActivityCategory, 'all'>) => {
    switch (cat) {
      case 'read': return <FileText size={13} />;
      case 'search': return <FileSearch size={13} />;
      case 'edit': return <FileCode size={13} />;
      case 'command': return <Terminal size={13} />;
      case 'test': return <FlaskConical size={13} />;
      case 'approval': return <ShieldAlert size={13} />;
      case 'error': return <AlertCircle size={13} />;
      default: return <Wrench size={13} />;
    }
  };

  return (
    <div className="ttg-timeline-root" data-testid="conversation-timeline">
      <div className="ttg-timeline-filters" role="tablist" aria-label="Lọc hoạt động">
        {FILTER_META.map(({ id, label }) => {
          const count = id === 'all' ? entries.length : entries.filter((e) => e.category === id).length;
          if (id !== 'all' && count === 0) return null;
          return (
            <button
              key={id}
              type="button"
              role="tab"
              aria-selected={filter === id}
              className={`ttg-timeline-chip${filter === id ? ' is-active' : ''}`}
              onClick={() => {setFilter(id); setExpanded(false)}}
            >
              <span>{label}</span>
              <small>{count}</small>
            </button>
          );
        })}
      </div>

      {filtered.length === 0 ? (
        <div className="ttg-timeline-empty">{VI.timeline.empty}</div>
      ) : (
        <ol className="ttg-timeline-list">
          {(expanded ? filtered : filtered.slice(-5)).map((entry) => (
            <li key={entry.id} className="ttg-timeline-item">
              <button
                type="button"
                className={`ttg-timeline-row is-${entry.status}`}
                onClick={() => onJumpToEntry(entry)}
                title={[entry.title,entry.detail,VI.timeline.jumpTo].filter(Boolean).join(' · ')}
              >
                <span className="ttg-timeline-icon">{iconFor(entry.category)}</span>
                <span className="ttg-timeline-copy">
                  <strong>{entry.title}</strong>
                  {entry.detail && <small>{entry.detail}</small>}
                </span>
                <span className="ttg-timeline-meta">
                  <span>#{entry.turnIndex}</span>
                  {entry.status === 'done' && <CheckCircle2 size={12} style={{ color: 'var(--ttg-success)' }} />}
                  {entry.status === 'error' && <AlertCircle size={12} style={{ color: 'var(--ttg-danger)' }} />}
                  {entry.status === 'reconciliation' && <span style={{ color: 'var(--ttg-warning)' }}>Cần đối soát</span>}
                </span>
              </button>
              {onInspectEntry && entry.toolCall && (
                <button
                  type="button"
                  className="ttg-timeline-inspect-btn"
                  onClick={() => onInspectEntry(entry)}
                  aria-label={VI.actions.inspectDetails + " · " + entry.title}
                  title={VI.actions.inspectDetails}
                >
                  <ChevronRight size={14} aria-hidden="true" />
                </button>
              )}
            </li>
          ))}
        </ol>
      )}
      {filtered.length > 5 && <button className="ttg-history-more" type="button" aria-expanded={expanded} onClick={()=>setExpanded(!expanded)}>
        {expanded ? 'Thu gọn' : 'Xem thêm ' + (filtered.length-5) + ' thao tác trước'}
      </button>}
    </div>
  );
});

ConversationTimeline.displayName = 'ConversationTimeline';
