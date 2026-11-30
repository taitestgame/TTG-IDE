import React, { useEffect, useRef, useState } from 'react';
import { ImpactSession, currentImpact, impactLocation, type ImpactNode, type ImpactRequest, type ImpactResult, type ImpactRun } from '../../services/impactLab';
import './ImpactLab.css';
import { editorDiagnostic } from '../../services/editorDiagnostics';

interface Props { request: ImpactRequest; workspace?: string; activeFile: string; content: string; onOpen: (path: string, range: any) => void; onClose: () => void }
const colors: Record<string, string> = { TARGET: '#38bdf8', DIRECTLY_REFERENCED: '#60a5fa', POTENTIALLY_AFFECTED: '#fbbf24', INDIRECTLY_RELATED: '#94a3b8', UNKNOWN: '#c084fc' };
export const ImpactLab: React.FC<Props> = ({ request, workspace, activeFile, content, onOpen, onClose }) => {
  const session = useRef(new ImpactSession(() => (window as any).go.main.App));
  const generation = useRef(0); const source = useRef({ file: request.file, content });
  const [result, setResult] = useState<ImpactResult>(); const [run, setRun] = useState<ImpactRun>();
  const [busy, setBusy] = useState(''); const [error, setError] = useState(''); const [selected, setSelected] = useState<string[]>([]);
  const [tab, setTab] = useState('graph'); const [focus, setFocus] = useState<ImpactNode>(); const [page, setPage] = useState(0);
  useEffect(() => {
    const current = ++generation.current; source.current = { file: request.file, content };
    editorDiagnostic('ANALYZE_REQUEST_STARTED', { scope: request.scope });
    setBusy('Analyzing disk snapshot…'); setError(''); setResult(undefined); setRun(undefined); setSelected([]); setPage(0);
    void session.current.analyze(request, workspace).then(value => { if (current === generation.current && value) { setResult(value); setFocus(value.target); editorDiagnostic('IMPACT_PANEL_OPENED', { nodes: value.nodes.length }); } }).catch(e => { if (current === generation.current) { setError(String(e)); editorDiagnostic('IMPACT_PANEL_FAILED', { error: String(e) }); } }).finally(() => { if (current === generation.current) setBusy(''); });
    return () => { ++generation.current; void session.current.cancel().catch(() => {}); };
    // Analysis runs only for an explicit new request, never a cursor/content change.
  }, [request, workspace]);
  const fresh = result && currentImpact(result, activeFile, content, source.current.file, source.current.content);
  const open = (node: ImpactNode) => { setFocus(node); const dest = impactLocation(node.location); if (dest.path) onOpen(dest.path, dest.range); };
  const runTests = async () => {
    if (!result || !fresh || !selected.length) return;
    const current = ++generation.current; setBusy('Running selected disk tests…'); setError(''); setRun(undefined);
    try { const value = await session.current.run(result, selected); if (current === generation.current && value) setRun(value); }
    catch (e) { if (current === generation.current) { setError(String(e)); if (String(e).includes('STALE')) setResult(r => r ? { ...r, snapshot: { ...r.snapshot, stale: true } } : r); } }
    finally { if (current === generation.current) setBusy(''); }
  };
  const cancel = async () => { ++generation.current; setBusy('Canceling…'); try { await session.current.cancel(); } catch (e) { setError(String(e)); } finally { setBusy(''); setError('Canceled. Any late result was discarded; analyze again if the backend is still finishing.'); } };
  const tests = result?.tests ?? [];
  const shownNodes = result?.nodes ?? []; const graph = shownNodes.length <= 60;
  const positions = new Map(shownNodes.map((n, i) => [n.id, { x: 12 + (i % 4) * 175, y: 12 + Math.floor(i / 4) * 62 }]));
  return <section className="impact-lab" aria-label="Impact Lab">
    <header><strong>Impact Lab</strong><span>{busy || (result ? `${result.durationMs} ms · ${result.snapshot.files} snapshot files` : 'Go source evidence')}</span>{busy && <button onClick={() => void cancel()}>Cancel</button>}<button aria-label="Close Impact Lab" onClick={onClose}>×</button></header>
    {error && <p role="alert" className="impact-warning">{error}</p>}
    {result && <>
      <div className="impact-overview"><strong>{result.target.name}</strong><code>{result.target.package}</code><span>{result.references} references · {result.directCallers} direct callers · {tests.length} test candidates</span></div>
      <p className="impact-snapshot"><strong>DISK_SNAPSHOT</strong> · {result.snapshot.analyzedAt} · <code title={result.snapshot.id}>{result.snapshot.id.slice(0, 16)}</code>{result.snapshot.editorDirty && <b> · EDITOR_HAS_UNSAVED_CHANGES</b>}{(!fresh || run?.stale) && <b> · STALE — analyze again</b>}</p>
      <p className="impact-note">Static relation indicates dependency or possible impact; it does not predict breakage. Drafts are never saved. Tests execute disk code with the same native terminal authority as a user command.</p>
      {(result.warnings ?? []).map((w, i) => <p className="impact-warning" key={i}>{w}</p>)}
      {result.truncated && <p className="impact-warning">Bounded result: graph or workspace coverage is incomplete.</p>}
      <nav aria-label="Impact views">{['graph', 'tests', 'evidence'].map(t => <button key={t} aria-pressed={tab === t} onClick={() => setTab(t)}>{t === 'graph' ? 'Impact Graph' : t === 'tests' ? 'Related Tests' : 'Evidence'}</button>)}</nav>
      {tab === 'graph' && <>
        <div className="impact-legend">{Object.entries(colors).map(([name, color]) => <span key={name} style={{ color }}>● {name}</span>)}</div>
        <div className="impact-graph">
          {graph ? <svg viewBox={`0 0 715 ${Math.max(90, Math.ceil(shownNodes.length / 4) * 62 + 12)}`} role="group" aria-label="Static impact graph">
            <defs><marker id="impact-arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="5" markerHeight="5" orient="auto"><path d="M0 0L10 5L0 10z" fill="#64748b" /></marker></defs>
            {result.edges.map((e, i) => { const a = positions.get(e.source), b = positions.get(e.target); return a && b ? <path key={i} d={`M${a.x + 78},${a.y + 21} L${b.x + 78},${b.y + 21}`} stroke={e.confidence === 'STATIC_RESOLVED' ? '#64748b' : '#52525b'} strokeDasharray={e.confidence === 'STATIC_RESOLVED' ? undefined : '4 4'} markerEnd="url(#impact-arrow)" fill="none"><title>{e.type}: {e.method}</title></path> : null; })}
            {shownNodes.map(n => { const p = positions.get(n.id)!; return <g key={n.id} role="button" tabIndex={0} aria-label={`Open ${n.name} ${n.location.file}:${n.location.line}`} transform={`translate(${p.x},${p.y})`} onClick={() => open(n)} onKeyDown={e => { if (e.key === 'Enter' || e.key === ' ') open(n); }}><title>{n.kind}: {n.name} — {n.location.file}:{n.location.line}</title><rect width="157" height="42" rx="5" fill="var(--ag-bg-base, #111215)" stroke={colors[n.relation] || colors.UNKNOWN} /><text x="7" y="16" fill="currentColor">{n.name.length > 22 ? `${n.name.slice(0, 21)}…` : n.name}</text><text x="7" y="32" fill="#94a3b8">{n.kind} · L{n.location.line || '?'}</text></g>; })}
          </svg> : <><p>Large graph — bounded list view.</p>{shownNodes.slice(page * 20, page * 20 + 20).map(n => <button className="impact-location" key={n.id} onClick={() => open(n)}>{n.name} · {n.relation} · {n.location.file}:{n.location.line}</button>)}<button disabled={!page} onClick={() => setPage(p => p - 1)}>Previous</button><button disabled={(page + 1) * 20 >= shownNodes.length} onClick={() => setPage(p => p + 1)}>Next</button></>}
        </div>
      </>}
      {tab === 'tests' && <div className="impact-tests">
        {!tests.length && <p>No test candidates found within this snapshot and depth. This does not prove no relevant tests exist.</p>}
        {tests.length > 0 && <><button disabled={!!busy} onClick={() => setSelected(tests.filter(t => t.relation === 'STATIC_REFERENCE_PATH').slice(0, 32).map(t => t.id))}>Select static candidates</button><button disabled={!!busy || !fresh || !selected.length} onClick={() => void runTests()}>Run selected disk tests ({selected.length})</button></>}
        {tests.map(t => <div key={t.id}><label><input type="checkbox" disabled={!!busy || (!selected.includes(t.id) && selected.length >= 32)} checked={selected.includes(t.id)} onChange={e => setSelected(s => e.target.checked ? [...s, t.id] : s.filter(id => id !== t.id))} />{t.name}</label> <strong className="impact-status">{run?.tests.find(v => v.id === t.id)?.status || t.status}</strong><button className="impact-location" onClick={() => onOpen(t.file, { startLine: t.line, endLine: t.line, id: `impact-test:${t.id}` })}>{t.file}:{t.line}</button><small>{t.relation}: {t.reason}</small></div>)}
        {run && <p>Run observation: <strong>{run.status}</strong> · {run.durationMs} ms. Passing selected tests does not verify all impact.</p>}
        {(run?.warnings ?? []).map((w, i) => <p className="impact-warning" key={i}>{w}</p>)}
      </div>}
      {tab === 'evidence' && <div className="impact-evidence">
        <p>Snapshot file SHA256: <code>{result.snapshot.fileHash}</code></p>
        {focus && <p>Selected: {focus.name} · {focus.location.file}:{focus.location.line}</p>}
        {result.edges.filter(e => !focus || e.source === focus.id || e.target === focus.id).slice(0, 80).map((e, i) => <div key={i}><b>{e.type} · {e.confidence}</b><button className="impact-location" onClick={() => { const d = impactLocation(e.evidence); onOpen(d.path, d.range); }}>{e.evidence.file}:{e.evidence.line}</button><small>{e.method}</small></div>)}
        <details><summary>Unresolved / uncertain ({result.unresolved?.length ?? 0})</summary>{(result.unresolved ?? []).map((u, i) => <div key={i}><b>{u.name}: {u.reason}</b><button className="impact-location" onClick={() => { const d = impactLocation(u.location); onOpen(d.path, d.range); }}>{u.location.file}:{u.location.line}</button></div>)}</details>
        <details><summary>Type/parser diagnostics ({result.diagnostics?.length ?? 0})</summary><pre>{(result.diagnostics ?? []).join('\n')}</pre></details>
        {(run?.receipts ?? []).map((r, i) => <details key={i}><summary>Terminal receipt {r.taskId || 'not started'} · exit {r.exitCode ?? 'UNKNOWN'} · {r.canceled ? 'CANCELED' : r.done ? 'DONE' : 'UNKNOWN'}</summary><code>{r.command}</code><p>{r.directory}</p>{r.error && <p>{r.error}</p>}<p>stdout/stderr merged by existing terminal capture · {r.outputPath} {r.truncated ? 'TRUNCATED — missing events stay UNKNOWN' : ''}</p><pre>{r.output}</pre></details>)}
      </div>}
    </>}
    {!result && !busy && !error && <p>No analysis. Choose a Go symbol or File scope.</p>}
  </section>;
};
