// ============================================================================
// TỆP: frontend/src/components/filetree/IDEEnhancedSidebar.tsx
// MỤC ĐÍCH: Thanh bên của chế độ IDE với các tab Tệp, Tìm kiếm, Git (ActivityTab) và cây thư mục nâng cao.
// LIÊN KẾT: Được IDEMode.tsx dùng; gọi WailsService, getFileIcon (TrajectoryStream) và StandardFileIcon.
// ============================================================================

import React, { useState, useMemo, useEffect } from 'react';
import {
  Files,
  Search,
  GitBranch,
  LayoutGrid,
  Plug,
  Wrench,
  Settings,
  ChevronDown,
  ChevronRight,
  MoreHorizontal,
  Folder,
  FolderOpen,
  FileCode,
  FileText,
  Terminal,
  Activity,
  ShieldCheck,
  RotateCcw,
  FilePlus,
  FolderPlus,
  RefreshCw,
  ChevronsDownUp,
  Trash2,
  Copy,
  Edit3,
  FolderMinus,
} from 'lucide-react';
import { WailsService } from '../../services/wailsBridge';
import { getFileIcon } from '../agent/TrajectoryStream';
import { StandardFileIcon } from '../common/StandardFileIcon';

export type ActivityTab = 'files' | 'search' | 'git';

// [IDEEnhancedSidebarProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho ide enhanced sidebar props | Liên kết: frontend/src/components/filetree/IDEEnhancedSidebar.tsx.
interface IDEEnhancedSidebarProps {
  activeTab: ActivityTab;
  onTabChange: (tab: ActivityTab) => void;
  files: string[];
  activeFile: string;
  onSelectFile: (file: string) => void;
  onRefreshFiles: (preserveFile?: string) => void;
  workspaceName?: string;
  sidebarWidth?: number;
  onOpenSettings?: (tab?: string) => void;
  isCollapsed?: boolean;
  onToggleCollapse?: () => void;
}

// [TreeNode] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho tree node | Liên kết: frontend/src/components/filetree/IDEEnhancedSidebar.tsx.
interface TreeNode {
  name: string;
  path: string;
  isDir: boolean;
  children: Record<string, TreeNode>;
}

export const IDEEnhancedSidebar: React.FC<IDEEnhancedSidebarProps> = ({
  activeTab,
  onTabChange,
  files,
  activeFile,
  onSelectFile,
  onRefreshFiles,
  workspaceName = 'Anchuyennganh',
  sidebarWidth = 260,
  onOpenSettings,
  isCollapsed = false,
  onToggleCollapse,
}) => {
  const [openFolders, setOpenFolders] = useState<Record<string, boolean>>({
    internal: true,
    'internal/agent': true,
    'internal/capabilities': true,
    'internal/capabilities/tools': true,
    'internal/capabilities/tools/fs': true,
    plugins: true,
    docs: false,
    frontend: false,
  });

  const [searchQuery, setSearchQuery] = useState('');
  const [searchResults, setSearchResults] = useState<string[]>([]);
  const [gitStatus, setGitStatus] = useState<string>('');
  const [gitCommitMsg, setGitCommitMsg] = useState('');

  // Inline creation states (Zero ugly browser prompts!)
  const [creatingType, setCreatingType] = useState<'file' | 'folder' | null>(null);
  const [newEntryName, setNewEntryName] = useState('');

  // Danh sách các thư mục chỉ xóa / ẩn khỏi IDE (không xóa dữ liệu ổ đĩa)
  const [removedFolders, setRemovedFolders] = useState<string[]>(() => {
    try {
      const saved = localStorage.getItem('ttgide_removed_folders');
      return saved ? JSON.parse(saved) : [];
    } catch {
      return [];
    }
  });

  const handleRemoveFolderFromIDE = (folderPath: string) => {
    const clean = (folderPath || '').replace(/^[/\\]+|[/\\]+$/g, '');
    if (!clean) return;
    setRemovedFolders((prev) => {
      const next = Array.from(new Set([...prev, clean]));
      try {
        localStorage.setItem('ttgide_removed_folders', JSON.stringify(next));
      } catch {}
      return next;
    });
  };

  const handleRestoreRemovedFolders = () => {
    setRemovedFolders([]);
    try {
      localStorage.removeItem('ttgide_removed_folders');
    } catch {}
    onRefreshFiles();
  };

  const toggleFolder = (folderPath: string) => {
    setOpenFolders((prev) => ({
      ...prev,
      [folderPath]: !prev[folderPath],
    }));
  };

  // Tự động mở toàn bộ các thư mục cha khi một tệp tin được chọn hoặc tạo mới
  useEffect(() => {
    if (!activeFile) return;
    const clean = activeFile.replace(/\\/g, '/');
    const parts = clean.split('/');
    if (parts.length > 1) {
      const toOpen: Record<string, boolean> = {};
      let acc = '';
      for (let i = 0; i < parts.length - 1; i++) {
        acc = acc ? `${acc}/${parts[i]}` : parts[i];
        toOpen[acc] = true;
      }
      setOpenFolders((prev) => ({ ...prev, ...toOpen }));
    }
  }, [activeFile]);

  // Load real git status when tab is shown
  const loadGitStatus = async () => {
    try {
      const out = await WailsService.gitStatus();
      setGitStatus(out);
    } catch {
      setGitStatus('');
    }
  };

  useEffect(() => {
    if (activeTab === 'git') {
      loadGitStatus();
    }
  }, [activeTab]);

  const handleStartCreateFile = () => {
    setCreatingType('file');
    setNewEntryName('');
  };

  const handleStartCreateFolder = () => {
    setCreatingType('folder');
    setNewEntryName('');
  };

  const handleCommitCreation = async () => {
    if (!newEntryName.trim()) {
      setCreatingType(null);
      return;
    }
    const clean = newEntryName.trim();
    try {
      if (creatingType === 'file') {
        await WailsService.saveFile(clean, '');
        onSelectFile(clean);
        onRefreshFiles(clean);
      } else if (creatingType === 'folder') {
        await WailsService.createFolder(clean);
        onRefreshFiles();
      }
    } catch (e) {
      console.error('Lỗi tạo tệp/thư mục:', e);
    } finally {
      setCreatingType(null);
      setNewEntryName('');
    }
  };

  const handleDeleteFile = async (e: React.MouseEvent, filePath: string) => {
    e.stopPropagation();
    const fileName = filePath.split(/[/\\]/).pop() || filePath;
    if (window.confirm(`Bạn có chắc chắn muốn xóa "${fileName}" không?`)) {
      await WailsService.deleteFile(filePath);
      onRefreshFiles();
    }
  };

  // Context Menu state
  const [contextMenu, setContextMenu] = useState<{
    x: number;
    y: number;
    path: string;
    name: string;
    isDir: boolean;
  } | null>(null);

  useEffect(() => {
    const handleClose = () => setContextMenu(null);
    if (contextMenu) {
      window.addEventListener('click', handleClose);
      window.addEventListener('contextmenu', handleClose);
      const handleKeyDown = (e: KeyboardEvent) => {
        if (e.key === 'Escape') setContextMenu(null);
      };
      window.addEventListener('keydown', handleKeyDown);
      return () => {
        window.removeEventListener('click', handleClose);
        window.removeEventListener('contextmenu', handleClose);
        window.removeEventListener('keydown', handleKeyDown);
      };
    }
  }, [contextMenu]);

  const handleRename = async (targetPath: string) => {
    const currentName = targetPath.split(/[/\\]/).pop() || targetPath;
    const parentDir = targetPath.includes('/') ? targetPath.substring(0, targetPath.lastIndexOf('/')) : '';
    const newName = window.prompt(`Đổi tên "${currentName}" thành:`, currentName);
    if (newName && newName.trim() && newName.trim() !== currentName) {
      const cleanNew = newName.trim();
      const newPath = parentDir ? `${parentDir}/${cleanNew}` : cleanNew;
      try {
        await WailsService.renameFile(targetPath, newPath);
        onRefreshFiles(newPath);
      } catch (err) {
        console.error('Lỗi khi đổi tên:', err);
      }
    }
  };

  const handleDelete = async (targetPath: string) => {
    const name = targetPath.split(/[/\\]/).pop() || targetPath;
    if (window.confirm(`Bạn có chắc chắn muốn xóa "${name}" không?`)) {
      try {
        await WailsService.deleteFile(targetPath);
        onRefreshFiles();
      } catch (err) {
        console.error('Lỗi khi xóa:', err);
      }
    }
  };

  const handleCopyPath = async (targetPath: string, isRelative: boolean) => {
    try {
      if (isRelative) {
        await navigator.clipboard.writeText(targetPath);
      } else {
        const ws = await WailsService.getWorkspace();
        const full = ws ? `${ws.replace(/\\/g, '/')}/${targetPath}` : targetPath;
        await navigator.clipboard.writeText(full);
      }
    } catch (e) {
      console.error(e);
    }
  };

  const handleRevealInExplorer = async (targetPath: string) => {
    try {
      await WailsService.revealInExplorer(targetPath);
    } catch (e) {
      console.error(e);
    }
  };

  const handleOpenInTerminal = async (targetPath: string, isDir: boolean) => {
    const dir = isDir ? targetPath : (targetPath.includes('/') ? targetPath.substring(0, targetPath.lastIndexOf('/')) : '');
    try {
      await WailsService.runCommand(`cd "${dir || '.'}"`);
    } catch (e) {
      console.error(e);
    }
  };

  // Lọc bỏ các thư mục người dùng đã chọn đóng/xóa khỏi IDE (giữ 100% dữ liệu ổ đĩa)
  const visibleFiles = useMemo(() => {
    if (removedFolders.length === 0) return files;
    return files.filter((f) => {
      const cleanF = f.replace(/^[/\\]+/, '');
      return !removedFolders.some((rf) => cleanF === rf || cleanF.startsWith(rf + '/') || cleanF.startsWith(rf + '\\'));
    });
  }, [files, removedFolders]);

  // Build real dynamic nested tree from files list
  const fileTree = useMemo(() => {
    const root: TreeNode = { name: '', path: '', isDir: true, children: {} };

    visibleFiles.forEach((filePath) => {
      const parts = filePath.split(/[/\\]/);
      let current = root;

      parts.forEach((part, index) => {
        const isLast = index === parts.length - 1;
        const currentPath = parts.slice(0, index + 1).join('/');

        if (!current.children[part]) {
          current.children[part] = {
            name: part,
            path: currentPath,
            isDir: !isLast,
            children: {},
          };
        }
        current = current.children[part];
      });
    });

    return root;
  }, [visibleFiles]);

  // Helper icon for file extension using standard language vector icons
  const renderFileIcon = (name: string) => {
    return <StandardFileIcon filename={name} size={15} />;
  };

  // Recursive tree renderer
  const renderNode = (node: TreeNode, depth: number = 0) => {
    const childrenList = Object.values(node.children);
    // Sort directories first, then files
    childrenList.sort((a, b) => {
      if (a.isDir === b.isDir) return a.name.localeCompare(b.name);
      return a.isDir ? -1 : 1;
    });

    return (
      <div key={node.path || 'root'} style={{ display: 'flex', flexDirection: 'column' }}>
        {childrenList.map((child) => {
          if (child.isDir) {
            const isIgnoredFolder = child.name === 'node_modules' || child.name === '.git' || child.name === 'dist' || child.name === '.ttgide';
            const isOpen = openFolders[child.path] ?? (!isIgnoredFolder && depth <= 1);
            return (
              <div key={child.path} style={{ display: 'flex', flexDirection: 'column' }}>
                <div
                  draggable={true}
                  onDragStart={(e) => {
                    e.dataTransfer.setData('application/x-ttgide-file', child.path);
                    e.dataTransfer.setData('text/plain', child.path);
                  }}
                  onClick={() => toggleFolder(child.path)}
                  onContextMenu={(e) => {
                    e.preventDefault();
                    e.stopPropagation();
                    setContextMenu({
                      x: Math.min(e.clientX, window.innerWidth - 220),
                      y: Math.min(e.clientY, window.innerHeight - 300),
                      path: child.path,
                      name: child.name,
                      isDir: true,
                    });
                  }}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: '5px',
                    padding: '3px 6px',
                    paddingLeft: `${depth * 14 + 6}px`,
                    cursor: 'pointer',
                    color: '#d4d4d8',
                    fontSize: '12px',
                    userSelect: 'none',
                  }}
                  className="hover:bg-white/5"
                >
                  {isOpen ? <ChevronDown size={13} color="#71717a" /> : <ChevronRight size={13} color="#71717a" />}
                  <StandardFileIcon filename={child.name} isFolder={true} isOpen={isOpen} size={15} />
                  <span>{child.name}</span>
                </div>
                {isOpen && renderNode(child, depth + 1)}
              </div>
            );
          }

          // File Item
          const isActive = activeFile === child.path;
          return (
            <div
              key={child.path}
              draggable={true}
              onDragStart={(e) => {
                e.dataTransfer.setData('application/x-ttgide-file', child.path);
                e.dataTransfer.setData('text/plain', child.path);
              }}
              onClick={() => onSelectFile(child.path)}
              onContextMenu={(e) => {
                e.preventDefault();
                e.stopPropagation();
                setContextMenu({
                  x: Math.min(e.clientX, window.innerWidth - 220),
                  y: Math.min(e.clientY, window.innerHeight - 300),
                  path: child.path,
                  name: child.name,
                  isDir: false,
                });
              }}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: '6px',
                padding: '3px 6px',
                paddingLeft: `${depth * 14 + 20}px`,
                cursor: 'pointer',
                background: isActive ? 'rgba(2, 132, 199, 0.22)' : 'transparent',
                color: isActive ? '#ffffff' : '#a1a1aa',
                fontSize: '12px',
                borderRadius: '3px',
                userSelect: 'none',
              }}
              className="hover:bg-white/5 group"
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: '6px', overflow: 'hidden' }}>
                {renderFileIcon(child.name)}
                <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  {child.name}
                </span>
              </div>
            </div>
          );
        })}
      </div>
    );
  };

  const handleTabClick = (tab: ActivityTab) => {
    if (isCollapsed) {
      onToggleCollapse?.();
      onTabChange(tab);
    } else if (activeTab === tab) {
      onToggleCollapse?.();
    } else {
      onTabChange(tab);
    }
  };

  return (
    <div style={{ display: 'flex', height: '100%', background: 'var(--ag-bg-surface, #18181b)', flexShrink: 0 }}>
      {/* COLLAPSED SLIM RAIL (Only when collapsed — 38px minimal strip) */}
      {isCollapsed && (
        <div
          className="workbench-activity-rail"
          style={{
            width: '38px',
            height: '100%',
            background: 'var(--ag-bg-surface, #18181b)',
            borderRight: '1px solid var(--ag-border, #27272a)',
            display: 'flex',
            flexDirection: 'column',
            alignItems: 'center',
            justifyContent: 'space-between',
            padding: '8px 0',
            flexShrink: 0,
          }}
        >
          <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', gap: '4px', width: '100%' }}>
            <button onClick={() => handleTabClick('files')} title="Mở cây thư mục (Files)" style={{ width: '28px', height: '28px', borderRadius: '6px', background: 'transparent', border: 'none', color: '#94a3b8', display: 'flex', alignItems: 'center', justifyContent: 'center', cursor: 'pointer' }} className="hover:bg-white/10 hover:text-white"><Files size={15} /></button>
            <button onClick={() => handleTabClick('search')} title="Tìm trong dự án (Search)" style={{ width: '28px', height: '28px', borderRadius: '6px', background: 'transparent', border: 'none', color: '#94a3b8', display: 'flex', alignItems: 'center', justifyContent: 'center', cursor: 'pointer' }} className="hover:bg-white/10 hover:text-white"><Search size={15} /></button>
            <button onClick={() => handleTabClick('git')} title="Quản lý mã nguồn (Git)" style={{ width: '28px', height: '28px', borderRadius: '6px', background: 'transparent', border: 'none', color: '#94a3b8', display: 'flex', alignItems: 'center', justifyContent: 'center', cursor: 'pointer' }} className="hover:bg-white/10 hover:text-white"><GitBranch size={15} /></button>
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', alignItems: 'center', gap: '4px' }}>
            <button type="button" onClick={() => onOpenSettings?.('mcp')} title="Kết nối ứng dụng / MCP" style={{ width: '28px', height: '28px', borderRadius: '6px', background: 'transparent', border: 'none', color: '#94a3b8', display: 'flex', alignItems: 'center', justifyContent: 'center', cursor: 'pointer' }} className="hover:bg-white/10 hover:text-white"><Plug size={15} /></button>
            <button type="button" onClick={() => onOpenSettings?.('tools')} title="Công cụ & Kỹ năng" style={{ width: '28px', height: '28px', borderRadius: '6px', background: 'transparent', border: 'none', color: '#94a3b8', display: 'flex', alignItems: 'center', justifyContent: 'center', cursor: 'pointer' }} className="hover:bg-white/10 hover:text-white"><Wrench size={15} /></button>
          </div>
        </div>
      )}

      {/* UNIFIED CLEAN SIDEBAR PANEL (When expanded — zero wasted rail space) */}
      {!isCollapsed && (
        <div
          style={{
            width: `${Math.max(196, sidebarWidth)}px`,
            height: '100%',
            background: 'var(--ag-bg-surface, #18181b)',
            borderRight: '1px solid var(--ag-border, #27272a)',
            display: 'flex',
            flexDirection: 'column',
            fontSize: '11.5px',
            overflow: 'hidden',
          }}
        >
          {/* Top Unified Switcher Bar (Files | Search | Git) */}
          <div style={{ padding: '8px 8px 6px', display: 'flex', flexDirection: 'column', gap: '6px', borderBottom: '1px solid var(--ag-border, #27272a)' }}>
            <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr 1fr', gap: '2px', padding: '2px', background: 'var(--ag-bg-base, #141415)', border: '1px solid var(--ag-border, #27272a)', borderRadius: '6px' }}>
              {[
                { id: 'files' as ActivityTab, label: 'Tệp', Icon: Files },
                { id: 'search' as ActivityTab, label: 'Tìm', Icon: Search },
                { id: 'git' as ActivityTab, label: 'Git', Icon: GitBranch },
              ].map(({ id: tabId, label, Icon }) => {
                const isAct = activeTab === tabId;
                return (
                  <button
                    key={tabId}
                    type="button"
                    onClick={() => onTabChange(tabId)}
                    style={{
                      height: '24px',
                      display: 'inline-flex',
                      alignItems: 'center',
                      justifyContent: 'center',
                      gap: '4px',
                      border: 'none',
                      borderRadius: '4px',
                      background: isAct ? 'rgba(255, 255, 255, 0.08)' : 'transparent',
                      color: isAct ? '#ffffff' : '#94a3b8',
                      fontSize: '11px',
                      fontWeight: isAct ? 600 : 500,
                      cursor: 'pointer',
                      transition: 'all 0.12s ease',
                    }}
                  >
                    <Icon size={12} color={isAct ? 'var(--ag-blue, #38bdf8)' : 'currentColor'} />
                    <span>{label}</span>
                  </button>
                );
              })}
            </div>

            {/* Sub-header with Workspace Name & Quick Actions */}
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '0 2px' }}>
              <span style={{ fontSize: '11px', fontWeight: 700, color: '#cbd5e1', letterSpacing: '0.03em', textTransform: 'uppercase', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                {activeTab === 'files' ? workspaceName : activeTab === 'search' ? 'Tìm trong mã nguồn' : 'Quản lý Git'}
              </span>
              {activeTab === 'files' ? (
                <div style={{ display: 'flex', alignItems: 'center', gap: '6px', flexShrink: 0 }}>
                  <button type="button" title="Tệp mới" onClick={handleStartCreateFile} style={{ background: 'none', border: 'none', color: '#94a3b8', cursor: 'pointer', padding: '2px', display: 'flex' }} className="hover:text-white"><FilePlus size={14} /></button>
                  <button type="button" title="Thư mục mới" onClick={handleStartCreateFolder} style={{ background: 'none', border: 'none', color: '#94a3b8', cursor: 'pointer', padding: '2px', display: 'flex' }} className="hover:text-white"><FolderPlus size={14} /></button>
                  <button type="button" title="Làm mới" onClick={() => onRefreshFiles()} style={{ background: 'none', border: 'none', color: '#94a3b8', cursor: 'pointer', padding: '2px', display: 'flex' }} className="hover:text-white"><RefreshCw size={13} /></button>
                  <button type="button" title="Thu gọn thư mục" onClick={() => setOpenFolders({})} style={{ background: 'none', border: 'none', color: '#94a3b8', cursor: 'pointer', padding: '2px', display: 'flex' }} className="hover:text-white"><ChevronsDownUp size={14} /></button>
                </div>
              ) : (
                <MoreHorizontal size={14} style={{ cursor: 'pointer', color: '#94a3b8' }} onClick={() => onRefreshFiles()} />
              )}
            </div>
          </div>

        {/* TAB 1: FILES EXPLORER */}
        {activeTab === 'files' && (
          <>
            <div
              onContextMenu={(e) => {
                e.preventDefault();
                setContextMenu({
                  x: Math.min(e.clientX, window.innerWidth - 220),
                  y: Math.min(e.clientY, window.innerHeight - 300),
                  path: '',
                  name: workspaceName,
                  isDir: true,
                });
              }}
              style={{ flex: 1, overflowY: 'auto', padding: '6px 4px' }}
            >

              {/* INLINE NEW FILE / NEW FOLDER CREATION (VS Code Style) */}
              {creatingType !== null && (
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: '6px',
                    padding: '3px 8px 3px 20px',
                    background: 'rgba(2, 132, 199, 0.15)',
                    border: '1px solid #0284c7',
                    borderRadius: '4px',
                    margin: '2px 4px',
                  }}
                >
                  {creatingType === 'file' ? (
                    <FileCode size={13} color="#38bdf8" />
                  ) : (
                    <Folder size={13} color="#eab308" />
                  )}
                  <input
                    type="text"
                    autoFocus
                    value={newEntryName}
                    onChange={(e) => setNewEntryName(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') {
                        e.preventDefault();
                        handleCommitCreation();
                      } else if (e.key === 'Escape') {
                        e.preventDefault();
                        setCreatingType(null);
                        setNewEntryName('');
                      }
                    }}
                    onBlur={() => {
                      if (!newEntryName.trim()) setCreatingType(null);
                    }}
                    placeholder={creatingType === 'file' ? 'Tên tệp (main.go)...' : 'Tên thư mục (utils)...'}
                    style={{
                      flex: 1,
                      background: 'transparent',
                      border: 'none',
                      outline: 'none',
                      color: '#ffffff',
                      fontSize: '12px',
                      fontFamily: 'monospace',
                    }}
                  />
                  <span style={{ fontSize: '9px', color: '#94a3b8' }}>↵ Enter</span>
                </div>
              )}

              {/* Dynamic Real File Tree */}
              {renderNode(fileTree)}
            </div>
          </>
        )}

        {/* TAB 2: SEARCH */}
        {activeTab === 'search' && (
          <div style={{ padding: '12px', display: 'flex', flexDirection: 'column', gap: '8px', flex: 1, overflowY: 'auto' }}>
            <input
              type="text"
              value={searchQuery}
              onChange={(e) => setSearchQuery(e.target.value)}
              onKeyDown={async (e) => {
                if (e.key !== 'Enter' || !searchQuery.trim()) return;
                try {
                  const out = await WailsService.grepSearch(searchQuery);
                  if (!out || out.trim().length === 0) {
                    setSearchResults([`Không tìm thấy kết quả nào cho "${searchQuery}"`]);
                  } else {
                    setSearchResults(out.split('\n').filter(Boolean).slice(0, 50));
                  }
                } catch (err: any) {
                  setSearchResults([`Lỗi tìm kiếm: ${err?.message || err}`]);
                }
              }}
              placeholder="Search in files (Enter to search)..."
              style={{
                width: '100%',
                background: 'var(--ag-bg-base, #141416)',
                border: '1px solid var(--ag-border, #2e2e34)',
                borderRadius: '4px',
                padding: '6px 8px',
                color: '#ffffff',
                fontSize: '11px',
                outline: 'none',
                boxSizing: 'border-box',
              }}
            />
            {searchResults.length === 0 && (
              <div style={{ fontSize: '11px', color: '#71717a', textAlign: 'center', marginTop: '16px' }}>
                Press Enter to search
              </div>
            )}
            {searchResults.map((line, i) => {
              const parts = line.split(':');
              const file = parts[0] || '';
              const lineNum = parts[1] || '';
              const content = parts.slice(2).join(':');
              return (
                <div key={i} style={{ fontSize: '11px', color: '#d4d4d8', padding: '3px 4px', borderRadius: '3px', cursor: 'pointer' }}
                  className="hover:bg-white/5"
                  onClick={() => onSelectFile(file.replace(/^\.[\/\\]/, ''))}
                >
                  <span style={{ color: '#38bdf8' }}>{file}</span>
                  {lineNum && <span style={{ color: '#71717a' }}>:{lineNum}</span>}
                  <span style={{ color: '#a1a1aa' }}>{content}</span>
                </div>
              );
            })}
          </div>
        )}

        {/* TAB 3: SOURCE CONTROL (GIT) */}
        {activeTab === 'git' && (
          <div style={{ padding: '12px', display: 'flex', flexDirection: 'column', gap: '10px', flex: 1, overflowY: 'auto' }}>
            <textarea
              value={gitCommitMsg}
              onChange={(e) => setGitCommitMsg(e.target.value)}
              placeholder="Message (Ctrl+Enter to commit)..."
              onKeyDown={async (e) => {
                if (!((e.ctrlKey || e.metaKey) && e.key === 'Enter')) return;
                if (!gitCommitMsg.trim()) return;
                await WailsService.gitCommit(gitCommitMsg);
                setGitCommitMsg('');
                await loadGitStatus();
              }}
              style={{
                height: '60px',
                background: 'var(--ag-bg-base, #141416)',
                border: '1px solid var(--ag-border, #2e2e34)',
                borderRadius: '4px',
                padding: '6px 8px',
                color: '#ffffff',
                fontSize: '11px',
                resize: 'none',
                outline: 'none',
              }}
            />
            <button
              onClick={async () => {
                if (!gitCommitMsg.trim()) return;
                const app = (window as any)?.go?.main?.App;
                if (app?.RunTerminalCommand) {
                  await app.RunTerminalCommand(`git add -A && git commit -m "${gitCommitMsg}"`);
                  setGitCommitMsg('');
                  const out = await app.RunTerminalCommand('git status --short');
                  setGitStatus(out);
                }
              }}
              style={{
                background: '#0284c7', border: 'none', borderRadius: '4px',
                padding: '6px', color: '#ffffff', fontWeight: 600,
                fontSize: '11px', cursor: 'pointer',
              }}
            >
              ✓ Commit (Ctrl+Enter)
            </button>
            <div style={{ borderTop: '1px solid #27272a', paddingTop: '8px', fontSize: '11px', color: '#71717a' }}>
              {gitStatus ? 'CHANGES' : 'No changes'}
            </div>
            {gitStatus
              ? gitStatus.split('\n').filter(Boolean).map((line, i) => (
                  <div key={i} style={{ fontSize: '11px', color: '#38bdf8', paddingLeft: '6px' }}>{line}</div>
                ))
              : <div style={{ fontSize: '11px', color: '#52525b', paddingLeft: '6px' }}>Working tree clean</div>}
          </div>
        )}

        {/* Compact Bottom Dock: MCP, Extensions, Tools (No duplicate Settings button) */}
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: 'repeat(3, 1fr)',
            gap: '4px',
            padding: '8px',
            borderTop: '1px solid rgba(255, 255, 255, 0.06)',
            background: 'var(--ag-bg-base, #080a0f)',
            flexShrink: 0,
          }}
        >
          {[
            { tab: 'mcp', label: 'MCP', Icon: Plug, title: 'Kết nối ứng dụng / MCP' },
            { tab: 'extensions', label: 'Gói', Icon: LayoutGrid, title: 'Gói mở rộng / Plugin' },
            { tab: 'tools', label: 'Tool', Icon: Wrench, title: 'Công cụ & Kỹ năng' },
          ].map(({ tab, label, Icon, title }) => (
            <button
              key={tab}
              type="button"
              title={title}
              onClick={() => onOpenSettings?.(tab)}
              style={{
                display: 'flex',
                flexDirection: 'column',
                alignItems: 'center',
                justifyContent: 'center',
                gap: '3px',
                padding: '6px 2px',
                borderRadius: '7px',
                border: '1px solid rgba(255, 255, 255, 0.05)',
                background: 'rgba(255, 255, 255, 0.025)',
                color: '#94a3b8',
                fontSize: '10px',
                fontWeight: 500,
                cursor: 'pointer',
                transition: 'all 0.14s ease',
              }}
              className="hover:bg-white/10 hover:text-white"
            >
              <Icon size={13} color="#38bdf8" />
              <span>{label}</span>
            </button>
          ))}
        </div>
      </div>
      )}

      {/* 4. CONTEXT MENU (VS Code File Explorer Style) */}
      {contextMenu && (
        <div
          onClick={(e) => e.stopPropagation()}
          style={{
            position: 'fixed',
            top: `${contextMenu.y}px`,
            left: `${contextMenu.x}px`,
            minWidth: '220px',
            background: '#18181b',
            border: '1px solid #3f3f46',
            borderRadius: '6px',
            padding: '4px',
            boxShadow: '0 10px 30px rgba(0, 0, 0, 0.75)',
            zIndex: 99999,
            display: 'flex',
            flexDirection: 'column',
            gap: '1px',
            fontSize: '12px',
            userSelect: 'none',
          }}
        >
          {/* Menu item: New File */}
          <div
            onClick={() => {
              setCreatingType('file');
              setNewEntryName(contextMenu.isDir && contextMenu.path ? `${contextMenu.path}/` : '');
              setContextMenu(null);
            }}
            style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
            className="hover:bg-blue-600 hover:text-white"
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
              <FilePlus size={14} />
              <span>New File...</span>
            </div>
          </div>

          {/* Menu item: New Folder */}
          <div
            onClick={() => {
              setCreatingType('folder');
              setNewEntryName(contextMenu.isDir && contextMenu.path ? `${contextMenu.path}/` : '');
              setContextMenu(null);
            }}
            style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
            className="hover:bg-blue-600 hover:text-white"
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
              <FolderPlus size={14} />
              <span>New Folder...</span>
            </div>
          </div>

          <div style={{ height: '1px', background: '#27272a', margin: '3px 4px' }} />

          {/* Menu item: Reveal in File Explorer */}
          <div
            onClick={() => {
              handleRevealInExplorer(contextMenu.path);
              setContextMenu(null);
            }}
            style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
            className="hover:bg-blue-600 hover:text-white"
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
              <FolderOpen size={14} />
              <span>Reveal in File Explorer</span>
            </div>
            <span style={{ fontSize: '10px', color: '#71717a' }}>Shift+Alt+R</span>
          </div>

          {/* Menu item: Open in Integrated Terminal */}
          <div
            onClick={() => {
              handleOpenInTerminal(contextMenu.path, contextMenu.isDir);
              setContextMenu(null);
            }}
            style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
            className="hover:bg-blue-600 hover:text-white"
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
              <Terminal size={14} />
              <span>Open in Integrated Terminal</span>
            </div>
          </div>

          <div style={{ height: '1px', background: '#27272a', margin: '3px 4px' }} />

          {/* Menu item: Copy Path */}
          <div
            onClick={() => {
              handleCopyPath(contextMenu.path, false);
              setContextMenu(null);
            }}
            style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
            className="hover:bg-blue-600 hover:text-white"
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
              <Copy size={14} />
              <span>Copy Path</span>
            </div>
            <span style={{ fontSize: '10px', color: '#71717a' }}>Shift+Alt+C</span>
          </div>

          {/* Menu item: Copy Relative Path */}
          <div
            onClick={() => {
              handleCopyPath(contextMenu.path, true);
              setContextMenu(null);
            }}
            style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
            className="hover:bg-blue-600 hover:text-white"
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
              <Copy size={14} />
              <span>Copy Relative Path</span>
            </div>
          </div>

          {contextMenu.path && (
            <>
              <div style={{ height: '1px', background: '#27272a', margin: '3px 4px' }} />

              {/* Menu item: Rename... */}
              <div
                onClick={() => {
                  handleRename(contextMenu.path);
                  setContextMenu(null);
                }}
                style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f4f4f5' }}
                className="hover:bg-blue-600 hover:text-white"
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                  <Edit3 size={14} />
                  <span>Rename...</span>
                </div>
                <span style={{ fontSize: '10px', color: '#71717a' }}>F2</span>
              </div>

              {/* Menu item: Remove Folder from IDE (Chỉ xóa/đóng khỏi IDE, KHÔNG xóa dữ liệu ổ đĩa) */}
              {contextMenu.isDir && (
                <div
                  onClick={() => {
                    handleRemoveFolderFromIDE(contextMenu.path);
                    setContextMenu(null);
                  }}
                  style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#fbbf24' }}
                  className="hover:bg-amber-600/30 hover:text-white"
                  title="Đóng / xóa thư mục này khỏi IDE mà KHÔNG xóa tệp tin trên ổ đĩa"
                >
                  <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                    <FolderMinus size={14} color="#fbbf24" />
                    <span>Remove Folder from IDE</span>
                  </div>
                </div>
              )}

              {/* Menu item: Delete (Xóa thực sự trên ổ đĩa) */}
              <div
                onClick={() => {
                  handleDelete(contextMenu.path);
                  setContextMenu(null);
                }}
                style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#f87171' }}
                className="hover:bg-red-600 hover:text-white"
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                  <Trash2 size={14} />
                  <span>Delete</span>
                </div>
                <span style={{ fontSize: '10px', color: '#71717a' }}>Del</span>
              </div>
            </>
          )}

          {/* Menu item: Khôi phục lại các thư mục đã đóng khỏi IDE */}
          {removedFolders.length > 0 && (
            <>
              <div style={{ height: '1px', background: '#27272a', margin: '3px 4px' }} />
              <div
                onClick={() => {
                  handleRestoreRemovedFolders();
                  setContextMenu(null);
                }}
                style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '6px 10px', borderRadius: '4px', cursor: 'pointer', color: '#38bdf8' }}
                className="hover:bg-sky-600/30 hover:text-white"
                title="Hiện lại toàn bộ các thư mục đã đóng trước đây"
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                  <RotateCcw size={14} color="#38bdf8" />
                  <span>Restore Hidden Folders ({removedFolders.length})</span>
                </div>
              </div>
            </>
          )}
        </div>
      )}
    </div>
  );
};
