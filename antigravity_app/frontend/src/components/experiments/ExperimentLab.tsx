// ============================================================================
// TỆP: frontend/src/components/experiments/ExperimentLab.tsx
// MỤC ĐÍCH: Phòng nghiên cứu (Research Workbench) — Việt hóa hoàn toàn, quy trình rõ ràng,
//           không hiển thị enum thô làm nhãn chính, bảo toàn 100% hợp đồng an toàn & bằng chứng.
// ============================================================================

import { GenerationPanel, type GenerationState } from './GenerationPanel';
import { LivingCodebasePanel } from './LivingCodebasePanel';
import { CausalDebuggerPanel } from './CausalDebuggerPanel';
import { ResumableLearningPanel } from './ResumableLearningPanel';
import React, { useEffect, useRef, useState } from 'react';
import { ShieldCheck, FlaskConical, Play, XCircle, Archive, CheckCircle2, FileSearch, Plus, X } from 'lucide-react';
import {
  VI,
  humanizeExperimentStatus,
  humanizeFixtureKind,
  humanizeGenerationMode,
} from '../../services/i18n';
import { ResearchSubLabId, getResearchSubLabMeta } from '../../services/navigation';
import './ResearchLab.css';

type Trial = { id: string; arm: string; repetition: number; status: string; outcome: string; reason: string; duration_ms: number; tests: Record<string, string>; benchmarks: { ns_per_op: number; iterations: number }[]; receipt: { task_id: string; exit_code?: number }; evidence: unknown[]; raw_sha256: string };
type Research = { generation?: GenerationState; task: string; objective: string; mode: string; transport: string; model: string; status: string; error?: string; budget: { max_model_requests: number; max_input_tokens: number; max_output_tokens: number; max_variants: number; max_repairs: number; wall_seconds: number }; requests: { id: string; status: string; stage: string; candidate: string; input_bytes: number; output_bytes: number; duration_ms: number; synthetic_usage: boolean; provider_prompt_tokens?: number; provider_completion_tokens?: number }[]; hypotheses: { id: string; rationale: string; expected_outcome: string; source_references: string[]; acceptance_criteria: string }[]; attempts: { candidate: string; lineage: string; revision: number; status: string; feedback: string; model_summary: string; error?: string; protocol_errors: number; tool_rejections: number }[]; input_bytes_reserved: number; output_tokens_reserved: number; repairs_used: number; token_accounting: string; isolation: string; order_seed: number; trial_order: string[] };
type Experiment = { research?: Research; id: string; hypothesis: string; kind: string; status: string; revision: number; canceled: boolean; archived: boolean; reviewed: boolean; baseline: { commit: string; fingerprint: string }; oracle_digest: string; oracle: unknown; variants: { id: string; candidate_mode: string; source: { fingerprint: string }; diff: string }[]; trials: Trial[]; decision: { winner?: string; outcome: string; rationale: string; arms: unknown[] } };
type LiveProposal = { experiment_id: string; digest: string; revision: number; approval_status: string; provider_status: string; pricing_status: string; boundary: { status: string }; [key: string]: unknown };
type Host = {
  PrepareControlledLiveAdmission(id: string, provider: string, model: string, profile: string): Promise<LiveProposal>;
  ApproveControlledLiveAdmission(id: string, digest: string, revision: number): Promise<void>;
  CreateControlledResearch(task: string, objective: string, mode: string, transport: string, maxRequests: number, maxRepairs: number, wallSeconds: number): Promise<Experiment>;
  CreateControlledExperiment(kind: string, hypothesis: string): Promise<Experiment>;
  RunControlledExperiment(id: string): Promise<Experiment>;
  GetControlledExperiment(id: string): Promise<Experiment>;
  ListControlledExperiments(): Promise<Experiment[]>;
  CancelControlledExperiment(id: string): Promise<void>;
  ReviewControlledExperiment(id: string, note: string): Promise<void>;
  ArchiveControlledExperiment(id: string): Promise<void>;
  ReadControlledExperimentEvidence(id: string, trial: string): Promise<string>;
};

function host(): Host {
  const h = (window as unknown as { go?: { main?: { App?: Host } } }).go?.main?.App;
  if (!h) throw new Error('Phòng nghiên cứu cần kết nối với backend TTG IDE Desktop.');
  return h;
}

export interface ExperimentLabProps {
  activeLab?: ResearchSubLabId;
  onActiveLabChange?: (lab: ResearchSubLabId) => void;
  focusedExperimentId?: string;
  onBackToVibe?: () => void;
  onInspectEvidence?: (title: string, content: string) => void;
}

export const ExperimentLab: React.FC<ExperimentLabProps> = ({
  activeLab,
  onActiveLabChange,
  focusedExperimentId,
  onBackToVibe,
  onInspectEvidence,
}) => {
  const [internalLabMode, setInternalLabMode] = useState<ResearchSubLabId>('experiments');
  const labMode = activeLab ?? internalLabMode;
  const setLabMode = (next: ResearchSubLabId) => {
    setInternalLabMode(next);
    onActiveLabChange?.(next);
  };

  const [liveProvider, setLiveProvider] = useState('NOT_CONFIGURED');
  const [liveModel, setLiveModel] = useState('NOT_CONFIGURED');
  const [liveProfile, setLiveProfile] = useState('generation_only');
  const [liveProposal, setLiveProposal] = useState<LiveProposal>();
  const [kind, setKind] = useState('bugfix');
  const [generationMode, setGenerationMode] = useState('DETERMINISTIC_FIXTURE');
  const [researchTask, setResearchTask] = useState('R01');
  const [transport, setTransport] = useState('native');
  const [maxRequests, setMaxRequests] = useState(24);
  const [maxRepairs, setMaxRepairs] = useState(1);
  const [wallSeconds, setWallSeconds] = useState(600);
  const [hypothesis, setHypothesis] = useState('Sửa điều kiện biên tuổi 18 sẽ vượt qua bộ kiểm chứng chung (common oracle).');
  const [experiment, setExperiment] = useState<Experiment>();
  const [history, setHistory] = useState<Experiment[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [showCreateDialog, setShowCreateDialog] = useState(false);
  const [note, setNote] = useState('Đã thẩm định bằng chứng và quyết định. Không tự động hợp nhất mã nguồn.');
  const selected = useRef('');

  const accept = (e: Experiment) => {
    if (selected.current === e.id) {
      setExperiment((old) => (old?.id === e.id && old.revision > e.revision ? old : e));
    }
  };

  const refresh = async () => {
    if (selected.current) accept(await host().GetControlledExperiment(selected.current));
  };

  useEffect(() => {
    let live = true;
    Promise.resolve()
      .then(() => host().ListControlledExperiments())
      .then((rows) => { if (live) setHistory(rows || []); })
      .catch((e) => { if (live) setError(String(e)); });
    return () => { live = false; };
  }, []);

  // Auto-load experiment linked from Vibe when focusedExperimentId changes
  useEffect(() => {
    if (!focusedExperimentId) return;
    selected.current = focusedExperimentId;
    host()
      .GetControlledExperiment(focusedExperimentId)
      .then((exp) => {
        accept(exp);
        setHistory((prev) => (prev.some((x) => x.id === exp.id) ? prev : [exp, ...prev]));
      })
      .catch(() => {});
  }, [focusedExperimentId]);

  useEffect(() => {
    if (!experiment?.id) return;
    let live = true;
    const update = () => {
      const id = selected.current;
      if (id) {
        host()
          .GetControlledExperiment(id)
          .then((e) => { if (live) accept(e); })
          .catch((e) => { if (live) setError(String(e)); });
      }
    };
    const timer = window.setInterval(update, 1500);
    const runtime = (window as unknown as { runtime?: { EventsOn?: (name: string, cb: () => void) => () => void } }).runtime;
    const off = runtime?.EventsOn?.('experiment:task', update);
    return () => {
      live = false;
      window.clearInterval(timer);
      off?.();
    };
  }, [experiment?.id]);

  const action = async (fn: () => Promise<void>) => {
    setError('');
    setBusy(true);
    try {
      await fn();
    } catch (e) {
      setError(String(e));
      await refresh().catch(() => {});
    } finally {
      setBusy(false);
    }
  };

  const create = () =>
    action(async () => {
      setLiveProposal(undefined);
      const e =
        generationMode === 'DETERMINISTIC_FIXTURE'
          ? await host().CreateControlledExperiment(kind, hypothesis)
          : await host().CreateControlledResearch(researchTask, hypothesis, generationMode, transport, maxRequests, maxRepairs, wallSeconds);
      selected.current = e.id;
      setExperiment(e);
      setHistory((rows) => [e, ...rows]);
      setShowCreateDialog(false);
    });

  const run = () =>
    action(async () => {
      if (experiment) accept(await host().RunControlledExperiment(experiment.id));
    });

  const cancel = async () => {
    if (!experiment) return;
    try {
      await host().CancelControlledExperiment(experiment.id);
      await refresh();
    } catch (e) {
      setError(String(e));
    }
  };

  const finished = experiment?.trials.filter((t) => t.status === 'FINISHED').length ?? 0;
  const activeMeta = getResearchSubLabMeta(labMode);

  return (
    <section aria-label={VI.research.title} className="ttg-research research-lab" data-testid="research-workbench">
      {/* V3 Section 8: Single navigation in sidebar — NO duplicate top tab bar! */}
      <header className="ttg-research-header" data-testid="research-header">
        <div className="ttg-research-header-copy">
          <h1>{activeMeta.label}</h1>
          <p>{activeMeta.shortDesc}</p>
        </div>

        <div className="ttg-research-actions" style={{ '--wails-draggable': 'no-drag' } as React.CSSProperties}>
          {onBackToVibe && (
            <button type="button" className="ttg-btn ttg-btn-ghost" onClick={onBackToVibe} title="Quay về hội thoại Vibe">
              <span>← Quay lại Vibe</span>
            </button>
          )}
          {labMode === 'experiments' && (
            <button
              type="button"
              className="ttg-btn ttg-btn-primary"
              data-testid="research-create-btn"
              onClick={() => setShowCreateDialog(true)}
            >
              <Plus size={14} />
              <span>Tạo thử nghiệm</span>
            </button>
          )}
        </div>
      </header>

      <div className="ttg-research-body">
        <div className="ttg-research-container">
          {labMode === 'living' && <LivingCodebasePanel />}
          {labMode === 'causal' && <CausalDebuggerPanel onSwitchToExperiments={() => setLabMode('experiments')} />}
          {labMode === 'resumable' && <ResumableLearningPanel />}

          {labMode === 'experiments' && (
            <>
              <div className="ttg-research-notice">
                <ShieldCheck size={15} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
                <span>{VI.research.safetyNotice}</span>
              </div>

              {/* Saved Experiments Master List */}
              {history.length > 0 && (
                <div className="ttg-research-card">
                  <div className="ttg-research-card-head">
                    <h2>Thử nghiệm đã lưu ({history.length})</h2>
                  </div>
                  <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
                    {history.slice(0, 12).map((row) => {
                      const isSel = experiment?.id === row.id;
                      return (
                        <button
                          key={row.id}
                          type="button"
                          className={`ttg-tree-row${isSel ? ' is-active' : ''}`}
                          onClick={() => {
                            selected.current = row.id;
                            refresh().catch((err) => setError(String(err)));
                          }}
                        >
                          <FlaskConical size={13} style={{ color: isSel ? 'var(--ttg-accent)' : 'var(--ttg-text-muted)', flexShrink: 0 }} />
                          <span className="ttg-tree-name">
                            <strong>{humanizeFixtureKind(row.kind)}</strong> · {row.hypothesis}
                          </span>
                          <span className="ttg-badge">{humanizeExperimentStatus(row.status)}</span>
                        </button>
                      );
                    })}
                  </div>
                </div>
              )}

              {/* Create Experiment Dialog (Only opens when user clicks "Tạo thử nghiệm") */}
              {showCreateDialog && (
                <div className="ttg-research-card ttg-animate-popover" data-testid="research-create-dialog">
                  <div className="ttg-research-card-head">
                    <h2>Thiết lập thử nghiệm mới</h2>
                    <button type="button" className="ttg-sidebar-icon-btn" onClick={() => setShowCreateDialog(false)} title="Đóng">
                      <X size={15} />
                    </button>
                  </div>

                  <div className="ttg-research-grid">
                    <label className="ttg-research-field">
                      <span>Phương thức thử nghiệm</span>
                      <select
                        aria-label="Phương thức tạo ứng viên"
                        className="ttg-select"
                        value={generationMode}
                        disabled={busy}
                        onChange={(e) => {
                          setGenerationMode(e.target.value);
                          setResearchTask(['LIVE_MODEL', 'LIVE_MODEL_GENERATION', 'GENERATION_FIXTURE'].includes(e.target.value) ? 'C01' : 'R01');
                          setLiveProposal(undefined);
                        }}
                      >
                        <option value="DETERMINISTIC_FIXTURE">{humanizeGenerationMode('DETERMINISTIC_FIXTURE')}</option>
                        <option value="SCRIPTED_MODEL">{humanizeGenerationMode('SCRIPTED_MODEL')}</option>
                        <option value="GENERATION_FIXTURE">{humanizeGenerationMode('GENERATION_FIXTURE')}</option>
                        <option value="LIVE_MODEL_GENERATION">{humanizeGenerationMode('LIVE_MODEL_GENERATION')}</option>
                        <option value="LIVE_MODEL">{humanizeGenerationMode('LIVE_MODEL')}</option>
                      </select>
                    </label>

                    {generationMode === 'DETERMINISTIC_FIXTURE' ? (
                      <label className="ttg-research-field">
                        <span>Bộ dữ liệu mục tiêu</span>
                        <select
                          aria-label="Bộ dữ liệu thử nghiệm"
                          className="ttg-select"
                          value={kind}
                          onChange={(e) => setKind(e.target.value)}
                          disabled={busy}
                        >
                          <option value="bugfix">{humanizeFixtureKind('bugfix')}</option>
                          <option value="performance">{humanizeFixtureKind('performance')}</option>
                          <option value="no_winner">{humanizeFixtureKind('no_winner')}</option>
                          <option value="cancellation">{humanizeFixtureKind('cancellation')}</option>
                        </select>
                      </label>
                    ) : (
                      <>
                        <label className="ttg-research-field">
                          <span>Mã tác vụ nghiên cứu</span>
                          <select
                            aria-label="Mã tác vụ nghiên cứu"
                            className="ttg-select"
                            value={researchTask}
                            onChange={(e) => {
                              setResearchTask(e.target.value);
                              setMaxRequests(e.target.value === 'R07' ? 1 : 24);
                            }}
                            disabled={busy}
                          >
                            {(['LIVE_MODEL', 'LIVE_MODEL_GENERATION', 'GENERATION_FIXTURE'].includes(generationMode)
                              ? ['C01', 'C02', 'C03', 'C04', 'C05', 'C06', 'C07', 'C08', 'C09', 'C10']
                              : ['R01', 'R02', 'R03', 'R04', 'R05', 'R06', 'R07', 'R08', 'R09', 'R10']
                            ).map((task) => (
                              <option key={task} value={task}>
                                {task}
                              </option>
                            ))}
                          </select>
                        </label>

                        <label className="ttg-research-field">
                          <span>Giao thức gọi công cụ</span>
                          <select
                            aria-label="Giao thức thực thi"
                            className="ttg-select"
                            value={transport}
                            onChange={(e) => setTransport(e.target.value)}
                            disabled={busy}
                          >
                            <option value="native">{VI.research.transports.native}</option>
                            <option value="text">{VI.research.transports.text}</option>
                          </select>
                        </label>
                      </>
                    )}
                  </div>

                  {generationMode !== 'DETERMINISTIC_FIXTURE' && (
                    <div className="ttg-research-grid">
                      <label className="ttg-research-field">
                        <span>Giới hạn số yêu cầu mô hình</span>
                        <input
                          aria-label="Giới hạn số yêu cầu mô hình"
                          className="ttg-input"
                          type="number"
                          min={1}
                          max={100}
                          value={maxRequests}
                          onChange={(e) => setMaxRequests(Number(e.target.value))}
                          disabled={busy}
                        />
                      </label>
                      <label className="ttg-research-field">
                        <span>Số lần tự sửa tối đa</span>
                        <input
                          aria-label="Số lần tự sửa tối đa"
                          className="ttg-input"
                          type="number"
                          min={0}
                          max={2}
                          value={maxRepairs}
                          onChange={(e) => setMaxRepairs(Number(e.target.value))}
                          disabled={busy}
                        />
                      </label>
                      <label className="ttg-research-field">
                        <span>Thời lượng tối đa (giây)</span>
                        <input
                          aria-label="Thời lượng tối đa"
                          className="ttg-input"
                          type="number"
                          min={1}
                          max={900}
                          value={wallSeconds}
                          onChange={(e) => setWallSeconds(Number(e.target.value))}
                          disabled={busy}
                        />
                      </label>
                    </div>
                  )}

                  <label className="ttg-research-field">
                    <span>Giả thuyết & mục tiêu kiểm chứng</span>
                    <textarea
                      aria-label="Giả thuyết nghiên cứu"
                      className="ttg-textarea"
                      rows={2}
                      maxLength={4096}
                      value={hypothesis}
                      onChange={(e) => setHypothesis(e.target.value)}
                      disabled={busy}
                    />
                  </label>

                  <div className="ttg-research-actions">
                    <button
                      type="button"
                      className="ttg-btn ttg-btn-primary"
                      onClick={create}
                      disabled={busy || !hypothesis.trim()}
                    >
                      <FlaskConical size={14} />
                      <span>Khởi tạo thử nghiệm</span>
                    </button>
                    <button type="button" className="ttg-btn ttg-btn-ghost" onClick={() => setShowCreateDialog(false)}>
                      Hủy
                    </button>
                    <details style={{ marginLeft: 'auto' }}>
                      <summary style={{ cursor: 'pointer', fontSize: 11.5, color: 'var(--ttg-text-muted)' }}>
                        {VI.research.advancedDetails}
                      </summary>
                      <div className="ttg-research-pre" style={{ marginTop: 6 }}>
                        {JSON.stringify({ generationMode, kind, researchTask, transport, maxRequests, maxRepairs, wallSeconds }, null, 2)}
                      </div>
                    </details>
                  </div>
                </div>
              )}

              {error && (
                <div className="research-lab-alert" role="alert">
                  {error}
                </div>
              )}

              {!experiment && !showCreateDialog && !error && (
                <div className="ttg-research-empty">
                  <FlaskConical size={22} style={{ color: 'var(--ttg-accent)' }} />
                  <strong>Chưa có thử nghiệm nào đang mở</strong>
                  <p>
                    Nhấn <strong>Tạo thử nghiệm</strong> ở góc trên bên phải để thiết lập giả thuyết và chạy kiểm chứng có kiểm soát. Bằng chứng thực thi sẽ mở trong bảng chi tiết bên phải khi có dữ liệu.
                  </p>
                </div>
              )}

              {experiment && (
                <>
                  {/* Bước 2: Tiến trình & Điều khiển */}
                  <div className="ttg-research-card">
                    <div className="ttg-research-card-head">
                      <div>
                        <h3>
                          2. Tiến trình thử nghiệm · <span className="ttg-badge">{humanizeExperimentStatus(experiment.status)}</span>
                        </h3>
                        <p style={{ margin: '4px 0 0', fontSize: 12.5, color: 'var(--ttg-text-secondary)' }}>
                          {experiment.hypothesis}
                        </p>
                      </div>
                      <div className="ttg-research-actions">
                        <button
                          type="button"
                          className="ttg-btn ttg-btn-primary"
                          onClick={run}
                          disabled={
                            busy ||
                            !!experiment.research?.generation ||
                            experiment.canceled ||
                            experiment.archived ||
                            experiment.status === 'BLOCKED' ||
                            (experiment.research !== undefined && experiment.research.status !== 'CREATED')
                          }
                        >
                          <Play size={13} />
                          <span>{experiment.research ? 'Chạy nghiên cứu có giới hạn' : 'Chạy đối chứng (3 nhánh × 3 lần)'}</span>
                        </button>
                        <button
                          type="button"
                          className="ttg-btn ttg-btn-danger"
                          onClick={cancel}
                          disabled={experiment.canceled || experiment.archived}
                        >
                          <XCircle size={13} />
                          <span>Hủy thử nghiệm</span>
                        </button>
                      </div>
                    </div>

                    <div style={{ fontSize: 12, color: 'var(--ttg-text-tertiary)' }}>
                      Hoàn tất: <strong>{finished}</strong> lượt chạy · Phiên bản cấu hình: <strong>#{experiment.revision}</strong> · Mã thử nghiệm: <code>{experiment.id}</code>
                    </div>

                    <details>
                      <summary>{VI.research.advancedDetails} · Baseline & Common Oracle</summary>
                      <pre className="ttg-research-pre">
                        {JSON.stringify(
                          {
                            baseline_commit: experiment.baseline.commit,
                            source_fingerprint: experiment.baseline.fingerprint,
                            oracle_digest: experiment.oracle_digest,
                            oracle: experiment.oracle,
                          },
                          null,
                          2
                        )}
                      </pre>
                    </details>
                  </div>

                  {/* Thông tin Research có kiểm soát */}
                  {experiment.research && (
                    <div className="ttg-research-card">
                      <div className="ttg-research-card-head">
                        <h3>
                          {humanizeGenerationMode(experiment.research.mode)} · {experiment.research.task}
                        </h3>
                        <span className="ttg-badge">{humanizeExperimentStatus(experiment.research.status)}</span>
                      </div>
                      <div style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
                        Mô hình: <code>{experiment.research.model}</code> · Giao thức: <code>{experiment.research.transport}</code> · Yêu cầu:{' '}
                        <strong>
                          {experiment.research.requests.length}/{experiment.research.budget.max_model_requests}
                        </strong>{' '}
                        · Tự sửa:{' '}
                        <strong>
                          {experiment.research.repairs_used}/{experiment.research.budget.max_repairs}
                        </strong>
                      </div>
                      {experiment.research.error && (
                        <div className="research-lab-alert" role="alert" style={{ marginBottom: 0 }}>
                          {experiment.research.error}
                        </div>
                      )}
                      <details>
                        <summary>Ngân sách tài nguyên, cô lập & bằng chứng yêu cầu mô hình</summary>
                        <pre className="ttg-research-pre">
                          {JSON.stringify(
                            {
                              budget: experiment.research.budget,
                              isolation: experiment.research.isolation,
                              token_accounting: experiment.research.token_accounting,
                              requests: experiment.research.requests,
                            },
                            null,
                            2
                          )}
                        </pre>
                      </details>
                    </div>
                  )}

                  {experiment.research?.generation && (
                    <GenerationPanel
                      key={experiment.id}
                      id={experiment.id}
                      mode={experiment.research.mode}
                      state={experiment.research.generation}
                      canceled={experiment.canceled || experiment.archived}
                      onChange={refresh}
                      onEvidence={(text) => onInspectEvidence?.('Bằng chứng sinh mã', text)}
                    />
                  )}

                  {/* Cấp phép tường minh cho LIVE_MODEL (giữ nguyên 100% safety contract) */}
                  {experiment.research?.mode === 'LIVE_MODEL' && (
                    <div className="ttg-research-card" aria-label="Cấp phép chạy nghiên cứu trực tiếp">
                      <h3>Cấp phép tường minh · Một lượt nghiên cứu duy nhất</h3>
                      <p style={{ margin: 0, fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
                        Hệ thống không tự đọc API key và không gửi yêu cầu ra ngoài cho tới khi giới hạn chi phí nhà cung cấp và chính sách thực thi cô lập được xác minh.
                      </p>
                      <div className="ttg-research-grid">
                        <label className="ttg-research-field">
                          <span>Nhà cung cấp yêu cầu</span>
                          <input className="ttg-input" maxLength={128} value={liveProvider} onChange={(e) => setLiveProvider(e.target.value)} />
                        </label>
                        <label className="ttg-research-field">
                          <span>Phiên bản mô hình cố định</span>
                          <input className="ttg-input" maxLength={128} value={liveModel} onChange={(e) => setLiveModel(e.target.value)} />
                        </label>
                        <label className="ttg-research-field">
                          <span>Hồ sơ thực thi</span>
                          <select className="ttg-select" value={liveProfile} onChange={(e) => setLiveProfile(e.target.value)}>
                            <option value="generation_only">Chỉ sinh mã · không thực thi mã</option>
                            <option value="isolated_oracle">Oracle cô lập · bị chặn cho tới khi worker được xác minh</option>
                          </select>
                        </label>
                      </div>
                      <div className="ttg-research-actions">
                        <button
                          type="button"
                          className="ttg-btn"
                          disabled={busy || experiment.canceled || experiment.archived}
                          onClick={() =>
                            action(async () => {
                              setLiveProposal(await host().PrepareControlledLiveAdmission(experiment.id, liveProvider, liveModel, liveProfile));
                            })
                          }
                        >
                          Chuẩn bị yêu cầu cấp phép
                        </button>
                        {liveProposal?.experiment_id === experiment.id && (
                          <button
                            type="button"
                            className="ttg-btn ttg-btn-primary"
                            disabled={busy || liveProposal.provider_status.startsWith('BLOCKED') || liveProposal.pricing_status.startsWith('BLOCKED')}
                            onClick={() =>
                              action(async () => {
                                await host().ApproveControlledLiveAdmission(experiment.id, liveProposal.digest, liveProposal.revision);
                              })
                            }
                          >
                            Phê duyệt lượt chạy (điều kiện tiên quyết đang chặn)
                          </button>
                        )}
                      </div>
                      {liveProposal?.experiment_id === experiment.id && (
                        <pre className="ttg-research-pre">{JSON.stringify(liveProposal, null, 2)}</pre>
                      )}
                    </div>
                  )}

                  {/* Bước 3: Bảng kết quả lượt chạy & Bằng chứng */}
                  <div className="ttg-research-card">
                    <div className="ttg-research-card-head">
                      <h3>3. Kết quả các lượt chạy & Bằng chứng kiểm chứng</h3>
                    </div>
                    {experiment.trials.length === 0 ? (
                      <div style={{ fontSize: 12, color: 'var(--ttg-text-muted)' }}>Chưa có lượt chạy nào. Nhấn nút chạy ở bước 2 để bắt đầu.</div>
                    ) : (
                      <div className="ttg-research-table-wrap">
                        <table className="ttg-research-table">
                          <thead>
                            <tr>
                              <th>Nhánh / Lần</th>
                              <th>Kết quả</th>
                              <th>Kiểm thử</th>
                              <th>Hiệu năng (ns/op)</th>
                              <th>Thời gian</th>
                              <th>Bằng chứng</th>
                            </tr>
                          </thead>
                          <tbody>
                            {experiment.trials.map((t) => (
                              <tr key={t.id}>
                                <td>
                                  <strong>{t.arm}</strong> #{t.repetition}
                                </td>
                                <td>
                                  <span className="ttg-badge">{humanizeExperimentStatus(t.outcome || t.status)}</span>
                                  {t.reason && <div style={{ fontSize: 11, color: 'var(--ttg-text-muted)', marginTop: 3 }}>{t.reason}</div>}
                                </td>
                                <td>
                                  {Object.entries(t.tests ?? {}).map(([name, status]) => (
                                    <div key={name}>
                                      {name}: <strong>{status}</strong>
                                    </div>
                                  ))}
                                </td>
                                <td>
                                  {t.benchmarks?.map((b, i) => (
                                    <div key={i}>
                                      {b.ns_per_op} ns/op · {b.iterations} vòng
                                    </div>
                                  ))}
                                </td>
                                <td>
                                  Mã thoát {t.receipt.exit_code ?? '—'} · {t.duration_ms} ms
                                </td>
                                <td>
                                  <button
                                    type="button"
                                    className="ttg-btn"
                                    disabled={t.status !== 'FINISHED'}
                                    onClick={() =>
                                      host()
                                        .ReadControlledExperimentEvidence(experiment.id, t.id)
                                        .then((text) => {
                                          onInspectEvidence?.(`Bằng chứng · ${t.arm} #${t.repetition}`, text);
                                        })
                                        .catch((e) => setError(String(e)))
                                    }
                                  >
                                    <FileSearch size={12} />
                                    <span>Xem bằng chứng</span>
                                  </button>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>

                  {/* Bước 4: Quyết định & Thẩm định */}
                  <div className="ttg-research-card">
                    <div className="ttg-research-card-head">
                      <h3>
                        4. Kết luận: {humanizeExperimentStatus(experiment.decision.outcome)}
                        {experiment.decision.winner ? ` · Nhánh thắng: ${experiment.decision.winner}` : ' · Không có nhánh thắng'}
                      </h3>
                      {experiment.reviewed && (
                        <span className="ttg-badge" style={{ color: 'var(--ttg-success)' }}>
                          <CheckCircle2 size={12} /> Đã ghi nhận thẩm định
                        </span>
                      )}
                    </div>
                    <p style={{ margin: 0, fontSize: 12.5, color: 'var(--ttg-text-secondary)' }}>{experiment.decision.rationale}</p>
                    <div className="ttg-research-actions">
                      <input
                        aria-label="Ghi chú thẩm định"
                        className="ttg-input"
                        style={{ flex: 1, minWidth: 220 }}
                        maxLength={4096}
                        value={note}
                        onChange={(e) => setNote(e.target.value)}
                      />
                      <button
                        type="button"
                        className="ttg-btn ttg-btn-primary"
                        disabled={busy || (!experiment.trials.length && !experiment.research?.generation?.candidate) || experiment.status === 'RUNNING'}
                        onClick={() =>
                          action(async () => {
                            await host().ReviewControlledExperiment(experiment.id, note);
                            await refresh();
                          })
                        }
                      >
                        <CheckCircle2 size={13} />
                        <span>Xác nhận thẩm định</span>
                      </button>
                      <button
                        type="button"
                        className="ttg-btn"
                        disabled={busy || experiment.status === 'RUNNING' || experiment.archived}
                        onClick={() =>
                          action(async () => {
                            await host().ArchiveControlledExperiment(experiment.id);
                            await refresh();
                          })
                        }
                      >
                        <Archive size={13} />
                        <span>Lưu trữ</span>
                      </button>
                    </div>
                  </div>
                </>
              )}
            </>
          )}
        </div>
      </div>
    </section>
  );
};
