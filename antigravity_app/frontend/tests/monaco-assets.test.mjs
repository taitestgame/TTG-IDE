import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createServer } from 'vite';
// Verify actual installed package exports through the production bundler's
// resolver: Node resolution alone accepts paths that Vite 5 cannot resolve.
const source=fs.readFileSync(new URL('../src/services/monacoLocal.ts',import.meta.url),'utf8');
const workers=[...source.matchAll(/from '(monaco-editor\/[^']+)\?worker'/g)].map(m=>m[1]);
assert.equal(workers.length,5);
const server=await createServer();
try {
  for(const worker of workers) {
    const resolved=await server.pluginContainer.resolveId(worker,new URL('../src/services/monacoLocal.ts',import.meta.url).pathname.replace(/^\/(.:)/,'$1'));
    assert.ok(resolved,`Vite must resolve local worker ${worker}`);
    assert.ok(fs.existsSync(resolved.id));
  }
} finally { await server.close(); }
console.log('All five local Monaco worker entries resolve through Vite and exist on disk');
