import React, { useEffect, useState } from 'react';



export type GenerationState = { status: string; capability: string; execution_authority: string; grant_digest?: string; candidate?: unknown; diff?: string; diff_digest?: string; request_id?: string; usage_kind: string; prompt_tokens?: number; completion_tokens?: number; cost_micros?: number; error?: string };

type Proposal = { experiment_id: string; digest: string; revision: number; provider_status: string; pricing_status: string;[key: string]: unknown };

type Route = { id: string; provider: string; model: string; version: string; endpoint: string };

type GenerationHost = { ListControlledGenerationRoutes(): Promise<Route[]>; PrepareControlledProviderGeneration(id: string, route: string, policy: string, maxSpendMicros: number): Promise<Proposal>; ApproveControlledProviderGeneration(id: string, digest: string, revision: number, ack: string): Promise<void>; PrepareControlledGenerationAdmission(id: string): Promise<Proposal>; ApproveControlledGenerationAdmission(id: string, digest: string, revision: number): Promise<void>; RunControlledGeneration(id: string): Promise<unknown>; ReadControlledGenerationEvidence(id: string): Promise<string> };

const style: React.CSSProperties = { padding: 14, border: '1px solid var(--ttg-border-subtle)', borderRadius: 12, marginBottom: 12, background: 'var(--ttg-bg-sidebar)' };

export function GenerationPanel({ id, mode, state, canceled, onChange, onEvidence }: { id: string; mode: string; state: GenerationState; canceled: boolean; onChange: () => Promise<void>; onEvidence: (raw: string) => void }) {

    const [proposal, setProposal] = useState<Proposal>(); const [busy, setBusy] = useState(false); const [error, setError] = useState('');

    const host = () => { const h = (window as unknown as { go?: { main?: { App?: GenerationHost } } }).go?.main?.App; if (!h) throw new Error('Desktop backend required'); return h; };

    const act = async (fn: () => Promise<void>) => { setBusy(true); setError(''); try { await fn(); } catch (e) { setError(String(e)); } finally { await onChange().catch(() => { }); setBusy(false); } };

    const fixture = mode === 'GENERATION_FIXTURE';

    const [routes, setRoutes] = useState<Route[]>([]); const [route, setRoute] = useState(''); const [policy, setPolicy] = useState('STRICT_HARD_CAP'); const [spend, setSpend] = useState(0); const [risk, setRisk] = useState(false);

    useEffect(() => { if (!fixture) host().ListControlledGenerationRoutes().then(setRoutes).catch(e => setError(String(e))); }, [fixture]);

    useEffect(() => { setProposal(undefined); setRisk(false); }, [id]);

    const prepare = () => act(async () => { setProposal(undefined); setRisk(false); setProposal(fixture ? await host().PrepareControlledGenerationAdmission(id) : await host().PrepareControlledProviderGeneration(id, route, policy, spend)); });

    const approve = () => act(async () => { if (fixture) await host().ApproveControlledGenerationAdmission(id, proposal!.digest, proposal!.revision); else await host().ApproveControlledProviderGeneration(id, proposal!.digest, proposal!.revision, risk ? 'I_ACCEPT_NO_ABSOLUTE_SPEND_CAP_FOR_THIS_EXACT_RUN' : ''); });

    return <section aria-label="Generation only review" style={style}>

        <h3>{fixture ? 'GENERATION_FIXTURE · synthetic provider' : 'LIVE_MODEL_GENERATION'} · {state.status}</h3>

        <p>Data only · executable tool authority: {state.execution_authority}. Candidate is never applied, compiled or run. Oracle NOT_RUN.</p>

        <p>Usage: {state.usage_kind} · prompt tokens {state.prompt_tokens ?? 'unknown'} · completion tokens {state.completion_tokens ?? 'unknown'} · cost micros {state.cost_micros ?? 'unknown'}</p>

        <p>Provider fallback: DENY. Byte/token estimates do not certify a hard spend cap. Strict policy requires verified enforcement. Bounded risk requires separate owner acknowledgment for this exact run; limits and telemetry do not guarantee an absolute spend cap.</p>

        {!fixture && <div><label>Configured provider route<select aria-label="Configured generation route" value={route} onChange={e => { setRoute(e.target.value); setProposal(undefined); setRisk(false); }}><option value="">Select existing compatible model</option>{routes.map(r => <option key={r.id} value={r.id}>{r.provider} · {r.model} · {r.id}</option>)}</select></label>{!routes.length && <p>No compatibility-confirmed route in loaded model settings. No credentials loaded or requests sent by this panel.</p>}<label>Cost policy<select aria-label="Generation cost policy" value={policy} onChange={e => { setPolicy(e.target.value); setProposal(undefined); setRisk(false); }}><option>STRICT_HARD_CAP</option><option>EXPLICIT_BOUNDED_RISK</option></select></label><label>Permitted spend reference (USD micros)<input aria-label="Generation permitted spend micros" type="number" min={0} max={100000000} value={spend} onChange={e => { setSpend(Number(e.target.value)); setProposal(undefined); setRisk(false); }} /></label><p>This amount is not enforced as an absolute cap under bounded risk. One request per run; no fallback/retry. Credential is resolved only after an exact grant at dispatch.</p></div>}

        <button disabled={busy || canceled || state.status !== 'AWAITING_GRANT'} onClick={prepare}>Prepare generation grant</button>

        {proposal?.experiment_id === id && <><pre style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{JSON.stringify(proposal, null, 2)}</pre>{!fixture && policy === 'EXPLICIT_BOUNDED_RISK' && <label><input aria-label="Accept bounded spending risk for exact run" type="checkbox" checked={risk} onChange={e => setRisk(e.target.checked)} />I explicitly accept that request/token limits and usage telemetry do not guarantee an absolute spending cap for this exact run.</label>}<button disabled={(!fixture && !risk) || busy || canceled || proposal.provider_status.startsWith('BLOCKED') || proposal.pricing_status.startsWith('BLOCKED') || state.status !== 'AWAITING_GRANT'} onClick={approve}>{fixture ? 'Approve exact fixture generation · zero external spend' : 'Approve exact live generation'}</button></>}

        <button disabled={busy || canceled || !['AUTHORIZED_FIXTURE', 'AUTHORIZED_LIVE_GENERATION'].includes(state.status)} onClick={() => act(async () => { await host().RunControlledGeneration(id); })}>Generate candidate data only</button>

        <button disabled={busy || !state.request_id} onClick={() => act(async () => onEvidence(await host().ReadControlledGenerationEvidence(id)))}>Read generation evidence · verify hash</button>

        <details><summary>Generation provider telemetry</summary><pre style={{ whiteSpace: "pre-wrap" }}>{JSON.stringify(state, null, 2)}</pre></details>

        {error && <p role="alert">{error}</p>}{state.error && <p>{state.error}</p>}

        {!!state.candidate && <><h4>Validated candidate data · syntax/scope only</h4><pre style={{ whiteSpace: 'pre-wrap' }}>{JSON.stringify(state.candidate, null, 2)}</pre></>}

        {state.diff !== undefined && <details><summary>Review proposed diff · never applied</summary><pre style={{ whiteSpace: 'pre-wrap' }}>{state.diff || 'No proposed source change'}</pre><p>Digest {state.diff_digest}</p></details>}

    </section>;

}

