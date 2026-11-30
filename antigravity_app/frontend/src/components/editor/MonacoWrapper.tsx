// ============================================================================
// TỆP: frontend/src/components/editor/MonacoWrapper.tsx
// MỤC ĐÍCH: Bọc @monaco-editor/react thành trình soạn thảo mã; hỗ trợ tô sáng dải dòng (HighlightRange).
// LIÊN KẾT: Được IDEMode.tsx dùng để hiển thị/sửa tệp; gọi component Editor của @monaco-editor/react.
// ============================================================================

import React from 'react';
import Editor from '@monaco-editor/react';
import { editorDiagnostic } from '../../services/editorDiagnostics';
import { prepareMonaco } from '../../services/monacoStartup';
import { MonacoBoundary } from './MonacoBoundary';
import type { ImpactRequest } from '../../services/impactLab';

// [HighlightRange] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho highlight range | Liên kết: frontend/src/components/editor/MonacoWrapper.tsx.
export interface HighlightRange {
  startLine: number;
  endLine: number;
  id?: string;
}

// [MonacoWrapperProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho monaco wrapper props | Liên kết: frontend/src/components/editor/MonacoWrapper.tsx.
interface MonacoWrapperProps {
	 onAnalyzeImpact?: (request: Omit<ImpactRequest, 'editorDirty'>) => void;
  readOnly?: boolean;
  onEditorFocus?: () => void;
  onEditorBlur?: () => void;
  filePath: string;
  content: string;
  onChange: (value: string) => void;
  highlightRange?: HighlightRange | null;
}

export const MonacoWrapper: React.FC<MonacoWrapperProps> = ({
  onAnalyzeImpact,
  readOnly,
  onEditorFocus,
  onEditorBlur,
  filePath,
  content,
  onChange,
  highlightRange,
}) => {
  const editorRef = React.useRef<any>(null);
  const [resourcesReady, setResourcesReady] = React.useState(false);
  const [startupError, setStartupError] = React.useState('');
  const startupDeadline = React.useRef<ReturnType<typeof setTimeout>>();
  const monacoRef = React.useRef<any>(null);
  const focusSubscriptions = React.useRef<any[]>([]);
  const decorationsRef = React.useRef<string[]>([]);
  const localEdit = React.useRef<{ path: string; value: string } | null>(null);
  const appliedNavigation = React.useRef<{ path: string; range: HighlightRange | null | undefined }>();
  const impactCallback = React.useRef(onAnalyzeImpact);
  impactCallback.current = onAnalyzeImpact;
  const impactPath = React.useRef(filePath); impactPath.current = filePath;
  const analyzeImpact = React.useCallback((scope: 'auto'|'file' = 'auto') => {
    editorDiagnostic('ANALYZE_CLICKED', { ready: !!editorRef.current, scope });
    const editor = editorRef.current, model = editor?.getModel(); if (!model || !impactPath.current.endsWith('.go')) return;
    const position = editor.getPosition(), selection = editor.getSelection();
    impactCallback.current?.({ file: impactPath.current, line: position?.lineNumber || 1, column: position?.column || 1, selection: scope !== 'file' && selection && !selection.isEmpty() ? model.getValueInRange(selection) : '', scope });
  }, []);
  React.useEffect(() => {
    editorDiagnostic('MONACO_MOUNT_STARTED');
    let active = true, failed = false;
    const fail = (error: unknown) => { if (!active) return; failed = true; clearTimeout(startupDeadline.current); const message = String(error); setStartupError(message); editorDiagnostic('MONACO_FAILED', { error: message }); };
    // A single initialization deadline reports the blocked stage; no retry/reload loop.
    startupDeadline.current = setTimeout(() => { if (!editorRef.current) fail('MONACO_STARTUP_DEADLINE: local editor resources or mount did not become ready within 20 seconds. Draft retained; reopen Code to retry.'); }, 20000);
    prepareMonaco().then(() => { if (active && !failed) { editorDiagnostic('MONACO_RESOURCES_READY', { source: 'embedded' }); setResourcesReady(true); } }).catch(fail);
    return () => { active = false; clearTimeout(startupDeadline.current); };
  }, []);
  React.useEffect(() => {
    const listener = (e: Event) => analyzeImpact((e as CustomEvent).detail === 'file' ? 'file' : 'auto');
    window.addEventListener('ttgide-impact-analyze', listener);
    return () => window.removeEventListener('ttgide-impact-analyze', listener);
  }, [analyzeImpact]);

  React.useEffect(() => {
    const run = (event: Event) => { const action = (event as CustomEvent<string>).detail; const allowed = ['undo', 'redo', 'editor.action.clipboardCutAction', 'editor.action.clipboardCopyAction', 'editor.action.selectAll', 'editor.action.smartSelect.expand', 'editor.action.smartSelect.shrink']; if (allowed.includes(action) && editorRef.current) { editorRef.current.focus(); editorRef.current.trigger('menu', action, null); } };
    window.addEventListener('ttgide-editor-action', run);
    return () => window.removeEventListener('ttgide-editor-action', run);
  }, []);

  React.useEffect(() => {
    const suspend = () => editorRef.current?.updateOptions({ readOnly: true });
    window.addEventListener('ttgide-editor-suspend', suspend);
    return () => { window.removeEventListener('ttgide-editor-suspend', suspend); focusSubscriptions.current.forEach(s => s.dispose()); };
  }, []);

  // Tự động nhận diện ngôn ngữ lập trình dựa vào đuôi mở rộng của file
  const getLanguage = (path: string) => {
    if (path.endsWith('.py')) return 'python';
    if (path.endsWith('.go')) return 'go';
    if (path.endsWith('.ts') || path.endsWith('.tsx')) return 'typescript';
    if (path.endsWith('.js') || path.endsWith('.jsx')) return 'javascript';
    if (path.endsWith('.json')) return 'json';
    if (path.endsWith('.html')) return 'html';
    if (path.endsWith('.css')) return 'css';
    if (path.endsWith('.md')) return 'markdown';
    return 'plaintext';
  };

  // Tối ưu bộ nhớ: tắt worker semantic nặng và dọn dẹp các model cũ
  const handleBeforeMount = (monaco: any) => {
    editorDiagnostic('MONACO_BEFORE_MOUNT');
    if (monaco?.languages?.typescript) {
      monaco.languages.typescript.typescriptDefaults.setDiagnosticsOptions({
        noSemanticValidation: true,
        noSyntaxValidation: false,
      });
      monaco.languages.typescript.javascriptDefaults.setDiagnosticsOptions({
        noSemanticValidation: true,
        noSyntaxValidation: false,
      });
    }
  };

  const applyHighlight = (editor: any, monaco: any, range?: HighlightRange | null) => {
    if (!editor || !monaco) return;
    const model = editor.getModel();
    if (!model) return;

    if (!range || range.startLine <= 0) {
      // Xoá bôi đen và viền highlight khi chấp nhận (Accept)
      decorationsRef.current = editor.deltaDecorations(decorationsRef.current, []);
      const pos = editor.getPosition();
      if (pos) {
        editor.setSelection({
          startLineNumber: pos.lineNumber,
          startColumn: pos.column,
          endLineNumber: pos.lineNumber,
          endColumn: pos.column,
        });
      }
      return;
    }

    const maxLine = model.getLineCount();
    const startL = Math.max(1, Math.min(range.startLine, maxLine));
    const endL = Math.max(startL, Math.min(range.endLine, maxLine));
    const maxCol = model.getLineMaxColumn(endL);

    // 1. Cuộn đến vị trí đoạn code ở chính giữa màn hình editor
    editor.revealRangeInCenter({
      startLineNumber: startL,
      startColumn: 1,
      endLineNumber: endL,
      endColumn: maxCol,
    });

    // 2. Bôi đen đoạn code (Selection hiển thị khớp chính xác 100% Ảnh 2 của người dùng)
    editor.setSelection({
      startLineNumber: startL,
      startColumn: 1,
      endLineNumber: endL,
      endColumn: maxCol,
    });

    // 3. Đánh dấu viền màu và background highlight cho đoạn code
    decorationsRef.current = editor.deltaDecorations(decorationsRef.current, [
      {
        range: new monaco.Range(startL, 1, endL, maxCol),
        options: {
          isWholeLine: true,
          className: 'monaco-code-change-highlight',
          inlineClassName: 'monaco-code-change-inline',
          overviewRuler: {
            color: '#38bdf8',
            position: monaco.editor.OverviewRulerLane.Full,
          },
        },
      },
    ]);
  };

  const syncMonacoTheme = React.useCallback((monaco: any) => {
    if (!monaco?.editor) return;
    const styles = getComputedStyle(document.documentElement);
    const normalizeHex = (raw: string, fallback: string) => {
      const val = (raw || '').trim();
      if (/^#[0-9a-fA-F]{6}$/.test(val)) return val;
      if (/^#[0-9a-fA-F]{3}$/.test(val)) {
        return '#' + val[1] + val[1] + val[2] + val[2] + val[3] + val[3];
      }
      return fallback;
    };
    const isLight = typeof document !== 'undefined' && document.documentElement?.getAttribute?.('data-theme') === 'light';
    const bg = normalizeHex(styles.getPropertyValue('--ttg-bg-base') || styles.getPropertyValue('--ag-bg-base'), isLight ? '#ffffff' : '#151517');
    const surface = normalizeHex(styles.getPropertyValue('--ttg-bg-sidebar') || styles.getPropertyValue('--ag-bg-surface'), isLight ? '#f9fafb' : '#1b1b1c');
    const border = normalizeHex(styles.getPropertyValue('--ttg-border-default') || styles.getPropertyValue('--ag-border'), isLight ? '#e1e5ee' : '#2c2c2e');
    try {
      monaco.editor.defineTheme('ttg-theme', {
        base: isLight ? 'vs' : 'vs-dark',
        inherit: true,
        rules: [],
        colors: {
          'editor.background': bg,
          'editorGutter.background': bg,
          'editor.lineHighlightBackground': surface,
          'editorWidget.background': surface,
          'editorWidget.border': border,
          'minimap.background': bg,
        },
      });
      monaco.editor.setTheme('ttg-theme');
    } catch {}
  }, []);

  const handleMount = (editor: any, monaco: any) => {
    clearTimeout(startupDeadline.current);
    editorDiagnostic('MONACO_READY', { characters: editor.getModel()?.getValueLength?.() });
    editorRef.current = editor;
    monacoRef.current = monaco;
    syncMonacoTheme(monaco);
    focusSubscriptions.current.forEach(s => s.dispose());
    focusSubscriptions.current = [editor.onDidFocusEditorText(() => onEditorFocus?.()), editor.onDidBlurEditorText(() => { editor.updateOptions({readOnly:true}); onEditorBlur?.(); })];
    focusSubscriptions.current.push(editor.addAction({ id: 'ttgide.analyzeImpact', label: 'Analyze Impact', contextMenuGroupId: 'navigation', contextMenuOrder: 2, run: () => analyzeImpact('auto') }));
    try {
      const currentUri = monaco.Uri.file(filePath).toString();
      const models = monaco.editor.getModels();
      models.forEach((m: any) => {
        if (m.uri.toString() !== currentUri) {
          m.dispose();
        }
      });
    } catch {}

    if (highlightRange) {
      applyHighlight(editor, monaco, highlightRange);
    }
  };

  React.useEffect(() => {
    const onThemeUpdate = () => {
      if (monacoRef.current) syncMonacoTheme(monacoRef.current);
    };
    window.addEventListener('ttgide_theme_updated', onThemeUpdate);
    return () => window.removeEventListener('ttgide_theme_updated', onThemeUpdate);
  }, [syncMonacoTheme]);

  React.useEffect(() => {
    const changedTarget = appliedNavigation.current?.path !== filePath || appliedNavigation.current?.range !== highlightRange;
    const typed = localEdit.current?.path === filePath && localEdit.current?.value === content;
    appliedNavigation.current = { path: filePath, range: highlightRange };
    localEdit.current = null;
    if (typed && !changedTarget) return;
    if (editorRef.current && monacoRef.current) {
      applyHighlight(editorRef.current, monacoRef.current, highlightRange);
    }
  }, [highlightRange, filePath, content]);

  return (
    <div style={{ flex: 1, height: '100%', position: 'relative', background: 'var(--ag-bg-base)' }}>
      <style>{`
        .monaco-code-change-highlight {
          background: rgba(14, 165, 233, 0.22) !important;
          border-left: 3px solid var(--ag-blue, #38bdf8) !important;
        }
        .monaco-code-change-inline {
          background: rgba(56, 189, 248, 0.18) !important;
        }
      `}</style>
      {startupError ? <p role="alert">Editor initialization failed: {startupError}</p> : !resourcesReady ? <p role="status">Loading local editor resources…</p> : <MonacoBoundary onFailure={message => { clearTimeout(startupDeadline.current); setStartupError(message); editorDiagnostic('MONACO_FAILED', { error: message }); }}><Editor
        height="100%"
        theme="ttg-theme"
        path={filePath}
        language={getLanguage(filePath)}
        value={content}
        beforeMount={handleBeforeMount}
        onMount={handleMount}
        loading={<span role="status">Initializing local editor…</span>}
        onChange={(val) => { if (!readOnly && (val || '') !== content) { localEdit.current = { path: filePath, value: val || '' }; onChange(val || ''); } }}
        options={{
          readOnly: !!readOnly,
          minimap: { enabled: false },
          fontSize: 13,
          fontFamily: "'Fira Code', Consolas, Monaco, monospace",
          fontLigatures: true,
          smoothScrolling: true,
          scrollBeyondLastLine: false,
          automaticLayout: true,
          lineNumbers: 'on',
          renderWhitespace: 'selection',
          padding: { top: 12, bottom: 12 },
        }}
      /></MonacoBoundary>}
    </div>
  );
};
