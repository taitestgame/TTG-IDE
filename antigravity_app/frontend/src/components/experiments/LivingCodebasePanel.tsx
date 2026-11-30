import React, { useRef, useState } from 'react';

type Location = { file: string; line: number; column: number; endLine: number };
type LivingNode = {
  id: string;
  kind: string;
  name: string;
  package: string;
  location: Location;
  relation: string;
  depth: number;
  sourceFingerprint: string;
  snapshotId: string;
  generated?: boolean;
  provenance: string;
};
type LivingEdge = {
  source: string;
  target: string;
  type: string;
  evidence: Location;
  method: string;
  confidence: string;
  sourceFingerprint: string;
  snapshotId: string;
  heuristic: boolean;
  provenance: string;
};
type Unresolved = { name: string; reason: string; location: Location };
type TestItem = { id: string; name: string; package: string; file: string; line: number; relation: string; reason: string; status: string };
type IndexMetadata = {
  workspace: string;
  diskSnapshotId: string;
  effectiveSnapshotId: string;
  mode: string;
  dirtyFiles: string[];
  filesIndexed: number;
  reparsedFiles: number;
  cachedFiles: number;
  invalidatedFiles: number;
  nodeCount: number;
  edgeCount: number;
  partialTypeInfo: boolean;
  complete: boolean;
  truncated: boolean;
  indexedAt: string;
  durationMs: number;
  warnings: string[];
  diagnostics: string[];
};
type LivingIndexSummary = { metadata: IndexMetadata; changedFiles: string[]; changedSymbols: LivingNode[]; unresolved: Unresolved[] };
type SymbolSearchResult = { metadata: IndexMetadata; query: string; matches: LivingNode[]; truncated: boolean };
type SymbolDetailResult = {
  metadata: IndexMetadata;
  symbol: LivingNode;
  references: { staticReferences: LivingEdge[]; heuristicCandidates: LivingEdge[]; dynamicUnresolved: Unresolved[] };
  callers: { directCallers: LivingEdge[]; directCallees: LivingEdge[]; heuristicInterfaceCalls: LivingEdge[]; interfaceImplementations: LivingEdge[]; dynamicUnresolved: Unresolved[] };
  graph: { root: LivingNode; nodes: LivingNode[]; edges: LivingEdge[]; total: number; truncated: boolean };
  affected: { guaranteedStatic: LivingNode[]; heuristicAffected: LivingNode[]; relatedTests: TestItem[] };
  relevantTests: TestItem[];
};

type LivingHost = {
  IndexLivingCodebase(opID: string, dirtyDrafts: unknown[]): Promise<LivingIndexSummary>;
  CancelLivingCodebase(opID: string): Promise<boolean>;
  FindCodeSymbols(query: string, kind: string, limit: number): Promise<SymbolSearchResult>;
  GetCodeSymbolDetails(symbolID: string, depth: number, limit: number): Promise<SymbolDetailResult>;
};

function getHost(): LivingHost {
  const h = (window as unknown as { go?: { main?: { App?: LivingHost } } }).go?.main?.App;
  if (!h || typeof h.IndexLivingCodebase !== 'function') {
    throw new Error('Living Codebase backend binding unavailable.');
  }
  return h;
}

const card: React.CSSProperties = { padding: 14, border: '1px solid var(--ttg-border-subtle)', borderRadius: 12, marginBottom: 12, background: 'var(--ttg-bg-sidebar)' };
const btn: React.CSSProperties = { padding: '6px 11px', border: '1px solid var(--ttg-border-default)', borderRadius: 8, background: 'var(--ttg-bg-surface)', color: 'var(--ttg-text-primary)', marginRight: 8, cursor: 'pointer' };

export const LivingCodebasePanel: React.FC<{ onNavigateSource?: (file: string, line: number) => void }> = ({ onNavigateSource }) => {
  const [summary, setSummary] = useState<LivingIndexSummary>();
  const [query, setQuery] = useState('');
  const [kind, setKind] = useState('');
  const [matches, setMatches] = useState<LivingNode[]>([]);
  const [page, setPage] = useState(0);
  const [detail, setDetail] = useState<SymbolDetailResult>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const activeOp = useRef('');

  const refreshIndex = async () => {
    setError('');
    setBusy(true);
    const opID = `idx_${Date.now()}`;
    activeOp.current = opID;
    try {
      const res = await getHost().IndexLivingCodebase(opID, []);
      setSummary(res);
      const found = await getHost().FindCodeSymbols(query, kind, 100);
      setMatches(found.matches || []);
      setPage(0);
    } catch (e) {
      setError(String(e));
    } finally {
      if (activeOp.current === opID) activeOp.current = '';
      setBusy(false);
    }
  };

  const cancelIndex = async () => {
    if (!activeOp.current) return;
    try {
      await getHost().CancelLivingCodebase(activeOp.current);
      setError('Indexing canceled by user.');
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };

  const searchSymbols = async (q: string, k: string) => {
    setQuery(q);
    setKind(k);
    if (!summary) return;
    setError('');
    try {
      const found = await getHost().FindCodeSymbols(q, k, 100);
      setMatches(found.matches || []);
      setPage(0);
    } catch (e) {
      setError(String(e));
    }
  };

  const inspectSymbol = async (sym: LivingNode) => {
    setError('');
    setBusy(true);
    try {
      const d = await getHost().GetCodeSymbolDetails(sym.id, 3, 60);
      setDetail(d);
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  };

  const openSource = (file: string, line: number) => {
    if (onNavigateSource) {
      onNavigateSource(file, line);
    } else {
      window.dispatchEvent(new CustomEvent('ttgide-open-source', { detail: { file, line } }));
    }
  };

  const pageSize = 20;
  const visibleMatches = matches.slice(page * pageSize, (page + 1) * pageSize);
  const graphNodes = detail?.graph.nodes ?? [];
  const renderSvg = graphNodes.length > 0 && graphNodes.length <= 40;
  const positions = new Map(graphNodes.map((n, i) => [n.id, { x: 12 + (i % 4) * 175, y: 12 + Math.floor(i / 4) * 58 }]));

  return (
    <section aria-label="Living Codebase" style={{ color: 'var(--ttg-text-primary)' }}>
      <div style={card}>
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8, alignItems: 'center' }}>
          <button style={btn} disabled={busy} onClick={() => void refreshIndex()}>
            {busy ? 'Indexing…' : summary ? 'Reindex Workspace' : 'Index Living Codebase'}
          </button>
          {busy && <button style={btn} onClick={() => void cancelIndex()}>Cancel</button>}
          <input
            aria-label="Search symbols"
            placeholder="Filter symbols or packages…"
            value={query}
            onChange={(e) => void searchSymbols(e.target.value, kind)}
            style={{ ...btn, cursor: 'text', minWidth: 220 }}
          />
          <select aria-label="Symbol kind" value={kind} onChange={(e) => void searchSymbols(query, e.target.value)} style={btn}>
            <option value="">All kinds</option>
            <option value="FUNCTION">FUNCTION</option>
            <option value="METHOD">METHOD</option>
            <option value="INTERFACE">INTERFACE</option>
            <option value="STRUCT">STRUCT</option>
            <option value="TYPE">TYPE</option>
            <option value="TEST">TEST</option>
            <option value="FILE">FILE</option>
          </select>
        </div>
        {summary && (
          <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)', marginBottom: 0 }}>
            <strong>{summary.metadata.mode}</strong> · Snapshot <code>{summary.metadata.effectiveSnapshotId.slice(0, 14)}</code> ·{' '}
            {summary.metadata.filesIndexed} files ({summary.metadata.cachedFiles} cached / {summary.metadata.reparsedFiles} reparsed) ·{' '}
            {summary.metadata.nodeCount} nodes · {summary.metadata.edgeCount} edges · {summary.metadata.durationMs} ms
            {summary.metadata.partialTypeInfo && <strong style={{ color: '#fbbf24' }}> · PARTIAL_TYPE_INFORMATION</strong>}
          </p>
        )}
        {(summary?.metadata.warnings ?? []).map((w, i) => (
          <p key={i} style={{ fontSize: 12, color: '#fbbf24', margin: '4px 0 0' }}>{w}</p>
        ))}
      </div>

      {error && <p role="alert" style={{ color: '#fda4af' }}>{error}</p>}

      {matches.length > 0 && (
        <div style={card}>
          <h3 style={{ marginTop: 0, fontSize: 14 }}>Symbols ({matches.length})</h3>
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill,minmax(260px,1fr))', gap: 6 }}>
            {visibleMatches.map((m) => (
              <button
                key={m.id}
                style={{ ...btn, textAlign: 'left', marginRight: 0, borderColor: detail?.symbol.id === m.id ? '#38bdf8' : 'var(--ttg-border-subtle)' }}
                onClick={() => void inspectSymbol(m)}
              >
                <div><strong>{m.name}</strong> <small style={{ color: 'var(--ttg-text-secondary)' }}>({m.kind})</small></div>
                <div style={{ fontSize: 11, color: '#64748b' }}>{m.package} · L{m.location.line}</div>
              </button>
            ))}
          </div>
          {matches.length > pageSize && (
            <div style={{ marginTop: 8 }}>
              <button style={btn} disabled={page === 0} onClick={() => setPage((p) => p - 1)}>Prev</button>
              <span style={{ fontSize: 12, marginRight: 8 }}>Page {page + 1}/{Math.ceil(matches.length / pageSize)}</span>
              <button style={btn} disabled={(page + 1) * pageSize >= matches.length} onClick={() => setPage((p) => p + 1)}>Next</button>
            </div>
          )}
        </div>
      )}

      {detail && (
        <div style={card}>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
            <div>
              <h3 style={{ margin: 0 }}>{detail.symbol.name} <small style={{ color: '#38bdf8' }}>{detail.symbol.kind}</small></h3>
              <p style={{ margin: '4px 0', fontSize: 12, color: 'var(--ttg-text-secondary)' }}>
                {detail.symbol.package} · SHA256 <code>{detail.symbol.sourceFingerprint.slice(0, 14)}</code> · {detail.symbol.provenance}
              </p>
            </div>
            <button style={btn} onClick={() => openSource(detail.symbol.location.file, detail.symbol.location.line)}>
              Open {detail.symbol.location.file.split(/[/\\]/).pop()}:{detail.symbol.location.line}
            </button>
          </div>

          <h4 style={{ marginBottom: 6 }}>Dependency Graph ({graphNodes.length} nodes / {detail.graph.edges.length} edges)</h4>
          {renderSvg ? (
            <svg viewBox={`0 0 720 ${Math.max(80, Math.ceil(graphNodes.length / 4) * 58 + 16)}`} style={{ width: '100%', maxHeight: 320, background: 'var(--ttg-bg-base)', borderRadius: 6 }}>
              {detail.graph.edges.map((e, i) => {
                const a = positions.get(e.source);
                const b = positions.get(e.target);
                if (!a || !b) return null;
                return (
                  <path
                    key={i}
                    d={`M${a.x + 80},${a.y + 20} L${b.x + 80},${b.y + 20}`}
                    stroke={e.heuristic ? '#fbbf24' : '#38bdf8'}
                    strokeDasharray={e.heuristic ? '4 4' : undefined}
                    fill="none"
                  >
                    <title>{e.type} ({e.confidence}): {e.method}</title>
                  </path>
                );
              })}
              {graphNodes.map((n) => {
                const p = positions.get(n.id)!;
                return (
                  <g key={n.id} transform={`translate(${p.x},${p.y})`} style={{ cursor: 'pointer' }} onClick={() => openSource(n.location.file, n.location.line)}>
                    <rect width="160" height="40" rx="5" fill="var(--ttg-bg-surface)" stroke={n.id === detail.symbol.id ? '#38bdf8' : 'var(--ttg-border-default)'} />
                    <text x="8" y="16" fill="#f8fafc" fontSize="11">{n.name.length > 20 ? `${n.name.slice(0, 19)}…` : n.name}</text>
                    <text x="8" y="31" fill="var(--ttg-text-secondary)" fontSize="10">{n.kind} · L{n.location.line || '?'}</text>
                  </g>
                );
              })}
            </svg>
          ) : (
            <p style={{ fontSize: 12, color: 'var(--ttg-text-secondary)' }}>Bounded graph exceeds SVG limit ({graphNodes.length} nodes); inspect references and impact lists below.</p>
          )}

          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit,minmax(260px,1fr))', gap: 12, marginTop: 12 }}>
            <div>
              <strong>Static Callers ({detail.callers.directCallers.length}) & Callees ({detail.callers.directCallees.length})</strong>
              {detail.callers.directCallers.slice(0, 15).map((e, i) => (
                <div key={i} style={{ fontSize: 12 }}>
                  ← <code>{e.evidence.file.split(/[/\\]/).pop()}:{e.evidence.line}</code> ({e.confidence})
                </div>
              ))}
              {detail.callers.interfaceImplementations.length > 0 && (
                <p style={{ fontSize: 12, color: '#38bdf8' }}>Interface implementations: {detail.callers.interfaceImplementations.length} (STATIC_RESOLVED)</p>
              )}
              {detail.callers.heuristicInterfaceCalls.length > 0 && (
                <p style={{ fontSize: 12, color: '#fbbf24' }}>Heuristic interface dispatch candidates: {detail.callers.heuristicInterfaceCalls.length}</p>
              )}
            </div>
            <div>
              <strong>Affected Impact</strong>
              <div style={{ fontSize: 12 }}>Guaranteed static: {detail.affected.guaranteedStatic.length} · Heuristic: {detail.affected.heuristicAffected.length}</div>
              <strong style={{ display: 'block', marginTop: 8 }}>Related Tests ({detail.relevantTests.length})</strong>
              {detail.relevantTests.slice(0, 12).map((t) => (
                <div key={t.id} style={{ fontSize: 12 }}>
                  <button style={{ ...btn, padding: '2px 6px', fontSize: 11 }} onClick={() => openSource(t.file, t.line)}>{t.name}</button>
                  <span style={{ color: 'var(--ttg-text-secondary)' }}>{t.relation}</span>
                </div>
              ))}
            </div>
          </div>
        </div>
      )}
    </section>
  );
};
