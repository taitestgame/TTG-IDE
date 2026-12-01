import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import ts from 'typescript';

const require = createRequire(import.meta.url);
const read = path => readFileSync(new URL(`../src/${path}`, import.meta.url), 'utf8');
function load(path, overrides = {}) {
  const module = { exports: {} };
  const { outputText } = ts.transpileModule(read(path), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX, target: ts.ScriptTarget.ES2022 },
  });
  new Function('require', 'exports', outputText)(
    name => Object.hasOwn(overrides, name) ? overrides[name] : require(name),
    module.exports,
  );
  return module.exports;
}

const service = load('services/researchConversation.ts', {
  '../../wailsjs/go/main/App': {},
  '../../wailsjs/runtime/runtime': {},
});
const { belongsToResearchConversation, mergeResearchLinks } = service;
const row = (updates = {}) => ({
  researchId: 'research-1', chatSessionId: 'sess_1', workspaceRoot: 'C:\\Work\\Repo',
  toolName: 'experiment_run_workspace', status: 'RUNNING', summary: 'Đang đo phiên bản đối chứng',
  updatedAt: '2026-12-01T01:00:00Z', ...updates,
});

test('research links are scoped to the host-bound workspace and chat', () => {
  assert.equal(belongsToResearchConversation(row(), 'c:/work/repo/', 'sess_1'), true);
  assert.equal(belongsToResearchConversation(row(), 'C:/work/sibling', 'sess_1'), false);
  assert.equal(belongsToResearchConversation(row(), 'C:/work/repo', 'sess_2'), false);
  assert.equal(belongsToResearchConversation(row({ chatSessionId: '' }), 'C:/work/repo', 'sess_1'), false);
  assert.equal(belongsToResearchConversation(row({ workspaceRoot: '' }), 'C:/work/repo', 'sess_1'), false);
});

test('live completion retains its host identity through delayed or equal-time SQLite hydration', () => {
  const completed = row({ status: 'COMPLETED', experimentId: 'exp_a' });
  const live = mergeResearchLinks([row()], [completed], true);
  const earlier = row({ researchId: 'hyp_1', updatedAt: '2026-12-01T00:58:00Z' });
  assert.deepEqual(mergeResearchLinks(live, [row(), earlier]), [completed, earlier]);
  assert.deepEqual(mergeResearchLinks(live, [row({ updatedAt: '2026-12-01T00:59:00Z' })], true), live);
});

test('inline research renders honest status and collapsed technical evidence affordance', () => {
  const { ResearchConversation } = load('components/conversation/ResearchConversation.tsx', {
    '../../../wailsjs/go/main/App': {},
    '../../services/researchConversation': service,
    './ResearchConversation.css': {},
  });
  assert.equal(renderToStaticMarkup(createElement(ResearchConversation, { links: [] })), '');
  const markup = renderToStaticMarkup(createElement(ResearchConversation, { links: [
    row({ status: 'UNKNOWN_OUTCOME', experimentId: 'exp_a', oracleDigest: 'unexpanded-seal' }),
    row({ researchId: 'hyp_1', toolName: 'research_manage_hypotheses', summary: 'Giả thuyết từ máy chủ' }),
  ] }));
  assert.match(markup, /Chưa rõ kết quả/);
  assert.match(markup, /Bằng chứng và chi tiết/);
  assert.match(markup, /Giả thuyết từ máy chủ/);
  assert.doesNotMatch(markup, /unexpanded-seal|Kết luận kiểm chứng/);
});
