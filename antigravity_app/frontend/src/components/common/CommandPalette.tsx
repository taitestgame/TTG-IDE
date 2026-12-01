import React, { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  Check, Code2, FilePlus, FolderOpen, Layers, Play, RefreshCw, RotateCcw,
  Save, Search, Settings, Sparkles, Terminal, X,
} from 'lucide-react';
import type { AppMode } from '../../types';
import { useModalFocus } from './useModalFocus';

interface CommandItem {
  id: string;
  title: string;
  category: string;
  shortcut?: string;
  keywords?: string;
  icon: typeof Code2;
  action?: () => void;
}

interface CommandPaletteProps {
  isOpen: boolean;
  onClose: () => void;
  onSwitchMode: (mode: AppMode) => void;
  onOpenFolder: () => void;
  onSaveFile?: () => void;
  onNewFile?: () => void;
  onRunMultiAI?: () => void;
  onOpenSettings: () => void;
  onRollback?: () => void;
  onRunTests?: () => void;
  onRunBuild?: () => void;
  onRefreshFiles?: () => void;
}

const normalize = (text: string) => text.toLowerCase().normalize('NFD').replace(/\p{M}/gu, '').replace(/đ/g, 'd');

export function CommandPalette({
  isOpen, onClose, onSwitchMode, onOpenFolder, onSaveFile, onNewFile,
  onRunMultiAI, onOpenSettings, onRollback, onRunTests, onRunBuild, onRefreshFiles,
}: CommandPaletteProps) {
  const [query, setQuery] = useState('');
  const [selectedIndex, setSelectedIndex] = useState(0);
  const selectedRef = useRef<HTMLDivElement>(null);
  const dialog = useModalFocus(isOpen, onClose);

  useEffect(() => {
    if (!isOpen) {
      setQuery('');
      setSelectedIndex(0);
    }
  }, [isOpen]);

  const commands: CommandItem[] = [
    { id: 'switch_ide', title: 'Mở Lập trình', category: 'Không gian làm việc', shortcut: '1', keywords: 'ide code switch', icon: Code2, action: () => onSwitchMode('ide') },
    { id: 'switch_vibe', title: 'Mở Vibe', category: 'Không gian làm việc', shortcut: '2', keywords: 'chat switch', icon: Terminal, action: () => onSwitchMode('vibe') },
    { id: 'switch_assistant', title: 'Mở Trợ lý', category: 'Không gian làm việc', keywords: 'assistant switch', icon: Sparkles, action: () => onSwitchMode('assistant') },
    { id: 'switch_multi_ai', title: 'Mở Đa mô hình', category: 'Không gian làm việc', shortcut: '3', keywords: 'multi model switch', icon: Layers, action: () => onSwitchMode('multi-ai') },
    { id: 'open_folder', title: 'Mở thư mục dự án', category: 'Dự án', shortcut: 'O', keywords: 'open workspace folder', icon: FolderOpen, action: onOpenFolder },
    { id: 'new_file', title: 'Tạo tệp mới', category: 'Dự án', icon: FilePlus, action: onNewFile },
    { id: 'save_file', title: 'Lưu tệp hiện tại', category: 'Dự án', keywords: 'save file', icon: Save, action: onSaveFile },
    { id: 'refresh_files', title: 'Làm mới cây tệp', category: 'Dự án', keywords: 'refresh files', icon: RefreshCw, action: onRefreshFiles },
    { id: 'run_multi_ai', title: 'Chạy đối chiếu đa mô hình', category: 'AI', icon: Play, action: onRunMultiAI },
    { id: 'rollback_cp', title: 'Khôi phục checkpoint gần nhất', category: 'Dự án', keywords: 'rollback undo', icon: RotateCcw, action: onRollback },
    { id: 'run_tests', title: 'Chạy kiểm thử', category: 'Dự án', keywords: 'test', icon: Check, action: onRunTests },
    { id: 'run_build', title: 'Biên dịch dự án', category: 'Dự án', keywords: 'build', icon: Terminal, action: onRunBuild },
    { id: 'open_settings', title: 'Mở Cài đặt', category: 'Ứng dụng', shortcut: ',', keywords: 'settings', icon: Settings, action: onOpenSettings },
  ];
  const search = normalize(query.trim());
  const filtered = commands.filter(cmd => cmd.action && normalize(`${cmd.title} ${cmd.category} ${cmd.keywords || ''}`).includes(search));
  const selected = filtered[selectedIndex];

  useEffect(() => {
    if (isOpen) selectedRef.current?.scrollIntoView({ block: 'nearest' });
  }, [isOpen, selected?.id]);

  if (!isOpen) return null;

  const run = (cmd: CommandItem) => {
    onClose();
    cmd.action?.();
  };

  const handleKeyDown = (event: React.KeyboardEvent<HTMLInputElement>) => {
    if (event.nativeEvent.isComposing || !filtered.length) return;
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const offset = event.key === 'ArrowDown' ? 1 : -1;
      setSelectedIndex(index => (index + offset + filtered.length) % filtered.length);
    } else if (event.key === 'Enter' && selected) {
      event.preventDefault();
      run(selected);
    }
  };

  const mod = navigator.platform.startsWith('Mac') ? '⌘' : 'Ctrl';
  return createPortal(
    <div className="ttg-command-backdrop" onClick={onClose}>
      <div ref={dialog} className="ttg-command-palette" role="dialog" aria-modal="true" aria-label="Bảng lệnh" onClick={event => event.stopPropagation()}>
        <div className="ttg-command-search">
          <Search size={19} strokeWidth={1.7} aria-hidden="true" />
          <input
            type="text"
            role="combobox"
            aria-label="Tìm lệnh"
            aria-expanded="true"
            aria-controls="ttg-command-results"
            aria-activedescendant={selected ? `ttg-command-${selected.id}` : undefined}
            autoComplete="off"
            placeholder="Tìm lệnh…"
            value={query}
            onChange={event => { setQuery(event.target.value); setSelectedIndex(0); }}
            onKeyDown={handleKeyDown}
          />
          <button type="button" className="ttg-command-close" onClick={onClose} title="Đóng (Esc)" aria-label="Đóng bảng lệnh">
            <X size={16} strokeWidth={1.7} />
          </button>
        </div>
        <div className="ttg-command-results" id="ttg-command-results" role="listbox" aria-label="Kết quả tìm lệnh">
          {filtered.map((cmd, index) => (
            <div
              key={cmd.id}
              id={`ttg-command-${cmd.id}`}
              ref={index === selectedIndex ? selectedRef : undefined}
              className="ttg-command-row"
              role="option"
              aria-selected={index === selectedIndex}
              onMouseMove={() => setSelectedIndex(index)}
              onMouseDown={event => event.preventDefault()}
              onClick={() => run(cmd)}
            >
              <span className="ttg-command-icon"><cmd.icon size={16} strokeWidth={1.7} aria-hidden="true" /></span>
              <span className="ttg-command-label">
                <strong>{cmd.title}</strong>
                <small>{cmd.category}</small>
              </span>
              {cmd.shortcut && <kbd>{mod}+{cmd.shortcut}</kbd>}
            </div>
          ))}
        </div>
        {!filtered.length && <div className="ttg-command-empty" role="status">Không tìm thấy lệnh</div>}
        <div className="ttg-command-help"><span><kbd>↑</kbd> <kbd>↓</kbd> Chọn</span><span><kbd>Enter</kbd> Mở</span><span><kbd>Esc</kbd> Đóng</span></div>
      </div>
    </div>,
    document.body,
  );
}
