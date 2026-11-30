import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';

// Execute the real wrapper; reproduce a rejected or unresolved resource loader.
// React hooks/timers are deterministic, editor/file content stay unchanged.
async function scenario(mode) {
  const hooks = [], effects = [], timers = new Map(); let cursor = 0, nextTimer = 0, reject;
  const pending = new Promise((_, no) => { reject = no; }); pending.cancel = () => {};
  const React = {
    createElement: (type, props, ...children) => ({ type, props: { ...props, children } }),
    useRef: value => { const i = cursor++; return hooks[i] ??= { current: value }; },
    useState: initial => { const i = cursor++; if (!(i in hooks)) hooks[i] = initial; return [hooks[i], v => { hooks[i] = typeof v === 'function' ? v(hooks[i]) : v; }]; },
    useCallback: fn => { cursor++; return fn; },
    useEffect: (fn, deps) => { const i = cursor++; const old = hooks[i]; if (!old || deps.some((v, j) => v !== old.deps[j])) { effects.push(fn); hooks[i] = { deps }; } },
  };
  const Editor = () => {}; const exports = {};
  const source = fs.readFileSync(new URL('../src/components/editor/MonacoWrapper.tsx', import.meta.url), 'utf8');
  const js = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2020, jsx: ts.JsxEmit.React } }).outputText;
  const fakeWindow = { addEventListener() {}, removeEventListener() {} };
  const req = name => name === 'react' ? { default: React } : name === '@monaco-editor/react' ? { default: Editor, loader: { init: () => pending } } : name.endsWith('monacoStartup') ? { prepareMonaco: () => pending } : { editorDiagnostic() {} };
  new Function('exports','require','window','setTimeout','clearTimeout',js)(exports,req,fakeWindow,fn=>{timers.set(++nextTimer,fn);return nextTimer;},id=>timers.delete(id));
  const props = { filePath: 'core/engine.go', content: '// unsaved fixture draft', readOnly: false, onChange: () => assert.fail('startup must never rewrite a draft') };
  const render = () => { cursor=0; const view=exports.MonacoWrapper(props); while(effects.length)effects.shift()(); return view; };
  render();
  if(mode==='reject') reject(new Error('fixture resource unavailable')); else for(const fn of [...timers.values()])fn();
  await Promise.resolve(); await Promise.resolve(); await Promise.resolve();
  const view=render();
  const find = (n, fn) => n && (fn(n) ? n : n.props?.children?.flat(Infinity).map(x=>find(x,fn)).find(Boolean));
  const alert = find(view,n=>n.props?.role==='alert');
  assert.ok(alert, `${mode}: loader failure/pending must become a visible error, not infinite Loading`);
  assert.match(JSON.stringify(alert), mode==='reject' ? /fixture resource unavailable/ : /MONACO_STARTUP_DEADLINE/);
  assert.equal(find(view,n=>n.type===Editor),undefined,'failed initialization must not leave a hidden editor starting behind the error');
}
await scenario('reject'); await scenario('pending');
// The actual bootstrap coalesces concurrent mounts, configures the supplied local
// instance once, and retries only on a subsequent explicit call after rejection.
{
  const exports = {}; let calls=0, configs=0, unavailable=true; const monaco={editor:{}};
  const source=fs.readFileSync(new URL('../src/services/monacoStartup.ts',import.meta.url),'utf8');
  const js=ts.transpileModule(source,{compilerOptions:{module:ts.ModuleKind.CommonJS,target:ts.ScriptTarget.ES2020}}).outputText;
  new Function('exports','require',js)(exports,name=>name==='@monaco-editor/react'?{loader:{config: value=>{configs++;assert.equal(value.monaco,monaco);}}}:(calls++,unavailable?(()=>{throw Error('controlled unavailable resource');})():{monaco}));
  const first=exports.prepareMonaco();assert.equal(first,exports.prepareMonaco());await assert.rejects(first,/controlled unavailable/);assert.equal(calls,1);
  unavailable=false; const second=exports.prepareMonaco();assert.equal(second,exports.prepareMonaco());await second;await exports.prepareMonaco();assert.equal(calls,2);assert.equal(configs,1);
}
console.log('Monaco startup: rejected resource and pending loader produce explicit bounded errors without changing draft');
