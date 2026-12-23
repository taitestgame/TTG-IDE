// ============================================================================
// TỆP: frontend/src/components/shell/AppSidebar.tsx
// MỤC ĐÍCH: Single Left Sidebar theo ngữ cảnh V3:
//           - Code Mode: Mode Switcher nhỏ gọn (TTG · Lập trình ▼) + CodeSidebarContent (Tệp|Tìm|Git)
//           - Vibe / Trợ lý / Đa mô hình: Điều hướng Halyard + nội dung ngữ cảnh
// ============================================================================

import React, { memo, useEffect, useRef, useState } from 'react';
import {
  ArrowLeft,
  ChevronDown,
  Code2,
  Layers,
  Sparkles,
  Terminal,
  ChevronRight,
  Clock3,
  Eye,
  EyeOff,
  FolderOpen,
  History,
  List,
  Maximize2,
  MessageSquare,
  Monitor,
  Moon,
  MoreHorizontal,
  Network,
  PanelLeftClose,
  PanelLeftOpen,
  Plug,
  Plus,
  Search,
  Settings,
  Sun,
  Trash2,
} from 'lucide-react';
import { AppMode } from '../../types';
import { WailsService } from '../../services/wailsBridge';
import { VI } from '../../services/i18n';
import { WORKSPACE_ROUTES } from '../../services/navigation';
import { CodeSidebarContent } from '../filetree/CodeSidebarContent';

export interface SidebarSessionItem {
  id: string;
  title: string;
  createdAt?: string;
  updatedAt?: string;
}

export interface AppSidebarProps {
  mode: AppMode;
  previousMode?: AppMode;
  onModeChange: (mode: AppMode) => void;
  collapsed: boolean;
  onToggleCollapse: () => void;
  focusMode?: boolean;
  onToggleFocusMode?: () => void;
  workspace: string;
  files?: string[];
  activeFile?: string;
  onSelectFile?: (file: string) => void;
  onRefreshFiles?: (preserveFile?: string) => void;
  onOpenFolder: () => void;
  sessions: SidebarSessionItem[];
  currentSessionId: string;
  runningSessionId?: string | null;
  runningSessionIds?: readonly string[];
  onSelectSession: (sess: { id: string; title: string }) => void;
  onNewConversation: () => void;
  onDeleteSession: (e: React.MouseEvent, id: string) => void;
  onSummarizeSession?: (id: string) => void | Promise<void>;
  onOpenCommandPalette: () => void;
  onOpenSettings: (tab?: string) => void;
  assistantSessions?: SidebarSessionItem[];
  onDeleteAssistantSession?: (id: string) => void;
  currentAssistantSessionId?: string;
  onSelectAssistantSession?: (id: string) => void;
  onNewAssistantConversation?: () => void;
  onOpenAssistantPanel?: (panel: string) => void;
}

export const AppSidebar: React.FC<AppSidebarProps> = memo(({
  mode,
  previousMode = 'vibe',
  onModeChange,
  collapsed,
  onToggleCollapse,
  focusMode = false,
  onToggleFocusMode,
  workspace,
  files = [],
  activeFile = '',
  onSelectFile,
  onRefreshFiles,
  onOpenFolder,
  sessions,
  currentSessionId,
  runningSessionId,
  runningSessionIds,
  onSelectSession,
  onNewConversation,
  onDeleteSession,
  onSummarizeSession,
  onOpenCommandPalette,
  onOpenSettings,
  assistantSessions = [],
  onDeleteAssistantSession,
  currentAssistantSessionId = '',
  onSelectAssistantSession,
  onNewAssistantConversation,
  onOpenAssistantPanel,
}) => {
  const [searchQuery, setSearchQuery] = useState('');
  const searchInput = useRef<HTMLInputElement>(null);
  const [workspaceExpanded, setWorkspaceExpanded] = useState(true);
  const [modeMenuOpen, setModeMenuOpen] = useState(false);
  const modeMenuRef = useRef<HTMLDivElement>(null);
  const [showHistorySection, setShowHistorySection] = useState<boolean>(() => {
    try { return localStorage.getItem('ttg_sidebar_show_history') !== 'false'; } catch { return true; }
  });
  const [openMenuId, setOpenMenuId] = useState<string | null>(null);
  const [notchEnabled, setNotchEnabled] = useState<boolean | null>(null);
  const [themePreset, setThemePreset] = useState<string>(() => {
    try { return localStorage.getItem('ttgide_theme_color') || 'halyard-dark'; } catch { return 'halyard-dark'; }
  });

  useEffect(() => {
    const sync = (e: any) => setThemePreset(e?.detail?.id || localStorage.getItem('ttgide_theme_color') || 'halyard-dark');
    window.addEventListener('ttgide_theme_updated', sync);
    return () => window.removeEventListener('ttgide_theme_updated', sync);
  }, []);

  useEffect(() => {
    if (!modeMenuOpen) return;
    const onDown = (e: MouseEvent) => {
      if (modeMenuRef.current && !modeMenuRef.current.contains(e.target as Node)) {
        setModeMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, [modeMenuOpen]);

  useEffect(() => {
    const call = (window as any).go?.main?.App?.AssistantCall;
    if (typeof call !== 'function') return;
    let alive = true;
    call('notch', '{}')
      .then((raw: string) => {
        if (!alive || !raw) return;
        const parsed = JSON.parse(raw);
        if (typeof parsed?.enabled === 'boolean') setNotchEnabled(parsed.enabled);
      })
      .catch(() => {});
    return () => { alive = false; };
  }, []);

  const toggleNotch = async () => {
    const call = (window as any).go?.main?.App?.AssistantCall;
    if (typeof call !== 'function') return;
    try {
      const raw = await call('notch', '{}');
      const current = raw ? JSON.parse(raw) : { enabled: true, style: 'island', width: 640, scale: 100, popups: true, motion: true, completionPopups: true };
      const next = { ...current, enabled: !current.enabled };
      await call('notch_save', JSON.stringify(next));
      setNotchEnabled(next.enabled);
    } catch {}
  };

  useEffect(() => {
    if (!openMenuId) return;
    const close = () => setOpenMenuId(null);
    document.addEventListener('mousedown', close);
    return () => document.removeEventListener('mousedown', close);
  }, [openMenuId]);

  const cycleTheme = () => {
    const order = ['halyard-dark', 'halyard-light', 'halyard-system'];
    const next = order[(order.indexOf(themePreset) + 1) % order.length];
    setThemePreset(next);
    try { localStorage.setItem('ttgide_theme_color', next); } catch {}
    WailsService.saveSetting('ttgide_theme_color', next).catch(() => {});
    window.dispatchEvent(new CustomEvent('ttgide_theme_updated', { detail: { id: next } }));
  };

  const toggleHistoryVisible = () => {
    setShowHistorySection((prev) => {
      const next = !prev;
      try { localStorage.setItem('ttg_sidebar_show_history', String(next)); } catch {}
      return next;
    });
  };

  const workspaceName = workspace ? workspace.split(/[/\\]/).filter(Boolean).pop() || workspace : VI.nav.noProject;
  const normalizedQuery = searchQuery.trim().toLowerCase();

  const filteredSessions = normalizedQuery
    ? sessions.filter((s) => (s.title || s.id).toLowerCase().includes(normalizedQuery))
    : sessions;

  const filteredAssistantSessions = normalizedQuery
    ? assistantSessions.filter((s) => (s.title || s.id).toLowerCase().includes(normalizedQuery))
    : assistantSessions;

  const navItems: { id: AppMode; label: string; icon: React.ReactNode; shortcut?: string }[] = [
    { id: 'vibe', label: WORKSPACE_ROUTES.vibe.label, icon: <Terminal size={15} strokeWidth={1.75} />, shortcut: WORKSPACE_ROUTES.vibe.shortcut },
    { id: 'ide', label: WORKSPACE_ROUTES.ide.label, icon: <Code2 size={15} strokeWidth={1.75} />, shortcut: WORKSPACE_ROUTES.ide.shortcut },
    { id: 'assistant', label: WORKSPACE_ROUTES.assistant.label, icon: <Sparkles size={15} strokeWidth={1.75} />, shortcut: WORKSPACE_ROUTES.assistant.shortcut },
    { id: 'multi-ai', label: WORKSPACE_ROUTES['multi-ai'].label, icon: <Layers size={15} strokeWidth={1.75} />, shortcut: WORKSPACE_ROUTES['multi-ai'].shortcut },
  ];

  const themeTitle =
    themePreset === 'halyard-light'
      ? VI.theme.light
      : themePreset === 'halyard-system'
      ? VI.theme.system
      : VI.theme.dark;

  const handlePrimaryNewClick = () => {
    if (mode === 'assistant') {
      if (onNewAssistantConversation) onNewAssistantConversation();
      else window.dispatchEvent(new CustomEvent('ttg-assistant-new-chat'));
      return;
    }
    onNewConversation();
    if (mode !== 'vibe' && mode !== 'ide') onModeChange('vibe');
  };

  const isCodeMode = mode === 'ide';
  const isSettingsMode = mode === 'settings';

  useEffect(() => {
    if (collapsed || focusMode || isCodeMode || isSettingsMode) return;
    const focusSearch = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.altKey || event.shiftKey) return;
      if ((!event.ctrlKey && !event.metaKey) || event.key.toLowerCase() !== 'k') return;
      if (!searchInput.current || document.querySelector('[aria-modal="true"]')) return;
      event.preventDefault();
      searchInput.current.focus();
      searchInput.current.select();
    };
    window.addEventListener('keydown', focusSearch);
    return () => window.removeEventListener('keydown', focusSearch);
  }, [collapsed, focusMode, isCodeMode, isSettingsMode]);

  return (
    <div className={`ttg-sidebar${collapsed ? ' is-collapsed' : ''}`} data-testid="app-sidebar">
      {/* 1. Brand / Compact Mode Switcher (Code Mode) + Collapse */}
      <div className="ttg-sidebar-logo-row">
        {!collapsed && isCodeMode ? (
          <div className="ttg-mode-switcher" ref={modeMenuRef}>
            <button
              type="button"
              className="ttg-mode-switcher-trigger"
              data-testid="code-mode-switcher"
              onClick={() => setModeMenuOpen((v) => !v)}
              aria-expanded={modeMenuOpen}
              title="Chuyển không gian làm việc"
            >
              <span className="ttg-sidebar-brand-mark" style={{ width: 22, height: 22 }}>
                <Code2 size={14} strokeWidth={1.75} />
              </span>
              <span className="ttg-mode-switcher-label">TTG · {WORKSPACE_ROUTES.ide.label}</span>
              <ChevronDown size={13} style={{ color: 'var(--ttg-text-muted)', flexShrink: 0 }} />
            </button>
            {modeMenuOpen && (
              <div className="ttg-mode-switcher-menu ttg-animate-popover" role="menu">
                {navItems.map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    role="menuitem"
                    className={`ttg-mode-switcher-item${mode === item.id ? ' is-active' : ''}`}
                    onClick={() => {
                      setModeMenuOpen(false);
                      onModeChange(item.id);
                    }}
                  >
                    {item.icon}
                    <span>{item.label}</span>
                    {item.shortcut && <kbd className="ttg-kbd" style={{ marginLeft: 'auto' }}>{item.shortcut}</kbd>}
                  </button>
                ))}
              </div>
            )}
          </div>
        ) : !collapsed && isSettingsMode ? (
          <button
            type="button"
            className="ttg-sidebar-brand"
            data-testid="settings-back-btn"
            onClick={() => onModeChange(previousMode === 'settings' ? 'vibe' : previousMode)}
            title="Quay lại không gian trước"
          >
            <ArrowLeft size={15} />
            <span className="ttg-sidebar-brand-name" style={{ fontSize: 13 }}>Quay lại</span>
          </button>
        ) : !collapsed ? (
          <button
            type="button"
            className="ttg-sidebar-brand"
            onClick={() => onModeChange('vibe')}
            title="TTG IDE — Về không gian Vibe"
          >
            <span className="ttg-sidebar-brand-mark">
              <Terminal size={14} strokeWidth={2} />
            </span>
            <span className="ttg-sidebar-brand-name">
              TTG<span>IDE</span>
            </span>
          </button>
        ) : null}

        <button
          type="button"
          className="ttg-sidebar-icon-btn"
          onClick={onToggleCollapse}
          title={collapsed ? VI.nav.expandSidebar : VI.nav.collapseSidebar}
          aria-label={collapsed ? VI.nav.expandSidebar : VI.nav.collapseSidebar}
        >
          {collapsed ? <PanelLeftOpen size={15} /> : <PanelLeftClose size={15} />}
        </button>
      </div>

      {/* In Code Mode (expanded): dedicate the entire single sidebar to Explorer/Search/Git */}
      {isCodeMode && !collapsed ? (
        <div className="ttg-sidebar-region" style={{ overflow: 'hidden' }}>
          <CodeSidebarContent
            workspace={workspace}
            files={files}
            activeFile={activeFile}
            onSelectFile={(f) => onSelectFile?.(f)}
            onRefreshFiles={(p) => onRefreshFiles?.(p)}
            onOpenFolder={onOpenFolder}
          />
        </div>
      ) : (
        <>
          {/* 2. New Conversation Button (hidden in Settings) */}
          {!isSettingsMode && (
            <button
              type="button"
              className="ttg-sidebar-new-btn"
              data-testid="sidebar-new-conversation"
              onClick={handlePrimaryNewClick}
              title={mode === 'assistant' ? 'Tạo cuộc hội thoại Trợ lý mới' : VI.nav.newConversation}
              aria-label={mode === 'assistant' ? 'Tạo cuộc hội thoại Trợ lý mới' : VI.nav.newConversation}
            >
              <Plus size={15} strokeWidth={2} />
              {!collapsed && <span>{VI.nav.newConversation}</span>}
            </button>
          )}

          {/* 3. Search & Command Palette */}
          {!collapsed && !isSettingsMode && (
            <div className="ttg-sidebar-search">
              <Search size={13} />
              <input
                ref={searchInput}
                type="text"
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                placeholder={VI.nav.searchPlaceholder}
                aria-label={VI.nav.searchPlaceholder}
              />
              <button
                type="button"
                className="ttg-sidebar-icon-btn ttg-sidebar-command-trigger"
                onClick={onOpenCommandPalette}
                title={`${VI.nav.commandPalette} (Ctrl+Shift+P)`}
                aria-label={VI.nav.commandPalette}
              >
                <List size={15} strokeWidth={1.7} aria-hidden="true" />
              </button>
            </div>
          )}

          {/* 4. Primary Navigation */}
          <nav className="ttg-sidebar-nav" aria-label="Điều hướng chính">
            {navItems.map((item) => (
              <button
                key={item.id}
                type="button"
                className="ttg-sidebar-nav-item"
                data-nav-mode={item.id}
                aria-current={mode === item.id ? 'page' : undefined}
                onClick={() => onModeChange(item.id)}
                title={item.shortcut ? `${item.label} (${item.shortcut})` : item.label}
              >
                {item.icon}
                {!collapsed && <span className="ttg-sidebar-nav-label">{item.label}</span>}
              </button>
            ))}
          </nav>

          {/* 5. Contextual Scrollable Region */}
          {!collapsed && (
            <div className="ttg-sidebar-region">
              {mode === 'assistant' ? (
                <div className="ttg-workspace-group" data-testid="assistant-sidebar-context">
                  <div className="ttg-sidebar-section-label">
                    <span>Quản lý Trợ lý</span>
                  </div>
                  <button
                    type="button"
                    className="ttg-sidebar-nav-item ttg-sidebar-sub-item"
                    onClick={() => onOpenAssistantPanel?.('connections')}
                  >
                    <Plug size={13} />
                    <span className="ttg-sidebar-nav-label">Kết nối MCP & Ứng dụng</span>
                  </button>
                  <button
                    type="button"
                    className="ttg-sidebar-nav-item ttg-sidebar-sub-item"
                    onClick={() => onOpenAssistantPanel?.('schedule')}
                  >
                    <Clock3 size={13} />
                    <span className="ttg-sidebar-nav-label">Lịch chạy & Tự động hóa</span>
                  </button>
                  <button
                    type="button"
                    className="ttg-sidebar-nav-item ttg-sidebar-sub-item"
                    onClick={() => onOpenAssistantPanel?.('telegram')}
                  >
                    <Network size={13} />
                    <span className="ttg-sidebar-nav-label">Kênh Telegram</span>
                  </button>

                  <div className="ttg-sidebar-section-label" style={{ marginTop: 8 }}>
                    <span>Hội thoại Trợ lý</span>
                    <button
                      type="button"
                      className="ttg-sidebar-icon-btn"
                      style={{ width: 20, height: 20 }}
                      onClick={toggleHistoryVisible}
                      title={showHistorySection ? 'Ẩn lịch sử phiên' : 'Hiện lịch sử phiên'}
                    >
                      <History size={12} />
                    </button>
                  </div>
                  {showHistorySection && (
                    <div className="ttg-workspace-sessions" role="list" aria-label="Lịch sử hội thoại Trợ lý">
                      {filteredAssistantSessions.length === 0 ? (
                        <div className="workbench-empty-history">
                          {normalizedQuery ? 'Không tìm thấy phiên phù hợp.' : 'Chưa có cuộc hội thoại Trợ lý.'}
                        </div>
                      ) : (
                        filteredAssistantSessions.slice(0, 40).map((sess) => {
                          const isActive = sess.id === currentAssistantSessionId;
                          return (
                            <div key={sess.id} role="listitem" className={`ttg-session-row${isActive ? ' is-active' : ''}`}>
                              <button
                                type="button"
                                className="ttg-session-btn"
                                onClick={() => onSelectAssistantSession?.(sess.id)}
                                title={sess.title || sess.id}
                              >
                                <MessageSquare size={12} style={{ flexShrink: 0, opacity: 0.7 }} />
                                <span>{sess.title || VI.nav.newConversation}</span>
                              </button>
                              <button
                                type="button"
                                className="ttg-session-more"
                                aria-label="Tùy chọn phiên Trợ lý"
                                aria-expanded={openMenuId === sess.id}
                                onMouseDown={(e) => e.stopPropagation()}
                                onClick={() => setOpenMenuId(openMenuId === sess.id ? null : sess.id)}
                              >
                                <MoreHorizontal size={13} />
                              </button>
                              {openMenuId === sess.id && (
                                <div className="workbench-history-menu ttg-animate-popover" onMouseDown={(e) => e.stopPropagation()}>
                                  <button
                                    type="button"
                                    style={{ color: 'var(--ttg-danger)', display: 'flex', alignItems: 'center', gap: 6 }}
                                    onClick={() => {
                                      setOpenMenuId(null);
                                      onDeleteAssistantSession?.(sess.id);
                                    }}
                                  >
                                    <Trash2 size={12} /> Xóa phiên
                                  </button>
                                </div>
                              )}
                            </div>
                          );
                        })
                      )}
                    </div>
                  )}
                </div>
              ) : mode === 'multi-ai' ? (
                <div className="ttg-workspace-group" data-testid="multiai-sidebar-context">
                  <div className="ttg-sidebar-section-label">
                    <span>{VI.nav.workspace}</span>
                    <button
                      type="button"
                      className="ttg-sidebar-icon-btn"
                      style={{ width: 20, height: 20 }}
                      onClick={onOpenFolder}
                      title={`${VI.nav.openFolder} (Ctrl+O)`}
                    >
                      <FolderOpen size={12} />
                    </button>
                  </div>
                  <div className="ttg-workspace-toggle" title={workspace} style={{ cursor: 'default' }}>
                    <FolderOpen size={13} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
                    <span>{workspaceName}</span>
                  </div>
                </div>
              ) : isSettingsMode ? (
                <div className="ttg-workspace-group">
                  <div className="ttg-sidebar-context-note">
                    Cấu hình toàn cục cho TTG IDE được lưu tự động vào SQLite và đồng bộ tức thời.
                  </div>
                </div>
              ) : (
                <div className="ttg-workspace-group" data-testid="workspace-session-tree">
                  <div className="ttg-sidebar-section-label">
                    <span>{VI.nav.workspace}</span>
                    <div style={{ display: 'inline-flex', alignItems: 'center', gap: 2 }}>
                      <button
                        type="button"
                        className="ttg-sidebar-icon-btn"
                        style={{ width: 20, height: 20 }}
                        onClick={toggleHistoryVisible}
                        title={showHistorySection ? 'Ẩn lịch sử phiên' : 'Hiện lịch sử phiên'}
                      >
                        <History size={12} />
                      </button>
                      <button
                        type="button"
                        className="ttg-sidebar-icon-btn"
                        style={{ width: 20, height: 20 }}
                        onClick={onOpenFolder}
                        title={`${VI.nav.openFolder} (Ctrl+O)`}
                      >
                        <FolderOpen size={12} />
                      </button>
                    </div>
                  </div>

                  <div className="ttg-workspace-header-row">
                    <button
                      type="button"
                      className="ttg-workspace-toggle"
                      onClick={() => setWorkspaceExpanded((v) => !v)}
                      title={workspace}
                    >
                      {workspaceExpanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      <FolderOpen size={13} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
                      <span>{workspaceName}</span>
                    </button>
                  </div>

                  {workspaceExpanded && showHistorySection && (
                    <div className="ttg-workspace-sessions" role="list" aria-label="Phiên hội thoại trong không gian làm việc">
                      {filteredSessions.length === 0 ? (
                        <div className="workbench-empty-history">
                          {normalizedQuery ? 'Không tìm thấy phiên phù hợp.' : 'Chưa có cuộc hội thoại nào.'}
                        </div>
                      ) : (
                        filteredSessions.slice(0, 40).map((sess) => {
                          const isActive = sess.id === currentSessionId;
                          const isRunning = sess.id === runningSessionId || runningSessionIds?.includes(sess.id);
                          return (
                            <div
                              key={sess.id}
                              role="listitem"
                              className={`ttg-session-row${isActive ? ' is-active' : ''}`}
                            >
                              <button
                                type="button"
                                className="ttg-session-btn"
                                onClick={() => {
                                  onSelectSession(sess);
                                  if (mode !== 'vibe') onModeChange('vibe');
                                }}
                                title={sess.title || sess.id}
                              >
                                {isRunning ? (
                                  <span className="workbench-running-dot" />
                                ) : (
                                  <MessageSquare size={12} style={{ flexShrink: 0, opacity: 0.7 }} />
                                )}
                                <span>{sess.title || VI.nav.newConversation}</span>
                              </button>
                              <button
                                type="button"
                                className="ttg-session-more"
                                aria-label="Tùy chọn phiên"
                                onMouseDown={(e) => e.stopPropagation()}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setOpenMenuId(openMenuId === sess.id ? null : sess.id);
                                }}
                              >
                                <MoreHorizontal size={13} />
                              </button>
                              {openMenuId === sess.id && (
                                <div
                                  className="workbench-history-menu ttg-animate-popover"
                                  onMouseDown={(e) => e.stopPropagation()}
                                >
                                  {onSummarizeSession && (
                                    <button
                                      type="button"
                                      onClick={() => {
                                        setOpenMenuId(null);
                                        void onSummarizeSession(sess.id);
                                      }}
                                    >
                                      Tóm tắt ngữ cảnh
                                    </button>
                                  )}
                                  <button
                                    type="button"
                                    style={{ color: 'var(--ttg-danger)', display: 'flex', alignItems: 'center', gap: 6 }}
                                    onClick={(e) => {
                                      setOpenMenuId(null);
                                      onDeleteSession(e, sess.id);
                                    }}
                                  >
                                    <Trash2 size={12} /> Xóa phiên
                                  </button>
                                </div>
                              )}
                            </div>
                          );
                        })
                      )}
                    </div>
                  )}
                </div>
              )}
            </div>
          )}
        </>
      )}

      {/* 6. Bottom-Pinned Sidebar Footer */}
      <div className="ttg-sidebar-footer" data-testid="sidebar-footer">
        <div className="ttg-sidebar-footer-row">
          <button
            type="button"
            className="ttg-sidebar-footer-btn"
            aria-current={isSettingsMode ? 'page' : undefined}
            onClick={() => onOpenSettings('providers')}
            title={`${VI.nav.settings} (Ctrl+,)`}
            aria-label={`${VI.nav.settings} (Ctrl+,)`}
          >
            <Settings size={15} />
            {!collapsed && <span>{VI.nav.settings}</span>}
          </button>

          {!collapsed && notchEnabled !== null && (
            <button
              type="button"
              className="ttg-sidebar-icon-btn"
              onClick={() => void toggleNotch()}
              title={notchEnabled ? VI.nav.notchShow : VI.nav.notchHide}
              aria-label={notchEnabled ? VI.nav.notchShow : VI.nav.notchHide}
            >
              {notchEnabled ? <Eye size={14} /> : <EyeOff size={14} />}
            </button>
          )}

          {!collapsed && onToggleFocusMode && (
            <button
              type="button"
              className="ttg-sidebar-icon-btn"
              onClick={onToggleFocusMode}
              title={focusMode ? VI.nav.exitFocusMode : `${VI.nav.focusMode} (Ctrl+\\)`}
              aria-label={focusMode ? VI.nav.exitFocusMode : VI.nav.focusMode}
            >
              <Maximize2 size={13} />
            </button>
          )}

          <button
            type="button"
            className="ttg-sidebar-icon-btn"
            onClick={cycleTheme}
            title={themeTitle}
            aria-label={themeTitle}
          >
            {themePreset === 'halyard-light' ? (
              <Sun size={14} />
            ) : themePreset === 'halyard-system' ? (
              <Monitor size={14} />
            ) : (
              <Moon size={14} />
            )}
          </button>
        </div>
      </div>
    </div>
  );
});

AppSidebar.displayName = 'AppSidebar';
