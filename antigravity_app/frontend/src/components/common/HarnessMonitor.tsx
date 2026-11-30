// ============================================================================
// TỆP: frontend/src/components/common/HarnessMonitor.tsx
// MỤC ĐÍCH: Bảng giám sát chu trình Harness và học hỏi tự động: theo dõi tiến hóa kỹ năng, ghi nhớ bài học và tự sửa sai.
// LIÊN KẾT: Hiển thị trong tab Cài đặt Harness để người dùng kiểm soát tri thức mà IDE tự tích lũy.
// ============================================================================

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { WailsService } from '../../services/wailsBridge';
import './HarnessMonitor.css';
import type { TaskObservation } from '../../services/taskObservation';

import type { HarnessOverview, DesktopHealth } from '../../types';

const eventNames: Record<string, string> = {
  rag_recall: 'RAG · truy xuất ngữ cảnh',
  run_started: 'Bắt đầu lượt chạy', run_finished: 'Kết thúc lượt chạy',
  tool_start: 'Bắt đầu công cụ', tool_end: 'Kết quả công cụ',
  model_started: 'Đang chờ model', latency_phase: 'Model đã trả lời',
  background_review_started: 'Đang rà soát để ghi nhớ', background_review_completed: 'Đã rà soát để ghi nhớ',
  background_review_failed: 'Rà soát ghi nhớ thất bại', background_review_skipped: 'Đã bỏ qua rà soát',
};
// [time] Tác dụng: Component/Hàm giao diện xử lý time | Liên kết: frontend/src/components/common/HarnessMonitor.tsx.
const time = (value?: string) => !value || value.startsWith('0001-') ? 'Chưa ghi nhận' : new Date(value).toLocaleString('vi-VN');

// [HarnessMonitor] Tác dụng: Component/Hàm giao diện xử lý harness monitor | Liên kết: frontend/src/components/common/HarnessMonitor.tsx.
export const HarnessMonitor: React.FC = () => {
  const [data, setData] = useState<HarnessOverview | null>(null);
  const [tasks, setTasks] = useState<TaskObservation[]>([]);
  const [candidates, setCandidates] = useState<{id:string;kind:string;content:string;source:string;namespace:string;status:string}[]>([]);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [health, setHealth] = useState<DesktopHealth | null>(null);
  const [probing, setProbing] = useState(false);
  const [filter, setFilter] = useState('all');
  const [editing, setEditing] = useState<{ target: string; original: string; text: string } | null>(null);
  const [mutating, setMutating] = useState(false);
  const inFlight = useRef(false);
  const generation = useRef(0);

  const refresh = useCallback(async () => {
    if (inFlight.current) return;
    inFlight.current = true;
    const current = generation.current;
    setBusy(true);
    try {
      const [result, observations, proposals] = await Promise.all([WailsService.getHarnessOverview(), WailsService.getTaskObservations(), (window as any).go?.main?.App?.ListMemoryCandidates?.() ?? Promise.resolve([])]);
      if (generation.current === current) { setData(result); setTasks(observations); setCandidates(proposals || []); setError(''); }
    } catch (reason: any) {
      if (generation.current === current) setError(String(reason?.message || reason));
    } finally {
      if (generation.current === current) { inFlight.current = false; setBusy(false); }
    }
  }, []);

  useEffect(() => {
    void refresh();
    const timer = window.setInterval(() => { if (!document.hidden) void refresh(); }, 5000);
    return () => { generation.current++; inFlight.current = false; window.clearInterval(timer); };
  }, [refresh]);

  const probe = async () => {
    setProbing(true);
    try { setHealth(await WailsService.getDesktopControlHealth()); }
    catch (reason: any) { setHealth({ installed: false, ready: false, version: '', platform: '', accessibility: '', error: String(reason?.message || reason) }); }
    finally { setProbing(false); }
  };

  const events = data?.activity || [];
  const mutate = async (operation: () => Promise<void>) => {
    setMutating(true);
    try { await operation(); setEditing(null); await refresh(); }
    catch (reason: any) { setError(String(reason?.message || reason)); }
    finally { setMutating(false); }
  };
  const tools = events.filter((event) => event.kind === 'tool_end');
  const failures = tools.filter((event) => !event.success).length;
  const calls = events.filter((event) => event.kind === 'latency_phase');
  const modelSeconds = calls.length ? (calls.reduce((sum, event) => sum + event.durationMs, 0) / calls.length / 1000).toFixed(1) : '—';
  const skills = data?.learning?.skills || [];
  const learned = skills.filter((skill) => skill.managed);
  const shown = events.filter((event) => filter === 'all' || (filter === 'errors' ? !event.success : filter === 'rag' ? event.kind === 'rag_recall' : event.kind.startsWith('background_review')));

  return (
    <div className="harness-monitor settings-page">
      {tasks.length > 0 && <details className="harness-section"><summary>Theo dõi tác vụ</summary><p>Kết quả worker và mức xác minh được hiển thị riêng.</p><ul>{tasks.map(task => <li key={task.canonical_task_id}>{task.origin} · {task.task_id.slice(0, 32)} · {task.status} · {task.verification}</li>)}</ul></details>}
      <header className="harness-heading">
        <div><span className="dialog-eyebrow">VẬN HÀNH / BỘ NHỚ</span><h3>Harness & khả năng học</h3><p>Dữ liệu từ runtime, bộ nhớ và skill của workspace hiện tại.</p></div>
        <button type="button" onClick={() => void refresh()} disabled={busy}>{busy ? 'Đang cập nhật…' : 'Làm mới'}</button>
      </header>
      {error && <div className="dialog-notice is-error" role="alert">{error}</div>}
      <section className="harness-section"><h4>Đề xuất memory chờ kiểm chứng</h4><p>Review/model chỉ tạo candidate. Chấp thuận là hướng dẫn do người dùng duyệt, không phải chứng nhận sự thật hoặc tool receipt.</p>
        {candidates.map(candidate => <div key={candidate.id} className="harness-section"><b>{candidate.kind} · {candidate.status}</b><p style={{whiteSpace:'pre-wrap'}}>{candidate.content}</p><small>{candidate.source} · {candidate.namespace}</small>
          {candidate.status === 'UNVERIFIED' && <button disabled={mutating} onClick={() => void mutate(() => (window as any).go.main.App.ReviewMemoryCandidate(candidate.id,candidate.id,'approve'))}>Tôi đã kiểm tra · Chấp thuận</button>}
          <button disabled={mutating} onClick={() => { const text=window.prompt('Sửa candidate; bản sửa cần được duyệt lại.',candidate.content); if(text?.trim()) void mutate(() => (window as any).go.main.App.CorrectMemoryCandidate(candidate.id,candidate.id,text)); }}>Sửa</button>
          <button disabled={mutating} onClick={() => void mutate(() => (window as any).go.main.App.ReviewMemoryCandidate(candidate.id,candidate.id,'revoke'))}>Thu hồi</button>
          <button disabled={mutating} onClick={() => void mutate(() => (window as any).go.main.App.ReviewMemoryCandidate(candidate.id,candidate.id,'delete'))}>Ẩn candidate</button>
        </div>)}
      </section>
      {data && <>
        <div className="harness-stats">
          <div><span>Phiên đang chạy</span><strong>{data.activeRuns?.length || 0}</strong><small>Runtime chính · không tính arena riêng</small></div>
          <div><span>Kết quả công cụ</span><strong>{tools.length}<em>{failures} lỗi</em></strong><small>Trong {events.length} sự kiện gần nhất</small></div>
          <div><span>Thời gian model trung bình</span><strong>{modelSeconds}<em>giây</em></strong><small>{calls.length} lượt có số đo</small></div>
          <div><span>Skill do reviewer tạo</span><strong>{learned.length}</strong><small>Tách khỏi {data.availableSkills} skill có sẵn</small></div>
        </div>

        <section className="harness-section">
          <div className="harness-section-title"><h4>Phiên & thư mục thực tế</h4><span>Workspace IDE: {data.workspace}</span></div>
          <p>Chat Telegram riêng dùng thư mục telegram trong workspace. Chỉ /new, /sessions hoặc trả lời vào một phiên IDE đã liên kết mới chọn phiên IDE. /stop giữ nguyên liên kết và thư mục.</p>
          {data.activeContexts?.length ? <div className="harness-table-scroll"><table><thead><tr><th>Phiên</th><th>Nguồn</th><th>Thư mục công cụ</th></tr></thead><tbody>{data.activeContexts.map((run) => <tr key={run.sessionId}><td>{run.sessionId}</td><td>{run.telegramChatId ? `Telegram · ${run.telegramChatId}` : 'IDE / runtime'}</td><td>{run.workingDirectory}</td></tr>)}</tbody></table></div> : <p>Không có lượt đang chạy trong runtime chính.</p>}
        </section>

        <section className="harness-section">
          <div className="harness-section-title"><h4>Điều khiển máy tính không cần ảnh</h4><button type="button" onClick={() => void probe()} disabled={probing}>{probing ? 'Đang kiểm tra…' : 'Kiểm tra UI Automation'}</button></div>
          <p>Đọc cây UI → tìm phần tử → thao tác bằng ref → đọc lại kết quả. Hỗ trợ click, nhập, chọn mục, cuộn và checkbox; ảnh là một công cụ riêng.</p>
          <div className="harness-facts"><span>agent-desktop <b>{health ? (health.ready ? 'Sẵn sàng' : 'Chưa sẵn sàng') : data.desktopInstalled ? 'Đã cài · chưa kiểm tra' : 'Chưa cài'}</b></span><span>Version <b>{health?.version || '—'}</b></span><span>Accessibility <b>{health?.accessibility || '—'}</b></span></div>
          {health?.error && <p className="harness-error" role="status">{health.error}</p>}
          <small>Ứng dụng phải cung cấp UI Automation. Canvas/game, cửa sổ đặc quyền cao hoặc điều khiển tùy biến có thể cần công cụ khác. Kiểm tra trạng thái không có nghĩa đã thử thao tác với mọi ứng dụng.</small>
        </section>

        <section className="harness-section">
          <div className="harness-section-title"><h4>Cấu hình harness đang dùng</h4><span>{data.model || 'Chưa chọn model'}</span></div>
          <div className="harness-facts"><span>Quyền <b>{data.permission}</b></span><span>Giới hạn lượt <b>{data.maxTurns}</b></span><span>Nén ngữ cảnh <b>{Math.round(data.compactionThreshold * 100)}%</b></span><span>Công cụ / MCP <b>{data.toolCount} / {data.mcpToolCount}</b></span></div>
          <p>Model im lặng 2 phút sẽ bị ngắt; có chặn vòng lặp không tiến triển. Review nền tối đa một lượt mỗi runtime, giới hạn 90 giây và 2.048 output token; bỏ qua lời chào và subagent.</p>
        </section>

        <section className="harness-section">
          <div className="harness-section-title"><h4>Nó học bằng cách nào?</h4><span>Ghi nhớ · không huấn luyện lại model</span></div>
          <p>Sau phiên thành công, reviewer chỉ ghi đề xuất chưa xác minh. Chỉ hướng dẫn được người dùng duyệt mới được bổ sung vào ngữ cảnh; không tự áp dụng thành rules hoặc skill. Đây là tích lũy hướng dẫn; chưa phải bằng chứng chất lượng model tự tăng.</p>
          <div className="harness-memory-grid">
            {[
              { title: 'Bài học dự án', target: 'memory', entries: data.lessons || [] },
              { title: 'Sở thích người dùng', target: 'user', entries: data.preferences || [] },
              { title: 'Quy tắc dự án', target: 'rules', entries: data.rules || [] },
            ].map((group) => <div key={group.title}><h5>{group.title}<span>{group.entries.length}</span></h5>{group.entries.length ? <ul>{group.entries.map((entry, index) => <li key={index}><span>{entry}</span>{data.excludedMemories?.includes(entry) && <small className="harness-memory-excluded">Không đưa vào context: thông tin phiên cũ, sai phạm vi hoặc suy diễn chưa được xác minh.</small>}<button type="button" disabled={mutating} onClick={() => setEditing({ target: group.target, original: entry, text: entry })}>Sửa</button></li>)}</ul> : <p>Chưa có mục được lưu.</p>}</div>)}
          </div>
          {editing && <form className="harness-memory-editor" onSubmit={(event) => { event.preventDefault(); if (editing.text.trim()) void mutate(() => WailsService.updateHarnessMemory(data.workspace, editing.target, editing.original, editing.text)); }}><label htmlFor="harness-memory-text">Chỉnh sửa mục nhớ</label><textarea id="harness-memory-text" rows={4} value={editing.text} onChange={(event) => setEditing({ ...editing, text: event.target.value })} /><div><button type="submit" disabled={mutating || !editing.text.trim()}>Lưu thay đổi</button><button type="button" disabled={mutating} onClick={() => void mutate(() => WailsService.updateHarnessMemory(data.workspace, editing.target, editing.original, ''))}>Xóa mục này</button><button type="button" disabled={mutating} onClick={() => setEditing(null)}>Đóng</button></div><small>Sở thích áp dụng cho người dùng trên các workspace. Mục đã thay đổi bởi review khác sẽ bị từ chối để tránh sửa nhầm.</small></form>}
        </section>

        <section className="harness-section">
          <div className="harness-section-title"><h4>Hành trình skill</h4><span>Rà soát định kỳ gần nhất: {time(data.learning?.lastCuration)}</span></div>
          <p>Chuyển phần theo dõi nguồn gốc, tần suất sử dụng và trạng thái từ Hermes. Skill cài sẵn hoặc chỉ được sử dụng không được tính là tự học.</p>
          {skills.length ? <div className="harness-table-scroll"><table><thead><tr><th>Skill</th><th>Nguồn</th><th>Trạng thái</th><th>Lượt dùng ghi nhận</th><th>Hoạt động gần nhất</th><th>Quản lý</th></tr></thead><tbody>{skills.map((skill) => <tr key={skill.name}><td>{skill.name}{skill.pinned && <small> · đã ghim</small>}</td><td>{skill.managed ? 'Reviewer tạo' : 'Cài / dùng sẵn'}</td><td>{skill.state || 'Đã theo dõi'}</td><td>{skill.useCount}</td><td>{time(skill.lastActivity)}</td><td><div className="harness-row-actions"><button type="button" disabled={mutating} onClick={() => void mutate(() => WailsService.manageHarnessSkill(data.workspace, skill.name, skill.pinned ? 'unpin' : 'pin'))}>{skill.pinned ? 'Bỏ ghim' : 'Ghim'}</button>{skill.managed && <button type="button" disabled={mutating} onClick={() => void mutate(() => WailsService.manageHarnessSkill(data.workspace, skill.name, skill.state === 'archived' ? 'restore' : 'archive'))}>{skill.state === 'archived' ? 'Khôi phục' : 'Lưu trữ'}</button>}</div></td></tr>)}</tbody></table></div> : <p>Chưa có lịch sử skill trong workspace này.</p>}
        </section>

        <section className="harness-section">
          <div className="harness-section-title"><h4>Nhật ký vận hành</h4><select aria-label="Lọc nhật ký harness" value={filter} onChange={(event) => setFilter(event.target.value)}><option value="all">Tất cả</option><option value="errors">Lỗi</option><option value="learning">Ghi nhớ</option><option value="rag">RAG</option></select></div>
          <small>Lưu tối đa 2.000 sự kiện, hiển thị tối đa 500. Chỉ lưu metadata; không ghi prompt, tham số công cụ, kết quả riêng tư hoặc suy nghĩ.</small>
          {shown.length ? <div className="harness-table-scroll"><table><thead><tr><th>Thời gian</th><th>Sự kiện</th><th>Chi tiết</th><th>Thời gian / số mục</th></tr></thead><tbody>{shown.map((event) => <tr key={event.id} className={event.success ? '' : 'harness-failed'}><td>{time(event.createdAt)}</td><td>{eventNames[event.kind] || event.kind}<small>{event.sessionId}</small></td><td>{event.name === 'review_busy' ? 'Đã có review khác / runtime đã dừng' : event.name === 'trivial_or_subagent' ? 'Lời chào hoặc subagent' : event.name || '—'}</td><td>{event.kind === 'rag_recall' ? `${event.durationMs} ms · ${event.count} nguồn` : event.durationMs ? `${(event.durationMs / 1000).toFixed(2)}s` : event.kind === 'background_review_completed' ? `${event.count} đề xuất áp dụng` : event.success ? '—' : 'Thất bại'}</td></tr>)}</tbody></table></div> : <p>Chưa có sự kiện phù hợp. Nhật ký bắt đầu từ bản cập nhật này; không dựng lại từ các log cũ.</p>}
        </section>

        <section className="harness-section">
          <h4>Giới hạn còn lại</h4>
          <p>Chưa có sandbox cấp hệ điều hành hoặc benchmark chứng minh model thông minh hơn sau khi học. Các backend Docker/SSH và plugin provider/media của Hermes chưa được chuyển sang runtime Go. MCP và skill hiện có vẫn dùng chung với IDE.</p>
          {data.warnings?.map((warning) => <p className="harness-error" key={warning}>{warning}</p>)}
        </section>
        <footer className="harness-footer">Cập nhật: {time(data.capturedAt)} · {data.workspace}</footer>
      </>}
    </div>
  );
};
