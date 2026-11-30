// ============================================================================
// TỆP: frontend/src/components/layout/TitleBar.tsx
// MỤC ĐÍCH: Thanh tiêu đề ứng dụng: chuyển chế độ (AppMode), chọn workspace, cài đặt, tìm kiếm.
// LIÊN KẾT: Được App.tsx render; nhúng LayoutControls và dùng isBinaryFile, kiểu AppMode.
// ============================================================================

import { isBinaryFile } from '../../services/fileKinds';
import React, { useEffect, useRef, useState } from 'react';
import { Code2, MessageSquare, Settings, Search, FolderOpen, Sun, Moon, Monitor } from 'lucide-react';
import { AppMode } from '../../types';
import { LayoutControls } from './LayoutControls';
import { WailsService } from '../../services/wailsBridge';
import './Workbench.css';

// [TitleBarProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho title bar props | Liên kết: frontend/src/components/layout/TitleBar.tsx.
interface TitleBarProps {
  mode: AppMode;
  onModeChange: (mode: AppMode) => void;
  workspace: string;
  activeFile?: string;
  checkpointCount?: number;
  onQuickRollback?: () => void;
  onOpenFolder?: () => void;
  onOpenCommandPalette?: () => void;
  onOpenSettings?: (tab?: string) => void;
  onNewFile?: () => void;
  onSaveFile?: () => void;
  onRunTests?: () => void;
  showLeftSidebar?: boolean;
  onToggleLeftSidebar?: () => void;
  showTerminal?: boolean;
  onToggleTerminal?: () => void;
  showRightChat?: boolean;
  onToggleRightChat?: () => void;
  onResetLayout?: () => void;
  isArenaOpen?: boolean;
}

// [TitleBar] Tác dụng: Component/Hàm giao diện xử lý title bar | Liên kết: frontend/src/components/layout/TitleBar.tsx.
export const TitleBar: React.FC<TitleBarProps> = (props) => {
  const { mode, onModeChange, workspace, onOpenFolder, onOpenCommandPalette, onOpenSettings, onNewFile, onSaveFile, onRunTests, onQuickRollback, checkpointCount = 0 } = props;
  const [menu, setMenu] = useState('');
  const [themePreset, setThemePreset] = useState<string>(() => {
    try { return localStorage.getItem('ttgide_theme_color') || 'halyard-dark'; } catch { return 'halyard-dark'; }
  });
  useEffect(() => {
    const syncTheme = (e: any) => {
      const next = e?.detail?.id || localStorage.getItem('ttgide_theme_color') || 'halyard-dark';
      setThemePreset(next);
    };
    window.addEventListener('ttgide_theme_updated', syncTheme);
    return () => window.removeEventListener('ttgide_theme_updated', syncTheme);
  }, []);
  const cycleTheme = () => {
    const order = ['halyard-dark', 'halyard-light', 'halyard-system'];
    const idx = order.indexOf(themePreset);
    const next = order[(idx + 1) % order.length];
    setThemePreset(next);
    try { localStorage.setItem('ttgide_theme_color', next); } catch {}
    WailsService.saveSetting('ttgide_theme_color', next).catch(() => {});
    window.dispatchEvent(new CustomEvent('ttgide_theme_updated', { detail: { id: next } }));
  };
  const themeLabel = themePreset === 'halyard-light' ? 'Giao diện: Sáng (Halyard Light)' : themePreset === 'halyard-system' ? 'Giao diện: Theo hệ thống' : 'Giao diện: Tối (Halyard Dark)';
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => { const close = (event: MouseEvent) => { if (!root.current?.contains(event.target as Node)) setMenu(''); }; const escape = (event: KeyboardEvent) => { if (event.key === 'Escape') setMenu(''); }; document.addEventListener('mousedown', close); document.addEventListener('keydown', escape); return () => { document.removeEventListener('mousedown', close); document.removeEventListener('keydown', escape); }; }, []);
  const editor = (action: string) => window.dispatchEvent(new CustomEvent('ttgide-editor-action', { detail: action }));
  const menus: Record<string, { label: string; shortcut?: string; run: () => void; disabled?: boolean }[]> = {
    'Dự án': [
      { label: 'Mở thư mục…', shortcut: 'Ctrl+O', run: () => onOpenFolder?.() },
      { label: 'Tệp mới', shortcut: 'Ctrl+N', run: () => onNewFile?.() },
      { label: 'Lưu tệp hiện tại', shortcut: 'Ctrl+S', run: () => onSaveFile?.(), disabled: !props.activeFile || isBinaryFile(props.activeFile) },
      { label: 'Tìm tệp / lệnh…', shortcut: 'Ctrl+Shift+P', run: () => onOpenCommandPalette?.() },
      { label: 'Cài đặt', shortcut: 'Ctrl+,', run: () => onOpenSettings?.() },
    ],
    'Chỉnh sửa': [
      { label: 'Hoàn tác', shortcut: 'Ctrl+Z', run: () => editor('undo') },
      { label: 'Làm lại', shortcut: 'Ctrl+Y', run: () => editor('redo') },
      { label: 'Cắt', shortcut: 'Ctrl+X', run: () => editor('editor.action.clipboardCutAction') },
      { label: 'Sao chép', shortcut: 'Ctrl+C', run: () => editor('editor.action.clipboardCopyAction') },
      { label: 'Chọn tất cả', shortcut: 'Ctrl+A', run: () => editor('editor.action.selectAll') },
      { label: 'Mở rộng vùng chọn', run: () => editor('editor.action.smartSelect.expand') },
      { label: 'Thu vùng chọn', run: () => editor('editor.action.smartSelect.shrink') },
    ],
    'Hiển thị': [
      { label: 'Trợ lý trong IDE', shortcut: 'Ctrl+Space', run: () => { onModeChange('assistant'); } },
      { label: 'Trình soạn thảo', run: () => onModeChange('ide') },
      { label: 'Vibe · Hội thoại', run: () => onModeChange('vibe') },
      { label: 'Thanh tệp', run: () => props.onToggleLeftSidebar?.() },
      { label: 'Terminal', run: () => props.onToggleTerminal?.() },
      { label: 'Khung hội thoại', run: () => props.onToggleRightChat?.() },
      { label: 'Khôi phục bố cục', run: () => props.onResetLayout?.() },
    ],
    'Chạy': [
      { label: 'Thoát TTG IDE', run: () => { void (window as any).go?.main?.App?.QuitTTG(); } },
      { label: 'Chạy kiểm thử', run: () => onRunTests?.() },
      { label: 'Khôi phục checkpoint gần nhất', run: () => onQuickRollback?.(), disabled: checkpointCount === 0 },
    ],
    'Trợ giúp': [
      { label: 'Phím tắt', run: () => onOpenSettings?.('shortcuts') },
      { label: 'Nhà cung cấp & model', run: () => onOpenSettings?.('providers') },
      { label: 'Theo dõi harness', run: () => onOpenSettings?.('harness') },
    ],
  };
  return <header className="workbench-titlebar">
    <div className="workbench-brand"><button type="button" onClick={() => onModeChange('vibe')}>TTG<span>IDE</span></button>{mode === 'ide' && <><span className="workbench-title-divider"/><button type="button" className="workbench-folder" title={workspace} onClick={onOpenFolder}><FolderOpen size={12}/><span>{workspace.split(/[/\\]/).pop() || 'Mở dự án'}</span></button></>}</div>
    {mode === 'ide' ? <nav ref={root} className="workbench-menus" aria-label="Menu IDE">{Object.entries(menus).map(([name, entries]) => <div key={name}><button type="button" aria-expanded={menu === name} onClick={() => setMenu(menu === name ? '' : name)}>{name}</button>{menu === name && <div className="workbench-menu" role="menu">{entries.map((entry) => <button type="button" role="menuitem" key={entry.label} disabled={entry.disabled} onClick={() => { setMenu(''); entry.run(); }}><span>{entry.label}</span><kbd>{entry.shortcut}</kbd></button>)}</div>}</div>)}</nav> : <div />}
    <div className="workbench-mode" aria-label="Chế độ làm việc"><button type="button" aria-pressed={mode === 'ide'} onClick={() => onModeChange('ide')}><Code2 size={13}/>Code</button><button type="button" aria-pressed={mode === 'vibe'} onClick={() => onModeChange('vibe')}><MessageSquare size={13}/>Vibe</button><button type="button" aria-pressed={mode === 'assistant'} onClick={() => onModeChange('assistant')}><MessageSquare size={13}/>Trợ lý</button></div>
    <div className="workbench-title-actions">{mode === 'ide' && <LayoutControls showLeftSidebar={props.showLeftSidebar ?? true} onToggleLeftSidebar={props.onToggleLeftSidebar} showTerminal={props.showTerminal ?? true} onToggleTerminal={props.onToggleTerminal} showRightChat={props.showRightChat ?? false} onToggleRightChat={props.onToggleRightChat} onResetLayout={props.onResetLayout}/>}<button type="button" className="workbench-search" onClick={onOpenCommandPalette}><Search size={12}/><span>Tìm kiếm hoặc chạy lệnh</span><kbd>Ctrl+Shift+P</kbd></button><button type="button" className="workbench-icon" title={themeLabel} aria-label={themeLabel} onClick={cycleTheme}>{themePreset === 'halyard-light' ? <Sun size={14}/> : themePreset === 'halyard-system' ? <Monitor size={14}/> : <Moon size={14}/>}</button><button type="button" className="workbench-icon" title="Cài đặt & Chủ đề màu sắc (Ctrl+,)" aria-label="Cài đặt hệ thống (Ctrl+,)" onClick={() => onOpenSettings?.('appearance')}><Settings size={15}/></button></div>
  </header>;
};
