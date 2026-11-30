import React, { useEffect, useRef, useState } from 'react';

type CandidateCause = {
  id: string;
  symbolId: string;
  symbolName: string;
  file: string;
  line: number;
  sourceFingerprint: string;
  status: string;
  heuristic: boolean;
  confidenceLabel: string;
  rationale: string;
  experimentId?: string;
  oracleDigest?: string;
  oracleVerdict?: string;
};
type TimelineEntry = {
  id: string;
  timestamp: string;
  kind: string;
  summary: string;
  detail?: string;
  sourceFingerprint: string;
  operationId?: string;
  trialId?: string;
  status: string;
  untrusted: boolean;
  injectionFlagged?: boolean;
};
type ExperimentProposal = {
  id: string;
  investigationId: string;
  hypothesisId: string;
  sourceBaseline: string;
  pinnedOracle: string;
  allowedTargets: string[];
  expectedObservation: string;
  executionPolicy: string;
  status: string;
};
type Investigation = {
  id: string;
  workspace: string;
  sourceSnapshotId: string;
  diskSnapshotId: string;
  snapshotMode: string;
  status: string;
  findingSummary: string;
  candidates: CandidateCause[];
  timeline: TimelineEntry[];
  proposals: ExperimentProposal[];
  untrustedSanitized: boolean;
  warnings: string[];
  checksum: string;
};

type CausalHost = {
  AnalyzeCausalFailure(req: unknown): Promise<Investigation>;
  CancelCausalAnalysis(opID: string): Promise<boolean>;
  ListCausalInvestigations(): Promise<Investigation[]>;
  GetCausalInvestigation(id: string): Promise<Investigation>;
  ProposeCausalExperiment(invID: string, hypID: string, oracle: string): Promise<ExperimentProposal>;
};

function getHost(): CausalHost {
  const h = (window as unknown as { go?: { main?: { App?: CausalHost } } }).go?.main?.App;
  if (!h || typeof h.AnalyzeCausalFailure !== 'function') {
    throw new Error('Causal Debugger backend binding unavailable.');
  }
  return h;
}

const card: React.CSSProperties = { padding: 14, border: '1px solid var(--ttg-border-subtle)', borderRadius: 12, marginBottom: 12, background: 'var(--ttg-bg-sidebar)' };
const btn: React.CSSProperties = { padding: '6px 11px', border: '1px solid var(--ttg-border-default)', borderRadius: 8, background: 'var(--ttg-bg-surface)', color: 'var(--ttg-text-primary)', marginRight: 8, cursor: 'pointer' };

const statusColor: Record<string, string> = {
  VERIFIED_CAUSAL_EFFECT: 'var(--ttg-success)',
  SUPPORTED_CAUSE: 'var(--ttg-accent)',
  POSSIBLE_CAUSE: 'var(--ttg-warning)',
  OBSERVED_FAILURE: 'var(--ttg-text-tertiary)',
  REFUTED: 'var(--ttg-danger)',
  INCONCLUSIVE: 'var(--ttg-text-secondary)',
};

export const CausalDebuggerPanel: React.FC<{ onSwitchToExperiments?: () => void }> = ({ onSwitchToExperiments }) => {
  const [testName, setTestName] = useState('');
  const [errorMessage, setErrorMessage] = useState('');
  const [stackTrace, setStackTrace] = useState('');
  const [changedFile, setChangedFile] = useState('');
  const [investigation, setInvestigation] = useState<Investigation>();
  const [history, setHistory] = useState<Investigation[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const activeOp = useRef('');

  useEffect(() => {
    let live = true;
    Promise.resolve()
      .then(() => getHost().ListCausalInvestigations())
      .then((rows) => { if (live) setHistory(rows || []); })
      .catch(() => {});
    return () => { live = false; };
  }, []);

  const analyze = async () => {
    setError('');
    setBusy(true);
    const opID = `causal_${Date.now()}`;
    activeOp.current = opID;
    try {
      const changes = changedFile.trim() ? [{ file: changedFile.trim(), diffSummary: 'User-indicated changed file' }] : [];
      const inv = await getHost().AnalyzeCausalFailure({
        id: opID,
        observation: { testName, errorMessage, stackTrace },
        changes,
      });
      setInvestigation(inv);
      setHistory((prev) => [inv, ...prev.filter((x) => x.id !== inv.id)]);
    } catch (e) {
      setError(String(e));
    } finally {
      if (activeOp.current === opID) activeOp.current = '';
      setBusy(false);
    }
  };

  const cancel = async () => {
    if (!activeOp.current) return;
    try {
      await getHost().CancelCausalAnalysis(activeOp.current);
      setError('Causal analysis canceled.');
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };

  const proposeExperiment = async (hypID: string) => {
    if (!investigation) return;
    setError('');
    setBusy(true);
    try {
      await getHost().ProposeCausalExperiment(investigation.id, hypID, 'go test -mod=readonly -json -count=1 ./...');
      const updated = await getHost().GetCausalInvestigation(investigation.id);
      setInvestigation(updated);
      if (onSwitchToExperiments) onSwitchToExperiments();
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-label="Causal Debugger" style={{ color: 'var(--ttg-text-primary)' }}>
      <div style={card}>
        <h3 style={{ marginTop: 0 }}>Failure Observation → Causal Hypothesis Evaluation</h3>
        <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
          Static correlation and stack traces are strictly heuristic. Only controlled Common Oracle intervention produces <code>VERIFIED_CAUSAL_EFFECT</code>.
        </p>
        <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 8, marginBottom: 8 }}>
          <input aria-label="Failing test name" placeholder="Failing test (e.g. TestEligible)" value={testName} onChange={(e) => setTestName(e.target.value)} style={{ ...btn, cursor: 'text', marginRight: 0 }} />
          <input aria-label="Changed file" placeholder="Changed file (optional, e.g. impl.go)" value={changedFile} onChange={(e) => setChangedFile(e.target.value)} style={{ ...btn, cursor: 'text', marginRight: 0 }} />
        </div>
        <textarea aria-label="Failure error and stack trace" rows={3} placeholder="Paste failure output or Go stack trace (treated as UNTRUSTED input)…" value={stackTrace || errorMessage} onChange={(e) => { setStackTrace(e.target.value); setErrorMessage(e.target.value); }} style={{ ...btn, cursor: 'text', width: '98%', display: 'block', marginBottom: 8 }} />
        <button style={btn} disabled={busy} onClick={() => void analyze()}>{busy ? 'Analyzing…' : 'Analyze Causal Evidence'}</button>
        {busy && <button style={btn} onClick={() => void cancel()}>Cancel</button>}
        <select
          aria-label="Saved causal investigations"
          value={investigation?.id ?? ''}
          style={btn}
          onChange={(e) => {
            const id = e.target.value;
            if (id) void getHost().GetCausalInvestigation(id).then(setInvestigation).catch((err) => setError(String(err)));
          }}
        >
          <option value="" disabled>Saved investigations ({history.length})</option>
          {history.map((h) => <option key={h.id} value={h.id}>{h.status} · {h.id.slice(-10)}</option>)}
        </select>
      </div>

      {error && <p role="alert" style={{ color: '#fda4af' }}>{error}</p>}

      {investigation && (
        <>
          <div style={card}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
              <strong style={{ color: statusColor[investigation.status] || 'var(--ttg-text-primary)' }}>{investigation.status}</strong>
              <span style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
                Snapshot <code>{investigation.sourceSnapshotId.slice(0, 14)}</code> ({investigation.snapshotMode}) · SHA256 <code>{investigation.checksum.slice(0, 12)}</code>
              </span>
            </div>
            <p style={{ margin: '6px 0' }}>{investigation.findingSummary}</p>
            {(investigation.warnings ?? []).map((w, i) => <p key={i} style={{ fontSize: 12, color: '#fbbf24', margin: '4px 0 0' }}>{w}</p>)}
          </div>

          <div style={card}>
            <h4 style={{ marginTop: 0 }}>Candidate Causes ({investigation.candidates.length})</h4>
            {investigation.candidates.length === 0 && <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>No candidate causes identified (INCONCLUSIVE).</p>}
            {investigation.candidates.map((c) => (
              <div key={c.id} style={{ padding: 10, border: '1px solid var(--ttg-border-subtle)', borderRadius: 6, marginBottom: 8 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <strong>{c.symbolName}</strong>{' '}
                    <span style={{ color: statusColor[c.status] || 'var(--ttg-text-primary)', fontSize: 12 }}>{c.status}</span>{' '}
                    {c.heuristic && <span style={{ fontSize: 11, color: '#fbbf24' }}>[HEURISTIC]</span>}
                  </div>
                  <button style={btn} disabled={busy} onClick={() => void proposeExperiment(c.id)}>
                    Propose Experiment for Review
                  </button>
                </div>
                <div style={{ fontSize: 12, color: 'var(--ttg-text-secondary)', marginTop: 4 }}>{c.file}:{c.line} · {c.confidenceLabel}</div>
                <p style={{ fontSize: 12, margin: '4px 0 0' }}>{c.rationale}</p>
                {c.experimentId && <div style={{ fontSize: 11, color: '#38bdf8' }}>Experiment: {c.experimentId} · Verdict: {c.oracleVerdict}</div>}
              </div>
            ))}
          </div>

          <div style={card}>
            <h4 style={{ marginTop: 0 }}>Evidence Timeline ({investigation.timeline.length})</h4>
            {investigation.timeline.map((t) => (
              <div key={t.id} style={{ borderLeft: '2px solid var(--ttg-border-default)', paddingLeft: 10, marginBottom: 8, fontSize: 12 }}>
                <div>
                  <strong>{t.kind}</strong> · <span style={{ color: 'var(--ttg-text-secondary)' }}>{t.status}</span>
                  {t.untrusted && <span style={{ color: '#fbbf24', marginLeft: 6 }}>[UNTRUSTED]</span>}
                  {t.injectionFlagged && <span style={{ color: '#f87171', marginLeft: 6 }}>[INJECTION_ISOLATED]</span>}
                </div>
                <div>{t.summary}</div>
                <div style={{ fontSize: 11, color: '#64748b' }}>
                  Source: {t.sourceFingerprint.slice(0, 12)}{t.operationId ? ` · Op: ${t.operationId}` : ''}{t.trialId ? ` · Trial: ${t.trialId}` : ''}
                </div>
              </div>
            ))}
          </div>
        </>
      )}
    </section>
  );
};
