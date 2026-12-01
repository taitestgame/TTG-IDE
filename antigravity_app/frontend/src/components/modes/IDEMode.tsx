// ============================================================================
// TỆP: frontend/src/components/modes/IDEMode.tsx
// MỤC ĐÍCH: Giao diện chế độ IDE: sidebar tệp, trình soạn thảo Monaco, terminal và khung chat agent.
// LIÊN KẾT: Được App.tsx dùng; ghép IDEEnhancedSidebar, MonacoWrapper, AgentChatPanel, VSCodeTerminal và gọi WailsService.
// ============================================================================

import React, { useState, useEffect } from 'react';
import {
  X,
  FileText,
  Terminal,
  Save,
  MessageSquare,
  PanelLeft,
  RotateCcw,
  Maximize2,
} from 'lucide-react';
import { MonacoWrapper } from '../editor/MonacoWrapper';
import { ImpactLab } from '../editor/ImpactLab';
import type { ImpactRequest } from '../../services/impactLab';
import { AgentChatPanel } from '../agent/AgentChatPanel';
import { VSCodeTerminal } from '../terminal/VSCodeTerminal';
import { Plan, Checkpoint, ToolDefinition, Skill, ToolCall, UnifiedMessage, TrajectoryItem } from '../../types';
import { WailsService } from '../../services/wailsBridge';
import { PermissionMode } from '../common/PermissionSelector';
import { isBinaryFile } from '../../services/fileKinds';
import '../layout/Workbench.css';
import { StandardFileIcon } from '../common/StandardFileIcon';
import { PendingQuestionData } from '../agent/QuestionCard';

// [IDEModeProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho ide mode props | Liên kết: frontend/src/components/modes/IDEMode.tsx.
interface IDEModeProps {
  notificationControl?: React.ReactNode;
  researchActivity?: React.ReactNode;
  workspace?: string;
  files: string[];
  activeFile: string;
  fileContent: string;
  checkpoints: Checkpoint[];
  tools: ToolDefinition[];
  skills: Skill[];
  onSelectFile: (file: string) => void;
  onContentChange: (newContent: string) => void;
  onSaveFile?: (file: string, content: string) => Promise<void>;
  editorReadOnly?: boolean;
  editorConflict?: string | null;
  onResolveEditorConflict?: (decision: 'reload'|'rebase') => void;
  onEditorFocus?: () => void;
  onEditorBlur?: () => void;
  onRefreshFiles: (preserveFile?: string) => void;
  onTriggerAgent: (prompt: string, verifyCmd?: string, sessionId?: string) => Promise<Plan>;
  onRollback: (id: string) => void;
  onOpenSettings?: (tab?: string) => void;

  permissionMode?: PermissionMode;
  onSelectPermissionMode?: (mode: PermissionMode) => void;
  pendingQuestion?: PendingQuestionData | null;
  onAnswerQuestion?: (answer: string) => void;
  onClearPlan?: () => void;
  pendingApproval?: { requestId: string; toolName: string; args: any; reason: string } | null;
  onApproveTool?: () => void;
  onDenyTool?: () => void;

  // Shared Chat State & Handlers
  currentSessionId: string;
  activeConversationTitle: string;
  messages: UnifiedMessage[];
  sessions: { id: string; title: string; createdAt?: string }[];
  loading: boolean;
  liveStatus: string | null;
  liveThinking: string | null;
  livePlan: Plan | null;
  liveToolCalls: ToolCall[];
  liveTrajectory?: TrajectoryItem[];
  liveAnswer?: string | null;
  liveSeconds: number;
  selectedModel: string;
  onSelectModel: (m: string) => void;
  onSendMessage: (text: string, images?: string[], files?: string[], intent?: 'execute_plan' | 'quantum_lab', arenaModels?: string[]) => void;
  onCancelChat: () => void;
  onSelectSession: (sess: { id: string; title: string }) => void;
  onNewConversation: () => void;
  onDeleteSession: (e: React.MouseEvent, id: string) => void;
  onUndoMessage?: (msg: UnifiedMessage) => Promise<void> | void;

  showLeftSidebar?: boolean;
  onToggleLeftSidebar?: () => void;
  showTerminal?: boolean;
  onToggleTerminal?: () => void;
  showRightChat?: boolean;
  onToggleRightChat?: () => void;
  onToggleFocusMode?: () => void;
  onResetLayout?: () => void;

  activeHighlight?: { filePath: string; startLine: number; endLine: number; id?: string } | null;
  onOpenFile?: (path: string, lineOrRange?: any) => void;
  onAcceptChange?: (filePath?: string) => void;
}

export const IDEMode: React.FC<IDEModeProps> = ({
  notificationControl,
  researchActivity,
  workspace,
  files,
  activeFile,
  fileContent,
  checkpoints,
  tools,
  skills,
  activeHighlight,
  onOpenFile,
  onAcceptChange,
  onSelectFile,
  onContentChange,
  onSaveFile,
  editorReadOnly,
  editorConflict,
  onResolveEditorConflict,
  onEditorFocus,
  onEditorBlur,
  onRefreshFiles,
  onTriggerAgent,
  onRollback,
  onOpenSettings,
  permissionMode,
  onSelectPermissionMode,
  pendingQuestion,
  onAnswerQuestion,
  onClearPlan,
  pendingApproval,
  onApproveTool,
  onDenyTool,
  currentSessionId,
  activeConversationTitle,
  messages,
  sessions,
  loading,
  liveStatus,
  liveThinking,
  livePlan,
  liveToolCalls,
  liveTrajectory = [],
  liveAnswer = null,
  liveSeconds,
  selectedModel,
  onSelectModel,
  onSendMessage,
  onCancelChat,
  onSelectSession,
  onNewConversation,
  onDeleteSession,
  onUndoMessage,
  showLeftSidebar,
  onToggleLeftSidebar,
  showTerminal,
  onToggleTerminal,
  showRightChat,
  onToggleRightChat,
  onToggleFocusMode,
  onResetLayout,
}) => {
  const [chatWidth, setChatWidth] = useState(340);
  const [isDraggingRight, setIsDraggingRight] = useState(false);

  const [localShowLeftSidebar, setLocalShowLeftSidebar] = useState(true);
  const [localShowTerminal, setLocalShowTerminal] = useState(true);
  const [localShowRightChat, setLocalShowRightChat] = useState(false);

  const effectiveShowLeft = showLeftSidebar !== undefined ? showLeftSidebar : localShowLeftSidebar;
  const toggleLeftSidebar = onToggleLeftSidebar || (() => setLocalShowLeftSidebar((p) => !p));

  const effectiveShowTerminal = showTerminal !== undefined ? showTerminal : localShowTerminal;
  const toggleTerminal = onToggleTerminal || (() => setLocalShowTerminal((p) => !p));

  const effectiveShowRight = showRightChat !== undefined ? showRightChat : localShowRightChat;
  const toggleRightChat = onToggleRightChat || (() => setLocalShowRightChat((p) => !p));

  const [terminalHeight, setTerminalHeight] = useState(210);
  const [isDraggingTerminal, setIsDraggingTerminal] = useState(false);

  const [tabs, setTabs] = useState<{ name: string; path: string }[]>([]);
  const [dirtyFiles, setDirtyFiles] = useState<Record<string, boolean>>({});
  const [impactRequest, setImpactRequest] = useState<ImpactRequest>();
  const [impactScope, setImpactScope] = useState<'auto'|'file'>('auto');
  useEffect(() => { setImpactRequest(undefined); }, [workspace]);
  const [localHighlight, setLocalHighlight] = useState<{ filePath: string; startLine: number; endLine: number; id?: string } | null>(null);
  const effectiveHighlight = activeHighlight !== undefined ? activeHighlight : localHighlight;

  const handleOpenFileWithHighlight = (path: string, lineOrRange?: any) => {
    if (onOpenFile) {
      onOpenFile(path, lineOrRange);
      return;
    }
    onSelectFile(path);
    const isFolder = !path.includes('.') || path.endsWith('/') || path.endsWith('\\');
    if (!isFolder) {
      setTabs((prev) => {
        const cleanPrev = prev.filter((t) => t.path.includes('.') && !t.path.endsWith('/') && !t.path.endsWith('\\'));
        return cleanPrev.find((t) => t.path === path) ? cleanPrev : [...cleanPrev, { name: path.split(/[/\\]/).pop() || path, path }];
      });
    }
    if (lineOrRange) {
      if (typeof lineOrRange === 'number') {
        setLocalHighlight({ filePath: path, startLine: lineOrRange, endLine: lineOrRange });
      } else if (typeof lineOrRange === 'object' && lineOrRange.startLine) {
        setLocalHighlight({ ...lineOrRange, filePath: path });
      }
    }
  };

  const handleAcceptChangeInternal = (filePath?: string) => {
    if (onAcceptChange) {
      onAcceptChange(filePath);
    }
    setLocalHighlight(null);
  };

  // Mouse drag handlers for right AI chat splitter and terminal height resizer
  useEffect(() => {
    const handleMouseMove = (e: MouseEvent) => {
      if (isDraggingRight) {
        const newW = Math.max(280, Math.min(800, window.innerWidth - e.clientX));
        setChatWidth(newW);
      } else if (isDraggingTerminal) {
        const newH = Math.max(100, Math.min(window.innerHeight - 150, window.innerHeight - e.clientY - 35));
        setTerminalHeight(newH);
      }
    };

    const handleMouseUp = () => {
      setIsDraggingRight(false);
      setIsDraggingTerminal(false);
    };

    if (isDraggingRight || isDraggingTerminal) {
      document.addEventListener('mousemove', handleMouseMove);
      document.addEventListener('mouseup', handleMouseUp);
      document.body.style.cursor = isDraggingTerminal ? 'row-resize' : 'col-resize';
      document.body.style.userSelect = 'none';
    } else {
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
    }

    return () => {
      document.removeEventListener('mousemove', handleMouseMove);
      document.removeEventListener('mouseup', handleMouseUp);
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
    };
  }, [isDraggingRight, isDraggingTerminal]);

  // Sync activeFile into tabs (loại trừ thư mục, dọn dẹp các tab cũ)
  useEffect(() => {
    if (!activeFile) return;
    const isFolder = !activeFile.includes('.') || activeFile.endsWith('/') || activeFile.endsWith('\\');
    if (isFolder) return;

    setTabs((prev) => {
      const cleanPrev = prev.filter((t) => t.path.includes('.') && !t.path.endsWith('/') && !t.path.endsWith('\\'));
      if (cleanPrev.find((t) => t.path === activeFile || t.path.replace(/\\/g, '/') === activeFile.replace(/\\/g, '/'))) return cleanPrev;
      return [...cleanPrev, { name: activeFile.split(/[/\\]/).pop() || activeFile, path: activeFile }];
    });
  }, [activeFile]);

  const handleSave = async () => {
    if (activeFile && !isBinaryFile(activeFile) && onSaveFile) {
      try { await onSaveFile(activeFile, fileContent); } catch { return; }
      setDirtyFiles((prev) => ({ ...prev, [activeFile]: false }));
    }
  };

  // Ctrl+S save
  useEffect(() => {
    const handler = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key === 's' && activeFile) {
        e.preventDefault();
        handleSave();
      }
    };
    window.addEventListener('keydown', handler);
    return () => window.removeEventListener('keydown', handler);
  }, [activeFile, fileContent, onSaveFile]);

  const handleCloseTab = (e: React.MouseEvent, tabPath: string) => {
    e.stopPropagation();
    const remaining = tabs.filter((t) => t.path !== tabPath);
    setTabs(remaining);
    if (activeFile === tabPath && remaining.length > 0) {
      onSelectFile(remaining[remaining.length - 1].path);
    }
  };

  return (
    <div className="ide-workbench" data-testid="ide-workbench" style={{ display: 'flex', flex: 1, minHeight: 0, height: '100%', width: '100%', overflow: 'hidden', background: 'var(--ttg-ide-canvas, var(--ttg-bg-base))' }}>

      {/* CENTER: Editor + Terminal (Single Left Sidebar lives in WorkbenchShell) */}
      <div style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', height: '100%', overflow: 'hidden', background: 'var(--ttg-ide-canvas, var(--ttg-bg-base))' }}>

        {/* Unified Single-Row Editor Bar (Tabs + Single Layout Toolbar) */}
        <div
          data-testid="ide-editor-header"
          style={{
            height: '38px',
            background: 'var(--ttg-bg-sidebar)',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            borderBottom: '1px solid var(--ttg-border-subtle)',
            paddingRight: '10px',
            gap: '8px',
            userSelect: 'none',
            flexShrink: 0,
          }}
        >
          {/* Left: File Tabs */}
          <div style={{ display: 'flex', height: '100%', overflowX: 'auto', flex: 1, minWidth: 0 }}>
            {tabs.map((t) => {
              const isActive = activeFile === t.path;
              const isDirty = dirtyFiles[t.path];
              return (
                <div
                  key={t.path}
                  onClick={() => onSelectFile(t.path)}
                  title={t.path}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: '7px',
                    padding: '0 12px',
                    height: '100%',
                    flexShrink: 0,
                    background: isActive ? 'var(--ttg-bg-base)' : 'transparent',
                    color: isActive ? 'var(--ttg-text-primary)' : 'var(--ttg-text-secondary)',
                    fontSize: '12.5px',
                    fontWeight: isActive ? 600 : 400,
                    cursor: 'pointer',
                    borderRight: '1px solid var(--ttg-border-subtle)',
                    borderTop: isActive ? '2px solid var(--ttg-accent)' : '2px solid transparent',
                    transition: 'background var(--ttg-duration-fast) var(--ttg-ease), color var(--ttg-duration-fast) var(--ttg-ease)',
                  }}
                >
                  <StandardFileIcon filename={t.name} size={14} />
                  <span>{t.name}</span>
                  {isDirty ? (
                    <span
                      title="Chưa lưu (Nhấn để đóng)"
                      style={{
                        width: '7px',
                        height: '7px',
                        borderRadius: '50%',
                        background: 'var(--ttg-accent)',
                        display: 'inline-block',
                        marginLeft: '2px',
                      }}
                      onClick={(e) => handleCloseTab(e, t.path)}
                    />
                  ) : (
                    <X
                      size={13}
                      style={{ marginLeft: '2px', cursor: 'pointer', color: 'var(--ttg-text-muted)', opacity: 0.8 }}
                      onClick={(e) => handleCloseTab(e, t.path)}
                    />
                  )}
                </div>
              );
            })}
          </div>

          {/* Right: Single Unified Layout Toolbar */}
          <div style={{ display: 'flex', alignItems: 'center', gap: '4px', flexShrink: 0 }}>
            {notificationControl}
            {activeFile.endsWith('.go') && (
              <>
                <select
                  aria-label="Phạm vi phân tích tác động"
                  className="ttg-select"
                  value={impactScope}
                  onChange={e => setImpactScope(e.target.value as 'auto' | 'file')}
                  style={{ minHeight: 24, padding: '2px 6px', fontSize: 11, maxWidth: 110 }}
                >
                  <option value="auto">Ký hiệu / con trỏ</option>
                  <option value="file">Cả tệp</option>
                </select>
                <button
                  type="button"
                  className="ttg-btn"
                  style={{ height: 24, padding: '0 8px', fontSize: 11 }}
                  onClick={() => window.dispatchEvent(new CustomEvent('ttgide-impact-analyze', { detail: impactScope }))}
                  title="Phân tích tác động — đọc bản đĩa, không tự lưu nháp"
                >
                  Phân tích tác động
                </button>
              </>
            )}
            {activeFile && dirtyFiles[activeFile] && (
              <button
                type="button"
                className="ttg-btn ttg-btn-primary"
                style={{ height: 24, padding: '0 9px', fontSize: 11 }}
                onClick={handleSave}
                title="Lưu tệp (Ctrl+S)"
              >
                <Save size={12} />
                <span>Lưu</span>
              </button>
            )}

            <button
              type="button"
              className="ttg-sidebar-icon-btn"
              aria-pressed={effectiveShowLeft}
              onClick={toggleLeftSidebar}
              title="Ẩn/Hiện thanh bên"
              aria-label="Ẩn/Hiện thanh bên"
            >
              <PanelLeft size={15} />
            </button>
            <button
              type="button"
              className={`ttg-sidebar-icon-btn${effectiveShowTerminal ? ' is-pinned' : ''}`}
              aria-pressed={effectiveShowTerminal}
              onClick={toggleTerminal}
              title="Ẩn/Hiện Terminal (Ctrl+`)"
              aria-label="Ẩn/Hiện Terminal"
            >
              <Terminal size={15} />
            </button>
            <button
              type="button"
              className={`ttg-sidebar-icon-btn${effectiveShowRight ? ' is-pinned' : ''}`}
              aria-pressed={effectiveShowRight}
              onClick={toggleRightChat}
              title="Ẩn/Hiện AI Chat"
              aria-label="Ẩn/Hiện AI Chat"
            >
              <MessageSquare size={15} />
            </button>
            {onToggleFocusMode && (
              <button
                type="button"
                className="ttg-sidebar-icon-btn"
                onClick={onToggleFocusMode}
                title="Chế độ tập trung (Ctrl+\)"
                aria-label="Chế độ tập trung"
              >
                <Maximize2 size={14} />
              </button>
            )}
            {onResetLayout && (
              <button
                type="button"
                className="ttg-sidebar-icon-btn"
                onClick={onResetLayout}
                title="Khôi phục bố cục mặc định"
                aria-label="Khôi phục bố cục mặc định"
              >
                <RotateCcw size={14} />
              </button>
            )}
          </div>
        </div>

        {/* Breadcrumb bar when a file is active */}
        {activeFile && (
          <div
            style={{
              height: '26px',
              padding: '0 14px',
              display: 'flex',
              alignItems: 'center',
              gap: '6px',
              fontSize: '11.5px',
              color: 'var(--ttg-text-muted)',
              borderBottom: '1px solid var(--ttg-border-subtle)',
              background: 'var(--ttg-bg-base)',
              fontFamily: 'var(--ttg-font-mono)',
              flexShrink: 0,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
            title={activeFile}
          >
            <StandardFileIcon filename={activeFile.split(/[/\\]/).pop() || activeFile} size={13} />
            <span>{activeFile.replace(/\\/g, '/')}</span>
          </div>
        )}

        {editorConflict && <div role="alert" className="dialog-notice is-error"><p>Bản nháp chưa lưu được giữ lại. {editorConflict}</p><button onClick={() => onResolveEditorConflict?.('reload')}>Nạp lại đĩa · lưu bản nháp vào lịch sử</button><button onClick={() => onResolveEditorConflict?.('rebase')}>Giữ bản nháp · xác nhận phiên bản đĩa mới</button><small>Không tự ghi hoặc merge. Bản nháp chỉ được áp dụng khi anh bấm Lưu.</small></div>}
        {/* Monaco Editor */}
        <div style={{ flex: 1, overflow: 'hidden', minHeight: 0 }}>
          {activeFile && isBinaryFile(activeFile) ? <div className="workbench-editor-empty"><FileText size={28}/><h3>{activeFile.split(/[/\\]/).pop()}</h3><p>Tệp nhị phân · không mở bằng trình soạn thảo văn bản.</p><small>Chọn tệp mã nguồn từ cây thư mục để tiếp tục.</small></div> : activeFile ? (
            <MonacoWrapper
              onAnalyzeImpact={request => setImpactRequest({ ...request, editorDirty: !!dirtyFiles[request.file] })}
              readOnly={editorReadOnly}
              onEditorFocus={onEditorFocus}
              onEditorBlur={onEditorBlur}
              filePath={activeFile}
              content={fileContent}
              onChange={(val) => {
                setDirtyFiles((prev) => ({ ...prev, [activeFile]: true }));
                onContentChange(val);
              }}
              highlightRange={
                effectiveHighlight && (
                  effectiveHighlight.filePath === activeFile ||
                  effectiveHighlight.filePath.replace(/\\/g, '/') === activeFile.replace(/\\/g, '/') ||
                  effectiveHighlight.filePath.split(/[/\\]/).pop() === activeFile.split(/[/\\]/).pop()
                ) ? effectiveHighlight : null
              }
            />
          ) : (
            <div className="ttg-workspace-welcome" style={{ height: '100%', display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', color: 'var(--ttg-text-muted)', gap: '14px', userSelect: 'none', padding: '24px' }}>
              <div style={{ textAlign: 'center', maxWidth: 440 }}>
                <div style={{ fontSize: 11, fontWeight: 600, letterSpacing: '0.06em', textTransform: 'uppercase', color: 'var(--ttg-text-muted)' }}>
                  {workspace?.split(/[/\\]/).filter(Boolean).pop() || 'KHÔNG GIAN LÀM VIỆC'}
                </div>
                <h2 style={{ color: 'var(--ttg-text-primary)' }}>
                  Mở tệp để bắt đầu
                </h2>
                <p style={{ margin: 0, fontSize: 12.5, color: 'var(--ttg-text-tertiary)' }}>
                  Mở tệp từ cây thư mục bên trái hoặc chọn nhanh bên dưới.
                </p>
              </div>
              {files.filter((file) => !isBinaryFile(file)).length > 0 && (
                <div style={{ display: 'flex', flexWrap: 'wrap', justifyContent: 'center', gap: 6, maxWidth: 520 }}>
                  {files.filter((file) => !isBinaryFile(file)).slice(0, 6).map((file) => {
                    const name = file.split(/[/\\]/).pop() || file;
                    return (
                      <button
                        key={file}
                        type="button"
                        className="ttg-btn"
                        onClick={() => onSelectFile(file)}
                        title={file}
                      >
                        <StandardFileIcon filename={name} size={14} />
                        <span>{name}</span>
                      </button>
                    );
                  })}
                </div>
              )}
              <div style={{ display: 'flex', alignItems: 'center', gap: 12, fontSize: 11.5, color: 'var(--ttg-text-muted)' }}>
                <span><kbd className="ttg-kbd">Ctrl+Shift+P</kbd> Bảng lệnh</span>
                <span><kbd className="ttg-kbd">Ctrl+S</kbd> Lưu tệp</span>
                <span><kbd className="ttg-kbd">Ctrl+\</kbd> Tập trung</span>
              </div>
            </div>
          )}
        </div>

        {impactRequest && <ImpactLab request={impactRequest} workspace={workspace} activeFile={activeFile} content={fileContent} onOpen={handleOpenFileWithHighlight} onClose={() => setImpactRequest(undefined)} />}

        {/* HORIZONTAL DRAGGABLE RESIZER: Editor - Terminal */}
        {effectiveShowTerminal && (
          <div
            onMouseDown={(e) => {
              e.preventDefault();
              setIsDraggingTerminal(true);
            }}
            style={{
              height: '4px',
              cursor: 'row-resize',
              background: isDraggingTerminal ? 'var(--ag-blue, #38bdf8)' : 'var(--ag-border, #27272a)',
              zIndex: 40,
              flexShrink: 0,
              transition: 'background 0.15s ease',
            }}
            className="hover:bg-sky-500/60"
            title="Kéo lên / xuống để đổi chiều cao Terminal"
          />
        )}

        {/* Real VS Code Interactive PowerShell Terminal */}
        {effectiveShowTerminal ? (
          <VSCodeTerminal
            workspace={workspace}
            height={terminalHeight}
            onClose={() => toggleTerminal()}
          />
        ) : (
          <div
            onClick={() => toggleTerminal()}
            style={{
              height: '25px',
              borderTop: '1px solid var(--ag-border, #27272a)',
              background: 'var(--ag-bg-surface, #18181b)',
              display: 'flex',
              alignItems: 'center',
              gap: '6px',
              padding: '0 12px',
              fontSize: '11px',
              color: '#94a3b8',
              cursor: 'pointer',
              userSelect: 'none',
              flexShrink: 0,
            }}
            className="hover:text-white hover:bg-white/5"
            title="Mở bảng điều khiển Terminal (Ctrl+`)"
          >
            <Terminal size={12} style={{ color: 'var(--ttg-accent)' }} />
            <span style={{ fontWeight: 600 }}>Terminal</span>
            <span style={{ fontSize: '10px', color: 'var(--ttg-text-muted)' }}>powershell</span>
          </div>
        )}
        {/* Local Editor Status Bar (clean metadata only — no duplicate layout toggles) */}
        <footer className="workbench-status" data-testid="code-local-status">
          <span title={workspace}>{workspace || 'Chưa mở dự án'}</span>
          <div>
            {activeFile && <span>{activeFile.split(/[/\\]/).pop()}</span>}
            <span>{checkpoints.length} điểm lưu</span>
          </div>
        </footer>
      </div>

      {/* DRAGGABLE RESIZER: Editor - Chat & RIGHT: AI Assistant Panel */}
      {effectiveShowRight && (
        <>
          <div
            onMouseDown={(e) => {
              e.preventDefault();
              setIsDraggingRight(true);
            }}
            style={{
              width: '5px',
              cursor: 'col-resize',
              background: isDraggingRight ? '#0ea5e9' : 'transparent',
              zIndex: 50,
              flexShrink: 0,
              transition: 'background 0.15s ease',
            }}
            className="hover:bg-sky-500/50"
            title="Kéo sang trái/phải để đổi độ rộng Chat Assistant"
          />

          <AgentChatPanel
            researchActivity={researchActivity}
            width={chatWidth}
            files={files}
            onTriggerAgent={onTriggerAgent}
            checkpoints={checkpoints}
            onRollback={onRollback}
            activeFile={activeFile}
            onClose={() => toggleRightChat()}
            onOpenSettings={onOpenSettings}
            currentSessionId={currentSessionId}
            activeConversationTitle={activeConversationTitle}
            messages={messages}
            sessions={sessions}
            loading={loading}
            liveStatus={liveStatus}
            liveThinking={liveThinking}
            livePlan={livePlan}
            liveToolCalls={liveToolCalls}
            liveTrajectory={liveTrajectory}
            liveAnswer={liveAnswer}
            liveSeconds={liveSeconds}
            selectedModel={selectedModel}
            onSelectModel={onSelectModel}
            onSendMessage={onSendMessage}
            onCancelChat={onCancelChat}
            onSelectSession={onSelectSession}
            onNewConversation={onNewConversation}
            onDeleteSession={onDeleteSession}
            onUndoMessage={onUndoMessage}
            permissionMode={permissionMode}
            onSelectPermissionMode={onSelectPermissionMode}
            pendingQuestion={pendingQuestion}
            onAnswerQuestion={onAnswerQuestion}
            onClearPlan={onClearPlan}
            pendingApproval={pendingApproval}
            onApproveTool={onApproveTool}
            onDenyTool={onDenyTool}
            onOpenFile={onOpenFile || handleOpenFileWithHighlight}
            onAcceptChange={onAcceptChange || handleAcceptChangeInternal}
          />
        </>
      )}
    </div>
  );
};
