import { recordContextEvent } from './components/common/ContextMeter';
// ============================================================================
// TỆP: frontend/src/App.tsx
// MỤC ĐÍCH: Component gốc của ứng dụng: quản lý trạng thái toàn cục, chủ đề, sự kiện agent và chuyển giữa các chế độ.
// LIÊN KẾT: Được main.tsx render; dùng TitleBar, StatusBar, VibeMode, IDEMode, MultiAIMode, AssistantWindow, CommandPalette, SettingsModal và WailsService.
// ============================================================================

import { retractTurnText, finalizeTurnTrajectory, isTransientOrDirectiveText, isIncompleteTurn } from './services/turnState';
import { THEME_PRESETS, resolveEffectiveAppearance } from './services/themes';
import { extractFileMentions } from './services/fileMentions';
import { isBinaryFile } from './services/fileKinds';
import React, { useState, useEffect, useCallback, useRef } from 'react';
import { WorkbenchShell } from './components/shell/WorkbenchShell';
import { useWallpaper } from './services/wallpaper';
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
import { ResearchConversation } from './components/conversation/ResearchConversation';
import { researchToolLabels, useResearchConversation } from './services/researchConversation';
import { CommandPalette } from './components/common/CommandPalette';
import { SettingsModal } from './components/common/SettingsModal';
import { AppMode, Plan, Checkpoint, ToolDefinition, Skill, AgentEvent, ToolCall, UnifiedMessage, TrajectoryItem, MultiAIConfig } from './types';
import { WailsService } from './services/wailsBridge';
import { EditorBufferClient } from './services/editorBuffers';
import { editorDiagnostic } from './services/editorDiagnostics';
import { FolderOpen } from 'lucide-react';

import { PermissionMode } from './components/common/PermissionSelector';
import { PendingQuestionData, extractOptionsFromText, extractQuestionPrompt } from './components/agent/QuestionCard';
import { NotificationCenter } from './components/common/NotificationCenter';
import { addNotification, type NotificationEntry } from './services/notifications';
import { ConfirmUndoModal } from './components/common/ConfirmUndoModal';
import { ArenaModelItem } from './components/agent/MultiModelArenaCard';

import { trackFlow, type Flow } from './components/conversation/harnessFlow';

type VibeTurn = {
  flow?: Flow;
  controller: AbortController;
  canceling: boolean;
  delegated?: boolean;
  modelName?: string;
  dispose?: () => void;
  settled: boolean;
  workspaceGen: number;
  startedAt: number;
  seconds: number;
  status: string;
  thinking: string;
  plan: Plan | null;
  tools: ToolCall[];
  trajectory: TrajectoryItem[];
  answer: string | null;
  question: PendingQuestionData | null;
};

function isAssistantHistory(id: string): boolean {
  return /^(asst_|tg_|cron_asst_)/.test(id);
}

// [App] Tác dụng: Component/Hàm giao diện xử lý app | Liên kết: frontend/src/App.tsx.
export const App: React.FC = () => {
  const [mode, setMode] = useState<AppMode>('vibe');
  const wallpaper = useWallpaper();
  useEffect(() => { const off = (window as any).runtime?.EventsOn?.('assistant:open', () => setMode('assistant')); return () => off?.(); }, []);
  const [workspace, setWorkspace] = useState('');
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
  const [notifications, setNotifications] = useState<NotificationEntry[]>([]);
  const notificationId = useRef(0);

  const [permissionMode, setPermissionMode] = useState<PermissionMode>(() => {
    return (localStorage.getItem('ttgide_permission_mode') as PermissionMode) || 'full';
  });

  const handlePermissionChange = async (newMode: PermissionMode) => {
    setPermissionMode(newMode);
    localStorage.setItem('ttgide_permission_mode', newMode);
    try {
      await WailsService.setPermissionMode(newMode);
    } catch (e) {
      console.error('Lỗi lưu permissionMode:', e);
    }
  };

  // --- UNIFIED CHAT & SESSION STATE (Đồng bộ 100% giữa Vibe Workspace & IDE Mode) ---
  const [currentSessionId, setCurrentSessionId] = useState<string>(() => `sess_${Date.now()}`);
  const [legacyRunningSessionId, setRunningSessionId] = useState<string | null>(null);
  const currentSessionIdRef = useRef(currentSessionId);
  currentSessionIdRef.current = currentSessionId;
  const [activeConversationTitle, setActiveConversationTitle] = useState<string>('Cuộc hội thoại hiện tại');
  const [chatMessages, setChatMessages] = useState<UnifiedMessage[]>([]);
  const [sessions, setSessions] = useState<{ id: string; title: string; createdAt?: string; updatedAt?: string }[]>([]);
  const [legacyChatLoading, setChatLoading] = useState(false);
  const [legacyStatus, setLiveStatus] = useState<string | null>(null);
  const [legacyPlan, setLivePlan] = useState<Plan | null>(null);
  const [legacySeconds, setLiveSeconds] = useState(1);
  const vibeTurns = useRef(new Map<string, VibeTurn>());
  const vibeSubmissions = useRef(new Set<string>());
  const [, setVibeRevision] = useState(0);
  const refreshVibeTurns = () => setVibeRevision((revision) => revision + 1);
  const visibleTurn = vibeTurns.current.get(currentSessionId);
  const runningSessionId = visibleTurn ? currentSessionId : legacyRunningSessionId;
  const chatLoading = Boolean(visibleTurn) || legacyChatLoading;
  const liveStatus = visibleTurn?.status ?? legacyStatus;
  const liveThinking = visibleTurn?.thinking ?? null;
  const livePlan = visibleTurn ? visibleTurn.plan : legacyPlan;
  const liveToolCalls = visibleTurn ? [...visibleTurn.tools] : [];
  const liveTrajectory = visibleTurn ? [...visibleTurn.trajectory] : [];
  const liveAnswer = visibleTurn?.answer ?? null;
  const liveSeconds = visibleTurn?.seconds ?? legacySeconds;
  const pendingQuestion = visibleTurn?.question ?? null;

  const handleAnswerQuestion = async (ans: string) => {
    const sessionId = currentSessionIdRef.current;
    const run = vibeTurns.current.get(sessionId);
    const question = run?.question;
    if (!run || !question) {
      void handleSendMessage(ans);
      return;
    }
    let accepted: boolean;
    if (question.approvalId) {
      accepted = await WailsService.resolveToolApproval(question.approvalId, ans === question.options[0]).catch(() => false);
    } else if (question.questionId) {
      accepted = await WailsService.answerSessionQuestion(sessionId, question.questionId, ans).catch(() => false);
    } else {
      if (vibeTurns.current.size !== 1) return;
      WailsService.answerQuestion(ans);
      accepted = true;
    }
    if (!accepted || run.workspaceGen !== workspaceGenRef.current) return;
    if (run.question === question) {
      run.question = null;
      refreshVibeTurns();
    }
    if (question.question.startsWith('Authorize task capabilities [')) return;
    const id = 'ans_' + crypto.randomUUID();
    if (currentSessionIdRef.current === sessionId) {
      setChatMessages((prev) => [...prev, { id, sender: 'user', text: ans }]);
    }
    await WailsService.saveMessage(id, sessionId, 'user', ans, '{}').catch(() => {});
  };

  const handleClearPlan = () => {
    if (visibleTurn) {
      visibleTurn.plan = null;
      refreshVibeTurns();
    } else {
      setLivePlan(null);
    }
    setChatMessages((prev) =>
      prev.map((m) => (m.plan ? { ...m, plan: undefined } : m))
    );
    notify('Đã xóa kế hoạch.');
  };
  const [selectedModel, setSelectedModel] = useState<string>(() => {
    return localStorage.getItem('ttgide_selected_model') || 'nemotron-3.5-lightning-free';
  });

  const applyDisplayedModel = useCallback((modelId: string) => {
    if (!modelId) return;
    setSelectedModel(modelId);
    try { localStorage.setItem('ttgide_selected_model', modelId); } catch {}
  }, []);

  const handleSelectModel = useCallback((modelId: string) => {
    if (!modelId) return;
    try {
      applyDisplayedModel(modelId);
      WailsService.setAgentModel(modelId).catch((error) => console.warn('Lỗi lưu model đã chọn:', error));
    } catch (e) {
      console.warn('Lỗi lưu model đã chọn:', e);
    }
  }, [applyDisplayedModel]);

  // Đồng bộ model đã lưu vào backend ngay khi ứng dụng khởi chạy
  useEffect(() => {
    let current = true;
    WailsService.getSetting('selected_model').then((workspaceModel) => {
      if (!current) return;
      if (workspaceModel) {
        applyDisplayedModel(workspaceModel);
      } else {
        const saved = localStorage.getItem('ttgide_selected_model');
        if (saved) return WailsService.setAgentModel(saved);
      }
    }).catch(() => {});
    return () => { current = false; };
  }, [applyDisplayedModel]);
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
  const [assistantActivityOpen, setAssistantActivityOpen] = useState(false);
  const [assistantActivityHost, setAssistantActivityHost] = useState<HTMLDivElement | null>(null);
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
      for (const run of vibeTurns.current.values()) {
        run.controller.abort();
        run.dispose?.();
      }
      vibeTurns.current.clear();
      refreshVibeTurns();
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

  const researchLinks = useResearchConversation(workspace, workspaceGen, currentSessionId);
  const researchActivity = researchLinks.length ? (
    <ResearchConversation key={JSON.stringify([workspace, workspaceGen, currentSessionId])} links={researchLinks} />
  ) : undefined;

  const [showLeftSidebar, setShowLeftSidebar] = useState(true);
  const [showTerminal, setShowTerminal] = useState(true);
  const [showRightChat, setShowRightChat] = useState(false);

  useEffect(() => {
    const chatVisible = mode !== 'ide' || showRightChat;
    (window as any).go?.main?.App?.AssistantCall?.('notch_chat_visible', JSON.stringify({ enabled: chatVisible }))?.catch?.(() => {});
  }, [mode, showRightChat]);


  useEffect(() => { const refresh = () => { void WailsService.getRegisteredTools().then(setTools).catch(console.error); }; window.addEventListener('ttgide-tools-changed', refresh); return () => window.removeEventListener('ttgide-tools-changed', refresh); }, []);

  // Modals / Settings Workspace state (V3 Section 10: Settings is a first-class workspace)
  const [showCommandPalette, setShowCommandPalette] = useState(false);
  const [settingsTab, setSettingsTab] = useState<any>('providers');
  const handleOpenSettings = (tab?: any) => {
    if (tab) setSettingsTab(tab);
    if (mode !== 'settings') setPreviousMode(mode);
    setMode('settings');
  };

  const notify = useCallback((message: string, title = 'Ứng dụng', rotation?: NotificationEntry['rotation']) => {
    const entry: NotificationEntry = { id: ++notificationId.current, title, message, rotation, time: new Date(), unread: true };
    setNotifications(previous => addNotification(previous, entry));
  }, []);

  const markNotificationsRead = () => {
    setNotifications(previous => previous.map(entry => entry.unread ? { ...entry, unread: false } : entry));
  };

  const notificationsControl = <NotificationCenter entries={notifications} onMarkRead={markNotificationsRead}
    onClear={() => setNotifications([])}
    onDismiss={id => setNotifications(previous => previous.filter(entry => entry.id !== id))} />;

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
      notify(`Lỗi khi mở thư mục: ${err}`);
    }
  }, [workspace]);

  // Mở hộp thoại chọn thư mục dự án
  const handleOpenProjectFolder = async () => {
    try {
      const selected = await WailsService.openProjectDialog();
      if (selected) {
        await switchWorkspace(selected);
        const folderName = selected.split(/[/\\]/).pop() || selected;
        notify(`Đã mở dự án: ${folderName}`);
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
            try {
              await WailsService.setWorkspace(savedWs);
              setWorkspace((await WailsService.getWorkspace())?.trim() || cleanWs);
            } catch {
              setWorkspace(cleanWs);
            }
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

        // Reapply the user's saved choice after desktop startup.
        await WailsService.setPermissionMode(localStorage.getItem('ttgide_permission_mode') || 'full');
      } catch (e) {
        console.error('Lỗi khởi tạo TTG IDE App:', e);
      }
    };

    initApp();

    const unsubWs = WailsService.onWorkspaceChanged(async (newWs, modelId) => {
      if (!newWs) return;
      const clean = newWs.trim();
      if (modelId) applyDisplayedModel(modelId);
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
        notify(`Đã mở thư mục: ${folderName}`);
      } catch (e) {
        console.error('Lỗi khi nạp lại workspace sau khi kéo thả:', e);
      }
    });

    // Lắng nghe sự kiện Wails OnFileDrop trực tiếp từ hệ thống
    const handleSystemDrop = async (x: number, y: number, paths: string[]) => {
      if (paths && paths.length > 0) {
        const target = paths[0];
        // Chat consumes the actual File objects before the native workspace drop sees them.
        const elem = document.elementFromPoint(x, y);
        if (elem?.closest?.('[data-chat-panel], form, textarea')) return;

        // 2. Nếu là file code/văn bản/ảnh đơn lẻ -> Mở trong Editor thay vì đổi toàn bộ Workspace
        const ext = target.split('.').pop()?.toLowerCase() || '';
        const singleFileExts = ['py', 'js', 'ts', 'tsx', 'jsx', 'go', 'html', 'css', 'json', 'md', 'txt', 'png', 'jpg', 'jpeg', 'webp', 'gif'];
        if (singleFileExts.includes(ext)) {
          handleSelectFile(target);
          setMode('ide');
          notify(`Đã mở tệp: ${target.split(/[/\\]/).pop()}`);
          return;
        }

        // 3. Nếu là thư mục dự án -> Chuyển workspace
        await switchWorkspace(target);
        const folderName = target.split(/[/\\]/).pop() || target;
        notify(`Đã mở thư mục: ${folderName}`);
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
      recordContextEvent(evt);
      if (evt?.type === 'model_rotated' && evt?.payload) {
        const p = evt.payload as any;
        const nextId = p.toModelId || p.toModel;
        if (nextId && p.scope !== 'turn' && evt.sessionId === currentSessionIdRef.current && !vibeTurns.current.has(evt.sessionId)) {
          setSelectedModel(nextId);
          try {
            localStorage.setItem('ttgide_selected_model', nextId);
          } catch {}
        }
        const targetModel = p.toModel || nextId;
        if (targetModel) {
          notify('', 'Đã đổi mô hình', { session: evt.sessionId, from: p.fromModel || '', to: targetModel, count: 1 });
        }
        return;
      }
      if (!evt?.sessionId || evt.sessionId.startsWith('tg_chat_') || evt.sessionId.startsWith('cron_')) return;
      if (!evt.sessionId.startsWith('sess_')) return;
      if (evt.type === 'approval_resolved' && evt.payload?.requestId) {
        const requestId = String(evt.payload.requestId);
        resolvedApprovalIdsRef.current.add(requestId);
        setPendingApprovals(prev => prev.filter(item => item.sessionId !== evt.sessionId || item.requestId !== requestId));
        return;
      }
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
      if (evt.type === 'status' && !vibeTurns.current.has(evt.sessionId)) {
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
      runtime?.OnFileDropOff?.();
      unsubOsDrop?.();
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
        notify(`Đã mở tệp: ${target.split(/[/\\]/).pop()}`);
        return;
      }
      await switchWorkspace(target);
      const folderName = target.split(/[/\\]/).pop() || target;
      notify(`Đã mở thư mục dự án: ${folderName}`);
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
      if (error instanceof Error && error.message.includes('"BUFFER_IS_DIRECTORY"')) {
        setActiveFile(''); setFileContent(''); return;
      }
      setFileContent(editorClient.current.draft(filePath) ?? await WailsService.readFile(filePath).catch(() => ''));
      notify(`Không thể cấp quyền sửa tệp: ${String(error)}`);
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
      notify(`Đã lưu tệp: ${path.split(/[/\\]/).pop()}`);
    } catch (error) {
      setEditorConflict(String(error));
      notify(`Xung đột khi lưu; bản chưa lưu được giữ lại: ${String(error)}`);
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

  const handleTriggerAgent = async (prompt: string, verifyCmd?: string, sessionId?: string, extraFiles?: string[], modelId?: string, signal?: AbortSignal): Promise<Plan> => {
    const sid = sessionId || `session_${Date.now()}`;

    // Extract explicit @file mentions deterministically for read-only context attachments.
    // D07: Go host TriggerAgent binds these strictly via WithReadOnlyContextFiles (never CapProjectWrite).
    const mentionedFiles = extractFileMentions(prompt);
    const readContextFiles: string[] = [];
    if (extraFiles && extraFiles.length > 0) {
      for (const ef of extraFiles) {
        if (ef && !readContextFiles.includes(ef)) readContextFiles.push(ef);
      }
    }
    for (const mf of mentionedFiles) {
      if (mf && !readContextFiles.includes(mf)) readContextFiles.push(mf);
    }

    window.dispatchEvent(new Event('ttgide-editor-suspend')); setEditorWritable(false);
    await editorClient.current.releaseClean();
    signal?.throwIfAborted();
    let plan: Plan;
    try { plan = await WailsService.triggerAgent(
      sid,
      prompt,
      verifyCmd || '',
      readContextFiles,
      modelId
    ); } finally {
      if (activeFileRef.current) {
        await handleSelectFile(activeFileRef.current).catch((error) => console.warn('Không thể làm mới editor:', error));
      }
    }
    void loadFiles(activeFile).catch((error) => console.warn('Không thể làm mới danh sách tệp:', error));
    void WailsService.listCheckpoints().then(setCheckpoints).catch((error) => console.warn('Không thể làm mới checkpoint:', error));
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
        notify(`Đã tạo tệp: ${clean}`);
      } catch (e) {
        console.error('Lỗi tạo tệp:', e);
      }
    }
  };

  const handleRunTests = async () => {
    try {
      notify('Đang chạy kiểm thử tự động (go test ./...)...');
      const out = await WailsService.runCommand('go test ./...');
      notify(`Kiểm thử: ${out ? out.slice(0, 40) : 'Hoàn thành'}`);
    } catch (e) {
      console.error(e);
    }
  };

  const [undoPending, setUndoPending] = useState(false);
  const [undoModalState, setUndoModalState] = useState<{
    isOpen: boolean;
    sessionId: string;
    targetMsg?: UnifiedMessage;
    checkpointId?: string;
    modifiedFiles: string[];
    createdFiles: string[];
  }>({ isOpen: false, sessionId: '', modifiedFiles: [], createdFiles: [] });

  const openConfirmUndo = (msg?: UnifiedMessage, cpId?: string) => {
    // A transcript edit has no implicit file rollback. A checkpoint can be
    // selected separately, with its own exact preview.
    const sessionId = currentSessionIdRef.current;
    const checkpoint = msg ? undefined : (cpId
      ? checkpoints.find((item) => item.id === cpId)
      : checkpoints.find((item) => item.sessionId === sessionId));
    if (!msg && !checkpoint) {
      notify('Không tìm thấy checkpoint để khôi phục.');
      return;
    }
    setUndoModalState({
      isOpen: true,
      sessionId,
      targetMsg: msg,
      checkpointId: checkpoint?.id,
      modifiedFiles: checkpoint?.modifiedFiles ?? checkpoint?.files ?? [],
      createdFiles: checkpoint?.createdFiles ?? [],
    });
  };

  const handleConfirmUndoAction = async () => {
    const { targetMsg, checkpointId, sessionId } = undoModalState;
    const generation = workspaceGenRef.current;
    if (sessionId !== currentSessionIdRef.current || vibeSubmissions.current.has(sessionId)) return;
    if (checkpointId && ([...vibeTurns.current.keys()].some((id) => id !== sessionId) ||
        (legacyChatLoading && legacyRunningSessionId !== sessionId))) {
      notify('Hãy dừng các phiên đang dùng workspace trước khi khôi phục tệp.');
      return;
    }

    vibeSubmissions.current.add(sessionId);
    setUndoPending(true);
    try {
      if (vibeTurns.current.has(sessionId) || (legacyChatLoading && legacyRunningSessionId === sessionId)) {
        if (!await handleCancelChat()) return;
      }
      if (generation !== workspaceGenRef.current || sessionId !== currentSessionIdRef.current) return;
      if (checkpointId) {
        await WailsService.rollback(checkpointId);
        const updatedCps = await WailsService.listCheckpoints();
        setCheckpoints(updatedCps);
        await loadFiles();
        if (activeFile) await handleSelectFile(activeFile);
      } else if (targetMsg) {
        const index = chatMessages.findIndex((message) => message.id === targetMsg.id);
        if (index < 0) return;
        let start = index;
        while (start > 0 && chatMessages[start].sender !== 'user') start--;
        const original = chatMessages[start];
        await WailsService.deleteMessagesFrom(sessionId, original.id);
        if (generation !== workspaceGenRef.current || sessionId !== currentSessionIdRef.current) return;
        setChatMessages((prev) => {
          const cut = prev.findIndex((message) => message.id === original.id);
          return cut < 0 ? prev : prev.slice(0, cut);
        });
        if (original.sender === 'user') {
          window.dispatchEvent(new CustomEvent('ttgide-restore-prompt', { detail: original }));
        }
      }
      setUndoModalState((prev) => ({ ...prev, isOpen: false }));
    } catch (error) {
      notify('Không thể hoàn tác: ' + String(error));
    } finally {
      vibeSubmissions.current.delete(sessionId);
      setUndoPending(false);
    }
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
    notify('Đã khôi phục toàn bộ file về trạng thái trước đó.');
  };

  // 1-Click Apply solution from Multi-AI directly into Monaco Editor
  const handleApplySolutionFromMultiAI = async (solutionText: string) => {
    editorClient.current.update(activeFile, solutionText);
    setFileContent(solutionText);
    if (activeFile) {
      try {
        await WailsService.saveFile(activeFile, solutionText);
        notify(`Đã lưu và áp dụng giải pháp Multi-AI vào: ${activeFile}`);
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
      setSessions((list || []).filter(session => !isAssistantHistory(session.id)));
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
  }, [loadSessions]);

  useEffect(() => {
    setLiveSeconds(1);
    if (!legacyChatLoading) return;
    const timer = setInterval(() => setLiveSeconds((seconds) => seconds + 1), 1000);
    return () => clearInterval(timer);
  }, [legacyChatLoading]);

  const handleSelectSession = async (sess: { id: string; title: string }) => {
    if (isAssistantHistory(sess.id)) return;
    currentSessionIdRef.current = sess.id;
    setCurrentSessionId(sess.id);
    setActiveConversationTitle(sess.title);
    setChatMessages([]);
    await loadConversationMessages(sess.id);
  };

  const loadConversationMessages = async (sessionId: string) => {
    try {
      const msgs = await WailsService.getMessages(sessionId);
      if (currentSessionIdRef.current !== sessionId) return;
      if (msgs && msgs.length > 0) {
        const restored: UnifiedMessage[] = msgs.map((m: any) => {
          let extraData: any = {};
          const rawJson = m.toolCallsJson || m.toolCallsJSON || m.tool_calls_json;
          if (rawJson) {
            try {
              extraData = JSON.parse(rawJson);
            } catch {}
          }
          const restoredTools = extraData.toolCalls || (Array.isArray(extraData) ? extraData : undefined);
          const legacyDeadline = m.sender !== 'user' && extraData.runtimeError === 'TASK_DEADLINE' && Array.isArray(restoredTools);
          const cleanDeadline = (text: string) => {
            if (!legacyDeadline || typeof text !== 'string') return text;
            const marker = text.search(/\r?\n\r?\n(?:Kết quả công cụ đã ghi nhận:?|Recorded tool results:)\r?\n/);
            return marker < 0 ? text : text.slice(0, marker) + '\n\nĐã ghi nhận ' + restoredTools.length + ' thao tác. Xem chi tiết trong Lịch sử gọi công cụ.';
          };
          return {
            id: m.id || String(Date.now()),
            sender: m.sender === 'user' ? 'user' : 'agent',
            text: cleanDeadline(m.content),
            images: extraData.images || undefined,
            files: extraData.files || undefined,
            toolCalls: restoredTools,
            thinking: extraData.thinking,
            plan: extraData.plan,
            trajectory: legacyDeadline && Array.isArray(extraData.trajectory) ? extraData.trajectory.map((step: any) => step?.text ? {...step, text: cleanDeadline(step.text)} : step) : extraData.trajectory || undefined,
            workedTime: extraData.workedTime,
            statusNote: extraData.statusNote,
            providerFailure: extraData.providerFailure,
            runtimeError: extraData.runtimeError,
            timestamp: m.timestamp || m.Timestamp,
            multiArena: extraData.multiArena,
          };
        });
        const ids = new Set(restored.map((message) => message.id));
        setChatMessages((current) => [...restored, ...current.filter((message) => !ids.has(message.id))]);
      }
    } catch (error) {
      if (currentSessionIdRef.current === sessionId) console.warn('Không thể tải hội thoại:', error);
    }
  };

  const handleNewConversation = () => {
    const newId = `sess_${crypto.randomUUID()}`;
    currentSessionIdRef.current = newId;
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
      notify('Đã tạo session mới với bản tóm tắt tiếng Anh để tiếp tục công việc.');
    } catch (err: any) {
      notify(`Không thể tóm tắt session: ${err?.message || err}`);
    }
  };

  const handleCancelChat = async (): Promise<boolean> => {
    const sessionId = currentSessionIdRef.current;
    const run = vibeTurns.current.get(sessionId);
    if (!run) {
      if (legacyRunningSessionId !== sessionId) return false;
      await WailsService.cancelAgent(sessionId);
      setRunningSessionId(null);
      setChatLoading(false);
      setLiveStatus(null);
      return true;
    }
    if (run.canceling || run.settled) return false;
    run.canceling = true;
    run.controller.abort();
    run.status = 'Đang dừng phiên…';
    run.question = null;
    refreshVibeTurns();
    try {
      await WailsService.cancelAgent(sessionId);
    } catch (error) {
      run.canceling = false;
      if (run.settled && vibeTurns.current.get(sessionId) === run) vibeTurns.current.delete(sessionId);
      refreshVibeTurns();
      notify('TTG chưa xác nhận dừng phiên: ' + String(error));
      return false;
    }
    if (run.workspaceGen !== workspaceGenRef.current) return false;
    if (run.delegated) return true;
    const answer = run.answer?.trim();
    const stopMsg: UnifiedMessage = {
      id: 'stop_' + crypto.randomUUID(),
      sender: 'agent',
      text: answer ? answer + '\n\n*(Đã dừng tạo phản hồi theo yêu cầu)*' : 'Đã dừng tạo phản hồi theo yêu cầu của bạn',
      toolCalls: run.tools,
      thinking: run.thinking,
      trajectory: run.trajectory,
      plan: run.plan ?? undefined,
      statusNote: 'Đã dừng theo yêu cầu',
      timestamp: new Date().toISOString(),
    };
    if (currentSessionIdRef.current === sessionId) setChatMessages((prev) => [...prev, stopMsg]);
    await WailsService.saveMessage(stopMsg.id, sessionId, 'agent', stopMsg.text, JSON.stringify(stopMsg)).catch(() => {});
    if (vibeTurns.current.get(sessionId) === run) vibeTurns.current.delete(sessionId);
    refreshVibeTurns();
    return true;
  };

  const observeVibeTurn = (targetSessionId: string, run: VibeTurn) => {
    // Coalesce stream bursts without losing events in the per-turn state.
    let pendingFrame: number | undefined;
    const updateVisible = () => {
      if (currentSessionIdRef.current !== targetSessionId || pendingFrame !== undefined) return;
      pendingFrame = requestAnimationFrame(() => {
        pendingFrame = undefined;
        if (currentSessionIdRef.current === targetSessionId) refreshVibeTurns();
      });
    };
    const liveTimer = setInterval(() => {
      run.seconds = Math.floor((Date.now() - run.startedAt) / 1000) + 1;
      updateVisible();
    }, 1000);
    const currentRunTools = run.tools;
    let turnStartSecond = 1;
    let currentRunThinking = '';
    let currentTurnTextId = '';
    let currentTurnThoughtId = '';
    let providerFailure: UnifiedMessage['providerFailure'];
    const unsubAgent = WailsService.onAgentEvent((evt: any) => {
      if (!evt || run.controller.signal.aborted || run.workspaceGen !== workspaceGenRef.current) return;
      const evtSession = evt.sessionId || evt.sessionID;
      if (evtSession !== targetSessionId) return;
      try {

        run.flow = trackFlow(run.flow, evt.type, evt.payload);
        if (evt.type === 'provider_attempt') {
          run.modelName = evt.payload?.model;
          run.status = "Đang gọi " + run.modelName + " · Lần " + evt.payload?.attempt;
        }
        if (evt.type === 'status' && typeof evt.payload === 'string' && evt.payload.includes('Thử lại sau')) run.status = evt.payload;
        if (evt.type === 'model_rotated' && evt.payload?.scope === 'turn') {
          run.modelName = evt.payload.toModel || evt.payload.toModelId;
          run.status = 'Đang tiếp tục với ' + run.modelName;
        }
        if (evt.type === 'status' && run.delegated && typeof evt.payload === 'string' &&
            evt.payload.startsWith('Đang đợi bạn trả lời')) {
          run.status = evt.payload;
        }
        if (evt.type === 'provider_failure' && evt.payload?.stopReason) {
          providerFailure = evt.payload;
        } else if (evt.type === 'response_retracted') {
          const retractedAttemptId = typeof evt.payload?.attemptId === 'string' ? evt.payload.attemptId : '';
          const shouldRetractThought = Boolean(retractedAttemptId || evt.payload?.reason === 'transient_stream_error_retry');
          run.trajectory = retractTurnText(run.trajectory, currentTurnTextId, {
            attemptId: retractedAttemptId,
            thoughtId: currentTurnThoughtId,
            retractThought: shouldRetractThought,
          });
          currentTurnTextId = '';
          if (shouldRetractThought) {
            currentTurnThoughtId = '';
            const remainingThoughts = run.trajectory.filter(
              (item): item is Extract<TrajectoryItem, { type: 'thought' }> => item.type === 'thought'
            );
            const latestThought = remainingThoughts.length > 0 ? remainingThoughts[remainingThoughts.length - 1].text : '';
            currentRunThinking = latestThought;
            run.thinking = latestThought;
          }
          run.answer = null;
          run.status = evt.payload?.reason === 'output_limit_continuation' ? 'Đang hoàn tất câu trả lời dài' : 'Đang kiểm chứng trước khi kết luận';
          return;
        }
        if (evt.type === 'turn_start') { turnStartSecond = run.seconds; currentTurnTextId=''; currentTurnThoughtId=''; }

        if (evt.type === 'ask_question') {
          const payload = evt.payload as any;
          if (payload && payload.question) {
            run.question = {
              question: payload.question,
              options: Array.isArray(payload.options) ? payload.options : [],
              allowCustom: payload.allowCustom ?? true,
              isMultiSelect: payload.isMultiSelect ?? true,
              approvalId: typeof payload.approvalId === 'string' ? payload.approvalId : undefined,
              questionId: typeof payload.questionId === 'string' ? payload.questionId : undefined,
            };
            run.status = `Chờ bạn lựa chọn: ${payload.question.slice(0, 45)}...`;
          }
        } else if (evt.type === 'question_resolved') {
          const approvalId = evt.payload?.approvalId;
          const questionId = evt.payload?.questionId;
          if ((approvalId && run.question?.approvalId === approvalId) || (questionId && run.question?.questionId === questionId)) run.question = null;
        } else if (evt.type === 'tool_start') {
          const tc = evt.payload as ToolCall;
          if (tc) {
            const detail = tc.arguments?.path ? ` (${tc.arguments.path})` : tc.arguments?.command ? ` (${tc.arguments.command})` : '';
            run.status = `Đang thực thi: ${tc.name}${detail}...`;
            currentRunTools.push(tc);

            run.trajectory = retractTurnText(run.trajectory, currentTurnTextId).filter(
              (item) => item.type !== 'text' || !isTransientOrDirectiveText(item.text)
            );
            const traj = run.trajectory;
            const last = traj[traj.length - 1];
            if (last && last.type === 'thought' && (!last.seconds || last.seconds <= 1)) {
              last.seconds = Math.max(1, run.seconds - turnStartSecond);
            }
            currentTurnThoughtId = '';
            currentTurnTextId = '';
            traj.push({
              type: 'tool',
              toolCall: tc,
            });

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
          const tc = evt.payload && {...evt.payload, result:evt.payload.result ?? ''} as ToolCall;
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
            run.status = tc.isError ? `Lỗi khi chạy ${tc.name}` : `Đã hoàn thành: ${tc.name}`;

            const traj = run.trajectory;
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
            run.thinking = fullTh;
            const lines = fullTh.split('\n').filter(Boolean);
            const lastLine = lines[lines.length - 1] || fullTh;
            run.status = `Suy luận (${sec}s): ${lastLine.slice(0, 45)}...`;

            const traj = run.trajectory;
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
            run.answer = fullContent;

            const traj = run.trajectory;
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
          } else if (currentTurnTextId) {
            run.trajectory = retractTurnText(run.trajectory, currentTurnTextId);
            currentTurnTextId = '';
            run.answer = null;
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
            run.thinking = cleanTh;
            const lines = cleanTh.split('\n').filter(Boolean);
            const lastLine = lines[lines.length - 1] || cleanTh;
            run.status = `Suy luận (${thoughtSec}s): ${lastLine.slice(0, 45)}...`;

            const traj = run.trajectory;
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
          }
        } else if (evt.type === 'plan') {
          if (evt.payload) {
            run.plan = evt.payload as Plan;
          }
        }
      } finally {
        updateVisible();
      }
    });

    run.dispose = () => {
      if (pendingFrame !== undefined) cancelAnimationFrame(pendingFrame);
      clearInterval(liveTimer);
      unsubAgent();
    };
    return {
      get providerFailure() { return providerFailure; },
      get turnStartSecond() { return turnStartSecond; },
      get currentTurnTextId() { return currentTurnTextId; },
    };
  };

  useEffect(() => {
    const runtime = (window as any).runtime;
    const offStart = runtime?.EventsOn?.('vibe:delegated-start', (data: { sessionId: string }) => {
      const id = data?.sessionId;
      if (!id || vibeTurns.current.has(id)) return;
      const run: VibeTurn = {
        controller: new AbortController(), canceling: false, settled: false, delegated: true,
        workspaceGen: workspaceGenRef.current,
        startedAt: Date.now(), seconds: 1, status: 'Đang thực hiện công việc từ Trợ lý',
        thinking: '', plan: null, tools: [], trajectory: [], answer: null, question: null,
      };
      vibeTurns.current.set(id, run);
      observeVibeTurn(id, run);
      refreshVibeTurns();
      void loadSessions();
    });
    const offFinish = runtime?.EventsOn?.('vibe:delegated-finish', (id: string, saved: boolean) => {
      const run = vibeTurns.current.get(id);
      if (!run?.delegated || run.workspaceGen !== workspaceGenRef.current) return;
      run.dispose?.();
      vibeTurns.current.delete(id);
      setPendingApprovals(previous => previous.filter(item => item.sessionId !== id));
      refreshVibeTurns();
      if (saved && currentSessionIdRef.current === id) void loadConversationMessages(id);
      if (!saved) notify('TTG chưa lưu được kết quả công việc từ Trợ lý.');
    });
    return () => {
      offStart?.();
      offFinish?.();
    };
  }, [workspace, loadSessions]);

  const executeChatTurn = async (targetSessionId: string, promptWithImages: string, currentFiles: string[], modelId: string) => {
    if (vibeTurns.current.has(targetSessionId)) return;
    const run: VibeTurn = {
      controller: new AbortController(), canceling: false, settled: false,
      workspaceGen: workspaceGenRef.current,
      startedAt: Date.now(), seconds: 1, status: 'Đang xử lý…',
      thinking: '', plan: null, tools: [], trajectory: [], answer: null, question: null,
    };
    vibeTurns.current.set(targetSessionId, run);
    refreshVibeTurns();
    const observation = observeVibeTurn(targetSessionId, run);
    const currentRunTools = run.tools;

    try {
      const plan = await handleTriggerAgent(promptWithImages, '', targetSessionId, currentFiles, modelId, run.controller.signal);
      if (run.controller.signal.aborted || run.workspaceGen !== workspaceGenRef.current) return;
      run.plan = plan;
      if (activeFile) {
        WailsService.readFile(activeFile).then((c) => applyObservedContent(activeFile, c)).catch(() => {});
      }
      const durationSec = ((Date.now() - run.startedAt) / 1000).toFixed(1);
      const botMsgId = `bot_${crypto.randomUUID()}`;

      const finalTools = (plan.toolCalls && plan.toolCalls.length > 0)
        ? plan.toolCalls
        : currentRunTools;

      let answerText = '';
      const streamedAns = (run.answer || '').trim();
      const planAns = (plan.answer || '').trim();

      if (planAns.startsWith('Lỗi gọi Model AI:') || planAns.startsWith('⚠️ Lỗi')) {
        throw new Error(planAns);
      }

      const incomplete = isIncompleteTurn(plan);
      answerText = planAns || (incomplete ? '' : streamedAns);

      if (!answerText && incomplete) {
        answerText = 'Tác vụ chưa hoàn tất. Xem các bước thực thi trong hội thoại.';
      }
      if (!answerText) {
        answerText = plan.taskCompleted
          ? 'Tác vụ đã hoàn tất. Xem kết quả thực thi trong hội thoại.'
          : 'Lượt chạy kết thúc mà chưa có câu trả lời cuối. Xem các bước thực thi trong hội thoại.';
      }

      const resolvedThinking = (plan.thinking && plan.thinking.trim().length > 0) ? plan.thinking : (run.thinking || undefined);

      const traj = run.trajectory;
      const last = traj[traj.length - 1];
      if (last && last.type === 'thought' && (!last.seconds || last.seconds <= 1)) {
        last.seconds = Math.max(1, run.seconds - observation.turnStartSecond);
      }

      traj.splice(0,traj.length,...finalizeTurnTrajectory(traj,observation.currentTurnTextId,answerText));

      const botMsg: UnifiedMessage = {
        id: botMsgId,
        sender: 'agent',
        text: answerText,
        thinking: resolvedThinking,
        toolCalls: finalTools.length > 0 ? finalTools : undefined,
        trajectory: traj.length > 0 ? [...traj] : undefined,
        plan: plan,
        providerFailure: plan.stopReason === 'TASK_DEADLINE' ? undefined : plan.providerFailure || observation.providerFailure,
        runtimeError: plan.stopReason === 'TASK_DEADLINE' ? plan.stopReason : undefined,
        workedTime: `Phản hồi từ ${run.modelName || modelId} (${durationSec}s)`,
        timestamp: new Date().toISOString(),
      };

      // Chỉ thêm vào danh sách tin nhắn trên màn hình nếu người dùng vẫn đang ở session này
      if (currentSessionIdRef.current === targetSessionId) {
        run.answer = null;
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
        providerFailure: botMsg.providerFailure,
        runtimeError: botMsg.runtimeError,
      });
      // Luôn lưu vào SQLite theo đúng targetSessionId
      await WailsService.saveMessage(botMsgId, targetSessionId, 'agent', answerText, toolCallsJson);
    } catch (err: any) {
      if (run.controller.signal.aborted || run.workspaceGen !== workspaceGenRef.current) return;
      run.answer = null;
      const runtimeError = String(err?.message || err);
      const providerFailure = observation.providerFailure;
      const errMsg: UnifiedMessage = {
        id: `err_${crypto.randomUUID()}`,
        sender: 'agent',
        text: providerFailure
          ? 'Nhà cung cấp mô hình không tiếp nhận được yêu cầu. Tác vụ chưa hoàn tất.'
          : runtimeError.includes('UNKNOWN_OUTCOME')
            ? 'Tác vụ đã dừng vì chưa xác minh được kết quả của công cụ. Cần đối soát trước khi chạy lại.'
            : 'Tác vụ chưa hoàn tất. Xem bước gặp lỗi và chi tiết kỹ thuật bên dưới.',
        providerFailure,
        runtimeError: providerFailure ? undefined : runtimeError,
        toolCalls: [...currentRunTools],
        trajectory: run.trajectory.filter(item => item.type !== 'text'),
        timestamp: new Date().toISOString(),
      };
      if (currentSessionIdRef.current === targetSessionId) {
        setChatMessages((prev) => [...prev, errMsg]);
      }
      await WailsService.saveMessage(errMsg.id, targetSessionId, 'error', errMsg.text, JSON.stringify({ providerFailure, runtimeError: errMsg.runtimeError, toolCalls: errMsg.toolCalls, trajectory: errMsg.trajectory }));
    } finally {
      run.dispose?.();
      run.settled = true;
      if (!run.canceling && vibeTurns.current.get(targetSessionId) === run) {
        vibeTurns.current.delete(targetSessionId);
        refreshVibeTurns();
      }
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
    notify('Đã áp dụng câu trả lời vào phiên chat.');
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
    const thisSessionId = currentSessionIdRef.current;
    const generation = workspaceGenRef.current;
    const isArena = (models?.length ?? 0) >= 2;
    if ((legacyChatLoading && legacyRunningSessionId !== thisSessionId) ||
        (isArena && [...vibeTurns.current.keys()].some((id) => id !== thisSessionId))) {
      notify('Hãy chờ tác vụ đang chạy trước khi mở lượt Arena khác.');
      return;
    }
    if (vibeTurns.current.get(thisSessionId)?.canceling || vibeSubmissions.current.has(thisSessionId)) {
      window.dispatchEvent(new CustomEvent('ttgide-restore-prompt', { detail: { text, images, files } }));
      notify('Yêu cầu vẫn ở ô nhập. Hãy chờ phiên hiện tại xử lý xong.');
      return;
    }
    vibeSubmissions.current.add(thisSessionId);
    try {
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

      if (currentSessionIdRef.current !== thisSessionId || generation !== workspaceGenRef.current) return;

      if (vibeTurns.current.get(thisSessionId)?.canceling) {
        window.dispatchEvent(new CustomEvent('ttgide-restore-prompt', { detail: { text, images, files } }));
        return;
      }
      if (vibeTurns.current.has(thisSessionId) || (legacyChatLoading && legacyRunningSessionId === thisSessionId)) {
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
        notify('Đã gửi chỉ dẫn bổ sung vào phiên đang chạy!');
        return;
      }

      const userMsgId = `usr_${crypto.randomUUID()}`;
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
          if (currentSessionIdRef.current === thisSessionId) setActiveConversationTitle(title);
        }
        if (generation !== workspaceGenRef.current) return;
        await WailsService.saveMessage(userMsgId, thisSessionId, 'user', text, JSON.stringify({ files, images }));
        loadSessions();
      } catch (err) {
        if (currentSessionIdRef.current === thisSessionId && generation === workspaceGenRef.current) {
          setChatMessages((prev) => prev.filter((message) => message.id !== userMsgId));
          window.dispatchEvent(new CustomEvent('ttgide-restore-prompt', { detail: userMsg }));
          notify('Không lưu được yêu cầu, Vibe chưa chạy lượt này: ' + String(err));
        }
        return;
      }

      if (generation !== workspaceGenRef.current) return;

      // Nếu chọn từ 2 model trở lên -> Kích hoạt Multi-AI Arena
      if (models && models.length >= 2) {
        executeMultiAITurn(thisSessionId, text, promptWithImages, images, files, models);
        return;
      }

      // Nếu chỉ định 1 model cụ thể
      const turnModelId = models?.length === 1 ? models[0] : selectedModel;
      if (turnModelId !== selectedModel) {
        applyDisplayedModel(turnModelId);
      }

      void executeChatTurn(thisSessionId, promptWithImages, files, turnModelId);
    } finally {
      vibeSubmissions.current.delete(thisSessionId);
    }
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

  const hasDrawerOpen = mode === 'assistant'
    ? assistantActivityOpen
    : routeMeta.supportsInspector && (Boolean(activeDetailsPayload) || timelineDrawerOpen);

  return (
    <div
      onDragOverCapture={event => {
        if (isDraggingOver && (event.target as Element)?.closest?.('[data-chat-panel]')) setIsDraggingOver(false);
      }}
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
        wallpaperUrl={wallpaper.imageUrl}
        wallpaperDim={wallpaper.preferences.dim}
        glassBlur={wallpaper.preferences.blur}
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
            runningSessionId={legacyRunningSessionId}
            runningSessionIds={[...vibeTurns.current.keys()]}
            onSelectSession={handleSelectSession}
            onNewConversation={handleNewConversation}
            onDeleteSession={handleDeleteSession}
            onSummarizeSession={handleSummarizeSession}
            onOpenCommandPalette={() => setShowCommandPalette(true)}
            onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'providers')}
            assistantSessions={assistantSessions}
            onDeleteAssistantSession={(id) => {
              window.dispatchEvent(new CustomEvent('ttg-assistant-delete-session', { detail: { id } }));
            }}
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
        details={mode === 'assistant' ? <div ref={setAssistantActivityHost} className="ttg-assistant-activity-host" /> :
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
                flow={visibleTurn?.flow}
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
                    const call = entry.toolCall;
                    const isResearch = Object.prototype.hasOwnProperty.call(researchToolLabels, call.name);
                    const isDiscovery = call.name === 'tool_search' || call.name === 'tool_describe';
                    const summary = isResearch
                      ? 'Mở mục Nghiên cứu trong hội thoại để xem kết quả và bằng chứng đã ghi nhận.'
                      : isDiscovery ? 'Công cụ dùng để tìm hoặc đọc mô tả khả năng cần cho yêu cầu.' : undefined;
                    setScopedDetailsPayload({
                      kind: 'tool',
                      title: isResearch ? researchToolLabels[call.name] : entry.title,
                      subtitle: entry.detail,
                      content: summary ?? (typeof call.result === 'string'
                        ? call.result : JSON.stringify(call.arguments || call, null, 2)),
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
              onSaveFile={activeFile ? () => void handleSaveFile(activeFile, fileContent) : undefined}
              onOpenSettings={(tab?: string) => handleOpenSettings(tab || 'appearance')}
              onRollback={() => handleRollback()}
              onRefreshFiles={loadFiles}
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
                  Các hội thoại và công cụ sẽ chuyển sang dự án mới
                </div>
              </div>
            )}

            <ConfirmUndoModal
              isOpen={undoModalState.isOpen}
              onClose={() => { if (!undoPending) setUndoModalState((prev) => ({ ...prev, isOpen: false })); }}
              isLoading={undoPending}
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
            notificationControl={notificationsControl}
            activityHost={assistantActivityHost}
            activityOpen={assistantActivityOpen}
            onActivityOpenChange={setAssistantActivityOpen}
            autoOpenActivity={autoOpenActivity}
            onToggleAutoOpenActivity={handleToggleAutoOpenActivity}
            onSessionsSync={handleAssistantSessionsSync}
            onBack={() => void handleModeChange('vibe')}
          />
        )}
        <div style={{ height: '100%', width: '100%', display: mode === 'vibe' ? 'flex' : 'none', flexDirection: 'column', minHeight: 0 }}>
          <VibeMode
            notificationControl={mode === 'vibe' ? notificationsControl : undefined}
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
            researchActivity={mode === 'vibe' ? researchActivity : undefined}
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
                notify('Chưa có công cụ, diff hoặc tệp cần kiểm tra trong phiên này.');
              }
            }}
          />
        </div>
        <div style={{ height: '100%', width: '100%', display: mode === 'ide' ? 'flex' : 'none', flexDirection: 'column', minHeight: 0 }}>
          <IDEMode
            notificationControl={mode === 'ide' ? notificationsControl : undefined}
            researchActivity={mode === 'ide' ? researchActivity : undefined}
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
        {mode === 'multi-ai' && (
          <div style={{ height: '100%', width: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 }} data-testid="multi-ai-workspace">
            <MultiAIMode
              notificationControl={notificationsControl}
              onNotify={message => notify(message, 'Đối chiếu mô hình')}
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
            workspace={workspace}
            wallpaper={wallpaper}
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
