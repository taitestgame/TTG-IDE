// ============================================================================
// TỆP: frontend/src/App.tsx
// MỤC ĐÍCH: Component gốc của ứng dụng: quản lý trạng thái toàn cục, chủ đề, sự kiện agent và chuyển giữa các chế độ.
// LIÊN KẾT: Được main.tsx render; dùng TitleBar, StatusBar, VibeMode, IDEMode, MultiAIMode, AssistantWindow, CommandPalette, SettingsModal và WailsService.
// ============================================================================

import { retractTurnText, finalizeTurnTrajectory, isTransientOrDirectiveText } from './services/turnState';
import { THEME_PRESETS, resolveEffectiveAppearance } from './services/themes';
import { extractFileMentions } from './services/fileMentions';
import { isBinaryFile } from './services/fileKinds';
import React, { useState, useEffect, useCallback, useRef } from 'react';
import { WorkbenchShell } from './components/shell/WorkbenchShell';
import { AppSidebar, SidebarSessionItem } from './components/shell/AppSidebar';
import { DetailsDrawer, DetailsDrawerPayload } from './components/shell/DetailsDrawer';
import { TimelineActivityEntry } from './components/conversation/ConversationTimeline';
import { ActivityPanel } from './components/conversation/ActivityPanel';
import { WORKSPACE_ROUTES } from './services/navigation';
import { VI } from './services/i18n';
import { VibeMode } from './components/modes/VibeMode';
import AssistantWindow from './components/assistant/AssistantWindow';
import { IDEMode } from './components/modes/IDEMode';
import { MultiAIMode } from './components/modes/MultiAIMode';
import { ExperimentLab } from './components/experiments/ExperimentLab';
import { CommandPalette } from './components/common/CommandPalette';
import { SettingsModal } from './components/common/SettingsModal';
import { AppMode, Plan, Checkpoint, ToolDefinition, Skill, AgentEvent, ToolCall, UnifiedMessage, TrajectoryItem, MultiAIConfig } from './types';
import { WailsService } from './services/wailsBridge';
import { EditorBufferClient } from './services/editorBuffers';
import { editorDiagnostic } from './services/editorDiagnostics';
import { FolderOpen, ArrowDownCircle } from 'lucide-react';

import { PermissionMode } from './components/common/PermissionSelector';
import { PendingQuestionData, extractOptionsFromText, extractQuestionPrompt } from './components/agent/QuestionCard';
import { ConfirmUndoModal } from './components/common/ConfirmUndoModal';
import { ArenaModelItem } from './components/agent/MultiModelArenaCard';

// [App] Tác dụng: Component/Hàm giao diện xử lý app | Liên kết: frontend/src/App.tsx.
export const App: React.FC = () => {
  const [mode, setMode] = useState<AppMode>('vibe');
  useEffect(() => { const off = (window as any).runtime?.EventsOn?.('assistant:open', () => setMode('assistant')); return () => off?.(); }, []);
  const [workspace, setWorkspace] = useState('c:/code/python/Anchuyennganh');
  const [files, setFiles] = useState<string[]>([]);
  const [activeFile, setActiveFile] = useState('');
  const [fileContent, setFileContent] = useState('');
  const [editorWritable, setEditorWritable] = useState(false);
  const [editorConflict, setEditorConflict] = useState<string | null>(null);
  const editorClient = useRef(new EditorBufferClient(() => (window as any).go.main.App, error => console.error('Editor checkpoint:', error)));
  const editorSelection = useRef(0);
  const activeFileRef = useRef(activeFile); activeFileRef.current = activeFile;
  const applyObservedContent = (path: string, content: string) => {
    if(path.replace(/\\/g,'/').toLowerCase() === activeFileRef.current.replace(/\\/g,'/').toLowerCase() && !editorClient.current.anyDirty()) setFileContent(content);
  };
  const [activeHighlight, setActiveHighlight] = useState<{ filePath: string; startLine: number; endLine: number; id?: string } | null>(null);
  const [checkpoints, setCheckpoints] = useState<Checkpoint[]>([]);
  const [tools, setTools] = useState<ToolDefinition[]>([]);
  const [skills, setSkills] = useState<Skill[]>([]);
  const [isDraggingOver, setIsDraggingOver] = useState(false);
  const [notification, setNotification] = useState<string | null>(null);

  const [permissionMode, setPermissionMode] = useState<PermissionMode>(() => {
    return (localStorage.getItem('ttgide_permission_mode') as PermissionMode) || 'full';
  });

  const handlePermissionChange = async (newMode: PermissionMode) => {
    setPermissionMode(newMode);
    localStorage.setItem('ttgide_permission_mode', newMode);
    try {
      await WailsService.setPermissionMode(newMode);
      // Permission updated quietly without toast banner
    } catch (e) {
      console.error('Lỗi lưu permissionMode:', e);
    }
  };

  // --- UNIFIED CHAT & SESSION STATE (Đồng bộ 100% giữa Vibe Workspace & IDE Mode) ---
  const [currentSessionId, setCurrentSessionId] = useState<string>(() => `sess_${Date.now()}`);
  const [runningSessionId, setRunningSessionId] = useState<string | null>(null);
  const currentSessionIdRef = useRef(currentSessionId);
  currentSessionIdRef.current = currentSessionId;
  const [activeConversationTitle, setActiveConversationTitle] = useState<string>('Cuộc hội thoại hiện tại');
  const [chatMessages, setChatMessages] = useState<UnifiedMessage[]>([]);
  const [sessions, setSessions] = useState<{ id: string; title: string; createdAt?: string; updatedAt?: string }[]>([]);
  const [chatLoading, setChatLoading] = useState(false);
  const [liveStatus, setLiveStatus] = useState<string | null>(null);
  const [liveThinking, setLiveThinking] = useState<string | null>(null);
  const [livePlan, setLivePlan] = useState<Plan | null>(null);
  const [liveToolCalls, setLiveToolCalls] = useState<ToolCall[]>([]);
  const [liveTrajectory, setLiveTrajectory] = useState<TrajectoryItem[]>([]);
  const [liveAnswer, setLiveAnswer] = useState<string | null>(null);
  const liveAnswerRef = useRef<string | null>(null);
  const updateLiveAnswer = (val: string | null) => {
    liveAnswerRef.current = val;
    setLiveAnswer(val);
  };
  const currentRunTrajectoryRef = useRef<TrajectoryItem[]>([]);
  const liveSecondsRef = useRef<number>(1);
  const turnStartSecRef = useRef<number>(1);
  const [pendingQuestion, setPendingQuestion] = useState<PendingQuestionData | null>(null);

  const handleAnswerQuestion = (ans: string) => {
    WailsService.answerQuestion(ans);
    setPendingQuestion(null);
    if (!chatLoading) {
      // Khi Agent đã kết thúc lượt trước, người dùng bấm nút option sẽ tự động gửi như tin nhắn mới!
      handleSendMessage(ans);
      return;
    }
    const ansMsgId = `ans_${Date.now()}`;
    setChatMessages((prev) => [
      ...prev,
      {
        id: ansMsgId,
        sender: 'user',
        text: ans,
      },
    ]);
    if (currentSessionId) {
      WailsService.saveMessage(ansMsgId, currentSessionId, 'user', ans, '{}').catch(() => {});
    }
  };

  const handleClearPlan = () => {
    setLivePlan(null);
    setChatMessages((prev) =>
      prev.map((m) => (m.plan ? { ...m, plan: undefined } : m))
    );
    showToast('Đã xóa kế hoạch.');
  };
  const [liveSeconds, setLiveSeconds] = useState<number>(0);
  const [selectedModel, setSelectedModel] = useState<string>(() => {
    return localStorage.getItem('ttgide_selected_model') || 'nemotron-3.5-lightning-free';
  });

  const handleSelectModel = useCallback((modelId: string) => {
    if (!modelId) return;
    setSelectedModel(modelId);
    try {
      localStorage.setItem('ttgide_selected_model', modelId);
      WailsService.saveSetting('selected_model', modelId);
      WailsService.setAgentModel(modelId).catch(() => {});
    } catch (e) {
      console.warn('Lỗi lưu model đã chọn:', e);
    }
  }, []);

  // Đồng bộ model đã lưu vào backend ngay khi ứng dụng khởi chạy
  useEffect(() => {
    const saved = localStorage.getItem('ttgide_selected_model');
    if (saved) {
      WailsService.setAgentModel(saved).catch(() => {});
    } else {
      WailsService.getSetting('selected_model')
        .then((backendModel) => {
          if (backendModel) {
            setSelectedModel(backendModel);
            localStorage.setItem('ttgide_selected_model', backendModel);
            WailsService.setAgentModel(backendModel).catch(() => {});
          }
        })
        .catch(() => {});
    }
  }, []);
  const [modifiedFiles, setModifiedFiles] = useState<string[]>([]);
  const [showDiffCard, setShowDiffCard] = useState(false);

  // Layout states for Halyard WorkbenchShell & IDE panels
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(() => {
    try { return localStorage.getItem('ttg_shell_sidebar_collapsed') === 'true'; } catch { return false; }
  });
  const [focusMode, setFocusMode] = useState<boolean>(false);
  const handleSidebarCollapsedChange = useCallback((next: boolean) => {
    setSidebarCollapsed(next);
    try { localStorage.setItem('ttg_shell_sidebar_collapsed', String(next)); } catch {}
  }, []);

  // BUG-UI-02 + V3 Section 5: Scoped DetailsDrawer + Dynamic Auto-Open Activity Panel
  const [detailsByScope, setDetailsByScope] = useState<Record<string, DetailsDrawerPayload | null>>({});
  const [detailsPinned, setDetailsPinned] = useState<boolean>(false);
  const [timelineDrawerOpen, setTimelineDrawerOpen] = useState<boolean>(false);
  const [autoOpenActivity, setAutoOpenActivity] = useState<boolean>(() => {
    try { return localStorage.getItem('ttg_auto_open_activity') !== 'false'; } catch { return true; }
  });
  const handleToggleAutoOpenActivity = useCallback((next: boolean) => {
    setAutoOpenActivity(next);
    try { localStorage.setItem('ttg_auto_open_activity', String(next)); } catch {}
  }, []);
  const dismissedActivityTurnRef = useRef<string | null>(null);
  const lastActivityTurnKeyRef = useRef<string>('');
  const [previousMode, setPreviousMode] = useState<AppMode>('vibe');
  const activeDetailsScope = mode === 'vibe' || mode === 'ide' ? `${mode}:${currentSessionId}` : mode;
  const routeMeta = WORKSPACE_ROUTES[mode] || WORKSPACE_ROUTES.vibe;
  const activeDetailsPayload = routeMeta.supportsInspector ? (detailsByScope[activeDetailsScope] ?? null) : null;

  // Auto-open Activity Panel once per executing turn when tools/agents start (respecting manual dismissal)
  useEffect(() => {
    if (mode !== 'vibe' || !autoOpenActivity) return;
    const isThisSessionRunning = chatLoading && currentSessionId === runningSessionId;
    if (!isThisSessionRunning) return;
    const turnKey = `${currentSessionId}:${chatMessages.length}`;
    if (lastActivityTurnKeyRef.current !== turnKey) {
      lastActivityTurnKeyRef.current = turnKey;
      dismissedActivityTurnRef.current = null;
    }
    if ((liveToolCalls.length > 0 || Boolean(livePlan)) && dismissedActivityTurnRef.current !== turnKey) {
      setTimelineDrawerOpen(true);
    }
  }, [mode, autoOpenActivity, chatLoading, currentSessionId, runningSessionId, chatMessages.length, liveToolCalls.length, livePlan]);

  const setScopedDetailsPayload = useCallback(
    (next: DetailsDrawerPayload | null | ((prev: DetailsDrawerPayload | null) => DetailsDrawerPayload | null)) => {
      setTimelineDrawerOpen(false);
      setDetailsByScope((prev) => {
        const current = prev[activeDetailsScope] ?? null;
        const resolved = typeof next === 'function' ? next(current) : next;
        return { ...prev, [activeDetailsScope]: resolved };
      });
    },
    [activeDetailsScope]
  );

  // Close non-pinned drawer when switching sessions or modes
  useEffect(() => {
    if (!detailsPinned) {
      setTimelineDrawerOpen(false);
    }
  }, [mode, currentSessionId, detailsPinned]);

  // BUG-UI-01 FIX: Assistant contextual session bridge for AppSidebar
  const [assistantSessions, setAssistantSessions] = useState<SidebarSessionItem[]>([]);
  const [currentAssistantSessionId, setCurrentAssistantSessionId] = useState<string>('');
  const handleAssistantSessionsSync = useCallback((rows: SidebarSessionItem[], activeId: string) => {
    setAssistantSessions(rows);
    setCurrentAssistantSessionId(activeId);
  }, []);

  const [researchSubLab, setResearchSubLab] = useState<'experiments' | 'living' | 'causal' | 'resumable'>('experiments');
  const [focusedExperimentId, setFocusedExperimentId] = useState<string>('');
  const [researchSessionsByChat, setResearchSessionsByChat] = useState<Record<string, any>>({});
  const [autoOpenResearchLab, setAutoOpenResearchLab] = useState<boolean>(() => {
    try { return localStorage.getItem('ttg_auto_open_research_lab') === 'true'; } catch { return false; }
  });

  // BLK-01 + Phase 9 Pre-Gate: Scoped pending tool approval queue bound to requestId, sessionId,
  // workspace path, AND monotonic workspace generation (prevents A -> B -> A stale approval reuse).
  type ScopedApprovalRequest = {
    requestId: string;
    sessionId: string;
    workspace: string;
    workspaceGen: number;
    toolName: string;
    args: any;
    reason: string;
  };
  const [pendingApprovals, setPendingApprovals] = useState<ScopedApprovalRequest[]>([]);
  const resolvedApprovalIdsRef = useRef<Set<string>>(new Set());
  const workspaceRef = useRef<string>('');
  const workspaceGenRef = useRef<number>(1);
  const [workspaceGen, setWorkspaceGen] = useState<number>(1);
  useEffect(() => {
    const prev = workspaceRef.current;
    workspaceRef.current = workspace;
    if (prev && prev !== workspace) {
      const nextGen = workspaceGenRef.current + 1;
      workspaceGenRef.current = nextGen;
      setWorkspaceGen(nextGen);
      // Clear stale approvals from previous workspace generation (even if switching A -> B -> A).
      setPendingApprovals((list) => list.filter((item) => item.workspaceGen === nextGen));
    }
  }, [workspace]);

  const activePendingApproval = (() => {
    const match = pendingApprovals.find(
      (item) => item.sessionId === currentSessionId && item.workspace === workspace && item.workspaceGen === workspaceGen
    );
    if (!match) return null;
    return {
      requestId: match.requestId,
      toolName: match.toolName,
      args: match.args,
      reason: match.reason,
    };
  })();

  const resolveScopedToolApproval = useCallback(async (approved: boolean) => {
    const target = pendingApprovals.find(
      (item) => item.sessionId === currentSessionId && item.workspace === workspace && item.workspaceGen === workspaceGen
    );
    if (!target || !target.requestId) return;
    if (resolvedApprovalIdsRef.current.has(target.requestId)) return;
    resolvedApprovalIdsRef.current.add(target.requestId);
    setPendingApprovals((prev) => prev.filter((item) => item.requestId !== target.requestId));
    try {
      await WailsService.resolveToolApproval(target.requestId, approved);
    } catch (err) {
      console.error('[Approval UI] resolveToolApproval failed:', err);
    }
  }, [pendingApprovals, currentSessionId, workspace, workspaceGen]);

  // Subscribe to real Go backend research:session_event (Vibe <-> Research Lab live sync)
  useEffect(() => {
    const runtime = (window as any).runtime;
    const off = runtime?.EventsOn?.('research:session_event', (ev: any) => {
      if (!ev || !ev.researchId) return;
      const chatId = ev.chatSessionId || currentSessionIdRef.current;
      if (chatId) {
        setResearchSessionsByChat((prev) => ({ ...prev, [chatId]: ev }));
      }
      if (ev.experimentId) {
        setFocusedExperimentId(ev.experimentId);
      }
      if (ev.status === 'RUNNING' && autoOpenResearchLab) {
        const labMap: Record<string, 'experiments' | 'living' | 'causal' | 'resumable'> = {
          living: 'living',
          causal: 'causal',
          experiments: 'experiments',
          learning: 'resumable',
        };
        if (labMap[ev.lab]) setResearchSubLab(labMap[ev.lab]);
        setMode('research');
      }
    });
    return () => off?.();
  }, [autoOpenResearchLab]);

  // Hydrate persisted research session link for active Vibe session from SQLite backend
  useEffect(() => {
    const listFn = (window as any).go?.main?.App?.ListResearchSessions;
    if (typeof listFn !== 'function' || !currentSessionId) return;
    let alive = true;
    listFn(currentSessionId)
      .then((rows: any[]) => {
        if (!alive || !Array.isArray(rows) || rows.length === 0) return;
        setResearchSessionsByChat((prev) => ({ ...prev, [currentSessionId]: rows[0] }));
      })
      .catch(() => {});
    return () => { alive = false; };
  }, [currentSessionId]);

  const activeResearchSession = researchSessionsByChat[currentSessionId] || null;

  const handleOpenResearchFromVibe = useCallback((ev: any) => {
    const labMap: Record<string, 'experiments' | 'living' | 'causal' | 'resumable'> = {
      living: 'living',
      causal: 'causal',
      experiments: 'experiments',
      learning: 'resumable',
    };
    if (ev?.lab && labMap[ev.lab]) setResearchSubLab(labMap[ev.lab]);
    if (ev?.experimentId) setFocusedExperimentId(ev.experimentId);
    setPreviousMode('vibe');
    setMode('research');
  }, []);
  const [showLeftSidebar, setShowLeftSidebar] = useState(true);
  const [showTerminal, setShowTerminal] = useState(true);
  const [showRightChat, setShowRightChat] = useState(false);

  useEffect(() => {
    const chatVisible = mode !== 'ide' || showRightChat;
    (window as any).go?.main?.App?.AssistantCall?.('notch_chat_visible', JSON.stringify({ enabled: chatVisible }))?.catch?.(() => {});
  }, [mode, showRightChat]);

  const abortControllerRef = useRef<AbortController | null>(null);
  const messageQueueRef = useRef<{ text: string; promptWithImages: string; images: string[]; files?: string[] }[]>([]);

  useEffect(() => { const refresh = () => { void WailsService.getRegisteredTools().then(setTools).catch(console.error); }; window.addEventListener('ttgide-tools-changed', refresh); return () => window.removeEventListener('ttgide-tools-changed', refresh); }, []);

  // Modals / Settings Workspace state (V3 Section 10: Settings is a first-class workspace)
  const [showCommandPalette, setShowCommandPalette] = useState(false);
  const [settingsTab, setSettingsTab] = useState<any>('providers');
  const handleOpenSettings = (tab?: any) => {
    if (tab) setSettingsTab(tab);
    if (mode !== 'settings') setPreviousMode(mode);
    setMode('settings');
  };

  // Hiển thị thông báo toast tạm thời
  const showToast = (msg: string) => {
    setNotification(msg);
    setTimeout(() => setNotification(null), 4000);
  };

  // Khởi tạo và lắng nghe cập nhật chủ đề màu sắc giao diện tức thì (Đảm bảo lưu vĩnh viễn qua SQLite)
  useEffect(() => {
    const themes = Object.fromEntries(THEME_PRESETS.map(theme=>[theme.id,theme]));

    const MANAGED_VARS = [
      '--ttg-bg-base', '--ttg-bg-sidebar', '--ttg-bg-surface', '--ttg-border-default', '--ttg-accent',
      '--ag-bg-base', '--ag-bg-surface', '--ag-bg-sidebar', '--ag-bg-activity', '--ag-bg-card', '--ag-bg-input',
      '--ag-border', '--ag-border-subtle', '--ag-border-strong', '--ag-blue', '--ag-cyan', '--ag-blue-light', '--ag-blue-hover',
      '--wb-bg', '--wb-panel', '--wb-surface', '--wb-line', '--wb-accent',
      '--vibe-bg', '--vibe-sidebar', '--vibe-panel', '--vibe-border', '--vibe-accent',
      '--asst-bg', '--asst-sidebar', '--asst-surface', '--asst-border', '--asst-cyan',
      '--ag-bg-card-hover', '--ag-bg-hover', '--ag-bg-active',
    ];

    const renderCssVars = (themeId: string, customBg?: string | null, customSurface?: string | null, customBorder?: string | null, customAccent?: string | null) => {
      const normalizedId = themeId || 'halyard-dark';
      const preset = themes[normalizedId];
      const effectiveMode = resolveEffectiveAppearance(preset?.mode || (normalizedId === 'light' ? 'light' : 'dark'));

      document.documentElement.setAttribute('data-theme', effectiveMode);
      document.documentElement.setAttribute('data-theme-preset', normalizedId);
      document.body.classList.toggle('theme-light', effectiveMode === 'light');
      document.body.classList.toggle('theme-dark', effectiveMode === 'dark');

      // Halyard native presets rely purely on design-system.css tokens (no inline overrides)
      if (normalizedId === 'halyard-dark' || normalizedId === 'halyard-light' || normalizedId === 'halyard-system' || normalizedId === 'light' || normalizedId === 'dark') {
        MANAGED_VARS.forEach((v) => document.documentElement.style.removeProperty(v));
        document.body.style.removeProperty('background-color');
        return;
      }

      const bg = (normalizedId !== 'custom' && preset ? preset.bg : customBg) || '#151517';
      const surface = (normalizedId !== 'custom' && preset ? preset.surface : customSurface) || '#1b1b1c';
      const border = (normalizedId !== 'custom' && preset ? preset.border : customBorder) || 'rgba(255, 255, 255, 0.11)';
      const accent = (normalizedId !== 'custom' && preset ? preset.accent : customAccent) || '#679efe';

      document.documentElement.style.setProperty('--ttg-bg-base', bg);
      document.documentElement.style.setProperty('--ttg-bg-sidebar', surface);
      document.documentElement.style.setProperty('--ttg-border-default', border);
      document.documentElement.style.setProperty('--ttg-accent', accent);
      document.body.style.backgroundColor = bg;
    };

    // 1. Áp dụng ngay lập tức từ localStorage nếu có sẵn (mặc định: halyard-dark)
    const initThemeId = localStorage.getItem('ttgide_theme_color') || 'halyard-dark';
    const initBg = localStorage.getItem('ttgide_custom_bg');
    const initSurface = localStorage.getItem('ttgide_custom_surface');
    const initBorder = localStorage.getItem('ttgide_custom_border');
    const initAccent = localStorage.getItem('ttgide_custom_accent');
    renderCssVars(initThemeId, initBg, initSurface, initBorder, initAccent);

    // 2. Nạp cấu hình bền vững từ SQLite backend (tránh mất khi đóng ứng dụng)
    const loadFromSQLite = async () => {
      try {
        const [dbTheme, dbBg, dbSurface, dbBorder, dbAccent] = await Promise.all([
          WailsService.getSetting('ttgide_theme_color'),
          WailsService.getSetting('ttgide_custom_bg'),
          WailsService.getSetting('ttgide_custom_surface'),
          WailsService.getSetting('ttgide_custom_border'),
          WailsService.getSetting('ttgide_custom_accent'),
        ]);

        const activeTheme = dbTheme || initThemeId;
        const activeBg = dbBg || initBg;
        const activeSurface = dbSurface || initSurface;
        const activeBorder = dbBorder || initBorder;
        const activeAccent = dbAccent || initAccent;

        if (dbTheme) localStorage.setItem('ttgide_theme_color', dbTheme);
        if (dbBg) localStorage.setItem('ttgide_custom_bg', dbBg);
        if (dbSurface) localStorage.setItem('ttgide_custom_surface', dbSurface);
        if (dbBorder) localStorage.setItem('ttgide_custom_border', dbBorder);
        if (dbAccent) localStorage.setItem('ttgide_custom_accent', dbAccent);

        renderCssVars(activeTheme, activeBg, activeSurface, activeBorder, activeAccent);
      } catch (e) {
        console.warn('Lỗi nạp theme từ SQLite:', e);
      }
    };

    loadFromSQLite();

    const handleUpdate = (e: any) => {
      const d = e.detail;
      if (d) {
        renderCssVars(d.id, d.bg, d.surface, d.border, d.accent);
      } else {
        const tId = localStorage.getItem('ttgide_theme_color') || 'halyard-dark';
        const bg = localStorage.getItem('ttgide_custom_bg');
        const s = localStorage.getItem('ttgide_custom_surface');
        const b = localStorage.getItem('ttgide_custom_border');
        const a = localStorage.getItem('ttgide_custom_accent');
        renderCssVars(tId, bg, s, b, a);
      }
    };

    const mediaQuery = typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-color-scheme: light)') : null;
    const handleSystemChange = () => {
      const current = localStorage.getItem('ttgide_theme_color') || 'halyard-dark';
      if (current === 'halyard-system') {
        renderCssVars('halyard-system');
      }
    };

    window.addEventListener('ttgide_theme_updated', handleUpdate);
    mediaQuery?.addEventListener?.('change', handleSystemChange);
    return () => {
      window.removeEventListener('ttgide_theme_updated', handleUpdate);
      mediaQuery?.removeEventListener?.('change', handleSystemChange);
    };
  }, []);

  // Nạp danh sách file trong workspace và bảo lưu tệp đang chọn (không tự ý nhảy về README.md)
  const loadFiles = useCallback(async (preserveFile?: string) => {
    try {
      const fileListStr = await WailsService.listFiles();
      const parsed = fileListStr
        .split('\n')
        .map((f) => f.trim())
        .filter((f) => f.length > 0);
      setFiles(parsed);

      if (parsed.length > 0) {
        setActiveFile((prevActive) => {
          const candidate = preserveFile || prevActive;
          if (!candidate) return '';

          const normCand = candidate.replace(/\\/g, '/');
          const matched = parsed.find((p) => {
            const normP = p.replace(/\\/g, '/');
            return normP === normCand || normCand.endsWith('/' + normP) || normP.endsWith('/' + normCand) || normP.split('/').pop() === normCand.split('/').pop();
          });
          const target = matched || candidate;
          WailsService.readFile(target).then((content) => applyObservedContent(target, content)).catch(() => {});
          return target;
        });
      }
    } catch (e) {
      console.error('Không thể nạp danh sách tệp:', e);
    }
  }, []);

  // Chuyển đổi workspace sang thư mục mới
  const switchWorkspace = useCallback(async (newPath: string) => {
    if (!newPath || !newPath.trim()) return;
    const cleanPath = newPath.trim();
    if (workspace && (cleanPath === workspace || cleanPath.replace(/[/\\]+$/, '') === workspace.replace(/[/\\]+$/, ''))) {
      return;
    }
    try {
      await WailsService.setWorkspace(cleanPath);
      setWorkspace(cleanPath);
      if (!/[\\/]build[\\/]bin$/i.test(cleanPath)) {
        try { localStorage.setItem('ttgide_last_workspace', cleanPath); } catch {}
      }

      const fileListStr = await WailsService.listFiles();
      const parsed = fileListStr
        .split('\n')
        .map((f) => f.trim())
        .filter((f) => f.length > 0);
      setFiles(parsed);

      setActiveFile('');
      setFileContent('');

      const cps = await WailsService.listCheckpoints();
      setCheckpoints(cps);
    } catch (err) {
      console.error('Lỗi khi chuyển workspace:', err);
      showToast(`Lỗi khi mở thư mục: ${err}`);
    }
  }, [workspace]);

  // Mở hộp thoại chọn thư mục dự án
  const handleOpenProjectFolder = async () => {
    try {
      const selected = await WailsService.openProjectDialog();
      if (selected) {
        await switchWorkspace(selected);
        const folderName = selected.split(/[/\\]/).pop() || selected;
        showToast(`Đã mở dự án: ${folderName}`);
      }
    } catch (err) {
      console.error('Lỗi khi mở hộp thoại:', err);
    }
  };

  // Khởi tạo ứng dụng & nạp toàn bộ dữ liệu từ backend Go
  useEffect(() => {
    const initApp = async () => {
      try {
        const currentMode = await WailsService.getMode();
        if (currentMode) setMode(currentMode);

        const ws = await WailsService.getWorkspace();
        if (ws) {
          const cleanWs = ws.trim();
          const savedWs = (() => { try { return localStorage.getItem('ttgide_last_workspace') || ''; } catch { return ''; } })();
          // V3 Section 15: If launched from build/bin fallback, restore last valid user workspace
          if (/[\\/]build[\\/]bin$/i.test(cleanWs) && savedWs && !/[\\/]build[\\/]bin$/i.test(savedWs)) {
            await WailsService.setWorkspace(savedWs).catch(() => {});
            setWorkspace(savedWs);
          } else {
            setWorkspace(cleanWs);
            if (!/[\\/]build[\\/]bin$/i.test(cleanWs)) {
              try { localStorage.setItem('ttgide_last_workspace', cleanWs); } catch {}
            }
          }
        }

        await loadFiles();

        const cps = await WailsService.listCheckpoints();
        setCheckpoints(cps);

        const toolDefs = await WailsService.getRegisteredTools();
        setTools(toolDefs);

        const loadedSkills = await WailsService.getSkills();
        setSkills(loadedSkills);

        const pm = await WailsService.getPermissionMode();
        if (pm) setPermissionMode(pm as PermissionMode);
      } catch (e) {
        console.error('Lỗi khởi tạo TTG IDE App:', e);
      }
    };

    initApp();

    const unsubWs = WailsService.onWorkspaceChanged(async (newWs) => {
      if (!newWs) return;
      const clean = newWs.trim();
      setWorkspace(clean);
      try {
        const fileListStr = await WailsService.listFiles();
        const parsed = fileListStr
          .split('\n')
          .map((f) => f.trim())
          .filter((f) => f.length > 0);
        setFiles(parsed);
        const cps = await WailsService.listCheckpoints();
        setCheckpoints(cps);
        const folderName = clean.split(/[/\\]/).pop() || clean;
        showToast(`Đã mở thư mục: ${folderName}`);
      } catch (e) {
        console.error('Lỗi khi nạp lại workspace sau khi kéo thả:', e);
      }
    });

    // Lắng nghe sự kiện Wails OnFileDrop trực tiếp từ hệ thống
    const handleSystemDrop = async (x: number, y: number, paths: string[]) => {
      if (paths && paths.length > 0) {
        const target = paths[0];
        // 1. Nếu thả vào khu vực khung chat (AgentChatPanel hoặc VibeMode) -> Bắn sự kiện đính kèm vào chat
        const elem = document.elementFromPoint(x, y);
        if (elem?.closest?.('.chat-drop-zone, .agent-chat-panel, .vibe-chat-panel, form, textarea, [data-chat-panel]')) {
          window.dispatchEvent(new CustomEvent('ttgide-chat-drop', { detail: { path: target, paths } }));
          return;
        }

        // 2. Nếu là file code/văn bản/ảnh đơn lẻ -> Mở trong Editor thay vì đổi toàn bộ Workspace
        const ext = target.split('.').pop()?.toLowerCase() || '';
        const singleFileExts = ['py', 'js', 'ts', 'tsx', 'jsx', 'go', 'html', 'css', 'json', 'md', 'txt', 'png', 'jpg', 'jpeg', 'webp', 'gif'];
        if (singleFileExts.includes(ext)) {
          handleSelectFile(target);
          setMode('ide');
          showToast(`Đã mở tệp: ${target.split(/[/\\]/).pop()}`);
          return;
        }

        // 3. Nếu là thư mục dự án -> Chuyển workspace
        await switchWorkspace(target);
        const folderName = target.split(/[/\\]/).pop() || target;
        showToast(`Đã mở thư mục: ${folderName}`);
      }
    };

    const runtime = (window as any).runtime;
    if (runtime?.OnFileDrop) {
      runtime.OnFileDrop(handleSystemDrop, false);
    }
    const unsubOsDrop = runtime?.EventsOn?.('os:file-drop', (data: any) => {
      if (data?.paths) {
        handleSystemDrop(data.x || 0, data.y || 0, data.paths);
      }
    });

    const unsubAgent = WailsService.onAgentEvent((evt: AgentEvent) => {
      console.log('[Agent Event]:', evt);
      if (evt?.type === 'model_rotated' && evt?.payload) {
        const p = evt.payload as any;
        const nextId = p.toModelId || p.toModel;
        if (nextId) {
          setSelectedModel(nextId);
          try {
            localStorage.setItem('ttgide_selected_model', nextId);
          } catch {}
        }
        const msg = `🔄 Model ${p.fromModel || 'cũ'} bị giới hạn/lỗi (${p.reason || 'limit'}) → Đã tự xoay sang ${p.toModel || nextId} và tiếp tục chat!`;
        setLiveStatus(msg);
        showToast(msg);
        return;
      }
      if (!evt?.sessionId || evt.sessionId.startsWith('tg_chat_') || evt.sessionId.startsWith('cron_')) return;
      if (!evt.sessionId.startsWith('sess_')) return;
      if (evt.type === 'approval_required' && evt.payload) {
        const p = evt.payload as any;
        const reqId = String(p.requestId || p.request_id || '').trim();
        if (!reqId || resolvedApprovalIdsRef.current.has(reqId)) return;
        const entry: ScopedApprovalRequest = {
          requestId: reqId,
          sessionId: evt.sessionId,
          workspace: workspaceRef.current,
          workspaceGen: workspaceGenRef.current,
          toolName: String(p.toolName || p.tool_name || p.tool || 'tool'),
          args: p.args ?? p.arguments ?? {},
          reason: String(p.reason || p.description || 'Công cụ yêu cầu xác nhận từ người dùng.'),
        };
        setPendingApprovals((prev) => {
          if (prev.some((x) => x.requestId === reqId)) return prev;
          return [...prev, entry];
        });
        return;
      }
      if (evt.type === 'status') {
        const status = String(evt.payload || '').toLowerCase();
        if (['planning', 'executing', 'verifying', 'repairing'].includes(status)) {
          setRunningSessionId(evt.sessionId);
          setChatLoading(true);
          setLiveStatus(String(evt.payload));
        } else if (['success', 'failed', 'rolled_back', 'cancelled', 'canceled'].includes(status)) {
          setPendingApprovals((prev) => prev.filter((item) => item.sessionId !== evt.sessionId));
          setRunningSessionId((current) => {
            if (current === evt.sessionId) {
              setChatLoading(false);
              setLiveStatus(null);
            }
            return current === evt.sessionId ? null : current;
          });
        }
      }
    });
    const unsubTelegramActivity = runtime?.EventsOn?.('telegram:activity', (data: any) => {
      const sessionId = data?.sessionID;
      if (sessionId && sessionId === currentSessionIdRef.current) {
        const sender = data.type === 'message_received' ? 'user' : 'agent';
        if (data.type === 'message_received' || data.type === 'message_completed' || data.type === 'message_failed') {
          const text = data.type === 'message_failed' ? `⚠️ ${data.text || 'Lỗi khi xử lý tin nhắn Telegram.'}` : data.text;
          const message: UnifiedMessage = {
            id: data.messageID || `telegram_${Date.now()}`,
            sender,
            text: text || '',
            images: Array.isArray(data.images) ? data.images : undefined,
            timestamp: data.time || new Date().toISOString(),
          };
          setChatMessages((previous) => previous.some((item) => item.id === message.id) ? previous : [...previous, message]);
        }
      }
      if (sessionId) loadSessions();
    });

    // Toàn bộ phím tắt bàn phím toàn cục
    const handleKeyDown = (e: KeyboardEvent) => {
      // Ctrl+Shift+P: Command Palette
      if ((e.ctrlKey || e.metaKey) && e.shiftKey && e.key.toLowerCase() === 'p') {
        e.preventDefault();
        setShowCommandPalette((prev) => !prev);
      }
      // Ctrl+,: Toggle Settings Workspace
      else if ((e.ctrlKey || e.metaKey) && e.key === ',') {
        e.preventDefault();
        setMode((prev) => {
          if (prev === 'settings') return previousMode === 'settings' ? 'vibe' : previousMode;
          setPreviousMode(prev);
          return 'settings';
        });
      }
      // Ctrl+1: IDE Mode
      else if ((e.ctrlKey || e.metaKey) && e.key === '1') {
        e.preventDefault();
        handleModeChange('ide');
      }
      // Ctrl+2: AI Workspace Mode
      else if ((e.ctrlKey || e.metaKey) && e.key === '2') {
        e.preventDefault();
        handleModeChange('vibe');
      }
      // Ctrl+3: Multi-AI Mode
      else if ((e.ctrlKey || e.metaKey) && e.key === '3') {
        e.preventDefault();
        handleModeChange('multi-ai');
      }
      // Ctrl+4: Research Lab
      else if ((e.ctrlKey || e.metaKey) && e.key === '4') {
        e.preventDefault();
        handleModeChange('research');
      }
      // Ctrl+M: Cycle Modes (IDE -> AI -> Multi-AI -> IDE)
      else if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'm') {
        e.preventDefault();
        setMode((prev) => (prev === 'vibe' ? 'ide' : prev === 'ide' ? 'multi-ai' : 'vibe'));
      }
      // Ctrl+\: Toggle Focus Mode (ẩn/hiện toàn bộ sidebar)
      else if ((e.ctrlKey || e.metaKey) && e.key === '\\') {
        e.preventDefault();
        setFocusMode((prev) => !prev);
      }
      // Ctrl+O: Open Folder
      else if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'o') {
        e.preventDefault();
        handleOpenProjectFolder();
      }
    };
    window.addEventListener('keydown', handleKeyDown);

    const handleSwitchModeEvent = (e: any) => {
      if (e.detail) {
        handleModeChange(e.detail);
      }
    };
    window.addEventListener('ttgide_switch_mode', handleSwitchModeEvent);

    return () => {
      unsubWs();
      unsubAgent();
      unsubTelegramActivity?.();
      window.removeEventListener('keydown', handleKeyDown);
      window.removeEventListener('ttgide_switch_mode', handleSwitchModeEvent);
    };
  }, [loadFiles, switchWorkspace]);

  // Kéo thả dự án trực tiếp vào cửa sổ App
  const handleDragOver = (e: React.DragEvent) => {
    // 1. Kéo tệp nội bộ IDE (sidebar vào chat hoặc editor) -> Tuyệt đối không bật workspace overlay
    if (e.dataTransfer?.types?.includes('application/x-ttgide-file')) {
      if (isDraggingOver) setIsDraggingOver(false);
      return;
    }
    // 2. Kéo vào vùng chat, form nhập liệu hoặc editor -> Không hiển thị workspace overlay
    if ((e.target as HTMLElement)?.closest?.('.chat-drop-zone, .agent-chat-panel, .vibe-chat-panel, form, textarea, input, .editor-container, [data-chat-panel]')) {
      if (isDraggingOver) setIsDraggingOver(false);
      return;
    }
    // 3. Chỉ kích hoạt nếu kéo từ hệ điều hành bên ngoài
    if (!e.dataTransfer?.types?.includes('Files')) {
      if (isDraggingOver) setIsDraggingOver(false);
      return;
    }
    e.preventDefault();
    e.stopPropagation();
    if (!isDraggingOver) setIsDraggingOver(true);
  };

  const handleDragLeave = (e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    if (e.currentTarget.contains(e.relatedTarget as Node)) return;
    setIsDraggingOver(false);
  };

  const handleDrop = async (e: React.DragEvent) => {
    // Nếu drop vào khu vực chat hoặc là tệp nội bộ -> Bỏ qua cho drop handler con xử lý
    if (
      e.dataTransfer?.types?.includes('application/x-ttgide-file') ||
      (e.target as HTMLElement)?.closest?.('.chat-drop-zone, .agent-chat-panel, .vibe-chat-panel, form, textarea, input, .editor-container, [data-chat-panel]')
    ) {
      setIsDraggingOver(false);
      return;
    }
    e.preventDefault();
    e.stopPropagation();
    setIsDraggingOver(false);

    const handleDroppedTarget = async (target: string) => {
      const ext = target.split('.').pop()?.toLowerCase() || '';
      const singleFileExts = ['py', 'js', 'ts', 'tsx', 'jsx', 'go', 'html', 'css', 'json', 'md', 'txt', 'png', 'jpg', 'jpeg', 'webp', 'gif'];
      if (singleFileExts.includes(ext)) {
        handleSelectFile(target);
        setMode('ide');
        showToast(`Đã mở tệp: ${target.split(/[/\\]/).pop()}`);
        return;
      }
      await switchWorkspace(target);
      const folderName = target.split(/[/\\]/).pop() || target;
      showToast(`Đã mở thư mục dự án: ${folderName}`);
    };

    try {
      // 1. Thử giải mã đường dẫn file/folder tuyệt đối qua Wails ResolveFilePaths
      const runtime = (window as any).runtime;
      if (runtime?.ResolveFilePaths && e.dataTransfer.files.length > 0) {
        const resolvedPaths = await runtime.ResolveFilePaths(e.dataTransfer.files);
        if (resolvedPaths && resolvedPaths.length > 0 && resolvedPaths[0]) {
          await handleDroppedTarget(resolvedPaths[0]);
          return;
        }
      }
    } catch (err) {
      console.warn('Wails ResolveFilePaths warning:', err);
    }

    // 2. Dự phòng qua file.path nếu trình duyệt hỗ trợ
    const droppedFiles = e.dataTransfer.files;
    if (droppedFiles && droppedFiles.length > 0) {
      const firstFile = droppedFiles[0] as any;
      const droppedPath = firstFile.path;
      if (droppedPath) {
        await handleDroppedTarget(droppedPath);
      }
    }
  };

  const handleSelectFile = async (filePath: string) => {
    editorDiagnostic('EDITOR_OPEN_REQUESTED', { file: filePath.split(/[/\\]/).pop(), bridgeReady: typeof (window as any).go?.main?.App?.OpenEditorBuffer === 'function' });
    if(filePath !== activeFileRef.current) setEditorConflict(null);
    const selection = ++editorSelection.current;
    setActiveFile(filePath); setEditorWritable(false);
    if (!filePath || isBinaryFile(filePath)) { setFileContent(''); return; }
    try {
      editorDiagnostic('FILE_LOAD_STARTED');
      const buffer = await editorClient.current.open(filePath);
      if (selection !== editorSelection.current) return;
      setFileContent(buffer.content); setEditorWritable(true);
      editorDiagnostic('FILE_LOAD_SUCCEEDED', { characters: buffer.content.length });
    } catch (error) {
      editorDiagnostic('FILE_LOAD_FAILED', { error: String(error) });
      if (selection !== editorSelection.current) return;
      setFileContent(editorClient.current.draft(filePath) ?? await WailsService.readFile(filePath).catch(() => ''));
      showToast(`Không thể cấp quyền sửa tệp: ${String(error)}`);
    }
  };

  const handleOpenFile = useCallback((filePath: string, lineOrRange?: any) => {
    if (!filePath || !filePath.trim()) return;
    const cleanPath = filePath.trim();

    // Tệp văn phòng / PDF / nén / media: mở trực tiếp bằng ứng dụng mặc định trên máy
    if (/\.(?:docx|doc|pdf|xlsx|xls|pptx|ppt|zip|rar|7z|mp3|mp4|wav)$/i.test(cleanPath)) {
      const openArtifact = (window as any).go?.main?.App?.AssistantOpenArtifact;
      if (typeof openArtifact === 'function') {
        void openArtifact(cleanPath);
        return;
      }
    }

    // Loại trừ thư mục (không có phần mở rộng hoặc kết thúc bằng / hay \)
    const isFolder = !cleanPath.includes('.') || cleanPath.endsWith('/') || cleanPath.endsWith('\\');
    if (isFolder) {
      setMode('ide');
      return;
    }

    handleSelectFile(cleanPath);

    if (lineOrRange) {
      if (typeof lineOrRange === 'number') {
        setActiveHighlight({ filePath: cleanPath, startLine: lineOrRange, endLine: lineOrRange });
      } else if (typeof lineOrRange === 'object' && lineOrRange.startLine) {
        setActiveHighlight({ ...lineOrRange, filePath: cleanPath });
      }
    } else {
      setActiveHighlight(null);
    }

    setMode('ide');
  }, []);

  useEffect(() => {
    const onOpenSource = (ev: Event) => {
      const detail = (ev as CustomEvent<{ file?: string; line?: number }>).detail;
      if (detail?.file) {
        handleOpenFile(detail.file, detail.line);
      }
    };
    window.addEventListener('ttgide-open-source', onOpenSource);
    return () => window.removeEventListener('ttgide-open-source', onOpenSource);
  }, [handleOpenFile]);

  const handleAcceptChange = useCallback((filePath?: string) => {
    setActiveHighlight(null);
  }, []);

  const handleSaveFile = async (path: string, content: string) => {
    try {
      const buffer = await editorClient.current.save(path, content);
      if(!buffer.dirty) setEditorConflict(null);
      if (activeFileRef.current === path) setFileContent(buffer.content);
      await loadFiles(path);
      showToast(`Đã lưu tệp: ${path.split(/[/\\]/).pop()}`);
    } catch (error) {
      setEditorConflict(String(error));
      showToast(`Xung đột khi lưu; bản chưa lưu được giữ lại: ${String(error)}`);
      throw error;
    }
  };

  const resolveEditorConflict = async (decision: 'reload'|'rebase') => {
    window.dispatchEvent(new Event('ttgide-editor-suspend'));setEditorWritable(false);
    try { const buffer=await editorClient.current.resolve(activeFileRef.current,decision);setFileContent(buffer.content);setEditorConflict(null);setEditorWritable(true); }
    catch(error) {setEditorConflict(String(error));}
  };
  const handleModeChange = async (newMode: AppMode) => {
    window.dispatchEvent(new Event('ttgide-editor-suspend')); setEditorWritable(false); await editorClient.current.releaseClean();
    setMode(newMode);
    if (newMode === 'ide' && activeFileRef.current) await handleSelectFile(activeFileRef.current);
    await WailsService.setMode(newMode);
  };

  const handleTriggerAgent = async (prompt: string, verifyCmd?: string, sessionId?: string, extraFiles?: string[]): Promise<Plan> => {
    const sid = sessionId || `session_${Date.now()}`;

    // Extract explicit @file mentions deterministically without natural-language intent guessing.
    const mentionedFiles = extractFileMentions(prompt);

    let filesToSend: string[] = [];
    if (extraFiles && extraFiles.length > 0) {
      for (const ef of extraFiles) {
        if (!filesToSend.includes(ef)) filesToSend.push(ef);
      }
    }
    for (const mf of mentionedFiles) {
      if (!filesToSend.includes(mf)) filesToSend.push(mf);
    }

    window.dispatchEvent(new Event('ttgide-editor-suspend')); setEditorWritable(false);
    await editorClient.current.releaseClean();
    let plan: Plan;
    try { plan = await WailsService.triggerAgent(
      sid,
      prompt,
      verifyCmd || '',
      filesToSend
    ); } finally { if (activeFileRef.current) await handleSelectFile(activeFileRef.current); }
    await loadFiles(activeFile);
    const cps = await WailsService.listCheckpoints();
    setCheckpoints(cps);
    return plan;
  };

  const handleNewFile = async () => {
    const name = window.prompt('Nhập tên tệp mới cần tạo (ví dụ: main.py hoặc helo.py):');
    if (name && name.trim()) {
      try {
        const clean = name.trim();
        await WailsService.saveFile(clean, '');
        await loadFiles(clean);
        await handleSelectFile(clean);
        showToast(`Đã tạo tệp: ${clean}`);
      } catch (e) {
        console.error('Lỗi tạo tệp:', e);
      }
    }
  };

  const handleRunTests = async () => {
    try {
      showToast('Đang chạy kiểm thử tự động (go test ./...)...');
      const out = await WailsService.runCommand('go test ./...');
      showToast(`Kiểm thử: ${out ? out.slice(0, 40) : 'Hoàn thành'}`);
    } catch (e) {
      console.error(e);
    }
  };

  // State cho hộp thoại Confirm Undo modal
  const [undoModalState, setUndoModalState] = useState<{
    isOpen: boolean;
    targetMsg?: UnifiedMessage;
    checkpointId?: string;
    modifiedFiles: string[];
    createdFiles: string[];
  }>({
    isOpen: false,
    modifiedFiles: [],
    createdFiles: [],
  });

  const openConfirmUndo = (msg?: UnifiedMessage, cpId?: string) => {
    // 1. Tìm checkpoint mục tiêu
    const targetCp = cpId
      ? checkpoints.find((c) => c.id === cpId)
      : checkpoints.find((c) => c.sessionId === currentSessionId) || checkpoints[0];

    let modFiles: string[] = targetCp?.modifiedFiles ? [...targetCp.modifiedFiles] : [];
    let creFiles: string[] = targetCp?.createdFiles ? [...targetCp.createdFiles] : [];

    // 2. Bổ sung từ modifiedFiles hiện hành nếu có
    if (modifiedFiles && modifiedFiles.length > 0) {
      for (const mf of modifiedFiles) {
        if (!modFiles.includes(mf) && !creFiles.includes(mf)) {
          modFiles.push(mf);
        }
      }
    }

    // 3. Nếu checkpoint chưa có danh sách, trích xuất từ msg.toolCalls
    if (modFiles.length === 0 && creFiles.length === 0) {
      const inspectCalls = msg?.toolCalls || (chatMessages.length > 0 ? chatMessages[chatMessages.length - 1]?.toolCalls : undefined);
      if (inspectCalls) {
        for (const tc of inspectCalls) {
          const p = tc.arguments?.path || tc.arguments?.TargetFile || tc.arguments?.targetFile;
          if (typeof p === 'string' && p.trim()) {
            const cleanP = p.trim();
            if (tc.name === 'write_file' || tc.name === 'create_file') {
              if (!creFiles.includes(cleanP) && !modFiles.includes(cleanP)) creFiles.push(cleanP);
            } else if (['edit_file', 'modify_file', 'replace_file_content', 'multi_replace_file_content'].includes(tc.name)) {
              if (!modFiles.includes(cleanP)) modFiles.push(cleanP);
            }
          }
        }
      }
    }

    // 3. Dự phòng qua targetCp.files
    if (modFiles.length === 0 && creFiles.length === 0 && targetCp?.files) {
      modFiles = [...targetCp.files];
    }

    setUndoModalState({
      isOpen: true,
      targetMsg: msg,
      checkpointId: targetCp?.id || cpId,
      modifiedFiles: modFiles,
      createdFiles: creFiles,
    });
  };

  const handleConfirmUndoAction = async () => {
    const { targetMsg, checkpointId } = undoModalState;
    setUndoModalState((prev) => ({ ...prev, isOpen: false }));

    if (chatLoading && runningSessionId === currentSessionId) {
      handleCancelChat();
    }
    setRunningSessionId(null);
    setChatLoading(false);
    setLiveStatus(null);
    setPendingQuestion(null);

    // 1. Rollback file bằng Checkpoint Manager
    const targetCpId = checkpointId || (checkpoints.length > 0 ? checkpoints[0].id : '');
    if (targetCpId) {
      try {
        await WailsService.rollback(targetCpId);
        const updatedCps = await WailsService.listCheckpoints();
        setCheckpoints(updatedCps);
      } catch (err) {
        console.error('Lỗi khi rollback files:', err);
      }
    }

    // 2. Hoàn tác tin nhắn
    let promptToRestore = '';
    if (targetMsg) {
      const targetId = targetMsg.id;
      const idx = chatMessages.findIndex((m) => m.id === targetId);
      if (idx >= 0) {
        if (targetMsg.sender === 'user') {
          promptToRestore = targetMsg.text;
          setChatMessages((prev) => prev.slice(0, idx));
          await WailsService.deleteMessagesFrom(currentSessionId, targetId).catch(() => {});
        } else {
          // Là agent message: xóa cả lượt agent và user prompt tương ứng
          const userIdx = idx > 0 && chatMessages[idx - 1]?.sender === 'user' ? idx - 1 : idx;
          promptToRestore = chatMessages[userIdx]?.text || '';
          setChatMessages((prev) => prev.slice(0, userIdx));
          await WailsService.deleteMessagesFrom(currentSessionId, chatMessages[userIdx].id).catch(() => {});
        }
      }
    } else if (chatMessages.length > 0) {
      // Rollback lượt cuối cùng
      const lastMsg = chatMessages[chatMessages.length - 1];
      const prevMsg = chatMessages.length > 1 ? chatMessages[chatMessages.length - 2] : null;
      if (lastMsg.sender === 'agent' && prevMsg?.sender === 'user') {
        promptToRestore = prevMsg.text;
        setChatMessages((prev) => prev.slice(0, -2));
        await WailsService.deleteMessagesFrom(currentSessionId, prevMsg.id).catch(() => {});
      } else {
        promptToRestore = lastMsg.text;
        setChatMessages((prev) => prev.slice(0, -1));
        await WailsService.deleteMessagesFrom(currentSessionId, lastMsg.id).catch(() => {});
      }
    }

    // 3. Phục hồi prompt vào ô nhập
    if (promptToRestore) {
      window.dispatchEvent(new CustomEvent('ttgide-restore-prompt', { detail: { text: promptToRestore } }));
    }

    // 4. Nạp lại file
    await loadFiles();
    if (activeFile) {
      await handleSelectFile(activeFile);
    }
    showToast('Đã hoàn tác tin nhắn và khôi phục toàn bộ mã nguồn.');
  };

  const handleRollback = (id?: string) => {
    openConfirmUndo(undefined, id);
  };

  const handleRollbackFilesOnly = async (cpId?: string) => {
    const targetCp = cpId
      ? checkpoints.find((c) => c.id === cpId)
      : checkpoints.find((c) => c.sessionId === currentSessionId) || (checkpoints.length > 0 ? checkpoints[0] : null);

    const targetCpId = targetCp?.id || (checkpoints.length > 0 ? checkpoints[0].id : '');
    if (targetCpId) {
      try {
        await WailsService.rollback(targetCpId);
        const updatedCps = await WailsService.listCheckpoints();
        setCheckpoints(updatedCps);
      } catch (err) {
        console.error('Lỗi khi rollback files:', err);
      }
    }

    await loadFiles();
    if (activeFile) {
      await handleSelectFile(activeFile);
    }
    showToast('Đã khôi phục toàn bộ file về trạng thái trước đó.');
  };

  // 1-Click Apply solution from Multi-AI directly into Monaco Editor
  const handleApplySolutionFromMultiAI = async (solutionText: string) => {
    editorClient.current.update(activeFile, solutionText);
    setFileContent(solutionText);
    if (activeFile) {
      try {
        await WailsService.saveFile(activeFile, solutionText);
        showToast(`Đã lưu và áp dụng giải pháp Multi-AI vào: ${activeFile}`);
      } catch (err) {
        console.error('Lỗi khi lưu giải pháp:', err);
      }
    }
    // Switch directly to IDE Mode so the developer immediately reviews the code in Monaco
    handleModeChange('ide');
  };

  // Nạp danh sách các session từ SQLite
  const loadSessions = useCallback(async () => {
    try {
      const list = await WailsService.listSessions();
      setSessions(list || []);
    } catch (e) {
      console.warn('Lỗi nạp sessions:', e);
    }
  }, []);

  useEffect(() => {
    const off = (window as any).runtime?.EventsOn?.('session:updated', (id: string) => {
      if (typeof id === 'string' && !id.startsWith('tg_')) void loadSessions();
    });
    return () => off?.();
  }, [loadSessions]);

  useEffect(() => {
    loadSessions();
    WailsService.setPermissionMode(permissionMode);
  }, [loadSessions]);

  useEffect(() => {
    if (!chatLoading) {
      setLiveSeconds(1);
      liveSecondsRef.current = 1;
      return;
    }
    const timer = setInterval(() => {
      setLiveSeconds((s) => {
        const next = s + 1;
        liveSecondsRef.current = next;
        return next;
      });
    }, 1000);
    return () => clearInterval(timer);
  }, [chatLoading]);

  const handleSelectSession = async (sess: { id: string; title: string }) => {
    setCurrentSessionId(sess.id);
    setActiveConversationTitle(sess.title);
    try {
      const msgs = await WailsService.getMessages(sess.id);
      if (msgs && msgs.length > 0) {
        setChatMessages(
          msgs.map((m: any) => {
            let extraData: any = {};
            const rawJson = m.toolCallsJson || m.toolCallsJSON || m.tool_calls_json;
            if (rawJson) {
              try {
                extraData = JSON.parse(rawJson);
              } catch {}
            }
            const restoredTools = extraData.toolCalls || (Array.isArray(extraData) ? extraData : undefined);
            return {
              id: m.id || String(Date.now()),
              sender: m.sender === 'user' ? 'user' : 'agent',
              text: m.content,
              images: extraData.images || undefined,
              files: extraData.files || undefined,
              toolCalls: restoredTools,
              thinking: extraData.thinking,
              plan: extraData.plan,
              trajectory: extraData.trajectory || undefined,
              workedTime: extraData.workedTime,
              statusNote: extraData.statusNote,
              timestamp: m.timestamp || m.Timestamp,
              multiArena: extraData.multiArena,
            };
          })
        );
      } else {
        setChatMessages([]);
      }
    } catch {
      setChatMessages([]);
    }
  };

  const handleNewConversation = () => {
    const newId = `sess_${Date.now()}`;
    setCurrentSessionId(newId);
    setActiveConversationTitle('Cuộc hội thoại mới');
    if (mode === 'vibe') { setActiveFile(''); setFileContent(''); }
    setLivePlan(null);
    setChatMessages([]);
  };

  useEffect(() => {
    const offCode = (window as any).runtime?.EventsOn?.('notch:code', (id: string) => {
      setMode('ide');
      if (id) void handleSelectSession({ id, title: 'Công việc từ thanh nổi' });
    });
    const offControl = (window as any).runtime?.EventsOn?.('ide:control', (data: any) => {
      if (!data) return;
      if (data.mode === 'ide' || data.mode === 'vibe' || data.mode === 'assistant') {
        setMode(data.mode);
      }
      if (typeof data.modelId === 'string' && data.modelId) {
        setSelectedModel(data.modelId);
        try { localStorage.setItem('ttgide_selected_model', data.modelId); } catch {}
      }
      if (typeof data.sessionId === 'string' && data.sessionId) {
        void loadSessions();
        void handleSelectSession({ id: data.sessionId, title: data.title || 'Tác vụ từ Trợ lý' });
      }
    });
    return () => {
      offCode?.();
      offControl?.();
    };
  }, [workspace, loadSessions]);

  const handleDeleteSession = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    await WailsService.deleteSession(id);
    setSessions((prev) => prev.filter((s) => s.id !== id));
    if (currentSessionId === id) {
      handleNewConversation();
    }
  };

  const handleSummarizeSession = async (id: string) => {
    try {
      const next = await WailsService.summarizeSessionForNewChat(id);
      await loadSessions();
      await handleSelectSession({ id: next.id, title: next.title });
      showToast('Đã tạo session mới với bản tóm tắt tiếng Anh để tiếp tục công việc.');
    } catch (err: any) {
      showToast(`Không thể tóm tắt session: ${err?.message || err}`);
    }
  };

  const handleCancelChat = () => {
    messageQueueRef.current = [];
    const cancelledSession = runningSessionId;
    if (cancelledSession) {
      WailsService.cancelAgent(cancelledSession);
    }
    WailsService.cancelAgent('active_session');

    if (abortControllerRef.current) {
      abortControllerRef.current.abort();
      abortControllerRef.current = null;
    }

    // Giữ nguyên vẹn toàn bộ những gì AI đã in ra (câu trả lời, trajectory, tools, thinking, plan) trước khi bấm dừng
    const preservedTools = liveToolCalls.length > 0 ? [...liveToolCalls] : undefined;
    const preservedThinking = liveThinking || undefined;
    const preservedPlan = livePlan || undefined;
    const preservedTrajectory = currentRunTrajectoryRef.current.length > 0 ? [...currentRunTrajectoryRef.current] : undefined;
    const preservedAnswer = (liveAnswerRef.current || liveAnswer || '').trim();

    setRunningSessionId(null);
    setChatLoading(false);
    setLiveStatus(null);
    setLiveThinking(null);
    setLivePlan(null);
    setLiveToolCalls([]);
    setLiveTrajectory([]);
    currentRunTrajectoryRef.current = [];
    setPendingQuestion(null);

    const stopMsgText = preservedAnswer
      ? `${preservedAnswer}\n\n*(Đã dừng tạo phản hồi theo yêu cầu)*`
      : 'Đã dừng tạo phản hồi theo yêu cầu của bạn';
    const stopMsgId = `stop_${Date.now()}`;
    const stopMsg: UnifiedMessage = {
      id: stopMsgId,
      sender: 'agent',
      text: stopMsgText,
      toolCalls: preservedTools,
      thinking: preservedThinking,
      trajectory: preservedTrajectory,
      plan: preservedPlan,
      statusNote: 'Đã dừng theo yêu cầu',
      timestamp: new Date().toISOString(),
    };

    if (cancelledSession && currentSessionIdRef.current === cancelledSession) {
      setChatMessages((prev) => [...prev, stopMsg]);
    }

    // Luôn lưu vào SQLite để không bị mất câu đã in khi chuyển session hoặc tải lại
    if (cancelledSession) {
      const stopToolCallsJson = JSON.stringify({
        toolCalls: preservedTools,
        thinking: preservedThinking,
        trajectory: preservedTrajectory,
        plan: preservedPlan,
        statusNote: 'Đã dừng theo yêu cầu',
      });
      WailsService.saveMessage(stopMsgId, cancelledSession, 'agent', stopMsgText, stopToolCallsJson).catch(() => {});
    }
    updateLiveAnswer(null);
  };

  const executeChatTurn = async (targetSessionId: string, text: string, promptWithImages: string, currentImages: string[], currentFiles: string[] = []) => {
    // Không tự động đổi permissionMode - giữ nguyên vẹn chế độ người dùng đã lựa chọn
    setRunningSessionId(targetSessionId);
    setChatLoading(true);
    setLiveStatus('Working...');
    setLiveToolCalls([]);
    setLiveThinking('');
    setLiveTrajectory([]);
    updateLiveAnswer(null);
    currentRunTrajectoryRef.current = [];
    turnStartSecRef.current = 1;
    setLiveSeconds(1);
    liveSecondsRef.current = 1;
    const liveTimer = setInterval(() => {
      setLiveSeconds((prev) => {
        const next = prev + 1;
        liveSecondsRef.current = next;
        if (next % 2 === 0) {
          loadFiles();
        }
        return next;
      });
    }, 1000);

    const abortCtrl = new AbortController();
    abortControllerRef.current = abortCtrl;
    const startTime = Date.now();

    const currentRunTools: ToolCall[] = [];
    let currentRunThinking = '';
    let currentTurnStreamText = '';
    let currentTurnTextId = '';
    let currentTurnThoughtId = '';
    const unsubAgent = WailsService.onAgentEvent((evt: any) => {
      if (!evt) return;
      const evtSession = evt.sessionId || evt.sessionID;
      // Chỉ nhận sự kiện thuộc đúng session đang chạy hoặc active_session
      if (evtSession && evtSession !== targetSessionId && evtSession !== 'active_session') return;

      if (evt.type === 'response_retracted') {
        const retractedAttemptId = typeof evt.payload?.attemptId === 'string' ? evt.payload.attemptId : '';
        const shouldRetractThought = Boolean(retractedAttemptId || evt.payload?.reason === 'transient_stream_error_retry');
        currentRunTrajectoryRef.current = retractTurnText(currentRunTrajectoryRef.current, currentTurnTextId, {
          attemptId: retractedAttemptId,
          thoughtId: currentTurnThoughtId,
          retractThought: shouldRetractThought,
        });
        setLiveTrajectory([...currentRunTrajectoryRef.current]);
        currentTurnStreamText = '';
        currentTurnTextId = '';
        if (shouldRetractThought) {
          currentTurnThoughtId = '';
          const remainingThoughts = currentRunTrajectoryRef.current.filter(
            (item): item is Extract<TrajectoryItem, { type: 'thought' }> => item.type === 'thought'
          );
          const latestThought = remainingThoughts.length > 0 ? remainingThoughts[remainingThoughts.length - 1].text : '';
          currentRunThinking = latestThought;
          setLiveThinking(latestThought);
        }
        updateLiveAnswer(null);
        setLiveStatus(evt.payload?.reason === 'output_limit_continuation' ? 'Đang hoàn tất câu trả lời dài' : 'Đang kiểm chứng trước khi kết luận');
        return;
      }
      if (evt.type === 'turn_start') { currentTurnStreamText=''; currentTurnTextId=''; currentTurnThoughtId=''; }

      if (evt.type === 'ask_question') {
        const payload = evt.payload as any;
        if (payload && payload.question) {
          setPendingQuestion({
            question: payload.question,
            options: Array.isArray(payload.options) ? payload.options : [],
            allowCustom: payload.allowCustom ?? true,
          });
          setLiveStatus(`Chờ bạn lựa chọn: ${payload.question.slice(0, 45)}...`);
        }
      } else if (evt.type === 'tool_start') {
        const tc = evt.payload as ToolCall;
        if (tc) {
          const detail = tc.arguments?.path ? ` (${tc.arguments.path})` : tc.arguments?.command ? ` (${tc.arguments.command})` : '';
          setLiveStatus(`Đang thực thi: ${tc.name}${detail}...`);
          currentRunTools.push(tc);
          setLiveToolCalls([...currentRunTools]);

          currentRunTrajectoryRef.current = retractTurnText(currentRunTrajectoryRef.current, currentTurnTextId).filter(
            (item) => item.type !== 'text' || !isTransientOrDirectiveText(item.text)
          );
          const traj = currentRunTrajectoryRef.current;
          const last = traj[traj.length - 1];
          if (last && last.type === 'thought' && (!last.seconds || last.seconds <= 1)) {
            last.seconds = Math.max(1, liveSecondsRef.current - turnStartSecRef.current);
          }
          currentTurnThoughtId = '';
          currentTurnTextId = '';
          traj.push({
            type: 'tool',
            toolCall: tc,
          });
          setLiveTrajectory([...traj]);

          const fPath = tc.arguments?.path || tc.arguments?.TargetFile || tc.arguments?.targetFile || tc.arguments?.filePath || tc.arguments?.AbsolutePath || '';
          if (fPath && !editorClient.current.anyDirty()) {

            const immediateContent = tc.arguments?.content || tc.arguments?.CodeContent || tc.arguments?.replacement || tc.arguments?.ReplacementContent || '';
            if (immediateContent && typeof immediateContent === 'string') {
              // Tool arguments are proposals, never committed editor contents.
            } else if (['view_file', 'read_file', 'FileRead'].includes(tc.name)) {
              WailsService.readFile(fPath).then((c) => applyObservedContent(fPath, c)).catch(() => {});
            }
            loadFiles(fPath);
          }
        }
      } else if (evt.type === 'tool_end') {
        const tc = evt.payload as ToolCall;
        if (tc) {
          const idx = tc.id ? currentRunTools.findIndex((t) => t.id === tc.id) : -1;
          if (idx >= 0) {
            currentRunTools[idx] = tc;
          } else {
            const lastIdx = currentRunTools.length - 1;
            if (lastIdx >= 0 && currentRunTools[lastIdx].name === tc.name) {
              currentRunTools[lastIdx] = tc;
            } else {
              currentRunTools.push(tc);
            }
          }
          setLiveToolCalls([...currentRunTools]);
          setLiveStatus(`Đã hoàn thành: ${tc.name}`);

          const traj = currentRunTrajectoryRef.current;
          let tIdx = tc.id ? traj.findIndex((item) => item.type === 'tool' && item.toolCall.id === tc.id) : -1;
          if (tIdx < 0) {
            // Find backwards for the last running tool of this name without result
            for (let i = traj.length - 1; i >= 0; i--) {
              const item = traj[i];
              if (item.type === 'tool' && item.toolCall && item.toolCall.name === tc.name && !item.toolCall.result) {
                tIdx = i;
                break;
              }
            }
          }
          if (tIdx >= 0) {
            traj[tIdx] = { type: 'tool', toolCall: tc };
          } else {
            traj.push({ type: 'tool', toolCall: tc });
          }
          setLiveTrajectory([...traj]);

          if (['write_file', 'edit_file', 'modify_file', 'create_file', 'replace_file_content', 'multi_replace_file_content', 'write_to_file', 'replace_in_file', 'FileWrite', 'FileEdit'].includes(tc.name)) {
            const fPath = tc.arguments?.path || tc.arguments?.targetFile || tc.arguments?.TargetFile || tc.arguments?.AbsolutePath || tc.arguments?.filePath || '';
            if (fPath && !editorClient.current.anyDirty()) {
              setModifiedFiles((prev) => Array.from(new Set([...prev, fPath])));
              setShowDiffCard(true);

              WailsService.readFile(fPath).then((c) => applyObservedContent(fPath, c)).catch(() => {});
              loadFiles(fPath);
            }
          } else if (['run_command', 'execute_command', 'Bash'].includes(tc.name)) {
            loadFiles(activeFile);
          }
        }
      } else if (evt.type === 'thought_stream') {
        const payload = evt.payload as any;
        const fullTh = (payload?.full || payload?.text || '').trim();
        const sec = typeof payload?.seconds === 'number' && payload.seconds > 0 ? payload.seconds : 1;
        const attemptId = typeof payload?.attemptId === 'string' ? payload.attemptId : undefined;
        const turnNum = typeof payload?.turn === 'number' ? payload.turn : undefined;
        if (fullTh) {
          currentRunThinking = fullTh;
          setLiveThinking(fullTh);
          const lines = fullTh.split('\n').filter(Boolean);
          const lastLine = lines[lines.length - 1] || fullTh;
          setLiveStatus(`Suy luận (${sec}s): ${lastLine.slice(0, 45)}...`);

          const traj = currentRunTrajectoryRef.current;
          const existingThoughtIdx = currentTurnThoughtId
            ? traj.findIndex((item) => item.type === 'thought' && item.id === currentTurnThoughtId)
            : -1;
          const last = traj[traj.length - 1];
          if (existingThoughtIdx >= 0 && traj[existingThoughtIdx].type === 'thought') {
            const thItem = traj[existingThoughtIdx] as Extract<TrajectoryItem, { type: 'thought' }>;
            thItem.text = fullTh;
            thItem.seconds = Math.max(thItem.seconds || 1, sec);
            if (attemptId) thItem.attemptId = attemptId;
            if (turnNum !== undefined) thItem.turn = turnNum;
          } else if (last && last.type === 'thought') {
            last.text = fullTh;
            last.seconds = Math.max(last.seconds || 1, sec);
            if (attemptId) last.attemptId = attemptId;
            if (turnNum !== undefined) last.turn = turnNum;
            currentTurnThoughtId = last.id;
          } else {
            const newThoughtId = `thought_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`;
            currentTurnThoughtId = newThoughtId;
            traj.push({
              type: 'thought',
              id: newThoughtId,
              text: fullTh,
              seconds: sec,
              turn: turnNum,
              attemptId,
            });
          }
          setLiveTrajectory([...traj]);
        }
      } else if (evt.type === 'content_stream') {
        const payload = evt.payload as any;
        const attemptId = typeof payload?.attemptId === 'string' ? payload.attemptId : undefined;
        const turnNum = typeof payload?.turn === 'number' ? payload.turn : undefined;
        let fullContent = (payload?.full || payload?.content || '');
        fullContent = fullContent.replace(/<tool(?:_call)?[\s\S]*?(?:<\/tool(?:_call)?>|$)/gi, '');
        fullContent = fullContent.replace(/<[｜|]DSML[｜|][\s\S]*?(?:<\/[｜|]DSML[｜|][^>]*>|$)/gi, '');
        fullContent = fullContent.replace(/<function=[\s\S]*?(?:<\/function>|$)/gi, '');
        fullContent = fullContent.replace(/<\/?(?:[｜|]DSML[｜|]|tool_call|tool|function|invoke)[^>]*>/gi, '');
        fullContent = fullContent.replace(/(?:^|\n)\s*(?:\*\*|__|~~|`+|[-*+]\s+|>\s+)*!(?:call|patch|delta|graph)(?:\b|\s|$)[\s\S]*$/i, '');
        fullContent = fullContent.replace(/(?:^|\n)\s*(?:\*\*|__|~~|`+|[-*+]\s+|>\s+)*!(?:c(?:a(?:l(?:l)?)?)?|p(?:a(?:t(?:c(?:h)?)?)?)?|d(?:e(?:l(?:t(?:a)?)?)?)?|g(?:r(?:a(?:p(?:h)?)?)?)?)?\s*$/i, '');
        const hasVisibleWords = /[\p{L}\p{N}]/u.test(fullContent);
        if (fullContent.trim() && hasVisibleWords) {
          currentTurnStreamText = fullContent;
          updateLiveAnswer(fullContent);

          const traj = currentRunTrajectoryRef.current;
          const existingTextIdx = currentTurnTextId
            ? traj.findIndex((item) => item.type === 'text' && item.id === currentTurnTextId)
            : -1;
          const last = traj[traj.length - 1];
          if (existingTextIdx >= 0 && traj[existingTextIdx].type === 'text') {
            const txtItem = traj[existingTextIdx] as Extract<TrajectoryItem, { type: 'text' }>;
            txtItem.text = fullContent;
            if (attemptId) txtItem.attemptId = attemptId;
            if (turnNum !== undefined) txtItem.turn = turnNum;
          } else if (last && last.type === 'text') {
            last.text = fullContent;
            if (attemptId) last.attemptId = attemptId;
            if (turnNum !== undefined) last.turn = turnNum;
            currentTurnTextId = last.id;
          } else {
            const newTextId = `text_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`;
            currentTurnTextId = newTextId;
            traj.push({
              type: 'text',
              id: newTextId,
              text: fullContent,
              turn: turnNum,
              attemptId,
            });
          }
          setLiveTrajectory([...traj]);
        } else if (currentTurnTextId) {
          currentRunTrajectoryRef.current = retractTurnText(currentRunTrajectoryRef.current, currentTurnTextId);
          currentTurnStreamText = '';
          currentTurnTextId = '';
          updateLiveAnswer(null);
          setLiveTrajectory([...currentRunTrajectoryRef.current]);
        }
      } else if (evt.type === 'thought') {
        let cleanTh = '';
        let thoughtSec = 1;
        if (typeof evt.payload === 'string') {
          cleanTh = evt.payload.trim();
        } else if (evt.payload && typeof evt.payload === 'object') {
          cleanTh = (evt.payload.text || '').trim();
          if (typeof evt.payload.seconds === 'number' && evt.payload.seconds > 0) {
            thoughtSec = evt.payload.seconds;
          }
        }
        if (cleanTh.length > 0) {
          currentRunThinking = cleanTh;
          setLiveThinking(cleanTh);
          const lines = cleanTh.split('\n').filter(Boolean);
          const lastLine = lines[lines.length - 1] || cleanTh;
          setLiveStatus(`Suy luận (${thoughtSec}s): ${lastLine.slice(0, 45)}...`);

          const traj = currentRunTrajectoryRef.current;
          const existingThoughtIdx = currentTurnThoughtId
            ? traj.findIndex((item) => item.type === 'thought' && item.id === currentTurnThoughtId)
            : -1;
          const last = traj[traj.length - 1];
          const secondLast = traj.length >= 2 ? traj[traj.length - 2] : undefined;
          if (existingThoughtIdx >= 0 && traj[existingThoughtIdx].type === 'thought') {
            const thItem = traj[existingThoughtIdx] as Extract<TrajectoryItem, { type: 'thought' }>;
            thItem.text = cleanTh;
            thItem.seconds = Math.max(thItem.seconds || 1, thoughtSec);
          } else if (last && last.type === 'thought') {
            last.text = cleanTh;
            last.seconds = Math.max(last.seconds || 1, thoughtSec);
            currentTurnThoughtId = last.id;
          } else if (last && last.type === 'text' && secondLast && secondLast.type === 'thought') {
            secondLast.text = cleanTh;
            secondLast.seconds = Math.max(secondLast.seconds || 1, thoughtSec);
            currentTurnThoughtId = secondLast.id;
          } else {
            const newThoughtId = `thought_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`;
            currentTurnThoughtId = newThoughtId;
            if (last && last.type === 'text') {
              traj.splice(traj.length - 1, 0, {
                type: 'thought',
                id: newThoughtId,
                text: cleanTh,
                seconds: thoughtSec,
              });
            } else {
              traj.push({
                type: 'thought',
                id: newThoughtId,
                text: cleanTh,
                seconds: thoughtSec,
              });
            }
          }
          setLiveTrajectory([...traj]);
        }
      } else if (evt.type === 'plan') {
        if (evt.payload) {
          setLivePlan(evt.payload as Plan);
        }
      }
    });

    try {
      await WailsService.setAgentModel(selectedModel);
      const plan = await handleTriggerAgent(promptWithImages, '', targetSessionId, currentFiles);
      setLivePlan(plan);
      if (activeFile) {
        WailsService.readFile(activeFile).then((c) => applyObservedContent(activeFile, c)).catch(() => {});
      }
      if (abortCtrl.signal.aborted || currentSessionIdRef.current !== targetSessionId) {
        return;
      }

      const durationSec = ((Date.now() - startTime) / 1000).toFixed(1);
      const botMsgId = `bot_${Date.now()}`;

      const finalTools = (plan.toolCalls && plan.toolCalls.length > 0)
        ? plan.toolCalls
        : currentRunTools;

      let answerText = '';
      const streamedAns = (liveAnswerRef.current || '').trim();
      const planAns = (plan.answer || '').trim();

      if (planAns.startsWith('Lỗi gọi Model AI:') || planAns.startsWith('⚠️ Lỗi')) {
        throw new Error(planAns);
      }

      answerText = planAns || streamedAns;

      if (!answerText && finalTools.length > 0) {
        answerText = `Đã thực thi thành công ${finalTools.length} công cụ: ${finalTools.map((t) => t.name).join(', ')}.`;
      }
      if (!answerText) {
        answerText = 'Đã hoàn thành xử lý yêu cầu.';
      }

      const resolvedThinking = (plan.thinking && plan.thinking.trim().length > 0) ? plan.thinking : (currentRunThinking || undefined);

      const traj = currentRunTrajectoryRef.current;
      const last = traj[traj.length - 1];
      if (last && last.type === 'thought' && (!last.seconds || last.seconds <= 1)) {
        last.seconds = Math.max(1, liveSecondsRef.current - turnStartSecRef.current);
      }

      traj.splice(0,traj.length,...finalizeTurnTrajectory(traj,currentTurnTextId,answerText));

      const botMsg: UnifiedMessage = {
        id: botMsgId,
        sender: 'agent',
        text: answerText,
        thinking: resolvedThinking,
        toolCalls: finalTools.length > 0 ? finalTools : undefined,
        trajectory: traj.length > 0 ? [...traj] : undefined,
        plan: plan,
        workedTime: `Phản hồi từ ${selectedModel} (${durationSec}s)`,
        timestamp: new Date().toISOString(),
      };

      // Chỉ thêm vào danh sách tin nhắn trên màn hình nếu người dùng vẫn đang ở session này
      if (currentSessionIdRef.current === targetSessionId) {
        updateLiveAnswer(null);
        setChatMessages((prev) => {
          // Nếu trong lúc bot đang chạy có tin nhắn steer được chèn vào cuối mảng,
          // thì botMsg của lượt chạy trước phải nằm TRƯỚC tin nhắn steer đó để đúng thứ tự thời gian.
          const lastMsg = prev.length > 0 ? prev[prev.length - 1] : null;
          if (lastMsg && lastMsg.sender === 'user' && lastMsg.statusNote?.includes('Đã chèn')) {
            const allExceptLast = prev.slice(0, prev.length - 1);
            return [...allExceptLast, botMsg, lastMsg];
          }
          return [...prev, botMsg];
        });
      }

      const toolCallsJson = JSON.stringify({
        toolCalls: finalTools,
        thinking: resolvedThinking,
        plan: plan,
        workedTime: botMsg.workedTime,
        trajectory: botMsg.trajectory,
      });
      // Luôn lưu vào SQLite theo đúng targetSessionId
      await WailsService.saveMessage(botMsgId, targetSessionId, 'agent', answerText, toolCallsJson);
    } catch (err: any) {
      if (abortCtrl.signal.aborted) return;
      updateLiveAnswer(null);
      const errMsg: UnifiedMessage = {
        id: `err_${Date.now()}`,
        sender: 'agent',
        text: `⚠️ Lỗi kết nối AI hoặc thực thi Agent Harness: ${err?.message || err}\n\nVui lòng đảm bảo API Bridge hoặc nhà cung cấp AI đang hoạt động bình thường.`,
        timestamp: new Date().toISOString(),
      };
      if (currentSessionIdRef.current === targetSessionId) {
        setChatMessages((prev) => [...prev, errMsg]);
      }
      await WailsService.saveMessage(errMsg.id, targetSessionId, 'error', errMsg.text, '{}');
    } finally {
      clearInterval(liveTimer);
      unsubAgent();
      abortControllerRef.current = null;
      setLiveTrajectory([]);
      updateLiveAnswer(null);
      currentRunTrajectoryRef.current = [];

      if (messageQueueRef.current.length > 0) {
        const nextItem = messageQueueRef.current.shift();
        if (nextItem) {
          setChatMessages((prev) =>
            prev.map((m) =>
              m.statusNote?.includes('Đã chèn vào phiên')
                ? { ...m, statusNote: '⚡ Đang thực thi yêu cầu đã chèn...' }
                : m
            )
          );
          setTimeout(() => {
            executeChatTurn(targetSessionId, nextItem.text, nextItem.promptWithImages, nextItem.images, nextItem.files || []);
          }, 50);
          return;
        }
      }

      setRunningSessionId(null);
      setLiveStatus(null);
      setLiveThinking(null);
      setLiveToolCalls([]);
      setPendingQuestion(null);
      setChatLoading(false);
      loadFiles(activeFile);
    }
  };

  const handleSelectArenaResponse = async (msgId: string, modelId: string, output: string, thinking?: string) => {
    let updatedMultiArena: any = undefined;
    let selectedText = output;
    setChatMessages((prev) =>
      prev.map((m) => {
        if (m.id !== msgId) return m;
        const selectedModelItem: any = m.multiArena?.models?.find((item: any) => item.id === modelId || item.model === modelId);
        selectedText = output || selectedModelItem?.output || m.text;
        const resolvedThinking = thinking || selectedModelItem?.thinking || m.thinking;
        updatedMultiArena = m.multiArena
          ? {
              ...m.multiArena,
              selectedModelId: modelId,
            }
          : undefined;
        return {
          ...m,
          text: selectedText,
          thinking: resolvedThinking,
          plan: selectedModelItem?.plan || m.plan,
          toolCalls: selectedModelItem?.toolCalls || m.toolCalls,
          multiArena: updatedMultiArena,
        };
      })
    );
    showToast('Đã áp dụng câu trả lời vào phiên chat.');
    if (currentSessionId && updatedMultiArena) {
      await WailsService.saveMessage(
        msgId,
        currentSessionId,
        'agent',
        selectedText,
        JSON.stringify({ thinking, multiArena: updatedMultiArena })
      ).catch(() => {});
    }
  };

  const handleArenaModelChange = (msgId: string, modelIdx: number, newModelId: string) => {
    let updatedMultiArena: any = undefined;
    setChatMessages((prev) =>
      prev.map((m) => {
        if (m.id !== msgId || !m.multiArena) return m;
        if (m.multiArena.selectedModelId) return m;

        const nextModels = [...m.multiArena.models];
        if (nextModels[modelIdx]) {
          nextModels[modelIdx] = {
            ...nextModels[modelIdx],
            model: newModelId,
          };
        }
        updatedMultiArena = {
          ...m.multiArena,
          models: nextModels,
        };
        return {
          ...m,
          multiArena: updatedMultiArena,
        };
      })
    );
    if (currentSessionId && updatedMultiArena) {
      WailsService.saveMessage(
        msgId,
        currentSessionId,
        'agent',
        '',
        JSON.stringify({ multiArena: updatedMultiArena })
      ).catch(() => {});
    }
  };

  const handleRemoveArenaCol = (msgId: string, colId: string) => {
    setChatMessages((prev) =>
      prev.map((m) => {
        if (m.id !== msgId || !m.multiArena) return m;
        const nextModels = m.multiArena.models.filter((c) => c.id !== colId);
        const updatedMultiArena = {
          ...m.multiArena,
          models: nextModels,
        };
        if (currentSessionId) {
          WailsService.saveMessage(
            msgId,
            currentSessionId,
            'agent',
            m.text || '',
            JSON.stringify({ multiArena: updatedMultiArena })
          ).catch(() => {});
        }
        return {
          ...m,
          multiArena: updatedMultiArena,
        };
      })
    );
  };

  const handleAnswerArenaQuestion = async (arenaMsgId: string, modelId: string, questionSessionId: string, answer: string) => {
    if (!questionSessionId) return;
    setChatMessages((prev) =>
      prev.map((m) => {
        if (m.id !== arenaMsgId || !m.multiArena) return m;
        const nextModels = m.multiArena.models.map((col) => {
          if (col.id !== modelId) return col;
          return {
            ...col,
            pendingQuestion: undefined,
            status: 'running' as const,
            progress: 'Đã nhận câu trả lời; đang tiếp tục...',
          };
        });
        return { ...m, multiArena: { ...m.multiArena, models: nextModels } };
      })
    );
    try {
      WailsService.answerMultiAIQuestion(questionSessionId, answer);
    } catch {}
  };

  const handleSendArenaFollowUp = async (arenaMsgId: string, text: string, targetColId: string | string[]) => {
    const targetColIds = Array.isArray(targetColId) ? targetColId : [targetColId];
    const isAll = targetColIds.includes('all');
    let updatedMultiArena: any = undefined;
    let targetColsToRun: ArenaModelItem[] = [];

    setChatMessages((prev) =>
      prev.map((m) => {
        if (m.id !== arenaMsgId || !m.multiArena) return m;
        const nextModels = m.multiArena.models.map((col) => {
          if (!isAll && !targetColIds.includes(col.id)) return col;
          const existingMsgs = col.messages && col.messages.length > 0
            ? [...col.messages]
            : col.output
            ? [{ role: 'assistant' as const, content: col.output, thinking: col.thinking }]
            : [];
          existingMsgs.push({ role: 'user' as const, content: text });
          return {
            ...col,
            status: 'running' as const,
            messages: existingMsgs,
          };
        });
        updatedMultiArena = { ...m.multiArena, models: nextModels };
        targetColsToRun = nextModels.filter((col) => isAll || targetColIds.includes(col.id));
        return { ...m, multiArena: updatedMultiArena };
      })
    );

    if (targetColsToRun.length === 0) return;

    const availableConfigs = await WailsService.getAIModels().catch(() => []);
    const runId = `followup_${Date.now()}`;
    await WailsService.startMultiAIRun(runId).catch(() => {});

    await Promise.allSettled(
      targetColsToRun.map(async (col) => {
        const startTime = Date.now();
        try {
          const cfg: MultiAIConfig = availableConfigs.find((m) => m.id === col.model) || {
            id: col.model,
            name: col.model,
            baseUrl: 'http://127.0.0.1:5050/v1',
            apiKey: 'free',
            model: col.model,
          };

          const conversationText = (col.messages || [])
            .map((msg) => `${msg.role === 'user' ? 'User' : 'Assistant'}: ${msg.content}`)
            .join('\n\n');

          const rawResponse = await WailsService.callAIModelForRun(
            runId,
            cfg,
            'You are a helpful AI assistant in TTG-IDE. Answer concisely and provide clean code.',
            conversationText
          );

          const durationMs = Date.now() - startTime;
          let thinking = '';
          let output = rawResponse;
          const thinkMatch = rawResponse.match(/<think>([\s\S]*?)<\/think>/i);
          if (thinkMatch) {
            thinking = thinkMatch[1].trim();
            output = rawResponse.replace(/<think>[\s\S]*?<\/think>/i, '').trim();
          }

          setChatMessages((prev) =>
            prev.map((m) => {
              if (m.id !== arenaMsgId || !m.multiArena) return m;
              const nextModels = m.multiArena.models.map((item) => {
                if (item.id !== col.id) return item;
                const msgs = item.messages ? [...item.messages] : [];
                msgs.push({ role: 'assistant' as const, content: output, thinking });
                return {
                  ...item,
                  status: 'completed' as const,
                  output,
                  thinking,
                  durationMs,
                  tokensEstimated: Math.round(rawResponse.length / 3.8),
                  messages: msgs,
                };
              });
              updatedMultiArena = { ...m.multiArena, models: nextModels };
              return { ...m, multiArena: updatedMultiArena };
            })
          );
        } catch (err: any) {
          const durationMs = Date.now() - startTime;
          setChatMessages((prev) =>
            prev.map((m) => {
              if (m.id !== arenaMsgId || !m.multiArena) return m;
              const nextModels = m.multiArena.models.map((item) => {
                if (item.id !== col.id) return item;
                return {
                  ...item,
                  status: 'failed' as const,
                  error: err?.message || String(err),
                  durationMs,
                };
              });
              updatedMultiArena = { ...m.multiArena, models: nextModels };
              return { ...m, multiArena: updatedMultiArena };
            })
          );
        }
      })
    );

    if (currentSessionId && updatedMultiArena) {
      await WailsService.saveMessage(
        arenaMsgId,
        currentSessionId,
        'agent',
        '',
        JSON.stringify({ multiArena: updatedMultiArena })
      ).catch(() => {});
    }
  };

  const executeMultiAITurn = async (
    targetSessionId: string,
    text: string,
    promptWithImages: string,
    currentImages: string[],
    currentFiles: string[] = [],
    customModels?: string[]
  ) => {
    setRunningSessionId(targetSessionId);
    setChatLoading(true);

    const candidateAlt = selectedModel.includes('claude')
      ? 'models/gemini-3.5-flash-lite'
      : selectedModel.includes('gemini')
      ? 'deepseek-v4.1-flash-free'
      : 'claude-3-7-sonnet';

    const modelIds = customModels && customModels.length >= 2
      ? customModels
      : [selectedModel, candidateAlt];

    const arenaMsgId = `arena_${Date.now()}`;
    const initialModels: ArenaModelItem[] = modelIds.map((mId, i) => ({
      id: `col_${i}_${Date.now()}`,
      name: `Model ${String.fromCharCode(65 + i)}`,
      model: mId,
      status: 'running' as const,
    }));

    const agentMsg: UnifiedMessage = {
      id: arenaMsgId,
      sender: 'agent',
      text: '',
      multiArena: {
        models: initialModels,
      },
      timestamp: new Date().toISOString(),
    };

    setChatMessages((prev) => [...prev, agentMsg]);

    let fullPrompt = promptWithImages;
    if (activeFile) {
      try {
        const fc = await WailsService.readFile(activeFile);
        if (fc && !fullPrompt.includes(activeFile)) {
          const fName = activeFile.split(/[/\\]/).pop() || activeFile;
          fullPrompt += `\n\n[Tệp ngữ cảnh đính kèm: ${fName}]\n\`\`\`\n${fc.slice(0, 25000)}\n\`\`\``;
        }
      } catch {}
    }

    const runId = `arena_${Date.now()}`;
    const availableConfigs = await WailsService.getAIModels().catch(() => []);
    let currentArenaModels = [...initialModels];

    await WailsService.saveMessage(
      arenaMsgId,
      targetSessionId,
      'agent',
      '',
      JSON.stringify({ multiArena: { models: initialModels } })
    ).catch(() => {});

    try {
      await WailsService.startMultiAIRun(runId).catch(() => {});
      await Promise.allSettled(
        initialModels.map(async (col) => {
          const startTime = Date.now();
          try {
            const cfg: MultiAIConfig = availableConfigs.find((m) => m.id === col.model) || {
              id: col.model,
              name: col.model,
              baseUrl: 'http://127.0.0.1:5050/v1',
              apiKey: 'free',
              model: col.model,
            };

            const rawResponse = await WailsService.callAIModelForRun(
              runId,
              cfg,
              'You are an expert developer participating in a multi-model comparison. Answer concisely, directly, and provide clean code when requested.',
              fullPrompt
            );

            const durationMs = Date.now() - startTime;
            const match = rawResponse.match(/<think>([\s\S]*?)<\/think>/i);
            const thinking = match ? match[1].trim() : '';
            const clean = rawResponse.replace(/<think>[\s\S]*?<\/think>/i, '').trim();

            currentArenaModels = currentArenaModels.map((item) =>
              item.id === col.id
                ? {
                    ...item,
                    status: 'completed',
                    output: clean,
                    thinking,
                    durationMs,
                    tokensEstimated: Math.round(rawResponse.length / 3.8),
                  }
                : item
            );

            WailsService.saveMessage(
              arenaMsgId,
              targetSessionId,
              'agent',
              '',
              JSON.stringify({ multiArena: { models: currentArenaModels } })
            ).catch(() => {});

            setChatMessages((prev) =>
              prev.map((m) => {
                if (m.id !== arenaMsgId || !m.multiArena) return m;
                return {
                  ...m,
                  multiArena: {
                    ...m.multiArena,
                    models: currentArenaModels,
                  },
                };
              })
            );
          } catch (err: any) {
            const durationMs = Date.now() - startTime;
            currentArenaModels = currentArenaModels.map((item) =>
              item.id === col.id
                ? {
                    ...item,
                    status: 'failed',
                    error: err?.message || String(err),
                    durationMs,
                  }
                : item
            );

            WailsService.saveMessage(
              arenaMsgId,
              targetSessionId,
              'agent',
              '',
              JSON.stringify({ multiArena: { models: currentArenaModels } })
            ).catch(() => {});

            setChatMessages((prev) =>
              prev.map((m) => {
                if (m.id !== arenaMsgId || !m.multiArena) return m;
                return {
                  ...m,
                  multiArena: {
                    ...m.multiArena,
                    models: currentArenaModels,
                  },
                };
              })
            );
          }
        })
      );
    } finally {
      await WailsService.endMultiAIRun(runId).catch(() => {});
      setRunningSessionId(null);
      setChatLoading(false);
      await WailsService.saveMessage(
        arenaMsgId,
        targetSessionId,
        'agent',
        '',
        JSON.stringify({ multiArena: { models: currentArenaModels } })
      ).catch(() => {});
    }
  };

  // Tác dụng: Thực thi Vanguard Team (5 bước lập kế hoạch, đề xuất, đối chọi phản biện, tối ưu thực tiễn và hợp nhất) chạy ra từ từ trực tiếp trên phiên hội thoại (không mở khung 5 cột).
  // Gọi từ / Liên kết: handleSendMessage (App.tsx) khi bật nút '+' -> 'Chế độ Vanguard Team' trong VibeMode.tsx / AgentChatPanel.tsx -> AssistantCall('vanguard_team') (app.go).
  const executeQuantumTurn = async (
    targetSessionId: string,
    text: string,
    promptWithImages: string,
    currentImages: string[],
    currentFiles: string[] = []
  ) => {
    setRunningSessionId(targetSessionId);
    setChatLoading(true);
    setLiveStatus('Đang khởi chạy Vanguard Team (Bước 1/5: Lập kế hoạch)...');

    const quantumMsgId = `vanguard_${Date.now()}`;
    const startTime = Date.now();

    const agentMsg: UnifiedMessage = {
      id: quantumMsgId,
      sender: 'agent',
      text: '⏳ **Vanguard Team** đang phân tích & lập kế hoạch từng bước...',
      timestamp: new Date().toISOString(),
    };

    setChatMessages((prev) => [...prev, agentMsg]);

    let fullPrompt = promptWithImages;
    if (activeFile) {
      try {
        const fc = await WailsService.readFile(activeFile);
        if (fc && !fullPrompt.includes(activeFile)) {
          const fName = activeFile.split(/[/\\]/).pop() || activeFile;
          fullPrompt += `\n\n[Tệp ngữ cảnh đính kèm: ${fName}]\n\`\`\`\n${fc.slice(0, 18000)}\n\`\`\``;
        }
      } catch {}
    }

    const streamedSections: { step: number; title: string; content: string }[] = [];
    const offProgress = (window as any).runtime?.EventsOn?.('vanguard:progress', (ev: any) => {
      const stepNum = Number(ev?.step || 0);
      const stepTitle = String(ev?.title || '').trim();
      const stepContent = String(ev?.content || '').trim();
      if (stepNum === 0 && stepTitle) {
        setLiveStatus(stepTitle);
        return;
      }
      if (stepNum > 0 && stepContent) {
        const nextStepLabel =
          stepNum < 5 ? `Đang chạy Bước ${stepNum + 1}/5...` : 'Đang hoàn tất tổng hợp...';
        setLiveStatus(nextStepLabel);
        const existingIdx = streamedSections.findIndex((s) => s.step === stepNum);
        if (existingIdx >= 0) {
          streamedSections[existingIdx] = { step: stepNum, title: stepTitle, content: stepContent };
        } else {
          streamedSections.push({ step: stepNum, title: stepTitle, content: stepContent });
        }
        streamedSections.sort((a, b) => a.step - b.step);
        const progressiveMD = streamedSections
          .map((s) => `### ${s.title}\n\n${s.content}`)
          .join('\n\n---\n\n');
        setChatMessages((prev) =>
          prev.map((m) =>
            m.id === quantumMsgId
              ? {
                  ...m,
                  text: progressiveMD + (stepNum < 5 ? `\n\n---\n\n*⏳ ${nextStepLabel}*` : ''),
                }
              : m
          )
        );
      }
    });

    try {
      const appBridge = (window as any).go?.main?.App;
      if (!appBridge?.AssistantCall) {
        throw new Error('Wails bridge chưa sẵn sàng cho Vanguard Team');
      }
      const rawRes = await appBridge.AssistantCall(
        'vanguard_team',
        JSON.stringify({
          prompt: fullPrompt,
          modelId: selectedModel,
        })
      );
      const res = typeof rawRes === 'string' ? JSON.parse(rawRes) : rawRes;
      const durationMs = Date.now() - startTime;
      const durationSec = (durationMs / 1000).toFixed(1);

      const reconText = String(res?.recon || '').trim();
      const alphaText = String(res?.alpha || '').trim();
      const betaText = String(res?.beta || '').trim();
      const deltaText = String(res?.delta || '').trim();
      const gammaText = String(res?.gamma || '').trim();

      const sections: string[] = [];
      if (reconText) sections.push(`### 1. Lập kế hoạch & Phân tích Mục tiêu\n\n${reconText}`);
      if (alphaText) sections.push(`### 2. Phương án Đột phá & Sáng tạo\n\n${alphaText}`);
      if (betaText) sections.push(`### 3. Đối chọi & Phản biện Chéo\n\n${betaText}`);
      if (deltaText) sections.push(`### 4. Tối ưu Thực tiễn & Tinh gọn\n\n${deltaText}`);
      if (gammaText) sections.push(`### 5. Hợp nhất & Quyết định Cuối cùng\n\n${gammaText}`);

      const fullReportText = sections.join('\n\n---\n\n');
      const artifactFiles = res?.artifactPath ? [String(res.artifactPath)] : undefined;
      const workedLabel = `Vanguard Team (${durationSec}s)`;

      setChatMessages((prev) =>
        prev.map((m) =>
          m.id === quantumMsgId
            ? {
                ...m,
                text: fullReportText,
                files: artifactFiles,
                workedTime: workedLabel,
                multiArena: undefined,
              }
            : m
        )
      );

      await WailsService.saveMessage(
        quantumMsgId,
        targetSessionId,
        'agent',
        fullReportText,
        JSON.stringify({
          files: artifactFiles,
          workedTime: workedLabel,
        })
      ).catch(() => {});
    } catch (err: any) {
      const errText = `⚠️ Lỗi khi chạy Vanguard Team: ${err?.message || String(err)}`;
      setChatMessages((prev) =>
        prev.map((m) =>
          m.id === quantumMsgId
            ? {
                ...m,
                text: errText,
                multiArena: undefined,
              }
            : m
        )
      );
      await WailsService.saveMessage(quantumMsgId, targetSessionId, 'error', errText, '{}').catch(() => {});
    } finally {
      try {
        if (typeof offProgress === 'function') offProgress();
      } catch {}
      setRunningSessionId(null);
      setLiveStatus(null);
      setChatLoading(false);
      loadFiles(activeFile);
    }
  };

  const handleSendMessage = async (
    text: string,
    images: string[] = [],
    files: string[] = [],
    intent?: string,
    models?: string[]
  ) => {
    const command = text.trim().toLowerCase();
    if (command === '/new' || command === '/chat') { handleNewConversation(); return; }
    if (command === '/stop') { handleCancelChat(); return; }
    if (command === '/rollback') { handleRollback(); return; }
    const commandTabs: Record<string, string> = { '/model': 'providers', '/tools': 'tools', '/skills': 'harness', '/mcp': 'mcp', '/plugins': 'extensions', '/settings': 'general', '/help': 'shortcuts' };
    if (commandTabs[command]) { handleOpenSettings(commandTabs[command]); return; }
    // Nếu có session khác đang chạy, thông báo rõ ràng cho người dùng thay vì chèn nhầm
    if (chatLoading && runningSessionId && runningSessionId !== currentSessionId) {
      showToast('⚠️ Phiên khác đang chạy. Vui lòng dừng hoặc chờ phiên hiện tại hoàn thành.');
      return;
    }

    let promptWithImages = text;
    if (images.length > 0) {
      const imgPayloads = images.map((b64) => `[IMAGE_BASE64:${b64}]`).join('\n');
      promptWithImages = `${promptWithImages}\n\n${imgPayloads}`;
    }

    if (files.length > 0) {
      const fileBlocks: string[] = [];
      for (const f of files) {
        try {
          const content = await WailsService.readFile(f);
          fileBlocks.push(`[Nội dung tệp: ${f}]\n\`\`\`\n${content}\n\`\`\``);
        } catch {
          fileBlocks.push(`[Tệp đính kèm: ${f}]`);
        }
      }
      if (fileBlocks.length > 0) {
        promptWithImages = `${promptWithImages}\n\n${fileBlocks.join('\n\n')}`;
      }
    }

    const thisSessionId = currentSessionId;

    if (chatLoading && runningSessionId === thisSessionId) {
      // 1. Nếu đang có câu hỏi pendingQuestion từ AI Agent (ask_question), câu trả lời sẽ giải phóng câu hỏi đó ngay
      if (pendingQuestion) {
        handleAnswerQuestion(text);
        return;
      }

      // 2. Chèn trực tiếp thành một tin nhắn hiển thị rõ ràng ngay tại vị trí hiện tại của cuộc trò chuyện
      const steerMsgId = `steer_${Date.now()}`;
      const steerMsg: UnifiedMessage = {
        id: steerMsgId,
        sender: 'user',
        text,
        images,
        files: files.length > 0 ? files : undefined,
        timestamp: new Date().toISOString(),
        statusNote: '⚡ Đã chèn vào tiến trình đang chạy',
      };
      setChatMessages((prev) => [...prev, steerMsg]);
      WailsService.saveMessage(steerMsgId, thisSessionId, 'user', text, JSON.stringify({ files, images })).catch(() => {});
      WailsService.steerAgent(thisSessionId, promptWithImages || text);
      showToast('⚡ Đã gửi chỉ dẫn bổ sung vào phiên đang chạy!');
      return;
    }

    const userMsgId = `usr_${Date.now()}`;
    const userMsg: UnifiedMessage = {
      id: userMsgId,
      sender: 'user',
      text,
      images,
      files: files.length > 0 ? files : undefined,
      timestamp: new Date().toISOString(),
    };

    setChatMessages((prev) => [...prev, userMsg]);

    try {
      const existingSession = sessions.find((s) => s.id === thisSessionId);
      const title = text.replace(/\s+/g, ' ').trim().slice(0, 48);
      if (!existingSession || existingSession.title === 'Cuộc hội thoại mới') {
        await WailsService.saveSession(thisSessionId, title);
        setActiveConversationTitle(title);
      }
      await WailsService.saveMessage(userMsgId, thisSessionId, 'user', text, JSON.stringify({ files, images }));
      loadSessions();
    } catch (err) {
      console.warn('Lỗi lưu SQLite:', err);
    }

    // Nếu kích hoạt TTG Quantum Lab (3 luồng đối kháng song song)
    if (intent === 'quantum_lab') {
      executeQuantumTurn(thisSessionId, text, promptWithImages, images, files);
      return;
    }

    // Nếu chọn từ 2 model trở lên -> Kích hoạt Multi-AI Arena
    if (models && models.length >= 2) {
      executeMultiAITurn(thisSessionId, text, promptWithImages, images, files, models);
      return;
    }

    // Nếu chỉ định 1 model cụ thể
    if (models && models.length === 1 && models[0] !== selectedModel) {
      setSelectedModel(models[0]);
    }

    executeChatTurn(thisSessionId, text, promptWithImages, images, files);
  };

  const handleUndoMessage = (msg: UnifiedMessage) => {
    openConfirmUndo(msg);
  };

  const handleJumpToTimelineEntry = useCallback((entry: TimelineActivityEntry) => {
    const targetEl =
      entry.messageId === 'live'
        ? document.querySelector('[data-live-turn]')
        : document.getElementById(`vibe-msg-${entry.messageId}`);
    if (targetEl instanceof HTMLElement) {
      targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' });
      targetEl.classList.remove('ttg-highlight-target');
      void targetEl.offsetWidth;
      targetEl.classList.add('ttg-highlight-target');
      window.setTimeout(() => targetEl.classList.remove('ttg-highlight-target'), 1600);
    }
  }, []);

  const hasDrawerOpen = routeMeta.supportsInspector && (Boolean(activeDetailsPayload) || timelineDrawerOpen);

  return (
    <div
      onDragOver={handleDragOver}
      onDragLeave={handleDragLeave}
      onDrop={handleDrop}
      style={{
        height: '100vh',
        width: '100vw',
        overflow: 'hidden',
        background: 'var(--ttg-bg-base)',
        position: 'relative',
      }}
    >
      <WorkbenchShell
        modeKey={mode}
        sidebarCollapsed={sidebarCollapsed}
        focusMode={focusMode}
        onSidebarCollapsedChange={handleSidebarCollapsedChange}
        detailsOpen={hasDrawerOpen}
        sidebar={
          <AppSidebar
            mode={mode}
            previousMode={previousMode}
            onModeChange={(next) => {
              if (mode !== 'settings') setPreviousMode(mode);
              void handleModeChange(next);
            }}
            collapsed={sidebarCollapsed}
            onToggleCollapse={() => handleSidebarCollapsedChange(!sidebarCollapsed)}
            focusMode={focusMode}
            onToggleFocusMode={() => setFocusMode((prev) => !prev)}
            workspace={workspace}
            files={files}
            activeFile={activeFile}
            onSelectFile={handleSelectFile}
            onRefreshFiles={loadFiles}
            onOpenFolder={handleOpenProjectFolder}
            sessions={sessions}
            currentSessionId={currentSessionId}
            runningSessionId={runningSessionId}
            onSelectSession={handleSelectSession}
            onNewConversation={handleNewConversation}
            onDeleteSession={handleDeleteSession}
            onSummarizeSession={handleSummarizeSession}
            onOpenCommandPalette={() => setShowCommandPalette(true)}
            onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'providers')}
            researchSubLab={researchSubLab}
            onSelectResearchSubLab={setResearchSubLab}
            assistantSessions={assistantSessions}
            currentAssistantSessionId={currentAssistantSessionId}
            onSelectAssistantSession={(sessId) => {
              window.dispatchEvent(new CustomEvent('ttg-assistant-select-session', { detail: { id: sessId } }));
            }}
            onNewAssistantConversation={() => {
              window.dispatchEvent(new CustomEvent('ttg-assistant-new-chat'));
            }}
            onOpenAssistantPanel={(panel) => {
              window.dispatchEvent(new CustomEvent('ttg-assistant-open-panel', { detail: { panel } }));
            }}
          />
        }
        details={
          <DetailsDrawer
            payload={
              timelineDrawerOpen
                ? {
                    kind: 'trajectory',
                    title: VI.timeline.title,
                    subtitle: activeConversationTitle || workspace,
                  }
                : activeDetailsPayload
            }
            pinned={detailsPinned}
            onTogglePin={() => setDetailsPinned((p) => !p)}
            onClose={() => {
              if (timelineDrawerOpen && chatLoading && currentSessionId === runningSessionId) {
                dismissedActivityTurnRef.current = `${currentSessionId}:${chatMessages.length}`;
              }
              setTimelineDrawerOpen(false);
              setScopedDetailsPayload(null);
            }}
          >
            {timelineDrawerOpen && (
              <ActivityPanel
                sessionId={currentSessionId}
                messages={chatMessages}
                liveToolCalls={currentSessionId === runningSessionId ? liveToolCalls : []}
                livePlan={currentSessionId === runningSessionId ? livePlan : null}
                liveStatus={currentSessionId === runningSessionId ? liveStatus : null}
                liveSeconds={currentSessionId === runningSessionId ? liveSeconds : undefined}
                loading={chatLoading && currentSessionId === runningSessionId}
                modifiedFiles={modifiedFiles}
                pendingApproval={activePendingApproval}
                autoOpenActivity={autoOpenActivity}
                onToggleAutoOpen={handleToggleAutoOpenActivity}
                onOpenFile={handleOpenFile}
                onJumpToEntry={handleJumpToTimelineEntry}
                onInspectEntry={(entry) => {
                  if (entry.toolCall) {
                    setScopedDetailsPayload({
                      kind: 'tool',
                      title: entry.title,
                      subtitle: entry.detail,
                      content:
                        typeof entry.toolCall.result === 'string'
                          ? entry.toolCall.result
                          : JSON.stringify(entry.toolCall.arguments || entry.toolCall, null, 2),
                      meta: {
                        'Công cụ': entry.toolCall.name,
                        'Lượt': entry.turnIndex,
                        'Thời gian': entry.durationMs ? `${Math.round(entry.durationMs)} ms` : undefined,
                      },
                    });
                  }
                }}
              />
            )}
          </DetailsDrawer>
        }
        overlays={
          <>
            {focusMode && (
              <button
                type="button"
                className="ttg-focus-exit-pill"
                onClick={() => setFocusMode(false)}
                title={`${VI.nav.exitFocusMode} (Ctrl+\\)`}
              >
                <span>{VI.nav.exitFocusMode}</span>
              </button>
            )}
            <CommandPalette
              isOpen={showCommandPalette}
              onClose={() => setShowCommandPalette(false)}
              onSwitchMode={handleModeChange}
              onOpenFolder={handleOpenProjectFolder}
              onSaveFile={() => activeFile && handleSaveFile(activeFile, fileContent)}
              onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'appearance')}
              onRollback={() => handleRollback()}
              onRefreshFiles={loadFiles}
              onRunMultiAI={() => handleModeChange('multi-ai')}
            />

            {isDraggingOver && (
              <div
                style={{
                  position: 'absolute',
                  inset: 0,
                  background: 'var(--ttg-bg-backdrop)',
                  border: '2px dashed var(--ttg-accent)',
                  zIndex: 99999,
                  display: 'flex',
                  flexDirection: 'column',
                  alignItems: 'center',
                  justifyContent: 'center',
                  gap: '12px',
                  color: 'var(--ttg-text-primary)',
                  pointerEvents: 'none',
                }}
              >
                <FolderOpen size={40} style={{ color: 'var(--ttg-accent)' }} />
                <div style={{ fontSize: '18px', fontWeight: 600 }}>
                  Thả thư mục dự án vào đây để mở (Open Workspace)
                </div>
                <div style={{ fontSize: '13px', color: 'var(--ttg-text-secondary)' }}>
                  Toàn bộ giao diện Vibe, Code, Assistant & Research Lab sẽ chuyển sang dự án mới
                </div>
              </div>
            )}

            {notification && (
              <div
                role="status"
                style={{
                  position: 'fixed',
                  bottom: '20px',
                  right: '20px',
                  background: 'var(--ttg-bg-elevated)',
                  border: '1px solid var(--ttg-border-default)',
                  boxShadow: 'var(--ttg-shadow-lg)',
                  borderRadius: '10px',
                  padding: '9px 14px',
                  color: 'var(--ttg-text-primary)',
                  fontSize: '12.5px',
                  fontWeight: 500,
                  zIndex: 9999,
                  display: 'flex',
                  alignItems: 'center',
                  gap: '8px',
                }}
              >
                <ArrowDownCircle size={15} style={{ color: 'var(--ttg-accent)' }} />
                <span>{notification}</span>
              </div>
            )}

            <ConfirmUndoModal
              isOpen={undoModalState.isOpen}
              onClose={() => setUndoModalState((prev) => ({ ...prev, isOpen: false }))}
              onConfirm={handleConfirmUndoAction}
              modifiedFiles={undoModalState.modifiedFiles}
              createdFiles={undoModalState.createdFiles}
            />
          </>
        }
      >
        {mode === 'assistant' && (
          <AssistantWindow
            key={workspace}
            embeddedInShell
            onSessionsSync={handleAssistantSessionsSync}
            onBack={() => void handleModeChange('vibe')}
          />
        )}
        <div style={{ height: '100%', width: '100%', display: mode === 'vibe' ? 'flex' : 'none', flexDirection: 'column', minHeight: 0 }}>
          <VibeMode
            workspace={workspace}
            toolCount={tools.length}
            skillCount={skills.length}
            activeFile={activeFile}
            files={files}
            onSelectFile={(f) => handleOpenFile(f)}
            onOpenFile={handleOpenFile}
            onAcceptChange={handleAcceptChange}
            onOpenFolder={handleOpenProjectFolder}
            onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'vibe')}
            onRollback={() => handleRollbackFilesOnly()}
            onAnswerQuestion={handleAnswerQuestion}
            pendingQuestion={pendingQuestion}
            pendingApproval={activePendingApproval}
            onApproveTool={() => void resolveScopedToolApproval(true)}
            onDenyTool={() => void resolveScopedToolApproval(false)}
            currentSessionId={currentSessionId}
            runningSessionId={runningSessionId}
            activeConversationTitle={activeConversationTitle}
            conversationMessages={chatMessages}
            sessions={sessions}
            loading={chatLoading && currentSessionId === runningSessionId}
            liveStatus={currentSessionId === runningSessionId ? liveStatus : null}
            liveThinking={currentSessionId === runningSessionId ? liveThinking : null}
            livePlan={currentSessionId === runningSessionId ? livePlan : null}
            liveToolCalls={currentSessionId === runningSessionId ? liveToolCalls : []}
            liveTrajectory={currentSessionId === runningSessionId ? liveTrajectory : []}
            liveAnswer={currentSessionId === runningSessionId ? liveAnswer : null}
            liveSeconds={currentSessionId === runningSessionId ? liveSeconds : 1}
            selectedModel={selectedModel}
            onSelectModel={handleSelectModel}
            onSendMessage={handleSendMessage}
            onCancelChat={handleCancelChat}
            onSelectSession={handleSelectSession}
            onNewConversation={handleNewConversation}
            onDeleteSession={handleDeleteSession}
            onSummarizeSession={handleSummarizeSession}
            modifiedFiles={modifiedFiles}
            showDiffCard={showDiffCard}
            onCloseDiffCard={() => setShowDiffCard(false)}
            permissionMode={permissionMode}
            onSelectPermissionMode={handlePermissionChange}
            onUndoMessage={handleUndoMessage}
            onClearPlan={handleClearPlan}
            onSelectArenaResponse={handleSelectArenaResponse}
            onArenaModelChange={handleArenaModelChange}
            onSendArenaFollowUp={handleSendArenaFollowUp}
            onRemoveArenaCol={handleRemoveArenaCol}
            onAnswerArenaQuestion={handleAnswerArenaQuestion}
            detailsOpen={hasDrawerOpen}
            activeResearchSession={activeResearchSession}
            onOpenResearchSession={handleOpenResearchFromVibe}
            onInspectDetails={setScopedDetailsPayload}
            onToggleTimeline={() => {
              if (timelineDrawerOpen) {
                setTimelineDrawerOpen(false);
              } else {
                setScopedDetailsPayload(null);
                setTimelineDrawerOpen(true);
              }
            }}
            onToggleDetails={() => {
              if (hasDrawerOpen) {
                setTimelineDrawerOpen(false);
                setScopedDetailsPayload(null);
                return;
              }
              const hasTools = liveToolCalls.length > 0 || chatMessages.some((m) => (m.toolCalls?.length || 0) > 0);
              if (hasTools) {
                setTimelineDrawerOpen(true);
              } else if (modifiedFiles.length > 0) {
                setScopedDetailsPayload({
                  kind: 'diff',
                  title: 'Tệp đã thay đổi trong phiên',
                  subtitle: workspace,
                  content: modifiedFiles.join('\n'),
                });
              } else {
                showToast('Chưa có công cụ, diff hoặc tệp cần kiểm tra trong phiên này.');
              }
            }}
          />
        </div>
        <div style={{ height: '100%', width: '100%', display: mode === 'ide' ? 'flex' : 'none', flexDirection: 'column', minHeight: 0 }}>
          <IDEMode
            workspace={workspace}
            files={files}
            activeFile={activeFile}
            fileContent={fileContent}
            checkpoints={checkpoints}
            tools={tools}
            skills={skills}
            activeHighlight={activeHighlight}
            onOpenFile={handleOpenFile}
            onAcceptChange={handleAcceptChange}
            onSelectFile={handleSelectFile}
            editorReadOnly={!editorWritable || !editorClient.current.reserved(activeFile)}
            editorConflict={editorConflict}
            onResolveEditorConflict={resolveEditorConflict}
            onEditorFocus={() => { if(activeFileRef.current) void handleSelectFile(activeFileRef.current); }}
            onEditorBlur={() => { if(!editorClient.current.anyDirty()) {setEditorWritable(false); void editorClient.current.releaseClean().catch(console.error);} }}
            onContentChange={(val) => { editorClient.current.update(activeFile, val); setFileContent(val); }}
            onSaveFile={handleSaveFile}
            onRefreshFiles={loadFiles}
            onTriggerAgent={handleTriggerAgent}
            onRollback={handleRollbackFilesOnly}
            onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'appearance')}
            currentSessionId={currentSessionId}
            activeConversationTitle={activeConversationTitle}
            messages={chatMessages}
            sessions={sessions}
            loading={chatLoading && currentSessionId === runningSessionId}
            liveStatus={currentSessionId === runningSessionId ? liveStatus : null}
            liveThinking={currentSessionId === runningSessionId ? liveThinking : null}
            livePlan={currentSessionId === runningSessionId ? livePlan : null}
            liveToolCalls={currentSessionId === runningSessionId ? liveToolCalls : []}
            liveTrajectory={currentSessionId === runningSessionId ? liveTrajectory : []}
            liveAnswer={currentSessionId === runningSessionId ? liveAnswer : null}
            liveSeconds={currentSessionId === runningSessionId ? liveSeconds : 1}
            selectedModel={selectedModel}
            onSelectModel={handleSelectModel}
            onSendMessage={handleSendMessage}
            onCancelChat={handleCancelChat}
            onSelectSession={handleSelectSession}
            onNewConversation={handleNewConversation}
            onDeleteSession={handleDeleteSession}
            onUndoMessage={handleUndoMessage}
            permissionMode={permissionMode}
            onSelectPermissionMode={handlePermissionChange}
            pendingQuestion={pendingQuestion}
            onAnswerQuestion={handleAnswerQuestion}
            pendingApproval={activePendingApproval}
            onApproveTool={() => void resolveScopedToolApproval(true)}
            onDenyTool={() => void resolveScopedToolApproval(false)}
            onClearPlan={handleClearPlan}
            showLeftSidebar={!sidebarCollapsed}
            onToggleLeftSidebar={() => handleSidebarCollapsedChange(!sidebarCollapsed)}
            showTerminal={showTerminal}
            onToggleTerminal={() => setShowTerminal((p) => !p)}
            showRightChat={showRightChat}
            onToggleRightChat={() => setShowRightChat((p) => !p)}
            onToggleFocusMode={() => setFocusMode((p) => !p)}
            onResetLayout={() => {
              handleSidebarCollapsedChange(false);
              setFocusMode(false);
              setShowTerminal(true);
              setShowRightChat(false);
            }}
          />
        </div>
        {mode === 'research' && (
          <div style={{ height: '100%', width: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 }} data-testid="research-workspace">
            <ExperimentLab
              activeLab={researchSubLab}
              onActiveLabChange={setResearchSubLab}
              focusedExperimentId={focusedExperimentId}
              onBackToVibe={() => setMode('vibe')}
              onInspectEvidence={(title, content) =>
                setScopedDetailsPayload({ kind: 'evidence', title, subtitle: 'Bằng chứng Phòng nghiên cứu', content })
              }
            />
          </div>
        )}
        {mode === 'multi-ai' && (
          <div style={{ height: '100%', width: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 }} data-testid="multi-ai-workspace">
            <MultiAIMode
              workspace={workspace}
              activeFile={activeFile}
              onApplyToEditor={handleApplySolutionFromMultiAI}
              onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'appearance')}
            />
          </div>
        )}
        {mode === 'settings' && (
          <SettingsModal
            asWorkspace
            isOpen={true}
            initialTab={settingsTab}
            onClose={() => setMode(previousMode === 'settings' ? 'vibe' : previousMode)}
            onRefreshModels={loadFiles}
            selectedModel={selectedModel}
            onSelectModel={handleSelectModel}
          />
        )}
      </WorkbenchShell>
    </div>
  );
};

export default App;
