export type ImpactLocation = { file: string; line: number; column: number; endLine: number };
export type ImpactNode = { id: string; kind: string; name: string; package: string; location: ImpactLocation; relation: string; depth: number };
export type ImpactEdge = { source: string; target: string; type: string; evidence: ImpactLocation; method: string; confidence: string };
export type ImpactTest = { id: string; name: string; package: string; file: string; line: number; relation: string; reason: string; status: string };
export type ImpactRequest = { file: string; line: number; column: number; selection: string; scope: 'auto' | 'symbol' | 'file'; editorDirty: boolean };
export type ImpactResult = { id: string; workspace: string; target: ImpactNode; snapshot: { id: string; mode: string; analyzedAt: string; fileHash: string; editorDirty: boolean; stale: boolean; complete: boolean; files: number; bytes: number }; nodes: ImpactNode[]; edges: ImpactEdge[]; tests: ImpactTest[]; warnings: string[]; unresolved: { name: string; reason: string; location: ImpactLocation }[]; diagnostics: string[]; durationMs: number; truncated: boolean; directCallers: number; references: number };
export type ImpactRun = { id: string; snapshotId: string; status: string; tests: ImpactTest[]; receipts: { taskId: string; command: string; directory: string; done: boolean; canceled: boolean; exitCode: number | null; output: string; outputPath: string; truncated: boolean; error: string }[]; stale: boolean; durationMs: number; warnings: string[] };
export interface ImpactHost { AnalyzeCodeImpact(req: unknown): Promise<ImpactResult>; RunCodeImpactTests(req: unknown): Promise<ImpactRun>; CancelCodeImpact(id: string): Promise<boolean> }

export const impactLocation = (loc: ImpactLocation) => ({ path: loc.file, range: { startLine: Math.max(1, loc.line), endLine: Math.max(1, loc.line), id: `impact:${loc.file}:${loc.line}` } });
export const currentImpact = (result: ImpactResult, activeFile: string, content: string, analyzedFile: string, analyzedContent: string) => !result.snapshot.stale && !(activeFile === analyzedFile && content !== analyzedContent);

// Request generations prevent late results and canceled test success replacing a
// newer view. No polling, cursor-triggered analysis, or automatic test execution.
export class ImpactSession {
  private generation = 0;
  private active?: string;
  constructor(private host: () => ImpactHost, private id: () => string = () => crypto.randomUUID()) {}
  async analyze(request: ImpactRequest, workspace?: string): Promise<ImpactResult | undefined> {
    const generation = ++this.generation; const id = this.id(); this.active = id;
    try { const result = await this.host().AnalyzeCodeImpact({ ...request, id, workspace, maxDepth: 4, maxNodes: 120 }); return generation === this.generation ? result : undefined; }
    finally { if (generation === this.generation) this.active = undefined; }
  }
  async run(result: ImpactResult, tests: string[]): Promise<ImpactRun | undefined> {
    const generation = ++this.generation; const id = this.id(); this.active = id;
    try { const run = await this.host().RunCodeImpactTests({ id, analysisId: result.id, snapshotId: result.snapshot.id, testIds: tests, timeoutSeconds: 30 }); return generation === this.generation ? run : undefined; }
    finally { if (generation === this.generation) this.active = undefined; }
  }
  async cancel() { ++this.generation; const id = this.active; this.active = undefined; if (id) return this.host().CancelCodeImpact(id); return false; }
}
