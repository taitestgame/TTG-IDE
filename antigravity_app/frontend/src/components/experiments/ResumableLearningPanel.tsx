import React, { useEffect, useState } from 'react';

type TaskStep = { id: string; operationId: string; tool: string; summary: string; idempotent: boolean; hasExternalEffect: boolean; status: string };
type ResumableTask = {
  taskId: string;
  sessionId: string;
  objective: string;
  sourceBaselineFingerprint: string;
  checkpointId?: string;
  status: string;
  recoveryEligibility: string;
  fencingToken: number;
  completedSteps: TaskStep[];
  pendingSteps: TaskStep[];
  lastError?: string;
};
type ResumePlan = {
  taskId: string;
  currentStatus: string;
  eligibility: string;
  canResumeAutomatically: boolean;
  requiresHumanApproval: boolean;
  requiresReconciliation: boolean;
  sourceMatches: boolean;
  authorityValid: boolean;
  alreadyCommittedSteps: TaskStep[];
  safePendingSteps: TaskStep[];
  nonIdempotentPendingSteps: TaskStep[];
  unknownEffectSteps: TaskStep[];
  warnings: string[];
  fencingToken: number;
};
type LearningRecord = {
  id: string;
  taskId: string;
  sourceKind: string;
  observation: string;
  evidenceRefs: string[];
  sourceFingerprint: string;
  oracleDigest?: string;
  applicabilityScope: string;
  confidenceCategory: string;
  status: string;
  reviewAuthority: string;
  isModelGenerated: boolean;
  negativeResult: boolean;
  contradictsIds?: string[];
  untrustedSanitized: boolean;
  checksum: string;
};

type Phase3EHost = {
  ListResumableTasks(): Promise<ResumableTask[]>;
  PlanTaskRecovery(taskID: string, currentFingerprint: string): Promise<ResumePlan>;
  ResumeTaskSafe(taskID: string, expectedSourceFingerprint: string, expectedFencingToken: number): Promise<ResumableTask>;
  CancelResumableTask(taskID: string): Promise<ResumableTask>;
  ListVerifiedLearnings(): Promise<LearningRecord[]>;
  ReviewVerifiedLearning(id: string, expectedContentHash: string, decision: string): Promise<LearningRecord>;
};

function getHost(): Phase3EHost {
  const h = (window as unknown as { go?: { main?: { App?: Phase3EHost } } }).go?.main?.App;
  if (!h || typeof h.ListResumableTasks !== 'function') {
    throw new Error('Resumable Agent & Verified Learning backend bindings unavailable.');
  }
  return h;
}

const card: React.CSSProperties = { padding: 14, border: '1px solid var(--ttg-border-subtle)', borderRadius: 12, marginBottom: 12, background: 'var(--ttg-bg-sidebar)' };
const btn: React.CSSProperties = { padding: '6px 11px', border: '1px solid var(--ttg-border-default)', borderRadius: 8, background: 'var(--ttg-bg-surface)', color: 'var(--ttg-text-primary)', marginRight: 8, cursor: 'pointer' };

export const ResumableLearningPanel: React.FC = () => {
  const [tasks, setTasks] = useState<ResumableTask[]>([]);
  const [plan, setPlan] = useState<ResumePlan>();
  const [planSourceFp, setPlanSourceFp] = useState('');
  const [learnings, setLearnings] = useState<LearningRecord[]>([]);
  const [busy, setBusy] = useState(false);
  const [resuming, setResuming] = useState(false);
  const [resumeOutcome, setResumeOutcome] = useState('');
  const [error, setError] = useState('');

  const reload = async () => {
    setError('');
    setBusy(true);
    try {
      const [t, l] = await Promise.all([getHost().ListResumableTasks(), getHost().ListVerifiedLearnings()]);
      setTasks(t || []);
      setLearnings(l || []);
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };

  useEffect(() => { void reload(); }, []);

  const inspectPlan = async (task: ResumableTask) => {
    setError('');
    setResumeOutcome('');
    try {
      const p = await getHost().PlanTaskRecovery(task.taskId, task.sourceBaselineFingerprint);
      setPlan(p);
      setPlanSourceFp(task.sourceBaselineFingerprint);
    } catch (e) {
      setError(String(e));
    }
  };

  const resumeSafe = async (activePlan: ResumePlan) => {
    setError('');
    setResumeOutcome('');
    setResuming(true);
    try {
      const resumed = await getHost().ResumeTaskSafe(activePlan.taskId, planSourceFp, activePlan.fencingToken);
      setResumeOutcome(
        `Resumed ${resumed.taskId}: status=${resumed.status}, completed=${resumed.completedSteps?.length ?? 0}, pending=${resumed.pendingSteps?.length ?? 0}, fence=${resumed.fencingToken}`
      );
      setPlan(undefined);
      await reload();
    } catch (e) {
      setError(String(e));
    } finally {
      setResuming(false);
    }
  };

  const cancelTask = async (taskID: string) => {
    setError('');
    try {
      await getHost().CancelResumableTask(taskID);
      await reload();
    } catch (e) {
      setError(String(e));
    }
  };

  const reviewLearning = async (id: string, expectedContentHash: string, decision: 'approve' | 'revoke') => {
    setError('');
    try {
      await getHost().ReviewVerifiedLearning(id, expectedContentHash, decision);
      await reload();
    } catch (e) {
      setError(String(e));
    }
  };

  return (
    <section aria-label="Resumable Agent and Verified Learning" style={{ color: 'var(--ttg-text-primary)' }}>
      <div style={card}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
          <h3 style={{ margin: 0 }}>Resumable Tasks ({tasks.length})</h3>
          <button style={btn} disabled={busy} onClick={() => void reload()}>Refresh</button>
        </div>
        <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
          Persisted checkpoints never grant automatic execution authority. UNKNOWN_OUTCOME, stale source, and expired approval remain strictly BLOCKED. Cancel blocks future dispatches and resume, but does not guarantee an already-dispatched un-fenced external side effect did not occur.
        </p>
        {error && <p role="alert" style={{ color: '#fda4af' }}>{error}</p>}
        {resumeOutcome && <p role="status" style={{ color: '#86efac', fontSize: 12 }}>{resumeOutcome}</p>}
        {tasks.length === 0 && <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>No paused or interrupted tasks recorded in this workspace.</p>}
        {tasks.map((t) => (
          <div key={t.taskId} style={{ padding: 10, border: '1px solid var(--ttg-border-subtle)', borderRadius: 6, marginBottom: 8 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <div>
                <strong>{t.taskId}</strong> · <span style={{ color: t.status === 'UNKNOWN_OUTCOME' ? '#f87171' : '#38bdf8' }}>{t.status}</span>{' '}
                <small style={{ color: 'var(--ttg-text-secondary)' }}>({t.recoveryEligibility})</small>
              </div>
              <div>
                <button style={btn} onClick={() => void inspectPlan(t)}>Reconcile Plan</button>
                <button style={btn} disabled={t.status === 'CANCELED' || t.status === 'COMPLETED' || t.status === 'ANSWERED'} onClick={() => void cancelTask(t.taskId)}>Cancel</button>
              </div>
            </div>
            <div style={{ fontSize: 12, marginTop: 4 }}>{t.objective}</div>
            <div style={{ fontSize: 11, color: '#64748b' }}>
              Completed: {t.completedSteps?.length ?? 0} · Pending: {t.pendingSteps?.length ?? 0} · Checkpoint: {t.checkpointId || 'none'} · Fence: {t.fencingToken}
            </div>
          </div>
        ))}
        {plan && (
          <div style={{ padding: 10, border: '1px solid #38bdf8', borderRadius: 6, marginTop: 8, fontSize: 12 }}>
            <strong>Reconciliation Plan · {plan.taskId}</strong> — <span>{plan.eligibility}</span>
            <div>Source Match: {String(plan.sourceMatches)} · Authority Valid: {String(plan.authorityValid)} · Unknown Effects: {plan.unknownEffectSteps.length} · Already Committed: {plan.alreadyCommittedSteps.length}</div>
            {plan.warnings.map((w, i) => <div key={i} style={{ color: '#fbbf24' }}>⚠ {w}</div>)}
            <button
              style={{ ...btn, marginTop: 6 }}
              disabled={resuming || !plan.canResumeAutomatically || plan.requiresReconciliation || plan.requiresHumanApproval || plan.unknownEffectSteps.length > 0}
              onClick={() => void resumeSafe(plan)}
            >
              {resuming
                ? 'Resuming Safe Steps...'
                : plan.canResumeAutomatically && !plan.requiresHumanApproval && plan.unknownEffectSteps.length === 0
                  ? 'Resume Safe Idempotent Steps'
                  : 'Resume Blocked (Reconciliation / Approval Required)'}
            </button>
          </div>
        )}
      </div>

      <div style={card}>
        <h3 style={{ marginTop: 0 }}>Verified Learning Candidates ({learnings.length})</h3>
        <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
          Model summaries cannot self-promote. Independent Common Oracle evidence is kept distinct from user-reviewed guidance.
        </p>
        {learnings.length === 0 && <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>No learning records stored for this workspace.</p>}
        {learnings.map((l) => (
          <div key={l.id} style={{ padding: 10, border: '1px solid var(--ttg-border-subtle)', borderRadius: 6, marginBottom: 8 }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <div>
                <strong>{l.status}</strong> · <span style={{ color: '#38bdf8', fontSize: 12 }}>{l.confidenceCategory}</span>
                {l.negativeResult && <span style={{ color: '#fbbf24', fontSize: 11, marginLeft: 6 }}>[KNOWN_FAILED_APPROACH]</span>}
                {l.untrustedSanitized && <span style={{ color: '#f87171', fontSize: 11, marginLeft: 6 }}>[INJECTION_QUARANTINED]</span>}
              </div>
              <div>
                <button style={btn} disabled={l.status === 'REVOKED' || l.untrustedSanitized} onClick={() => void reviewLearning(l.id, l.checksum, 'approve')}>Approve</button>
                <button style={btn} disabled={l.status === 'REVOKED'} onClick={() => void reviewLearning(l.id, l.checksum, 'revoke')}>Revoke</button>
              </div>
            </div>
            <p style={{ fontSize: 12, margin: '4px 0' }}>{l.observation}</p>
            <div style={{ fontSize: 11, color: '#64748b' }}>
              Scope: {l.applicabilityScope} · Authority: {l.reviewAuthority} · Oracle: {l.oracleDigest || 'none'} · Refs: {l.evidenceRefs?.join(', ') || 'none'}
            </div>
          </div>
        ))}
      </div>
    </section>
  );
};
