// ============================================================================
// TỆP: frontend/src/components/agent/MultiModelArenaCard.tsx
// MỤC ĐÍCH: Thẻ giao diện hiển thị kết quả so sánh đồng thời từ nhiều model AI trong chế độ Multi-AI Arena.
// LIÊN KẾT: Nhận dữ liệu đa luồng từ App.tsx và render các cột phản hồi của từng model kèm chỉ số thời gian, token.
// ============================================================================

import React, { useState, useRef, useEffect } from 'react';
import {
  Check,
  Copy,
  Clock,
  ChevronDown,
  ChevronRight,
  AlertTriangle,
  Maximize2,
  Minimize2,
  X,
  FileText,
  Terminal,
  FileCode,
  Globe,
  Play,
  CheckCircle2,
  ExternalLink,
  Loader2,
} from 'lucide-react';
import { MarkdownMessage } from './MarkdownMessage';
import { ModelSelector } from './ModelSelector';
import { TrajectoryStream, WorkingIndicator } from './TrajectoryStream';
import { WailsService } from '../../services/wailsBridge';
import { ToolCall, Plan, TrajectoryItem } from '../../types';
import { QuestionCard, PendingQuestionData } from './QuestionCard';

// [ArenaModelItem] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho arena Model AI item | Liên kết: frontend/src/components/agent/MultiModelArenaCard.tsx.
export interface ArenaModelItem {
  id: string;
  name: string;
  model: string;
  arenaSessionId?: string;
  selectionId?: string;
  filesEdited?: string[];
  filesDeleted?: string[];
  progress?: string;
  status: 'idle' | 'running' | 'completed' | 'failed';
  output?: string;
  thinking?: string;
  error?: string;
  durationMs?: number;
  tokensEstimated?: number;
  messages?: { role: 'user' | 'assistant'; content: string; thinking?: string }[];
  toolCalls?: ToolCall[];
  trajectory?: TrajectoryItem[];
  liveOutput?: string;
  currentTurn?: number;
  pendingQuestion?: PendingQuestionData & { sessionId: string };
  answeredQuestions?: { question: string; answer: string; options?: string[]; timestamp?: number }[];
  plan?: Plan | null;
}

// [MultiModelArenaCardProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho multi Model AI arena card props | Liên kết: frontend/src/components/agent/MultiModelArenaCard.tsx.
interface MultiModelArenaCardProps {
  models: ArenaModelItem[];
  selectedModelId?: string;
  focusedColId?: string;
  focusedColIds?: string[];
  onSelectFocusCol?: (colId: string, modelName: string, output?: string) => void;
  onToggleCol?: (colId: string, modelName: string) => void;
  onToggleAll?: () => void;
  onRemoveCol?: (colId: string) => void;
  onSelectResponse: (modelId: string, output: string, thinking?: string) => void;
  onModelChange?: (modelIndex: number, newModelId: string) => void;
  onOpenSettings?: () => void;
  onOpenFile?: (path: string) => void;
  arenaMessageId?: string;
  onAnswerQuestion?: (arenaMessageId: string, modelId: string, questionSessionId: string, answer: string) => void;
}

// Trích xuất lệnh terminal từ toolCalls hoặc markdown text
// [extractModelCommands] Tác dụng: Component/Hàm giao diện xử lý extract Model AI commands | Liên kết: frontend/src/components/agent/MultiModelArenaCard.tsx.
const extractModelCommands = (item: ArenaModelItem): string[] => {
  const commands: string[] = [];
  if (item.toolCalls) {
    item.toolCalls.forEach((t) => {
      if (t.name === 'run_command' || t.name === 'execute_command' || t.name === 'cmd') {
        const cmd = t.arguments?.CommandLine || t.arguments?.command || t.arguments?.cmd;
        if (cmd && typeof cmd === 'string' && !commands.includes(cmd)) {
          commands.push(cmd);
        }
      }
    });
  }

  const allTexts: string[] = [];
  if (item.output) allTexts.push(item.output);
  if (item.messages) {
    item.messages.forEach((m) => {
      if (m.content) allTexts.push(m.content);
    });
  }

  const combined = allTexts.join('\n');
  const blockRegex = /```(?:bash|sh|cmd|powershell|shell|zsh)?\s*\n([\s\S]*?)```/gi;
  let match: RegExpExecArray | null;
  while ((match = blockRegex.exec(combined)) !== null) {
    const lines = match[1].split('\n');
    for (const line of lines) {
      const trimmed = line.trim();
      if (!trimmed || trimmed.startsWith('#')) continue;
      const clean = trimmed.replace(/^[$>]\s*/, '');
      if (clean && !commands.includes(clean)) {
        commands.push(clean);
      }
    }
  }

  const cliRegex = /(?:^|\n)\s*(?:[$>]\s*)?(npm\s+[^\n]+|pnpm\s+[^\n]+|yarn\s+[^\n]+|npx\s+[^\n]+|go\s+[^\n]+|git\s+[^\n]+|python\s+[^\n]+|pip\s+[^\n]+|cargo\s+[^\n]+|docker\s+[^\n]+)/gi;
  while ((match = cliRegex.exec(combined)) !== null) {
    const cmd = match[1].trim();
    if (cmd && !commands.includes(cmd)) {
      commands.push(cmd);
    }
  }

  return commands;
};

// Trích xuất mã nguồn / tệp chỉnh sửa từ output
// [extractModelCodeSnippets] Tác dụng: Component/Hàm giao diện xử lý extract Model AI code snippets | Liên kết: frontend/src/components/agent/MultiModelArenaCard.tsx.
const extractModelCodeSnippets = (item: ArenaModelItem): { lang: string; code: string; filename?: string }[] => {
  const snippets: { lang: string; code: string; filename?: string }[] = [];
  const allTexts: string[] = [];
  if (item.output) allTexts.push(item.output);
  if (item.messages) {
    item.messages.forEach((m) => {
      if (m.content) allTexts.push(m.content);
    });
  }

  const combined = allTexts.join('\n');
  const codeRegex = /```([a-zA-Z0-9_\-+]*)\s*\n([\s\S]*?)```/gi;
  let match: RegExpExecArray | null;
  while ((match = codeRegex.exec(combined)) !== null) {
    const lang = (match[1] || 'code').toLowerCase();
    if (['bash', 'sh', 'cmd', 'powershell', 'shell', 'zsh'].includes(lang)) continue;
    const code = match[2].trim();
    if (!code) continue;

    let filename: string | undefined = undefined;
    const firstLine = code.split('\n')[0] || '';
    const fileMatch = firstLine.match(/(?:\/\/|#|<!--|\/\*)\s*(?:file:?\s*)?([a-zA-Z0-9_\-./\\]+\.[a-zA-Z0-9]+)/i);
    if (fileMatch) {
      filename = fileMatch[1];
    }

    snippets.push({ lang, code, filename });
  }
  return snippets;
};

// Trích xuất các bước kế hoạch
// [extractModelPlan] Tác dụng: Component/Hàm giao diện xử lý extract Model AI kế hoạch thực thi (Plan) | Liên kết: frontend/src/components/agent/MultiModelArenaCard.tsx.
const extractModelPlan = (item: ArenaModelItem): string[] => {
  if (item.plan?.steps && item.plan.steps.length > 0) {
    return item.plan.steps.map((s) => s.description || s.title || String(s));
  }

  const allTexts: string[] = [];
  if (item.output) allTexts.push(item.output);
  if (item.messages) {
    item.messages.forEach((m) => {
      if (m.content) allTexts.push(m.content);
    });
  }

  const combined = allTexts.join('\n');
  const steps: string[] = [];
  const stepRegex = /(?:^|\n)\s*(?:\d+\.|\-\s*\[\s*\])\s*([^\n]+)/gi;
  let match: RegExpExecArray | null;
  while ((match = stepRegex.exec(combined)) !== null) {
    const s = match[1].trim();
    if (s && s.length > 4 && !steps.includes(s)) {
      steps.push(s);
    }
  }
  return steps.slice(0, 10);
};

// Trích xuất liên kết web
// [extractModelWebLinks] Tác dụng: Component/Hàm giao diện xử lý extract Model AI web links | Liên kết: frontend/src/components/agent/MultiModelArenaCard.tsx.
const extractModelWebLinks = (item: ArenaModelItem): string[] => {
  const links: string[] = [];
  const allTexts: string[] = [];
  if (item.output) allTexts.push(item.output);
  if (item.messages) {
    item.messages.forEach((m) => {
      if (m.content) allTexts.push(m.content);
    });
  }

  const combined = allTexts.join('\n');
  const urlRegex = /https?:\/\/[^\s)\]>"']+/gi;
  let match: RegExpExecArray | null;
  while ((match = urlRegex.exec(combined)) !== null) {
    const url = match[0].trim();
    if (url && !links.includes(url)) {
      links.push(url);
    }
  }
  return links;
};

export const MultiModelArenaCard: React.FC<MultiModelArenaCardProps> = ({
  models,
  selectedModelId,
  focusedColId,
  focusedColIds,
  onSelectFocusCol,
  onToggleCol,
  onToggleAll,
  onRemoveCol,
  onSelectResponse,
  onModelChange,
  onOpenSettings,
  onOpenFile,
  arenaMessageId,
  onAnswerQuestion,
}) => {
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [maximizedColId, setMaximizedColId] = useState<string | null>(null);
  const [colWidths, setColWidths] = useState<number[]>([]);
  const [colActiveViews, setColActiveViews] = useState<Record<string, 'none' | 'plan' | 'cmd' | 'code' | 'web'>>({});
  const [cmdRunningMap, setCmdRunningMap] = useState<Record<string, boolean>>({});
  const [cmdOutputMap, setCmdOutputMap] = useState<Record<string, string>>({});
  const containerRef = useRef<HTMLDivElement>(null);
  const draggingDividerRef = useRef<{ index: number; startX: number; startWidths: number[] } | null>(null);

  // Xử lý danh sách các cột được chọn (hỗ trợ cả focusedColIds mảng và focusedColId đơn lẻ)
  const activeFocusedIds: string[] =
    focusedColIds !== undefined
      ? focusedColIds
      : focusedColId
      ? focusedColId === 'all'
        ? models.map((m) => m.id)
        : [focusedColId]
      : [];

  const isAllFocused = models.length > 0 && models.every((m) => activeFocusedIds.includes(m.id));
  const arenaStillRunning = models.some((model) => model.status === 'running');
  const colBodyRefs = useRef<Record<string, HTMLDivElement | null>>({});

  useEffect(() => {
    if (models.length > 0) {
      const equalWidth = 100 / models.length;
      setColWidths(models.map(() => equalWidth));
    }
  }, [models.length]);

  // Luôn tự động cuộn xuống dưới cùng của cột khi nhận tin nhắn mới hoặc kết quả stream
  useEffect(() => {
    models.forEach((col) => {
      const el = colBodyRefs.current[col.id];
      if (el) {
        el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' });
      }
    });
  }, [models]);

  const handleCopy = (text: string, id: string) => {
    navigator.clipboard.writeText(text);
    setCopiedId(id);
    setTimeout(() => setCopiedId(null), 2000);
  };

  const toggleColView = (colId: string, view: 'plan' | 'cmd' | 'code' | 'web') => {
    setColActiveViews((prev) => ({
      ...prev,
      [colId]: prev[colId] === view ? 'none' : view,
    }));
  };

  const handleRunColCmd = async (colId: string, cmd: string) => {
    const key = `${colId}_${cmd}`;
    setCmdRunningMap((prev) => ({ ...prev, [key]: true }));
    try {
      const out = await WailsService.runCommand(cmd);
      setCmdOutputMap((prev) => ({
        ...prev,
        [key]: out || '(Lệnh hoàn tất thành công không có output)',
      }));
    } catch (err: any) {
      setCmdOutputMap((prev) => ({
        ...prev,
        [key]: `Lỗi: ${err?.message || err}`,
      }));
    } finally {
      setCmdRunningMap((prev) => ({ ...prev, [key]: false }));
    }
  };

  const handleToggleCol = (colId: string, modelName: string, output?: string) => {
    if (selectedModelId) return;
    if (onToggleCol) {
      onToggleCol(colId, modelName);
    } else if (onSelectFocusCol) {
      if (activeFocusedIds.includes(colId)) {
        onSelectFocusCol('', '');
      } else {
        onSelectFocusCol(colId, modelName, output);
      }
    }
  };

  const handleToggleAll = () => {
    if (selectedModelId) return;
    if (onToggleAll) {
      onToggleAll();
    } else if (onSelectFocusCol) {
      if (isAllFocused) {
        onSelectFocusCol('', '');
      } else {
        onSelectFocusCol('all', 'Tất cả model');
      }
    }
  };

  // Kéo thanh dọc để thay đổi kích thước cột - Giữ tổng đúng 100%, không bao giờ tràn
  const handleDividerMouseDown = (index: number, e: React.MouseEvent) => {
    e.preventDefault();
    draggingDividerRef.current = {
      index,
      startX: e.clientX,
      startWidths: [...colWidths],
    };

    const handleMouseMove = (ev: MouseEvent) => {
      if (!draggingDividerRef.current || !containerRef.current) return;
      const { index: colIdx, startX, startWidths } = draggingDividerRef.current;
      const containerWidth = containerRef.current.clientWidth;
      if (containerWidth <= 0) return;

      const deltaX = ev.clientX - startX;
      const deltaPercent = (deltaX / containerWidth) * 100;

      const minPercent = 15;
      const curLeft = startWidths[colIdx] || 100 / models.length;
      const curRight = startWidths[colIdx + 1] || 100 / models.length;

      const maxDeltaRight = Math.max(0, curRight - minPercent);
      const maxDeltaLeft = Math.max(0, curLeft - minPercent);
      const clampedDelta = Math.max(-maxDeltaLeft, Math.min(maxDeltaRight, deltaPercent));

      setColWidths((prev) => {
        const next = [...prev];
        next[colIdx] = curLeft + clampedDelta;
        next[colIdx + 1] = curRight - clampedDelta;
        return next;
      });
    };

    const handleMouseUp = () => {
      draggingDividerRef.current = null;
      document.removeEventListener('mousemove', handleMouseMove);
      document.removeEventListener('mouseup', handleMouseUp);
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
    };

    document.addEventListener('mousemove', handleMouseMove);
    document.addEventListener('mouseup', handleMouseUp);
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
  };

  const visibleModels = maximizedColId
    ? models.filter((m) => m.id === maximizedColId)
    : models;

  const miniToolBtnStyle = (isActive: boolean, hasData: boolean): React.CSSProperties => ({
    position: 'relative',
    display: 'inline-flex',
    alignItems: 'center',
    gap: '4px',
    padding: '2px 7px',
    borderRadius: '6px',
    fontSize: '11px',
    fontWeight: isActive ? 600 : 500,
    background: isActive ? 'rgba(56, 189, 248, 0.2)' : 'rgba(255, 255, 255, 0.04)',
    border: isActive ? '1px solid #38bdf8' : '1px solid rgba(255, 255, 255, 0.08)',
    color: isActive ? '#38bdf8' : hasData ? '#e2e8f0' : '#71717a',
    cursor: 'pointer',
    transition: 'all 0.15s ease',
  });

  const blueDotStyle: React.CSSProperties = {
    width: '5px',
    height: '5px',
    borderRadius: '50%',
    background: '#38bdf8',
    boxShadow: '0 0 6px #38bdf8',
  };

  return (
    <div
      style={{
        width: '100%',
        background: '#18181b',
        border: '1px solid #27272a',
        borderRadius: '12px',
        overflow: 'hidden',
        marginTop: '8px',
        marginBottom: '8px',
        display: 'flex',
        flexDirection: 'column',
        boxShadow: '0 8px 24px rgba(0, 0, 0, 0.35)',
      }}
    >
      {/* Header bar of Arena Card */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          padding: '8px 14px',
          background: '#141416',
          borderBottom: '1px solid #27272a',
          fontSize: '12px',
          color: '#a1a1aa',
          flexWrap: 'wrap',
          gap: '8px',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: '8px', flexWrap: 'wrap' }}>
          <span style={{ fontWeight: 600, color: '#f4f4f5' }}>Multi-Model Arena</span>
          <span style={{ fontSize: '11px', color: '#71717a' }}>
            ({models.length} model đối chiếu)
          </span>

          {/* Nút Chọn cả (Bấm 1 lần chọn tất cả, bấm lần 2 bỏ chọn cả) */}
          {!selectedModelId && (onToggleAll || onSelectFocusCol) && (
            <button
              type="button"
              onClick={handleToggleAll}
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: '4px',
                background: isAllFocused ? 'rgba(56, 189, 248, 0.2)' : 'rgba(255, 255, 255, 0.05)',
                border: isAllFocused ? '1px solid #38bdf8' : '1px solid #3f3f46',
                borderRadius: '9999px',
                padding: '2px 10px',
                color: isAllFocused ? '#38bdf8' : '#d4d4d8',
                fontSize: '11px',
                fontWeight: isAllFocused ? 600 : 500,
                cursor: 'pointer',
                transition: 'all 0.15s ease',
              }}
              className="hover:text-white hover:border-zinc-400"
              title={isAllFocused ? 'Bấm lần 2 để bỏ chọn tất cả' : 'Bấm 1 lần để chọn chat tiếp với tất cả model'}
            >
              <span>{isAllFocused ? `✓ Đang chọn cả (${models.length} model)` : `Chọn cả (${models.length} model)`}</span>
            </button>
          )}

          {maximizedColId && (
            <button
              type="button"
              onClick={() => setMaximizedColId(null)}
              style={{
                fontSize: '11px',
                color: '#38bdf8',
                background: 'rgba(56, 189, 248, 0.12)',
                border: '1px solid rgba(56, 189, 248, 0.3)',
                padding: '2px 8px',
                borderRadius: '4px',
                cursor: 'pointer',
                display: 'inline-flex',
                alignItems: 'center',
                gap: '4px',
              }}
              title="Nhấn để thoát chế độ phóng to, xem tất cả cột"
            >
              <Minimize2 size={11} />
              <span>Đang phóng to • Thu nhỏ lại</span>
            </button>
          )}
        </div>

        <div style={{ fontSize: '11px', color: '#71717a' }}>
          Chọn câu trả lời phù hợp nhất để áp dụng vào đoạn chat
        </div>
      </div>

      {/* Columns Container */}
      <div
        ref={containerRef}
        style={{
          display: 'flex',
          width: '100%',
          minWidth: 0,
          overflowX: 'hidden',
          background: '#27272a',
        }}
      >
        {visibleModels.map((item, vIdx) => {
          const originalIdx = models.findIndex((m) => m.id === item.id);
          const isSelected = selectedModelId === item.id;
          const isRunning = item.status === 'running';
          const isFailed = item.status === 'failed';
          const isColFocused = activeFocusedIds.includes(item.id);
          const currentColView = colActiveViews[item.id] || 'none';

          // Trích xuất công cụ của riêng model này
          const cmdList = extractModelCommands(item);
          const codeSnippets = extractModelCodeSnippets(item);
          const planSteps = extractModelPlan(item);
          const webLinks = extractModelWebLinks(item);

          const hasCmd = cmdList.length > 0;
          const hasCode = codeSnippets.length > 0;
          const hasPlan = planSteps.length > 0 || Boolean(item.plan);
          const hasWeb = webLinks.length > 0;

          const colWidthStyle = maximizedColId
            ? { flex: '1 1 100%', width: '100%', maxWidth: '100%' }
            : {
                flex: `0 0 ${colWidths[originalIdx] || 100 / models.length}%`,
                width: `${colWidths[originalIdx] || 100 / models.length}%`,
                maxWidth: `${colWidths[originalIdx] || 100 / models.length}%`,
                minWidth: 0,
                boxSizing: 'border-box' as const,
              };

          return (
            <React.Fragment key={item.id}>
              <div
                style={{
                  ...colWidthStyle,
                  background: isSelected
                    ? 'rgba(56, 189, 248, 0.05)'
                    : isColFocused
                    ? 'rgba(56, 189, 248, 0.04)'
                    : '#141416',
                  border: isSelected
                    ? '1.5px solid #38bdf8'
                    : isColFocused
                    ? '1.5px solid rgba(56, 189, 248, 0.7)'
                    : '1px solid transparent',
                  display: 'flex',
                  flexDirection: 'column',
                  minHeight: '260px',
                  transition: 'all 0.15s ease',
                  overflow: 'hidden',
                  boxSizing: 'border-box',
                }}
              >
                {/* Column Model Header */}
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    padding: '8px 10px',
                    background: isSelected ? 'rgba(56, 189, 248, 0.06)' : '#18181b',
                    borderBottom: '1px solid #27272a',
                    gap: '6px',
                    minWidth: 0,
                  }}
                >
                  <div style={{ flex: 1, minWidth: 0 }}>
                    {selectedModelId ? (
                      <div
                        style={{
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: '5px',
                          background: isSelected ? 'rgba(56, 189, 248, 0.12)' : 'rgba(255, 255, 255, 0.05)',
                          border: isSelected ? '1px solid #38bdf8' : '1px solid #2e2e34',
                          borderRadius: '9999px',
                          padding: '3px 10px',
                          color: isSelected ? '#38bdf8' : '#d4d4d8',
                          fontSize: '11.5px',
                          fontWeight: 500,
                          maxWidth: '100%',
                        }}
                        title={item.model}
                      >
                        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                          {item.model}
                        </span>
                      </div>
                    ) : (
                      <ModelSelector
                        selectedModelId={item.model}
                        onSelectModel={(newModelId) => onModelChange?.(originalIdx, newModelId)}
                        direction="down"
                        onOpenSettings={onOpenSettings}
                        compact={models.length >= 3 && !maximizedColId}
                      />
                    )}
                  </div>

                  {/* Actions: Duration, Maximize, Close X */}
                  <div style={{ display: 'flex', alignItems: 'center', gap: '4px', flexShrink: 0 }}>
                    {item.durationMs && (
                      <span
                        style={{
                          fontSize: '10.5px',
                          color: '#71717a',
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: '3px',
                          marginRight: '2px',
                        }}
                      >
                        <Clock size={10} />
                        <span>{(item.durationMs / 1000).toFixed(1)}s</span>
                      </span>
                    )}

                    {/* Phóng to / thu nhỏ riêng cột */}
                    <button
                      type="button"
                      onClick={() => setMaximizedColId(maximizedColId === item.id ? null : item.id)}
                      style={{
                        background: 'transparent',
                        border: 'none',
                        color: maximizedColId === item.id ? '#38bdf8' : '#71717a',
                        cursor: 'pointer',
                        padding: '2px 4px',
                        display: 'flex',
                        alignItems: 'center',
                        borderRadius: '4px',
                      }}
                      className="hover:text-white hover:bg-zinc-800"
                      title={maximizedColId === item.id ? 'Thu nhỏ lại (Xem tất cả)' : 'Phóng to câu trả lời này'}
                    >
                      {maximizedColId === item.id ? <Minimize2 size={13} /> : <Maximize2 size={13} />}
                    </button>

                    {/* Nút X tắt / xóa đoạn chat cột này khỏi khung đối chiếu */}
                    {onRemoveCol && (
                      <button
                        type="button"
                        disabled={arenaStillRunning}
                        onClick={(e) => {
                          e.stopPropagation();
                          onRemoveCol(item.id);
                        }}
                        style={{
                          background: 'transparent',
                          border: 'none',
                          color: '#71717a',
                          cursor: 'pointer',
                          padding: '2px 4px',
                          display: 'flex',
                          alignItems: 'center',
                          borderRadius: '4px',
                          transition: 'all 0.15s ease',
                        }}
                        className="hover:text-red-400 hover:bg-zinc-800"
                        title="Đóng / Xóa cột này khỏi khung đối chiếu"
                      >
                        <X size={13} />
                      </button>
                    )}
                  </div>
                </div>

                {/* Sub-header: 4 công cụ (Plan, CMD, Code, Web) hiển thị trực tiếp trên khung của từng AI */}
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    padding: '4px 10px',
                    background: '#161619',
                    borderBottom: '1px solid #222226',
                    gap: '4px',
                    overflowX: 'auto',
                  }}
                >
                  <div style={{ display: 'flex', alignItems: 'center', gap: '4px' }}>
                    {/* Tool 1: Plan */}
                    <button
                      type="button"
                        disabled={arenaStillRunning}
                      onClick={(e) => {
                        e.stopPropagation();
                        toggleColView(item.id, 'plan');
                      }}
                      style={miniToolBtnStyle(currentColView === 'plan', hasPlan)}
                      title={hasPlan ? `Kế hoạch (${planSteps.length} bước)` : 'Kế hoạch (Plan)'}
                    >
                      <FileText size={11} />
                      <span>Plan</span>
                      {hasPlan && <span style={blueDotStyle} />}
                    </button>

                    {/* Tool 2: CMD */}
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        toggleColView(item.id, 'cmd');
                      }}
                      style={miniToolBtnStyle(currentColView === 'cmd', hasCmd)}
                      title={hasCmd ? `Lệnh terminal (${cmdList.length} lệnh)` : 'Terminal / CMD'}
                    >
                      <Terminal size={11} />
                      <span>CMD</span>
                      {hasCmd && <span style={blueDotStyle} />}
                    </button>

                    {/* Tool 3: Code */}
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        toggleColView(item.id, 'code');
                      }}
                      style={miniToolBtnStyle(currentColView === 'code', hasCode)}
                      title={hasCode ? `Mã nguồn (${codeSnippets.length} đoạn code)` : 'Code & Tệp'}
                    >
                      <FileCode size={11} />
                      <span>Code</span>
                      {hasCode && <span style={blueDotStyle} />}
                    </button>

                    {/* Tool 4: Web */}
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        toggleColView(item.id, 'web');
                      }}
                      style={miniToolBtnStyle(currentColView === 'web', hasWeb)}
                      title={hasWeb ? `Liên kết web (${webLinks.length} URL)` : 'Web / Browser'}
                    >
                      <Globe size={11} />
                      <span>Web</span>
                      {hasWeb && <span style={blueDotStyle} />}
                    </button>
                  </div>
                </div>

                {/* In-Frame Tool View Drawer (nằm ngay trên khung của AI đó) */}
                {currentColView !== 'none' && (
                  <div
                    style={{
                      background: '#121214',
                      borderBottom: '1px solid #27272a',
                      padding: '10px 12px',
                      fontSize: '12px',
                      maxHeight: '260px',
                      overflowY: 'auto',
                      display: 'flex',
                      flexDirection: 'column',
                      gap: '8px',
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', borderBottom: '1px solid #1f1f23', paddingBottom: '6px' }}>
                      <span style={{ fontWeight: 600, color: '#38bdf8', display: 'flex', alignItems: 'center', gap: '5px' }}>
                        {currentColView === 'plan' && <FileText size={12} />}
                        {currentColView === 'cmd' && <Terminal size={12} />}
                        {currentColView === 'code' && <FileCode size={12} />}
                        {currentColView === 'web' && <Globe size={12} />}
                        <span>
                          {currentColView === 'plan' && `Kế hoạch (${planSteps.length})`}
                          {currentColView === 'cmd' && `Lệnh Terminal (${cmdList.length})`}
                          {currentColView === 'code' && `Mã nguồn / Tệp (${codeSnippets.length})`}
                          {currentColView === 'web' && `Liên kết Web (${webLinks.length})`}
                        </span>
                      </span>
                      <button
                        type="button"
                        onClick={() => toggleColView(item.id, currentColView)}
                        style={{
                          background: 'none',
                          border: 'none',
                          color: '#71717a',
                          cursor: 'pointer',
                          padding: '0 4px',
                          fontSize: '13px',
                        }}
                        className="hover:text-white"
                        title="Đóng xem công cụ này"
                      >
                        ×
                      </button>
                    </div>

                    {/* View: Plan */}
                    {currentColView === 'plan' && (
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                        {planSteps.length > 0 ? (
                          planSteps.map((step, sIdx) => (
                            <div
                              key={sIdx}
                              style={{
                                display: 'flex',
                                alignItems: 'flex-start',
                                gap: '8px',
                                background: '#18181b',
                                border: '1px solid #27272a',
                                borderRadius: '6px',
                                padding: '6px 8px',
                                color: '#e4e4e7',
                                fontSize: '11.5px',
                              }}
                            >
                              <CheckCircle2 size={13} style={{ color: '#38bdf8', marginTop: '1px', flexShrink: 0 }} />
                              <span style={{ lineHeight: 1.4 }}>{step}</span>
                            </div>
                          ))
                        ) : (
                          <div style={{ color: '#71717a', fontStyle: 'italic', fontSize: '11.5px' }}>
                            Mô hình chưa đề xuất các bước kế hoạch rõ ràng trong câu trả lời.
                          </div>
                        )}
                      </div>
                    )}

                    {/* View: CMD */}
                    {currentColView === 'cmd' && (
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
                        {cmdList.length > 0 ? (
                          cmdList.map((cmd, cIdx) => {
                            const runKey = `${item.id}_${cmd}`;
                            const isRunningCmd = cmdRunningMap[runKey];
                            const cmdOutput = cmdOutputMap[runKey];

                            return (
                              <div
                                key={cIdx}
                                style={{
                                  background: '#18181b',
                                  border: '1px solid #27272a',
                                  borderRadius: '6px',
                                  padding: '8px',
                                  display: 'flex',
                                  flexDirection: 'column',
                                  gap: '6px',
                                }}
                              >
                                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '6px' }}>
                                  <code style={{ color: '#38bdf8', fontFamily: 'monospace', fontSize: '11px', wordBreak: 'break-all' }}>
                                    $ {cmd}
                                  </code>
                                  <div style={{ display: 'flex', alignItems: 'center', gap: '4px', flexShrink: 0 }}>
                                    <button
                                      type="button"
                                      onClick={() => handleCopy(cmd, `${item.id}_cmd_${cIdx}`)}
                                      style={{
                                        background: 'rgba(255, 255, 255, 0.05)',
                                        border: '1px solid #3f3f46',
                                        borderRadius: '4px',
                                        color: copiedId === `${item.id}_cmd_${cIdx}` ? '#38bdf8' : '#a1a1aa',
                                        padding: '2px 6px',
                                        fontSize: '10.5px',
                                        cursor: 'pointer',
                                      }}
                                      className="hover:text-white"
                                      title="Sao chép lệnh"
                                    >
                                      {copiedId === `${item.id}_cmd_${cIdx}` ? 'Đã chép' : 'Chép'}
                                    </button>
                                    <button
                                      type="button"
                                      onClick={() => handleRunColCmd(item.id, cmd)}
                                      disabled={isRunningCmd}
                                      style={{
                                        background: 'rgba(56, 189, 248, 0.15)',
                                        border: '1px solid #38bdf8',
                                        borderRadius: '4px',
                                        color: '#38bdf8',
                                        padding: '2px 8px',
                                        fontSize: '10.5px',
                                        fontWeight: 600,
                                        cursor: isRunningCmd ? 'not-allowed' : 'pointer',
                                        display: 'inline-flex',
                                        alignItems: 'center',
                                        gap: '3px',
                                      }}
                                      className="hover:bg-sky-500 hover:text-white"
                                      title="Chạy lệnh này trực tiếp trong terminal"
                                    >
                                      {isRunningCmd ? <Loader2 size={10} className="animate-spin" /> : <Play size={10} />}
                                      <span>{isRunningCmd ? 'Đang chạy' : 'Chạy lệnh'}</span>
                                    </button>
                                  </div>
                                </div>

                                {cmdOutput && (
                                  <div
                                    style={{
                                      background: '#09090b',
                                      border: '1px solid #27272a',
                                      borderRadius: '4px',
                                      padding: '6px 8px',
                                      fontSize: '10.5px',
                                      fontFamily: 'monospace',
                                      color: '#a1a1aa',
                                      maxHeight: '90px',
                                      overflowY: 'auto',
                                      whiteSpace: 'pre-wrap',
                                    }}
                                  >
                                    {cmdOutput}
                                  </div>
                                )}
                              </div>
                            );
                          })
                        ) : (
                          <div style={{ color: '#71717a', fontStyle: 'italic', fontSize: '11.5px' }}>
                            Không tìm thấy lệnh shell/terminal trong nội dung của model này.
                          </div>
                        )}
                      </div>
                    )}

                    {/* View: Code */}
                    {currentColView === 'code' && (
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
                        {codeSnippets.length > 0 ? (
                          codeSnippets.map((snip, snIdx) => (
                            <div
                              key={snIdx}
                              style={{
                                background: '#18181b',
                                border: '1px solid #27272a',
                                borderRadius: '6px',
                                padding: '8px',
                                display: 'flex',
                                flexDirection: 'column',
                                gap: '6px',
                              }}
                            >
                              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                                <span style={{ fontSize: '11px', color: '#38bdf8', fontFamily: 'monospace' }}>
                                  {snip.filename || `Snippet (${snip.lang})`}
                                </span>
                                <div style={{ display: 'flex', alignItems: 'center', gap: '4px' }}>
                                  {snip.filename && onOpenFile && (
                                    <button
                                      type="button"
                                      onClick={() => onOpenFile(snip.filename!)}
                                      style={{
                                        background: 'rgba(255, 255, 255, 0.05)',
                                        border: '1px solid #3f3f46',
                                        borderRadius: '4px',
                                        color: '#a1a1aa',
                                        padding: '2px 6px',
                                        fontSize: '10.5px',
                                        cursor: 'pointer',
                                      }}
                                      className="hover:text-white"
                                    >
                                      Mở file
                                    </button>
                                  )}
                                  <button
                                    type="button"
                                    onClick={() => handleCopy(snip.code, `${item.id}_snip_${snIdx}`)}
                                    style={{
                                      background: 'rgba(255, 255, 255, 0.05)',
                                      border: '1px solid #3f3f46',
                                      borderRadius: '4px',
                                      color: copiedId === `${item.id}_snip_${snIdx}` ? '#38bdf8' : '#a1a1aa',
                                      padding: '2px 6px',
                                      fontSize: '10.5px',
                                      cursor: 'pointer',
                                    }}
                                    className="hover:text-white"
                                  >
                                    {copiedId === `${item.id}_snip_${snIdx}` ? 'Đã chép' : 'Chép'}
                                  </button>
                                </div>
                              </div>
                              <pre
                                style={{
                                  background: '#09090b',
                                  padding: '6px 8px',
                                  borderRadius: '4px',
                                  fontSize: '10.5px',
                                  fontFamily: 'monospace',
                                  color: '#e4e4e7',
                                  maxHeight: '100px',
                                  overflowY: 'auto',
                                  margin: 0,
                                }}
                              >
                                <code>{snip.code}</code>
                              </pre>
                            </div>
                          ))
                        ) : (
                          <div style={{ color: '#71717a', fontStyle: 'italic', fontSize: '11.5px' }}>
                            Không tìm thấy đoạn mã nguồn nào trong câu trả lời này.
                          </div>
                        )}
                      </div>
                    )}

                    {/* View: Web */}
                    {currentColView === 'web' && (
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                        {webLinks.length > 0 ? (
                          webLinks.map((url, uIdx) => (
                            <div
                              key={uIdx}
                              style={{
                                display: 'flex',
                                alignItems: 'center',
                                justifyContent: 'space-between',
                                background: '#18181b',
                                border: '1px solid #27272a',
                                borderRadius: '6px',
                                padding: '6px 8px',
                                gap: '8px',
                              }}
                            >
                              <a
                                href={url}
                                target="_blank"
                                rel="noreferrer"
                                style={{
                                  color: '#38bdf8',
                                  textDecoration: 'none',
                                  fontSize: '11px',
                                  overflow: 'hidden',
                                  textOverflow: 'ellipsis',
                                  whiteSpace: 'nowrap',
                                  display: 'inline-flex',
                                  alignItems: 'center',
                                  gap: '4px',
                                }}
                                className="hover:underline"
                              >
                                <ExternalLink size={11} />
                                <span>{url}</span>
                              </a>
                              <button
                                type="button"
                                onClick={() => handleCopy(url, `${item.id}_web_${uIdx}`)}
                                style={{
                                  background: 'rgba(255, 255, 255, 0.05)',
                                  border: '1px solid #3f3f46',
                                  borderRadius: '4px',
                                  color: copiedId === `${item.id}_web_${uIdx}` ? '#38bdf8' : '#a1a1aa',
                                  padding: '2px 6px',
                                  fontSize: '10.5px',
                                  cursor: 'pointer',
                                  flexShrink: 0,
                                }}
                                className="hover:text-white"
                              >
                                {copiedId === `${item.id}_web_${uIdx}` ? 'Đã chép' : 'Chép'}
                              </button>
                            </div>
                          ))
                        ) : (
                          <div style={{ color: '#71717a', fontStyle: 'italic', fontSize: '11.5px' }}>
                            Không có liên kết web hoặc truy vấn trình duyệt nào.
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                )}

                {/* Column Body */}
                <div
                  ref={(el) => {
                    colBodyRefs.current[item.id] = el;
                  }}
                  onClick={() => handleToggleCol(item.id, item.model, item.output)}
                  style={{
                    flex: 1,
                    padding: '12px',
                    overflowY: 'auto',
                    maxHeight: maximizedColId ? '70vh' : '520px',
                    display: 'flex',
                    flexDirection: 'column',
                    gap: '8px',
                    cursor: !selectedModelId ? 'pointer' : 'default',
                  }}
                >
                  {/* Error Banner */}
                  {isFailed && (
                    <div
                      style={{
                        padding: '10px 12px',
                        borderRadius: '8px',
                        background: 'rgba(239, 68, 68, 0.1)',
                        border: '1px solid rgba(239, 68, 68, 0.3)',
                        color: '#f87171',
                        fontSize: '12px',
                        display: 'flex',
                        alignItems: 'flex-start',
                        gap: '8px',
                      }}
                    >
                      <AlertTriangle size={14} style={{ marginTop: '2px', flexShrink: 0 }} />
                      <div style={{ wordBreak: 'break-word' }}>
                        {item.error || 'Mô hình gặp lỗi khi tạo phản hồi.'}
                      </div>
                    </div>
                  )}

                  {/* Follow-up conversation turns (nếu có các lượt hỏi tiếp riêng trong cột này) */}
                  {(() => {
                    const followUpMessages = (item.messages || []).filter((turn, idx) => {
                      if (idx === 0 && turn.role === 'user' && (item.messages?.length || 0) <= 2) {
                        return false;
                      }
                      if (
                        turn.role === 'user' &&
                        (item.answeredQuestions?.some((aq) => aq.answer === turn.content) ||
                          (item.toolCalls || []).some(
                            (tc) => tc.name === 'ask_question' && (tc.result === turn.content || tc.arguments?.answer === turn.content)
                          ))
                      ) {
                        return false;
                      }
                      return true;
                    });

                    if (followUpMessages.length === 0) return null;

                    return (
                      <div style={{ display: 'flex', flexDirection: 'column', gap: '8px', marginBottom: '6px' }}>
                        {followUpMessages.map((turn, tIdx) => (
                          <div key={tIdx} style={{ display: 'flex', flexDirection: 'column', gap: '4px' }}>
                            {turn.role === 'user' ? (
                              <div
                                style={{
                                  alignSelf: 'flex-end',
                                  background: 'rgba(56, 189, 248, 0.15)',
                                  border: '1px solid rgba(56, 189, 248, 0.35)',
                                  borderRadius: '12px 12px 2px 12px',
                                  padding: '6px 12px',
                                  fontSize: '12px',
                                  color: '#e0f2fe',
                                  maxWidth: '88%',
                                  wordBreak: 'break-word',
                                }}
                              >
                                {turn.content}
                              </div>
                            ) : (
                              <div style={{ alignSelf: 'flex-start', width: '100%', fontSize: '12.5px', lineHeight: '1.6', color: '#f4f4f5' }}>
                                {turn.thinking && (
                                  <div
                                    style={{
                                      border: '1px solid #27272a',
                                      borderRadius: '8px',
                                      background: '#18181b',
                                      overflow: 'hidden',
                                      marginBottom: '6px',
                                    }}
                                    onClick={(e) => e.stopPropagation()}
                                  >
                                    <div
                                      style={{
                                        padding: '6px 10px',
                                        fontSize: '11px',
                                        color: '#71717a',
                                        fontFamily: 'monospace',
                                        whiteSpace: 'pre-wrap',
                                        maxHeight: '120px',
                                        overflowY: 'auto',
                                        background: '#121214',
                                      }}
                                    >
                                      {turn.thinking}
                                    </div>
                                  </div>
                                )}
                                <MarkdownMessage content={turn.content} onOpenFile={onOpenFile} />
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    );
                  })()}

                  {/* 1. Trajectory Stream & Tool Execution Cards (CHRONOLOGICALLY FIRST - đúng chuẩn Antigravity) */}
                  {((item.trajectory?.length || 0) > 0 || (item.toolCalls?.length || 0) > 0) && (
                    <div onClick={(e) => e.stopPropagation()}>
                      <TrajectoryStream
                        trajectory={item.trajectory}
                        toolCalls={item.toolCalls}
                        isLive={isRunning}
                        hideWorkingIndicator
                        onOpenFile={onOpenFile}
                      />
                    </div>
                  )}

                  {/* 2. Interactive Pending Question Card (khi AI đang chờ người dùng lựa chọn) */}
                  {item.pendingQuestion && (
                    <div onClick={(e) => e.stopPropagation()}>
                      <QuestionCard
                        questionData={{ ...item.pendingQuestion, modelName: item.model }}
                        onSelectOption={(answer) => {
                          if (arenaMessageId) onAnswerQuestion?.(arenaMessageId, item.id, item.pendingQuestion!.sessionId, answer);
                        }}
                        onDismiss={() => {
                          if (arenaMessageId) onAnswerQuestion?.(arenaMessageId, item.id, item.pendingQuestion!.sessionId, 'Skip this question and continue with the safest reasonable default.');
                        }}
                      />
                    </div>
                  )}

                  {/* 3. Output Text (CHRONOLOGICALLY AFTER TOOLS/TRAJECTORY - không bị lộn ngược lên trên) */}
                  {item.output ? (
                    <div style={{ fontSize: '12.5px', lineHeight: '1.6', color: '#f4f4f5' }}>
                      <MarkdownMessage content={item.output} onOpenFile={onOpenFile} />
                    </div>
                  ) : item.liveOutput ? (
                    <div style={{ fontSize: '12.5px', lineHeight: '1.6', color: '#f4f4f5' }}>
                      <MarkdownMessage content={item.liveOutput} onOpenFile={onOpenFile} />
                    </div>
                  ) : !isRunning && !isFailed && (!item.messages || item.messages.length === 0) ? (
                    <div style={{ color: '#52525b', fontSize: '12px', fontStyle: 'italic', padding: '12px 0' }}>
                      Chờ gửi câu hỏi...
                    </div>
                  ) : null}

                  {/* 4. Working Indicator luôn nằm ở dưới cùng của cột khi model đang xử lý */}
                  {isRunning && (
                    <div style={{ padding: '6px 2px', display: 'flex', flexDirection: 'column', gap: '4px' }}>
                      <WorkingIndicator />
                      {item.progress && (
                        <div style={{ color: '#a1a1aa', fontSize: '11px', whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                          {item.progress}
                        </div>
                      )}
                    </div>
                  )}
                </div>

                {/* Column Footer Action */}
                <div
                  style={{
                    padding: '8px 12px',
                    background: '#18181b',
                    borderTop: '1px solid #27272a',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: '8px',
                  }}
                >
                  {item.output && (
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        handleCopy(item.output || '', item.id);
                      }}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: '4px',
                        background: 'transparent',
                        border: '1px solid #2e2e34',
                        borderRadius: '9999px',
                        padding: '4px 10px',
                        color: copiedId === item.id ? '#38bdf8' : '#a1a1aa',
                        fontSize: '11px',
                        cursor: 'pointer',
                        transition: 'all 0.15s ease',
                      }}
                      className="hover:text-white hover:border-zinc-500"
                      title="Sao chép câu trả lời này"
                    >
                      {copiedId === item.id ? <Check size={12} /> : <Copy size={12} />}
                      <span>{copiedId === item.id ? 'Đã chép' : 'Sao chép'}</span>
                    </button>
                  )}

                  {/* Nút chọn đoạn chat này: Bấm 1 lần chọn, bấm lần 2 bỏ chọn */}
                  {!selectedModelId && (onToggleCol || onSelectFocusCol) && item.output && (
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        handleToggleCol(item.id, item.model, item.output);
                      }}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: '5px',
                        background: isColFocused ? 'rgba(56, 189, 248, 0.2)' : 'rgba(255, 255, 255, 0.05)',
                        border: isColFocused ? '1px solid #38bdf8' : '1px solid #3f3f46',
                        borderRadius: '9999px',
                        padding: '4px 10px',
                        color: isColFocused ? '#38bdf8' : '#d4d4d8',
                        fontSize: '11px',
                        fontWeight: isColFocused ? 600 : 500,
                        cursor: 'pointer',
                        transition: 'all 0.15s ease',
                      }}
                      className="hover:text-white hover:border-zinc-400"
                      title={isColFocused ? 'Bấm lần 2 để bỏ chọn cột này' : 'Bấm để chọn chat tiếp trên cột này'}
                    >
                      <span>{isColFocused ? '✓ Đang chat tiếp' : 'Chat tiếp'}</span>
                    </button>
                  )}

                  {item.output && (
                    selectedModelId ? (
                      isSelected && (
                        <div
                          style={{
                            display: 'inline-flex',
                            alignItems: 'center',
                            gap: '6px',
                            background: 'rgba(56, 189, 248, 0.15)',
                            border: '1px solid #38bdf8',
                            borderRadius: '9999px',
                            padding: '4px 12px',
                            color: '#38bdf8',
                            fontSize: '11px',
                            fontWeight: 600,
                            marginLeft: 'auto',
                          }}
                        >
                          <Check size={12} strokeWidth={3} />
                          <span>Đã áp dụng vào session</span>
                        </div>
                      )
                    ) : (
                      <button
                        type="button"
                        disabled={arenaStillRunning}
                        onClick={(e) => {
                          e.stopPropagation();
                          onSelectResponse(item.id, item.output || '', item.thinking);
                        }}
                        style={{
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: '6px',
                          background: 'rgba(255, 255, 255, 0.08)',
                          border: '1px solid #3f3f46',
                          borderRadius: '9999px',
                          padding: '4px 12px',
                          color: '#f4f4f5',
                          fontSize: '11px',
                          fontWeight: 600,
                          cursor: arenaStillRunning ? 'not-allowed' : 'pointer',
                          opacity: arenaStillRunning ? 0.5 : 1,
                          transition: 'all 0.15s ease',
                          marginLeft: 'auto',
                        }}
                        className="hover:bg-white/15 hover:text-white hover:border-zinc-300"
                        title={arenaStillRunning ? 'Đợi tất cả model trong Arena hoàn tất rồi mới áp dụng.' : 'Áp dụng câu trả lời này làm câu trả lời chính thức của session'}
                      >
                        <Check size={12} strokeWidth={2} />
                        <span>{arenaStillRunning ? 'Đợi model hoàn tất' : 'Áp dụng vào session'}</span>
                      </button>
                    )
                  )}
                </div>
              </div>

              {/* Vertical Draggable Resizer between columns */}
              {!maximizedColId && vIdx < visibleModels.length - 1 && (
                <div
                  onMouseDown={(e) => handleDividerMouseDown(originalIdx, e)}
                  style={{
                    width: '4px',
                    cursor: 'col-resize',
                    background: '#27272a',
                    flexShrink: 0,
                    zIndex: 10,
                    position: 'relative',
                    transition: 'background 0.15s ease',
                  }}
                  className="hover:bg-sky-500 active:bg-sky-500"
                  title="Kéo thanh dọc để thu nhỏ / kéo to 2 cột này"
                />
              )}
            </React.Fragment>
          );
        })}
      </div>
    </div>
  );
};

