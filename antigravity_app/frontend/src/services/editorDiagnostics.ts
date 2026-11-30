// Event-driven editor diagnostics. No file content, credentials or polling.
export function editorDiagnostic(stage: string, detail: Record<string, unknown> = {}) {
  const message = JSON.stringify({ component: 'editor', at: new Date().toISOString(), stage, ...detail });
  console.info(message);
  try { (window as any).runtime?.LogPrint?.(message); } catch { /* logging cannot affect editing */ }
}
