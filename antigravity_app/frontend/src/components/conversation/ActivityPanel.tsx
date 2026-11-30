// ============================================================================
// TỆP: frontend/src/components/conversation/ActivityPanel.tsx
// MỤC ĐÍCH: Activity Panel động bên phải (V3 Section 5):
//           5 nhóm thu gọn/mở rộng từ dữ liệu runtime thực tế:
//           A. Nhiệm vụ hiện tại | B. Agent & Sub-agent | C. Lịch sử gọi công cụ
//           D. Thay đổi mã nguồn | E. Phê duyệt và lỗi
// ============================================================================

import React, { memo, useMemo, useState } from 'react';
import {
  AlertCircle,
  Bot,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  FileCode,
  ListChecks,
  ShieldAlert,
  Wrench,
} from 'lucide-react';
import { Plan, ToolCall, UnifiedMessage } from '../../types';
import { ConversationTimeline, TimelineActivityEntry } from './ConversationTimeline';

export interface ActivityPanelProps {
  sessionId: string;
  messages: UnifiedMessage[];
  liveToolCalls: ToolCall[];
  livePlan: Plan | null;
  liveStatus: string | null;
  liveSeconds?: number;
  loading: boolean;
  modifiedFiles: string[];
  pendingApproval?: { requestId: string; toolName: string; args: any; reason: string } | null;
  autoOpenActivity: boolean;
  onToggleAutoOpen: (next: boolean) => void;
  onJumpToEntry: (entry: TimelineActivityEntry) => void;
  onInspectEntry?: (entry: TimelineActivityEntry) => void;
  onOpenFile?: (path: string) => void;
}

export const ActivityPanel: React.FC<ActivityPanelProps> = memo(({
  sessionId,
  messages,
  liveToolCalls,
  livePlan,
  liveStatus,
  liveSeconds,
  loading,
  modifiedFiles,
  pendingApproval,
  autoOpenActivity,
  onToggleAutoOpen,
  onJumpToEntry,
  onInspectEntry,
  onOpenFile,
}) => {
  const [openGroups, setOpenGroups] = useState<Record<string, boolean>>({
    task: true,
    agents: true,
    tools: true,
    changes: true,
    alerts: true,
  });

  const toggle = (key: string) => setOpenGroups((p) => ({ ...p, [key]: !p[key] }));

  // Extract real sub-agent calls from runtime tool calls (never invent fake agents)
  const subAgentCalls = useMemo(() => {
    const all = [...messages.flatMap((m) => m.toolCalls || []), ...liveToolCalls];
    return all.filter((tc) => /subagent|invoke_subagent|delegate|vanguard/i.test(tc.name));
  }, [messages, liveToolCalls]);

  const errorCalls = useMemo(() => {
    const all = [...messages.flatMap((m) => m.toolCalls || []), ...liveToolCalls];
    return all.filter((tc) => tc.isError);
  }, [messages, liveToolCalls]);

  // Active plan: livePlan first, else latest plan from session messages
  const activePlan = useMemo(() => {
    if (livePlan && livePlan.steps?.length) return livePlan;
    for (let i = messages.length - 1; i >= 0; i--) {
      if (messages[i].plan?.steps?.length) return messages[i].plan!;
    }
    return null;
  }, [livePlan, messages]);

  const completedSteps = activePlan ? activePlan.steps.filter((s) => s.status === 'success').length : 0;

  return (
    <div className="ttg-activity-panel" data-testid="activity-panel">
      {/* Auto-open preference row */}
      <label className="ttg-activity-pref-row" style={{ cursor: 'pointer' }}>
        <span>Tự động mở khi AI hoạt động</span>
        <input
          type="checkbox"
          checked={autoOpenActivity}
          onChange={(e) => onToggleAutoOpen(e.target.checked)}
          style={{ margin: 0, cursor: 'pointer' }}
        />
      </label>

      {/* A. Nhiệm vụ hiện tại */}
      <section className="ttg-activity-group" aria-label="Nhiệm vụ hiện tại">
        <button type="button" className="ttg-activity-group-head" onClick={() => toggle('task')}>
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
            <ListChecks size={14} style={{ color: 'var(--ttg-accent)' }} />
            <span>Nhiệm vụ hiện tại</span>
          </span>
          {openGroups.task ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
        </button>
        {openGroups.task && (
          <div className="ttg-activity-group-body">
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', color: 'var(--ttg-text-secondary)' }}>
              <span>{loading ? liveStatus || 'Đang thực thi…' : 'Sẵn sàng'}</span>
              {loading && liveSeconds !== undefined && (
                <span style={{ display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 11, color: 'var(--ttg-text-muted)' }}>
                  <Clock size={11} /> {liveSeconds}s
                </span>
              )}
            </div>
            {activePlan ? (
              <div style={{ display: 'flex', flexDirection: 'column', gap: 4, marginTop: 4 }}>
                <div style={{ fontSize: 11.5, color: 'var(--ttg-text-muted)' }}>
                  Kế hoạch: {completedSteps}/{activePlan.steps.length} bước hoàn thành
                </div>
                {activePlan.steps.map((step) => (
                  <div key={step.id} style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                    <CheckCircle2
                      size={12}
                      style={{
                        color: step.status === 'success' ? 'var(--ttg-success)' : step.status === 'failed' ? 'var(--ttg-danger)' : 'var(--ttg-text-muted)',
                        flexShrink: 0,
                      }}
                    />
                    <span style={{ color: step.status === 'success' ? 'var(--ttg-text-secondary)' : 'var(--ttg-text-primary)' }}>
                      {step.title || step.description}
                    </span>
                  </div>
                ))}
              </div>
            ) : (
              <div style={{ fontSize: 11.5, color: 'var(--ttg-text-muted)' }}>Chưa có kế hoạch nhiều bước nào được ghi nhận.</div>
            )}
          </div>
        )}
      </section>

      {/* B. Agent và Sub-agent */}
      {(subAgentCalls.length > 0 || loading) && (
        <section className="ttg-activity-group" aria-label="Agent và Sub-agent">
          <button type="button" className="ttg-activity-group-head" onClick={() => toggle('agents')}>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
              <Bot size={14} style={{ color: 'var(--ttg-accent)' }} />
              <span>Agent & Sub-agent ({subAgentCalls.length + 1})</span>
            </span>
            {openGroups.agents ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
          </button>
          {openGroups.agents && (
            <div className="ttg-activity-group-body">
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                <strong>Agent chính</strong>
                <span className="ttg-badge">{loading ? 'Đang chạy' : 'Sẵn sàng'}</span>
              </div>
              {subAgentCalls.map((sc, i) => (
                <div key={sc.id || i} style={{ paddingLeft: 10, borderLeft: '2px solid var(--ttg-border-default)', fontSize: 11.5 }}>
                  <div><strong>{sc.toolSummary || sc.name}</strong></div>
                  <div style={{ color: sc.isError ? 'var(--ttg-danger)' : 'var(--ttg-text-muted)' }}>
                    {sc.isError ? 'Lỗi' : sc.result !== undefined ? 'Hoàn thành' : 'Đang thực thi'}
                    {sc.durationMs ? ` · ${Math.round(sc.durationMs)} ms` : ''}
                  </div>
                </div>
              ))}
            </div>
          )}
        </section>
      )}

      {/* C. Lịch sử gọi công cụ */}
      <section className="ttg-activity-group" aria-label="Lịch sử gọi công cụ">
        <button type="button" className="ttg-activity-group-head" onClick={() => toggle('tools')}>
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
            <Wrench size={14} style={{ color: 'var(--ttg-accent)' }} />
            <span>Lịch sử gọi công cụ</span>
          </span>
          {openGroups.tools ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
        </button>
        {openGroups.tools && (
          <div className="ttg-activity-group-body">
            <ConversationTimeline
              sessionId={sessionId}
              messages={messages}
              liveToolCalls={liveToolCalls}
              onJumpToEntry={onJumpToEntry}
              onInspectEntry={onInspectEntry}
            />
          </div>
        )}
      </section>

      {/* D. Thay đổi mã nguồn */}
      {modifiedFiles.length > 0 && (
        <section className="ttg-activity-group" aria-label="Thay đổi mã nguồn">
          <button type="button" className="ttg-activity-group-head" onClick={() => toggle('changes')}>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
              <FileCode size={14} style={{ color: 'var(--ttg-accent)' }} />
              <span>Thay đổi mã nguồn ({modifiedFiles.length})</span>
            </span>
            {openGroups.changes ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
          </button>
          {openGroups.changes && (
            <div className="ttg-activity-group-body">
              {modifiedFiles.map((f) => (
                <button
                  key={f}
                  type="button"
                  className="ttg-tree-row"
                  onClick={() => onOpenFile?.(f)}
                  title={`Mở ${f}`}
                >
                  <FileCode size={13} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
                  <span className="ttg-tree-name">{f.split(/[/\\]/).pop() || f}</span>
                </button>
              ))}
            </div>
          )}
        </section>
      )}

      {/* E. Phê duyệt và lỗi */}
      {(pendingApproval || errorCalls.length > 0) && (
        <section className="ttg-activity-group" aria-label="Phê duyệt và lỗi">
          <button type="button" className="ttg-activity-group-head" onClick={() => toggle('alerts')}>
            <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
              <ShieldAlert size={14} style={{ color: 'var(--ttg-danger)' }} />
              <span>Phê duyệt & Lỗi ({(pendingApproval ? 1 : 0) + errorCalls.length})</span>
            </span>
            {openGroups.alerts ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
          </button>
          {openGroups.alerts && (
            <div className="ttg-activity-group-body">
              {pendingApproval && (
                <div className="ttg-multiai-error" style={{ background: 'var(--ttg-warning-soft)', color: 'var(--ttg-warning)', borderColor: 'transparent' }}>
                  <strong>Chờ phê duyệt:</strong> {pendingApproval.toolName}
                  <div>{pendingApproval.reason}</div>
                </div>
              )}
              {errorCalls.map((ec, i) => (
                <div key={ec.id || i} className="ttg-multiai-error">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 5 }}>
                    <AlertCircle size={12} /> <strong>{ec.name}</strong>
                  </div>
                  <div style={{ marginTop: 2 }}>{typeof ec.result === 'string' ? ec.result.slice(0, 180) : 'Công cụ trả về lỗi.'}</div>
                </div>
              ))}
            </div>
          )}
        </section>
      )}
    </div>
  );
});

ActivityPanel.displayName = 'ActivityPanel';
