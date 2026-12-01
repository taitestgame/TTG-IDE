import { useEffect, useState } from 'react';
import { FlaskConical } from 'lucide-react';
import { GetCausalInvestigation, GetControlledExperiment } from '../../../wailsjs/go/main/App';
import type { causal, experiments } from '../../../wailsjs/go/models';
import { researchToolLabels, type ResearchLink } from '../../services/researchConversation';
import './ResearchConversation.css';

const statusLabels: Record<string, string> = {
  RUNNING: 'Đang chạy', WAITING_APPROVAL: 'Chờ phê duyệt', COMPLETED: 'Đã hoàn thành',
  FAILED: 'Thất bại', CANCELED: 'Đã hủy', CANCELLED: 'Đã hủy',
  UNKNOWN_OUTCOME: 'Chưa rõ kết quả', BLOCKED: 'Bị chặn',
  PROPOSED: 'Đã đề xuất', SUPPORTED: 'Có bằng chứng ủng hộ', REFUTED: 'Bị bác bỏ',
  INCONCLUSIVE: 'Chưa đủ bằng chứng', NO_DECISION: 'Chưa thể kết luận',
  BETTER: 'Cải thiện', WORSE: 'Kém hơn', EQUIVALENT: 'Tương đương',
  CORRECTNESS_PASS: 'Đạt kiểm thử', CORRECTNESS_FAIL: 'Không đạt kiểm thử',
  VALID_TRIAL: 'Lượt chạy hợp lệ', INVALID_TRIAL: 'Lượt chạy không hợp lệ',
  TEST_FAILED: 'Không đạt kiểm thử', TIMEOUT: 'Hết thời gian',
  PASS: 'Đạt', FAIL: 'Không đạt', INVALID: 'Không hợp lệ',
  VERIFIED: 'Đã kiểm chứng', UNVERIFIED: 'Chưa kiểm chứng',
};

const statusText = (status: string) => statusLabels[status] ?? (status ? 'Xem chi tiết' : 'Chưa có kết quả');
const metric = new Intl.NumberFormat('vi-VN', { maximumFractionDigits: 2 });

function ExperimentReadback({ experiment }: { experiment: experiments.Experiment }) {
  const decision = experiment.decision;
  const trials = experiment.trials ?? [];
  const proposals = (experiment.variants ?? []).filter(variant => variant.diff);
  return (
    <>
      {experiment.hypothesis && <p><strong>Giả thuyết</strong> {experiment.hypothesis}</p>}
      {decision?.outcome && <p><strong>Kết luận kiểm chứng</strong> {statusText(decision.outcome)}{decision.winner && ` · Nhánh ${decision.winner}`}</p>}
      {decision?.rationale && <p>{decision.rationale}</p>}
      {decision?.statistical_limitations && <p>{decision.statistical_limitations}</p>}
      {trials.length > 0 && (
        <ul className="ttg-research-trials" aria-label="Bằng chứng và số liệu thử nghiệm">
          {trials.map(trial => (
            <li key={trial.id}>
              <strong>{trial.arm} · Lượt {trial.repetition}</strong>
              <span>{statusText(trial.outcome || trial.status)} · {metric.format(trial.duration_ms)} ms</span>
              {trial.reason && <span>{trial.reason}</span>}
              {Object.entries(trial.tests ?? {}).map(([name, status]) => <span key={name}>{name} · {statusText(status)}</span>)}
              {(trial.benchmarks ?? []).map((sample, index) => (
                <span key={`${sample.name}-${index}`}>{sample.name} · {metric.format(sample.ns_per_op)} ns/op
                  {sample.bytes_per_op !== undefined && ` · ${metric.format(sample.bytes_per_op)} B/op`}
                  {sample.allocs_per_op !== undefined && ` · ${metric.format(sample.allocs_per_op)} allocs/op`}
                </span>
              ))}
              {trial.raw_sha256 && <span className="ttg-research-digest">SHA-256 log <code>{trial.raw_sha256}</code></span>}
            </li>
          ))}
        </ul>
      )}
      {proposals.length > 0 && (
        <details>
          <summary>Đề xuất thay đổi mã ({proposals.length})</summary>
          {proposals.map(variant => (
            <div key={variant.id}>
              <p><strong>Nhánh {variant.id}</strong></p>
              <pre className="ttg-research-diff">{variant.diff.slice(0, 16000)}</pre>
              {variant.diff.length > 16000 && <p>Bản xem trước đã rút gọn.</p>}
            </div>
          ))}
        </details>
      )}
    </>
  );
}

function ResearchDetails({ link }: { link: ResearchLink }) {
  const [experiment, setExperiment] = useState<experiments.Experiment>();
  const [investigation, setInvestigation] = useState<causal.Investigation>();
  const [readbackFailed, setReadbackFailed] = useState(false);
  useEffect(() => {
    let active = true;
    const fail = () => { if (active) setReadbackFailed(true); };
    if (link.experimentId) {
      void GetControlledExperiment(link.experimentId).then(value => {
        if (!active) return;
        if (value?.id === link.experimentId && (!link.oracleDigest || value.oracle_digest === link.oracleDigest)) {
          setExperiment(value);
        } else {
          setExperiment(undefined);
          fail();
        }
      }).catch(fail);
    }
    if (link.investigationId) {
      void GetCausalInvestigation(link.investigationId).then(value => { if (active && value?.id === link.investigationId) setInvestigation(value); }).catch(fail);
    }
    return () => { active = false; };
  }, [link.experimentId, link.investigationId, link.oracleDigest, link.status, link.updatedAt]);

  return (
    <div className="ttg-research-detail">
      {experiment && <ExperimentReadback experiment={experiment} />}
      {investigation?.findingSummary && <p><strong>Nhận định nguyên nhân</strong> {investigation.findingSummary}</p>}
      {investigation?.candidates?.length ? (
        <ul className="ttg-research-trials" aria-label="Các giả thuyết nguyên nhân">
          {investigation.candidates.map(candidate => (
            <li key={candidate.id}>
              <strong>{candidate.symbolName || 'Giả thuyết'}</strong>
              <span>{statusText(candidate.status)}</span>
            </li>
          ))}
        </ul>
      ) : null}
      <dl>
        <div><dt>Công cụ</dt><dd>{link.toolName}</dd></div>
        {link.experimentId && <div><dt>Thử nghiệm</dt><dd>{link.experimentId}</dd></div>}
        {link.investigationId && <div><dt>Điều tra</dt><dd>{link.investigationId}</dd></div>}
        {link.oracleDigest && <div><dt>Dấu xác thực kiểm chứng</dt><dd>{link.oracleDigest}</dd></div>}
      </dl>
      {link.error && <p><strong>Chi tiết lỗi</strong> {link.error}</p>}
      {readbackFailed && <p>Chưa đọc được một phần bằng chứng từ dự án.</p>}
    </div>
  );
}

function ResearchEntry({ link }: { link: ResearchLink }) {
  const [open, setOpen] = useState(false);
  return (
    <article className="ttg-research-entry">
      <div className="ttg-research-entry-header">
        <h4>{researchToolLabels[link.toolName] || 'Nghiên cứu'}</h4>
        <span className="ttg-research-status" data-status={link.status}>{statusText(link.status)}</span>
      </div>
      {link.summary && <p>{link.summary}</p>}
      <details onToggle={event => setOpen(event.currentTarget.open)}>
        <summary>{link.experimentId || link.investigationId || link.oracleDigest ? 'Bằng chứng và chi tiết' : 'Chi tiết kỹ thuật'}</summary>
        {open && <ResearchDetails key={JSON.stringify([link.experimentId, link.investigationId, link.oracleDigest])} link={link} />}
      </details>
    </article>
  );
}

export function ResearchConversation({ links }: { links: ResearchLink[] }) {
  if (!links.length) return null;
  const [latest, ...earlier] = links;
  return (
    <section className="ttg-research-conversation" data-testid="conversation-research" aria-label="Nghiên cứu trong hội thoại">
      <h3><FlaskConical size={15} aria-hidden="true" /> Nghiên cứu</h3>
      <ResearchEntry key={latest.researchId} link={latest} />
      {earlier.length > 0 && (
        <details className="ttg-research-earlier">
          <summary>{earlier.length} hoạt động nghiên cứu khác trong hội thoại</summary>
          {earlier.map(link => <ResearchEntry key={link.researchId} link={link} />)}
        </details>
      )}
    </section>
  );
}
