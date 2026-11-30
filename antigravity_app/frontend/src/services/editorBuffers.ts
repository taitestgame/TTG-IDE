export type BufferSnapshot = { token: string; path: string; namespace: string; version: string; content: string; dirty: boolean };
type Reply = { buffer: BufferSnapshot; conflict?: { code: string; path?: string }; error?: string };
export interface BufferHost {
  OpenEditorBuffer(path: string): Promise<Reply>;
  UpdateEditorBuffer(token: string, content: string): Promise<Reply>;
  CloseEditorBuffer(token: string): Promise<Reply>;
  ResolveEditorBuffer(token: string,version: string,decision: string): Promise<Reply>;
  SaveEditorBuffer(token: string, version: string, content: string): Promise<Reply>;
}
const checked = (reply: Reply) => { if (reply.conflict || reply.error) throw new Error(JSON.stringify(reply.conflict || { code: 'BUFFER_IO_ERROR', detail: reply.error })); return reply.buffer; };
type Entry = { buffer: BufferSnapshot; pending?: string; timer?: ReturnType<typeof setTimeout>; writing?: Promise<void> };
// Local state preserves drafts synchronously. Host reservation is required before
// editing; observations from tools never replace a dirty draft. Draft writes are
// coalesced, bounded to one pending value per file, and flushed before Save.
export class EditorBufferClient {
  private entries = new Map<string, Entry>();
  private releasing?: Promise<void>;
  constructor(private host: () => BufferHost, private onError: (error: unknown) => void = () => {}) {}
  private key(path: string) { return path.replace(/\\/g, '/').toLowerCase(); }
  reserved(path: string) { return this.entries.has(this.key(path)) && !this.releasing; }
  dirty(path: string) { return this.entries.get(this.key(path))?.buffer.dirty || false; }
  anyDirty() { return [...this.entries.values()].some(e => e.buffer.dirty); }
  draft(path: string) { const b = this.entries.get(this.key(path))?.buffer; return b?.dirty ? b.content : undefined; }
  async open(path: string) {
    if(this.releasing) await this.releasing;
    const key = this.key(path), existing = this.entries.get(key);
    if (existing) return existing.buffer;
    const buffer = checked(await this.host().OpenEditorBuffer(path));
    this.entries.set(key, { buffer }); return buffer;
  }
  update(path: string, content: string) {
    if(this.releasing) throw new Error("BUFFER_RELEASE_PENDING");
    const entry = this.entries.get(this.key(path)); if (!entry) throw new Error('BUFFER_NOT_RESERVED');
    entry.buffer.content = content; entry.buffer.dirty = true; entry.pending = content;
    if (entry.timer) clearTimeout(entry.timer);
    entry.timer = setTimeout(() => { entry.timer = undefined; void this.flush(path).catch(this.onError); }, 200);
  }
  async flush(path: string): Promise<void> {
    const entry = this.entries.get(this.key(path)); if (!entry) return;
    if (entry.timer) { clearTimeout(entry.timer); entry.timer = undefined; }
    if (entry.writing) { await entry.writing; return this.flush(path); }
    entry.writing = (async () => {
      while (entry.pending !== undefined) {
        const content = entry.pending; entry.pending = undefined;
        try { checked(await this.host().UpdateEditorBuffer(entry.buffer.token, content)); }
        catch (error) { entry.pending ??= content; throw error; }
      }
    })();
    try { await entry.writing; } finally { entry.writing = undefined; }
  }
  async save(path: string, content: string) {
    const entry = this.entries.get(this.key(path)); if (!entry) throw new Error('BUFFER_NOT_RESERVED');
    await this.flush(path);
    const revisionContent = entry.buffer.content;
    const saved = checked(await this.host().SaveEditorBuffer(entry.buffer.token, entry.buffer.version, content));
    // A newer keystroke arriving while Save was in flight stays dirty.
    entry.buffer.version = saved.version;
    if (entry.buffer.content === revisionContent) entry.buffer = saved;
    return entry.buffer;
  }
  async resolve(path: string,decision: 'reload'|'rebase') {
    await this.flush(path);
    const entry=this.entries.get(this.key(path));if(!entry) throw new Error('BUFFER_NOT_RESERVED');
    entry.buffer=checked(await this.host().ResolveEditorBuffer(entry.buffer.token,entry.buffer.version,decision));return entry.buffer;
  }
  async releaseClean() {
    if(this.releasing) return this.releasing;
    this.releasing=(async()=>{
      for (const [key, entry] of this.entries) if (!entry.buffer.dirty) {
        checked(await this.host().CloseEditorBuffer(entry.buffer.token)); this.entries.delete(key);
      }
    })();
    try { await this.releasing; } finally { this.releasing=undefined; }
  }
}
