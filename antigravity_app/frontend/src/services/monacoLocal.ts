import * as monaco from 'monaco-editor';
import EditorWorker from 'monaco-editor/editor/editor.worker.js?worker';
import JsonWorker from 'monaco-editor/language/json/json.worker.js?worker';
import CssWorker from 'monaco-editor/language/css/css.worker.js?worker';
import HtmlWorker from 'monaco-editor/language/html/html.worker.js?worker';
import TsWorker from 'monaco-editor/language/typescript/ts.worker.js?worker';
import { editorDiagnostic } from './editorDiagnostics';

// Vite emits same-origin assets, embedded by Wails. No CDN or network fallback.
(self as any).MonacoEnvironment = {
  getWorker(_: string, label: string) {
    const Worker = label === 'json' ? JsonWorker : ['css','scss','less'].includes(label) ? CssWorker : ['html','handlebars','razor'].includes(label) ? HtmlWorker : ['typescript','javascript'].includes(label) ? TsWorker : EditorWorker;
    const worker = new Worker();
    worker.addEventListener('error', () => editorDiagnostic('MONACO_WORKER_FAILED', { label }), { once: true });
    return worker;
  },
};
export { monaco };
