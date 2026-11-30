// ============================================================================
// TỆP: frontend/src/components/modes/MultiAIMode.tsx
// MỤC ĐÍCH: Không gian Đa mô hình (so sánh song song nhiều model AI trong sandbox độc lập).
//           Đã sửa hoàn toàn BUG-UI-03 (100% semantic light/dark/system tokens) và
//           BUG-UI-04 (xóa banner Research Lab thừa, đồng bộ tiêu đề & điều hướng).
// ============================================================================

import React, { useState, useEffect, useRef } from 'react';
import {
  Play,
  Square,
  Plus,
  RotateCcw,
  Copy,
  Check,
  Trash2,
  Split,
  ChevronDown,
  ChevronRight,
  FileCode,
  FileText,
  Clock,
  Sparkles,
  X,
} from 'lucide-react';
import { MultiAIConfig } from '../../types';
import { WailsService } from '../../services/wailsBridge';
import { MarkdownMessage } from '../agent/MarkdownMessage';
import { ModelSelector } from '../agent/ModelSelector';
import { VI } from '../../services/i18n';
import './MultiAIMode.css';

interface MultiAIModeProps {
  workspace?: string;
  activeFile?: string;
  onApplyToEditor?: (content: string) => void;
  onOpenSettings?: () => void;
  onClose?: () => void;
}

interface ArenaColumn {
  id: string;
  name: string;
  model: string;
  status: 'idle' | 'running' | 'completed' | 'failed';
  output?: string;
  thinking?: string;
  error?: string;
  durationMs?: number;
  tokensEstimated?: number;
  arenaSessionId?: string;
  arenaSelectionId?: string;
  filesEdited?: string[];
  filesDeleted?: string[];
}

const DEFAULT_MODELS = [
  'deepseek-v4.1-flash-free',
  'glm-5.3-flash-free',
  'gemini-2.5-flash-free',
  'nemotron-3.5-lightning-free',
  'big-pickle',
  'beam-free',
  'longcat-2.5-preview-free',
  'mimo-v2.6-flash-free',
  'minimax-m3.1-flash-free',
];

export const MultiAIMode: React.FC<MultiAIModeProps> = ({
  activeFile,
  onApplyToEditor,
  onClose,
  onOpenSettings,
}) => {
  const [sharedPrompt, setSharedPrompt] = useState('');
  const [includeActiveFile, setIncludeActiveFile] = useState(true);
  const [isRunning, setIsRunning] = useState(false);
  const [activeModelConfigs, setActiveModelConfigs] = useState<MultiAIConfig[]>([]);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [notification, setNotification] = useState<string | null>(null);
  const [expandedThinking, setExpandedThinking] = useState<Record<string, boolean>>({});
  const [isNarrow, setIsNarrow] = useState<boolean>(() => (typeof window !== 'undefined' ? window.innerWidth < 960 : false));
  const [activeTabId, setActiveTabId] = useState<string>('arena-col-1');

  const [columns, setColumns] = useState<ArenaColumn[]>([
    { id: 'arena-col-1', name: 'Mô hình A', model: 'deepseek-v4.1-flash-free', status: 'idle' },
    { id: 'arena-col-2', name: 'Mô hình B', model: 'glm-5.3-flash-free', status: 'idle' },
  ]);

  const [columnWidths, setColumnWidths] = useState<number[]>([50, 50]);
  const containerRef = useRef<HTMLDivElement>(null);
  const isDraggingRef = useRef<number | null>(null);
  const dragStartXRef = useRef<number>(0);
  const startWidthsRef = useRef<number[]>([]);
  const activeRunRef = useRef<string | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    const onResize = () => setIsNarrow(window.innerWidth < 960);
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, []);

  useEffect(() => {
    if (!columns.some((c) => c.id === activeTabId) && columns.length > 0) {
      setActiveTabId(columns[0].id);
    }
  }, [columns, activeTabId]);

  useEffect(() => {
    const loadModels = async () => {
      try {
        const m = await WailsService.getAIModels();
        if (m && m.length > 0) {
          setActiveModelConfigs(m);
        } else {
          const avail = await WailsService.fetchAvailableModels();
          setActiveModelConfigs(
            avail.map((id) => ({
              id,
              name: id,
              baseUrl: 'http://127.0.0.1:5050/v1',
              apiKey: 'free',
              model: id,
            }))
          );
        }
      } catch (e) {
        console.error('Lỗi khi nạp danh sách mô hình:', e);
      }
    };
    loadModels();
  }, []);

  const extractThinking = (text: string) => {
    const match = text.match(/<think>([\s\S]*?)<\/think>/i);
    if (match) {
      const thinking = match[1].trim();
      const clean = text.replace(/<think>[\s\S]*?<\/think>/i, '').trim();
      return { thinking, clean };
    }
    return { thinking: '', clean: text };
  };

  useEffect(
    () =>
      WailsService.onAgentEvent((evt: any) => {
        const sessionId = evt?.sessionId || evt?.sessionID;
        if (evt?.type === 'multi_ai:model_completed' && sessionId === activeRunRef.current) {
          const result = evt.payload;
          const index = Number(String(result?.selectionId || '').split('#').pop());
          if (Number.isInteger(index) && index >= 0 && index < columns.length) {
            const raw = result.plan?.answer || result.answer || '';
            const { thinking, clean } = extractThinking(raw);
            setColumns((prev) =>
              prev.map((col, columnIndex) =>
                columnIndex === index
                  ? {
                      ...col,
                      status: result.status === 'success' ? 'completed' : 'failed',
                      output: clean,
                      thinking,
                      error: result.error,
                      durationMs: result.durationMs,
                      tokensEstimated: Math.round(raw.length / 3.8),
                      arenaSessionId: sessionId,
                      arenaSelectionId: result.selectionId,
                      filesEdited: result.filesEdited,
                      filesDeleted: result.filesDeleted,
                    }
                  : col
              )
            );
          }
          return;
        }
        if (!sessionId?.includes('_model_')) return;
        const payload = evt?.payload?.event?.payload || evt?.payload || {};
        const modelName = evt?.payload?.modelId || 'Mô hình đối chiếu';
        if (evt.type === 'approval_required' && payload.requestId) {
          const approved = window.confirm(
            `${modelName} yêu cầu phê duyệt công cụ ${payload.toolName || 'tool'}:\n${JSON.stringify(
              payload.arguments || {},
              null,
              2
            )}\n\n${payload.reason || ''}`
          );
          void WailsService.resolveToolApproval(payload.requestId, approved);
        } else if (evt.type === 'ask_question' && payload.question) {
          const answer = window.prompt(`${modelName}: ${payload.question}`, payload.options?.join(', ') || '');
          if (answer !== null) WailsService.answerMultiAIQuestion(sessionId, answer);
          else WailsService.answerMultiAIQuestion(sessionId, 'Tiếp tục với lựa chọn mặc định an toàn nhất.');
        }
      }),
    [columns.length]
  );

  const showToast = (msg: string) => {
    setNotification(msg);
    setTimeout(() => setNotification(null), 3000);
  };

  const resolveModelConfig = (modelId: string, name: string): MultiAIConfig =>
    activeModelConfigs.find((item) => item.id === modelId || item.model === modelId) || {
      id: modelId,
      name,
      baseUrl: 'http://127.0.0.1:5050/v1',
      apiKey: 'free',
      model: modelId,
    };

  const handleAddColumn = () => {
    if (columns.length >= 4) {
      showToast(VI.multiAi.maxModelsToast);
      return;
    }
    const nextIdx = columns.length;
    const letter = String.fromCharCode(65 + nextIdx);
    const fallbackModel = DEFAULT_MODELS[nextIdx % DEFAULT_MODELS.length];
    const newCol: ArenaColumn = {
      id: `arena-col-${Date.now()}`,
      name: `Mô hình ${letter}`,
      model: fallbackModel,
      status: 'idle',
    };
    const nextCols = [...columns, newCol];
    setColumns(nextCols);
    setColumnWidths(nextCols.map(() => 100 / nextCols.length));
    setActiveTabId(newCol.id);
  };

  const handleRemoveColumn = (id: string) => {
    if (columns.length <= 1) {
      showToast(VI.multiAi.minModelsToast);
      return;
    }
    const nextCols = columns.filter((c) => c.id !== id);
    setColumns(nextCols);
    setColumnWidths(nextCols.map(() => 100 / nextCols.length));
  };

  const handleModelChange = (colId: string, model: string) => {
    setColumns((prev) => prev.map((c) => (c.id === colId ? { ...c, model } : c)));
  };

  const handleClearAll = () => {
    setColumns((prev) =>
      prev.map((c) => ({
        ...c,
        status: 'idle',
        output: undefined,
        thinking: undefined,
        error: undefined,
        durationMs: undefined,
        tokensEstimated: undefined,
        arenaSessionId: undefined,
        arenaSelectionId: undefined,
        filesEdited: undefined,
        filesDeleted: undefined,
      }))
    );
    showToast('Đã làm sạch toàn bộ kết quả đối chiếu.');
  };

  const handleCopyOutput = (text: string, id: string) => {
    navigator.clipboard.writeText(text);
    setCopiedId(id);
    setTimeout(() => setCopiedId(null), 2000);
  };

  const handleMouseDown = (splitterIndex: number, e: React.MouseEvent) => {
    e.preventDefault();
    isDraggingRef.current = splitterIndex;
    dragStartXRef.current = e.clientX;
    startWidthsRef.current = [...columnWidths];
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';

    const handleMouseMove = (moveEvent: MouseEvent) => {
      if (isDraggingRef.current === null || !containerRef.current) return;
      const containerWidth = containerRef.current.clientWidth;
      if (containerWidth <= 0) return;

      const deltaPercent = ((moveEvent.clientX - dragStartXRef.current) / containerWidth) * 100;
      const idx = isDraggingRef.current;
      const prevWidths = startWidthsRef.current;
      const minPercent = 18;

      let newWidthA = prevWidths[idx] + deltaPercent;
      let newWidthB = prevWidths[idx + 1] - deltaPercent;

      if (newWidthA < minPercent) {
        newWidthA = minPercent;
        newWidthB = prevWidths[idx] + prevWidths[idx + 1] - minPercent;
      } else if (newWidthB < minPercent) {
        newWidthB = minPercent;
        newWidthA = prevWidths[idx] + prevWidths[idx + 1] - minPercent;
      }

      setColumnWidths((prev) => {
        const next = [...prev];
        next[idx] = newWidthA;
        next[idx + 1] = newWidthB;
        return next;
      });
    };

    const handleMouseUp = () => {
      isDraggingRef.current = null;
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
      window.removeEventListener('mousemove', handleMouseMove);
      window.removeEventListener('mouseup', handleMouseUp);
    };

    window.addEventListener('mousemove', handleMouseMove);
    window.addEventListener('mouseup', handleMouseUp);
  };

  const handleDoubleClickSplitter = (idx: number) => {
    setColumnWidths((prev) => {
      const next = [...prev];
      const sum = next[idx] + next[idx + 1];
      next[idx] = sum / 2;
      next[idx + 1] = sum / 2;
      return next;
    });
  };

  const handleRunSingle = async (colId: string) => {
    if (!sharedPrompt.trim()) {
      showToast('Vui lòng nhập câu hỏi chung trước khi chạy.');
      textareaRef.current?.focus();
      return;
    }
    const col = columns.find((item) => item.id === colId);
    if (!col || isRunning) return;
    const cfg = resolveModelConfig(col.model, col.name);
    const runId = `arena_${Date.now()}_${col.id}`;
    activeRunRef.current = runId;
    const startedAt = Date.now();
    setColumns((prev) =>
      prev.map((item) =>
        item.id === colId
          ? { ...item, status: 'running', output: undefined, thinking: undefined, error: undefined, filesEdited: undefined, filesDeleted: undefined }
          : item
      )
    );
    try {
      await WailsService.startMultiAIRun(runId);
      let prompt = sharedPrompt.trim();
      if (includeActiveFile && activeFile) {
        try {
          const content = await WailsService.readFile(activeFile);
          const fileName = activeFile.replace(/\\/g, '/').split('/').pop() || activeFile;
          prompt += `\n\n[Active file: ${fileName}]\n${content.slice(0, 30000)}`;
        } catch {}
      }
      const arena = await WailsService.triggerMultiAIArena(runId, prompt, '', [cfg]);
      const result = arena.results?.[0];
      if (!result) throw new Error('Mô hình không trả về kết quả từ sandbox.');
      const raw = result.plan?.answer || result.answer || '';
      const { thinking, clean } = extractThinking(raw);
      setColumns((prev) =>
        prev.map((item) =>
          item.id === colId
            ? {
                ...item,
                status: result.status === 'success' ? 'completed' : 'failed',
                output: clean,
                thinking,
                error: result.error,
                durationMs: result.durationMs || Date.now() - startedAt,
                tokensEstimated: Math.round(raw.length / 3.8),
                arenaSessionId: runId,
                arenaSelectionId: result.selectionId,
                filesEdited: result.filesEdited,
                filesDeleted: result.filesDeleted,
              }
            : item
        )
      );
    } catch (err: any) {
      setColumns((prev) =>
        prev.map((item) =>
          item.id === colId
            ? { ...item, status: 'failed', error: err?.message || String(err), durationMs: Date.now() - startedAt }
            : item
        )
      );
    } finally {
      await WailsService.endMultiAIRun(runId).catch(() => {});
      if (activeRunRef.current === runId) activeRunRef.current = null;
    }
  };

  const handleRunAll = async () => {
    if (isRunning) {
      const runId = activeRunRef.current;
      activeRunRef.current = null;
      if (runId) await WailsService.cancelMultiAIRun(runId);
      setIsRunning(false);
      setColumns((prev) => prev.map((item) => (item.status === 'running' ? { ...item, status: 'idle' } : item)));
      showToast('Đã gửi yêu cầu dừng toàn bộ tiến trình đối chiếu.');
      return;
    }
    if (!sharedPrompt.trim()) {
      showToast('Vui lòng nhập câu hỏi chung trước khi chạy đối chiếu.');
      textareaRef.current?.focus();
      return;
    }
    const runId = `arena_${Date.now()}`;
    activeRunRef.current = runId;
    setIsRunning(true);
    const models = columns.map((col) => resolveModelConfig(col.model, col.name));
    setColumns((prev) =>
      prev.map((item) => ({
        ...item,
        status: 'running',
        output: undefined,
        thinking: undefined,
        error: undefined,
        durationMs: undefined,
        tokensEstimated: undefined,
        filesEdited: undefined,
        filesDeleted: undefined,
      }))
    );
    try {
      await WailsService.startMultiAIRun(runId);
      let prompt = sharedPrompt.trim();
      if (includeActiveFile && activeFile) {
        try {
          const content = await WailsService.readFile(activeFile);
          const fileName = activeFile.replace(/\\/g, '/').split('/').pop() || activeFile;
          prompt += `\n\n[Active file: ${fileName}]\n${content.slice(0, 30000)}`;
        } catch {}
      }
      const arena = await WailsService.triggerMultiAIArena(runId, prompt, '', models);
      if (activeRunRef.current !== runId) return;
      setColumns((prev) =>
        prev.map((col, index) => {
          const result = arena.results?.[index];
          if (!result) return { ...col, status: 'failed', error: 'Không nhận được phản hồi cho mô hình này.' };
          const raw = result.plan?.answer || result.answer || '';
          const { thinking, clean } = extractThinking(raw);
          return {
            ...col,
            status: result.status === 'success' ? 'completed' : 'failed',
            output: clean,
            thinking,
            error: result.error,
            durationMs: result.durationMs,
            tokensEstimated: Math.round(raw.length / 3.8),
            arenaSessionId: runId,
            arenaSelectionId: result.selectionId,
            filesEdited: result.filesEdited,
            filesDeleted: result.filesDeleted,
          };
        })
      );
      showToast('Hoàn tất đối chiếu đa mô hình trong sandbox riêng biệt.');
    } catch (err: any) {
      if (activeRunRef.current === runId) showToast(err?.message || 'Đối chiếu đa mô hình thất bại.');
    } finally {
      await WailsService.endMultiAIRun(runId).catch(() => {});
      if (activeRunRef.current === runId) {
        activeRunRef.current = null;
        setIsRunning(false);
      }
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') {
      e.preventDefault();
      handleRunAll();
    }
  };

  const visibleColumns = isNarrow ? columns.filter((c) => c.id === activeTabId) : columns;
  const allColumnsEmpty = columns.every((c) => c.status === 'idle' && !c.output && !c.error && !c.thinking);

  return (
    <div className="ttg-multiai" data-testid="multi-ai-root">
      {notification && (
        <div className="ttg-multiai-toast ttg-animate-popover" role="status">
          {notification}
        </div>
      )}

      {/* 1. Unified Multi-AI Workspace Header (Synchronized with Sidebar Nav — BUG-UI-04) */}
      <header className="ttg-multiai-header" data-testid="multi-ai-header">
        <div className="ttg-multiai-title-group">
          <Split size={16} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
          <h1>{VI.multiAi.title}</h1>
          <span className="ttg-badge">{columns.length} mô hình</span>
        </div>

        <div className="ttg-multiai-header-actions">
          <button type="button" className="ttg-btn ttg-btn-ghost" onClick={handleClearAll} title="Làm sạch toàn bộ phản hồi">
            <RotateCcw size={13} />
            <span>{VI.actions.clear}</span>
          </button>
          <button
            type="button"
            className="ttg-btn"
            onClick={handleAddColumn}
            disabled={columns.length >= 4}
            title={columns.length >= 4 ? VI.multiAi.maxModelsToast : VI.multiAi.addModel}
          >
            <Plus size={13} />
            <span>{VI.multiAi.addModel}</span>
          </button>
          {onClose && (
            <button type="button" className="ttg-btn ttg-btn-ghost" onClick={onClose} title={VI.actions.close}>
              <X size={13} />
              <span>{VI.actions.close}</span>
            </button>
          )}
        </div>
      </header>

      {/* Narrow viewport tab switcher */}
      {isNarrow && columns.length > 1 && (
        <div className="ttg-multiai-tabs" role="tablist" aria-label="Chọn mô hình đang xem">
          {columns.map((col) => (
            <button
              key={col.id}
              type="button"
              role="tab"
              aria-selected={col.id === activeTabId}
              className="ttg-multiai-tab"
              onClick={() => setActiveTabId(col.id)}
            >
              <span>{col.name}</span>
              <span className="ttg-badge">{col.model.split('/').pop()}</span>
            </button>
          ))}
        </div>
      )}

      {/* 2. Unified Empty State OR Side-by-side Resizable Comparison Columns (V3 Section 9) */}
      {allColumnsEmpty ? (
        <div className="ttg-multiai-columns" style={{ flexDirection: 'column' }} data-testid="multi-ai-unified-empty">
          {/* Compact Model Selector Strip */}
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, padding: '10px 20px', borderBottom: '1px solid var(--ttg-border-subtle)', background: 'var(--ttg-bg-sidebar)', flexWrap: 'wrap' }}>
            {columns.map((col) => (
              <div key={col.id} style={{ display: 'inline-flex', alignItems: 'center', gap: 6, padding: '3px 8px', borderRadius: 8, border: '1px solid var(--ttg-border-default)', background: 'var(--ttg-bg-base)' }}>
                <span style={{ fontSize: 11, fontWeight: 600, color: 'var(--ttg-text-muted)' }}>{col.name}</span>
                <ModelSelector
                  selectedModelId={col.model}
                  onSelectModel={(newModelId) => handleModelChange(col.id, newModelId)}
                  direction="down"
                  onOpenSettings={onOpenSettings}
                />
                {columns.length > 1 && (
                  <button
                    type="button"
                    className="ttg-sidebar-icon-btn"
                    style={{ width: 20, height: 20 }}
                    onClick={() => handleRemoveColumn(col.id)}
                    title={VI.multiAi.removeColumn}
                    aria-label={VI.multiAi.removeColumn}
                  >
                    <X size={12} />
                  </button>
                )}
              </div>
            ))}
          </div>

          <div className="ttg-multiai-empty" style={{ maxWidth: 420 }}>
            <Split size={24} strokeWidth={1.5} style={{ color: 'var(--ttg-accent)' }} />
            <strong style={{ fontSize: 15 }}>So sánh song song {columns.length} mô hình</strong>
            <p>
              Nhập một câu hỏi chung bên dưới để chạy đồng thời trên các mô hình đã chọn trong sandbox độc lập, đối chiếu kết quả, thời gian phản hồi và thay đổi mã nguồn.
            </p>
          </div>
        </div>
      ) : (
      <div ref={containerRef} className="ttg-multiai-columns">
        {visibleColumns.map((col, idx) => {
          const widthPercent = isNarrow ? 100 : columnWidths[idx] ?? 100 / visibleColumns.length;
          const isLast = idx === visibleColumns.length - 1;

          return (
            <React.Fragment key={col.id}>
              <section className="ttg-multiai-col" style={{ width: `${widthPercent}%` }} aria-label={col.name}>
                <div className="ttg-multiai-col-head">
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0, flex: 1 }}>
                    <span className="ttg-badge">{col.name}</span>
                    <ModelSelector
                      selectedModelId={col.model}
                      onSelectModel={(newModelId) => handleModelChange(col.id, newModelId)}
                      direction="down"
                      onOpenSettings={onOpenSettings}
                    />
                  </div>

                  <div style={{ display: 'flex', alignItems: 'center', gap: 2, flexShrink: 0 }}>
                    {col.output && (
                      <>
                        <button
                          type="button"
                          className="ttg-sidebar-icon-btn"
                          onClick={() => handleCopyOutput(col.output!, col.id)}
                          title={copiedId === col.id ? VI.actions.copied : VI.actions.copy}
                        >
                          {copiedId === col.id ? <Check size={13} style={{ color: 'var(--ttg-success)' }} /> : <Copy size={13} />}
                        </button>
                        {onApplyToEditor && (
                          <button
                            type="button"
                            className="ttg-sidebar-icon-btn"
                            onClick={() => {
                              onApplyToEditor(col.output!);
                              showToast(`Đã áp dụng kết quả từ ${col.name} vào trình soạn thảo.`);
                            }}
                            title={VI.multiAi.applyToEditor}
                          >
                            <FileCode size={13} />
                          </button>
                        )}
                      </>
                    )}

                    {!isRunning &&
                      col.arenaSessionId &&
                      (col.filesEdited?.length || 0) + (col.filesDeleted?.length || 0) > 0 &&
                      col.status === 'completed' && (
                        <button
                          type="button"
                          className="ttg-sidebar-icon-btn"
                          style={{ color: 'var(--ttg-accent)' }}
                          onClick={async () => {
                            try {
                              await WailsService.selectMultiAISolution(col.arenaSessionId!, col.arenaSelectionId || col.model);
                              showToast(`Đã áp dụng thay đổi từ sandbox của ${col.name}.`);
                            } catch (err: any) {
                              showToast(err?.message || 'Không thể áp dụng thay đổi từ sandbox.');
                            }
                          }}
                          title={VI.multiAi.applySandbox}
                        >
                          <Check size={13} />
                        </button>
                      )}

                    <button
                      type="button"
                      className="ttg-sidebar-icon-btn"
                      onClick={() => handleRunSingle(col.id)}
                      disabled={col.status === 'running'}
                      title={VI.multiAi.rerunSingle}
                    >
                      <RotateCcw size={13} />
                    </button>

                    {columns.length > 1 && (
                      <button
                        type="button"
                        className="ttg-sidebar-icon-btn"
                        onClick={() => handleRemoveColumn(col.id)}
                        title={VI.multiAi.removeColumn}
                      >
                        <Trash2 size={13} />
                      </button>
                    )}
                  </div>
                </div>

                <div className="ttg-multiai-col-meta">
                  <div style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                    {col.status === 'idle' && <span>{VI.status.idle}</span>}
                    {col.status === 'running' && (
                      <span style={{ color: 'var(--ttg-accent)', display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                        <span className="ttg-status-dot" style={{ background: 'var(--ttg-accent)' }} />
                        {VI.status.running}
                      </span>
                    )}
                    {col.status === 'completed' && (
                      <span style={{ color: 'var(--ttg-success)', display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                        <span className="ttg-status-dot" style={{ background: 'var(--ttg-success)' }} />
                        {VI.status.completed}
                      </span>
                    )}
                    {col.status === 'failed' && <span style={{ color: 'var(--ttg-danger)' }}>{VI.status.failed}</span>}
                  </div>

                  {col.durationMs !== undefined && (
                    <div style={{ display: 'inline-flex', alignItems: 'center', gap: 8 }}>
                      <span style={{ display: 'inline-flex', alignItems: 'center', gap: 3 }}>
                        <Clock size={11} /> {(col.durationMs / 1000).toFixed(1)}s
                      </span>
                      {col.tokensEstimated !== undefined && <span>~{col.tokensEstimated} token</span>}
                    </div>
                  )}
                </div>

                <div className="ttg-multiai-col-body">
                  {col.status === 'idle' && !col.output && !col.error && (
                    <div className="ttg-multiai-empty">
                      <Split size={22} strokeWidth={1.5} />
                      <strong>{VI.multiAi.emptyColumnTitle}</strong>
                      <p>{VI.multiAi.emptyColumnHint}</p>
                    </div>
                  )}

                  {col.status === 'running' && !col.output && (
                    <div className="ttg-multiai-empty">
                      <div className="ttg-spinner" />
                      <span>Đang tạo phản hồi từ {col.model}…</span>
                    </div>
                  )}

                  {col.error && (
                    <div className="ttg-multiai-error" role="alert">
                      <strong>Lỗi thực thi:</strong>
                      <div style={{ marginTop: 4 }}>{col.error}</div>
                    </div>
                  )}

                  {col.thinking && (
                    <div className="ttg-multiai-thinking">
                      <button
                        type="button"
                        className="ttg-multiai-thinking-toggle"
                        onClick={() => setExpandedThinking((prev) => ({ ...prev, [col.id]: !prev[col.id] }))}
                      >
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                          <Sparkles size={12} style={{ color: 'var(--ttg-accent)' }} />
                          <span>
                            {VI.multiAi.thinkingLabel} ({((col.durationMs || 1000) / 1000).toFixed(1)}s)
                          </span>
                        </span>
                        {expandedThinking[col.id] ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      </button>
                      {expandedThinking[col.id] && (
                        <div className="ttg-multiai-thinking-body">
                          <MarkdownMessage content={col.thinking} plain={true} />
                        </div>
                      )}
                    </div>
                  )}

                  {col.output && (
                    <div style={{ fontSize: 13.5, lineHeight: 1.6 }}>
                      <MarkdownMessage content={col.output} />
                    </div>
                  )}
                </div>
              </section>

              {!isNarrow && !isLast && (
                <div
                  className="ttg-multiai-splitter"
                  onMouseDown={(e) => handleMouseDown(idx, e)}
                  onDoubleClick={() => handleDoubleClickSplitter(idx)}
                  title="Kéo để chỉnh độ rộng cột (Nhấp đúp để chia đều)"
                >
                  <div className="ttg-multiai-splitter-line" />
                </div>
              )}
            </React.Fragment>
          );
        })}
      </div>
      )}

      {/* 3. Shared Prompt Composer Dock */}
      <div className="ttg-multiai-composer-wrap">
        <div className="ttg-multiai-composer">
          <div className="ttg-multiai-composer-top">
            <div style={{ display: 'inline-flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <span style={{ fontWeight: 600, color: 'var(--ttg-text-secondary)' }}>{VI.multiAi.sharedPromptLabel}</span>
              {activeFile && (
                <label className="ttg-badge" style={{ cursor: 'pointer', gap: 5 }}>
                  <input
                    type="checkbox"
                    checked={includeActiveFile}
                    onChange={(e) => setIncludeActiveFile(e.target.checked)}
                    style={{ margin: 0, width: 12, height: 12 }}
                  />
                  <FileText size={11} />
                  <span>@{activeFile.split(/[/\\]/).pop() || activeFile}</span>
                </label>
              )}
            </div>
            <span>Ctrl+Enter để chạy</span>
          </div>

          <textarea
            ref={textareaRef}
            className="ttg-multiai-textarea"
            value={sharedPrompt}
            onChange={(e) => setSharedPrompt(e.target.value)}
            onKeyDown={handleKeyDown}
            placeholder={VI.multiAi.sharedPromptPlaceholder}
          />

          <div className="ttg-multiai-composer-bottom">
            <span>
              {VI.multiAi.runningCount} <strong>{columns.length}</strong> mô hình
            </span>
            <button
              type="button"
              className={`ttg-btn ${isRunning ? 'ttg-btn-danger' : 'ttg-btn-primary'}`}
              onClick={handleRunAll}
            >
              {isRunning ? (
                <>
                  <Square size={12} fill="currentColor" />
                  <span>{VI.actions.stop}</span>
                </>
              ) : (
                <>
                  <Play size={12} fill="currentColor" />
                  <span>{VI.multiAi.runAll}</span>
                </>
              )}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};
