import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';

// Mount the real wrapper with deterministic hooks and a Monaco surface that
// reproduces setValue moving a tracked selection to EOF. No browser oracle edits.
const hooks = [], effects = []; let cursor = 0;
const React = {
  createElement: (type, props, ...children) => ({ type, props: { ...props, children } }),
  useRef: value => { const i = cursor++; return hooks[i] ??= { current: value }; },
  useState: value => { cursor++; return [typeof value === 'boolean' ? true : value, () => {}]; },
  useCallback: (fn, deps) => { const i = cursor++; const old = hooks[i]; if (!old || deps.some((v, j) => v !== old.deps[j])) hooks[i] = { fn, deps }; return hooks[i].fn; },
  useEffect: (fn, deps) => { const i = cursor++; const old = hooks[i]; if (!old || deps.some((v, j) => v !== old.deps[j])) { effects.push(fn); hooks[i] = { deps }; } },
};
globalThis.window = { addEventListener() {}, removeEventListener() {} };
globalThis.document = { documentElement: {} }; globalThis.getComputedStyle = () => ({ getPropertyValue: () => '' });
const Editor = () => {}; const exports = {};
const source = fs.readFileSync(new URL('../src/components/editor/MonacoWrapper.tsx', import.meta.url), 'utf8');
const output = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, jsx: ts.JsxEmit.React } }).outputText;
new Function('exports', 'require', output)(exports, name => name === 'react' ? { default: React } : name.endsWith('monacoStartup') ? { prepareMonaco: () => Promise.resolve() } : name.endsWith('editorDiagnostics') ? { editorDiagnostic() {} } : { default: Editor });
const findEditor = node => node?.type === Editor ? node : node?.props?.children?.map(findEditor).find(Boolean);
const render = props => { cursor = 0; const node = findEditor(exports.MonacoWrapper(props)); while (effects.length) effects.shift()(); return node; };
let selectedLine = 0, selections = 0, localEdits = 0;
const editor = { getModel: () => ({ getLineCount: () => 4, getLineMaxColumn: () => 40 }), revealRangeInCenter() {}, setSelection: range => { selectedLine = range.startLineNumber; selections++; }, deltaDecorations: () => [], onDidFocusEditorText: () => ({ dispose() {} }), onDidBlurEditorText: () => ({ dispose() {} }), addAction: () => ({ dispose() {} }) };
const monaco = { Range: class {}, editor: { defineTheme() {}, setTheme() {}, OverviewRulerLane: { Full: 1 } } };
const range = { startLine: 3, endLine: 3, id: 'exact-path-line' };
let props = { filePath: 'consumer/use.go', content: 'old buffer', readOnly: false, highlightRange: range, onChange: () => { localEdits++; } };
let node = render(props); node.props.onMount(editor, monaco); assert.equal(selectedLine, 3);
selectedLine = 4; props = { ...props, content: 'loaded consumer source' }; node = render(props);
assert.equal(selectedLine, 3, 'async buffer load must reapply requested line, not leave highlight at EOF');
const beforeTyping = selections; node.props.onChange('user typed'); props = { ...props, content: 'user typed' }; render(props);
assert.equal(localEdits, 1); assert.equal(selections, beforeTyping, 'typing must not reset cursor/selection to a navigation highlight');
console.log('Impact navigation: async source load re-highlights exact line; local typing keeps cursor');
