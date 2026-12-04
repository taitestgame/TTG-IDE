import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';

// Execute the browser fallback itself; dependencies are the real TS modules.
function load(url) {
  const compiled = ts.transpileModule(fs.readFileSync(url, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020 },
  }).outputText;
  const exports = {};
  new Function('exports', 'require', compiled)(exports, spec => load(new URL(spec + '.ts', url)));
  return exports;
}
globalThis.window = {};
const { WailsService } = load(new URL('../src/services/wailsBridge.ts', import.meta.url));
const requests = [];
globalThis.fetch = async (url, init) => {
  requests.push({ url, init });
  return { ok: true, status: 200, json: async () => url.endsWith('/models')
    ? { data: [{ id: 'fixture-model' }] } : { choices: [{ message: { content: 'fixture answer' } }] } };
};
const key = 'inbound-fixture-only';
assert.deepEqual(await WailsService.fetchAvailableModels('http://localhost:5050/v1', key), ['fixture-model']);
assert.equal(requests.at(-1).init.headers.Authorization, `Bearer ${key}`);
assert.equal(await WailsService.callAIModel({ baseUrl: 'http://localhost:5050/v1', apiKey: key, model: 'fixture-model' }, '', 'fixture'), 'fixture answer');
assert.equal(requests.at(-1).init.headers.Authorization, `Bearer ${key}`);
await WailsService.callAIModel({ apiKey: 'free', model: 'fixture-model' }, '', 'fixture');
assert.equal(requests.at(-1).init.headers.Authorization, undefined);
for (const status of [401, 403]) {
  globalThis.fetch = async () => ({ ok: false, status, text: async () => 'unauthorized' });
  await assert.rejects(WailsService.fetchAvailableModels('http://localhost:5050/v1', key), /Local bridge/);
  await assert.rejects(WailsService.callAIModel({ apiKey: key, model: 'fixture-model' }, '', 'fixture'), /API HTTP/);
}
console.log('Bridge browser fallback: explicit auth forwarded, free is not auth, auth failures remain visible');

globalThis.localStorage = { getItem: () => 'null' };
assert.deepEqual(await WailsService.getMCPServers(), []);
const servers = [{ name: 'configured-mcp', status: 'configured' }];
globalThis.window = { go: { main: { App: {
  GetMCPServers: async () => null,
  GetIDEConnectors: async () => [{ name: 'catalog-entry' }],
} } } };
const { WailsService: desktop } = load(new URL('../src/services/wailsBridge.ts', import.meta.url));
assert.deepEqual(await desktop.getMCPServers(), []);
assert.deepEqual(await desktop.getIDEConnectors(), [{ name: 'catalog-entry' }]);
window.go.main.App.GetMCPServers = async () => servers;
assert.deepEqual(await desktop.getMCPServers(), servers);
console.log('MCP settings can load an empty desktop profile and preserve configured servers');
