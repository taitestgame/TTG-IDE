import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import ts from 'typescript';

const source = readFileSync(new URL('../src/services/notifications.ts', import.meta.url), 'utf8');
const moduleExports = {};
new Function('exports', ts.transpileModule(source, { compilerOptions: {
  module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022,
} }).outputText)(moduleExports);
const { addNotification } = moduleExports;

const rotation = (id, session, from, to, ms = id * 400) => ({
  id, title: 'model', message: '', time: new Date(ms), unread: true,
  rotation: { session, from, to, count: 1 },
});

test('a single fallback chain remains one notification and retains its endpoints', () => {
  const initial = [{ ...rotation(1, 'session-a', 'A', 'B'), unread: false }];
  const other = rotation(2, 'session-b', 'B', 'D');
  const entries = addNotification([other, ...initial], rotation(3, 'session-a', 'B', 'C'));
  assert.equal(entries.length, 2);
  assert.equal(entries[0].id, 1);
  assert.equal(entries[0].unread, true);
  assert.deepEqual(entries[0].rotation, { session: 'session-a', from: 'A', to: 'C', count: 2 });
  assert.equal(entries[1], other);
});

test('unrelated, unscoped and expired rotations do not merge', () => {
  const current = rotation(1, 'session-a', 'A', 'B');
  for (const next of [
    rotation(2, 'session-a', 'X', 'Y'),
    rotation(2, 'session-a', 'B', 'C', 130_000),
    rotation(2, '', 'B', 'C'),
    rotation(2, 'session-b', 'B', 'C'),
  ]) {
    assert.deepEqual(addNotification([current], next), [next, current]);
  }
});
