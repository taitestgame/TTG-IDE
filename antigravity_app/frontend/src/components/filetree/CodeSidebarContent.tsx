// ============================================================================
// TỆP: frontend/src/components/filetree/CodeSidebarContent.tsx
// MỤC ĐÍCH: Nội dung sidebar trái duy nhất cho Code Mode (Tệp | Tìm kiếm | Git).
//           Dùng StandardFileIcon cho mọi định dạng tệp, loại bỏ cấu trúc sidebar kép
//           và 3 card MCP/Extensions/Tools nặng nề ở footer Explorer.
// ============================================================================

import React, { memo, useEffect, useMemo, useState } from 'react';
import {
  ChevronDown,
  ChevronRight,
  ChevronsDownUp,
  Copy,
  Edit3,
  FilePlus,
  Files,
  FolderOpen,
  FolderPlus,
  GitBranch,
  RefreshCw,
  Search,
  Trash2,
} from 'lucide-react';
import { StandardFileIcon } from '../common/StandardFileIcon';
import { WailsService } from '../../services/wailsBridge';

type CodeTab = 'files' | 'search' | 'git';

interface TreeNode {
  name: string;
  path: string;
  isDir: boolean;
  children: Record<string, TreeNode>;
}

interface CodeSidebarContentProps {
  workspace: string;
  files: string[];
  activeFile: string;
  dirtyFiles?: Record<string, boolean>;
  onSelectFile: (file: string) => void;
  onRefreshFiles: (preserveFile?: string) => void;
  onOpenFolder: () => void;
}

export const CodeSidebarContent: React.FC<CodeSidebarContentProps> = memo(({
  workspace,
  files,
  activeFile,
  dirtyFiles = {},
  onSelectFile,
  onRefreshFiles,
  onOpenFolder,
}) => {
  const [tab, setTab] = useState<CodeTab>('files');
  const [openFolders, setOpenFolders] = useState<Record<string, boolean>>({});
  const [searchQuery, setSearchQuery] = useState('');
  const [gitStatus, setGitStatus] = useState('');
  const [creatingType, setCreatingType] = useState<'file' | 'folder' | null>(null);
  const [newEntryName, setNewEntryName] = useState('');
  const [contextMenu, setContextMenu] = useState<{ x: number; y: number; path: string; name: string; isDir: boolean } | null>(null);

  const workspaceName = workspace ? workspace.split(/[/\\]/).filter(Boolean).pop() || workspace : 'Chưa mở dự án';

  // Auto-expand parent folders of activeFile
  useEffect(() => {
    if (!activeFile) return;
    const parts = activeFile.replace(/\\/g, '/').split('/');
    if (parts.length > 1) {
      const next: Record<string, boolean> = {};
      let acc = '';
      for (let i = 0; i < parts.length - 1; i++) {
        acc = acc ? `${acc}/${parts[i]}` : parts[i];
        next[acc] = true;
      }
      setOpenFolders((prev) => ({ ...prev, ...next }));
    }
  }, [activeFile]);

  // Load git status when Git tab active
  const loadGitStatus = async () => {
    try {
      const out = await WailsService.gitStatus();
      setGitStatus(out || '');
    } catch {
      setGitStatus('');
    }
  };

  useEffect(() => {
    if (tab === 'git') void loadGitStatus();
  }, [tab]);

  useEffect(() => {
    if (!contextMenu) return;
    const close = () => setContextMenu(null);
    window.addEventListener('click', close);
    window.addEventListener('contextmenu', close);
    return () => {
      window.removeEventListener('click', close);
      window.removeEventListener('contextmenu', close);
    };
  }, [contextMenu]);

  const tree = useMemo(() => {
    const root: TreeNode = { name: workspaceName, path: '', isDir: true, children: {} };
    for (const raw of files) {
      const clean = raw.replace(/\\/g, '/').replace(/^\/+/, '');
      if (!clean) continue;
      const parts = clean.split('/');
      let cur = root;
      let acc = '';
      for (let i = 0; i < parts.length; i++) {
        const part = parts[i];
        acc = acc ? `${acc}/${part}` : part;
        const isDir = i < parts.length - 1;
        if (!cur.children[part]) {
          cur.children[part] = { name: part, path: acc, isDir, children: {} };
        }
        cur = cur.children[part];
      }
    }
    return root;
  }, [files, workspaceName]);

  const matchedFiles = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return [];
    return files.filter((f) => f.toLowerCase().includes(q)).slice(0, 60);
  }, [files, searchQuery]);

  const handleCommitCreate = async () => {
    const clean = newEntryName.trim();
    if (!clean) {
      setCreatingType(null);
      return;
    }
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

  const handleRename = async (targetPath: string) => {
    const currentName = targetPath.split(/[/\\]/).pop() || targetPath;
    const parent = targetPath.includes('/') ? targetPath.slice(0, targetPath.lastIndexOf('/')) : '';
    const nextName = window.prompt(`Đổi tên "${currentName}" thành:`, currentName);
    if (nextName && nextName.trim() && nextName.trim() !== currentName) {
      const nextPath = parent ? `${parent}/${nextName.trim()}` : nextName.trim();
      await WailsService.renameFile(targetPath, nextPath);
      onRefreshFiles(nextPath);
    }
  };

  const handleDelete = async (targetPath: string) => {
    const name = targetPath.split(/[/\\]/).pop() || targetPath;
    if (window.confirm(`Xóa "${name}" khỏi dự án?`)) {
      await WailsService.deleteFile(targetPath);
      onRefreshFiles();
    }
  };

  const renderNodes = (nodes: Record<string, TreeNode>, depth = 0): React.ReactNode => {
    const sorted = Object.values(nodes).sort((a, b) => {
      if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
      return a.name.localeCompare(b.name);
    });

    return sorted.map((node) => {
      const isOpen = !!openFolders[node.path];
      const normActive = activeFile.replace(/\\/g, '/');
      const isActive = !node.isDir && (normActive === node.path || normActive.endsWith(`/${node.path}`));
      const isDirty = !node.isDir && Boolean(dirtyFiles[node.path] || dirtyFiles[activeFile] && isActive);

      return (
        <React.Fragment key={node.path}>
          <button
            type="button"
            className={`ttg-tree-row${isActive ? ' is-active' : ''}`}
            style={{ paddingLeft: `${8 + depth * 14}px` }}
            onClick={() => {
              if (node.isDir) {
                setOpenFolders((prev) => ({ ...prev, [node.path]: !prev[node.path] }));
              } else {
                onSelectFile(node.path);
              }
            }}
            onContextMenu={(e) => {
              e.preventDefault();
              setContextMenu({ x: e.clientX, y: e.clientY, path: node.path, name: node.name, isDir: node.isDir });
            }}
            title={node.path}
          >
            <span className="ttg-tree-chevron">
              {node.isDir ? (isOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />) : null}
            </span>
            <StandardFileIcon filename={node.name} isFolder={node.isDir} isOpen={isOpen} size={15} />
            <span className="ttg-tree-name">{node.name}</span>
            {isDirty && <span className="ttg-tree-dirty-dot" title="Chưa lưu" />}
          </button>
          {node.isDir && isOpen && renderNodes(node.children, depth + 1)}
        </React.Fragment>
      );
    });
  };

  return (
    <div className="ttg-code-sidebar" data-testid="code-single-sidebar">
      {/* Compact Segmented Tabs: Tệp | Tìm kiếm | Git */}
      <div className="ttg-code-tabs" role="tablist" aria-label="Công cụ trình soạn thảo">
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'files'}
          className={`ttg-code-tab${tab === 'files' ? ' is-active' : ''}`}
          onClick={() => setTab('files')}
          title="Cây thư mục dự án"
        >
          <Files size={13} />
          <span>Tệp</span>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'search'}
          className={`ttg-code-tab${tab === 'search' ? ' is-active' : ''}`}
          onClick={() => setTab('search')}
          title="Tìm kiếm tệp trong dự án"
        >
          <Search size={13} />
          <span>Tìm</span>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === 'git'}
          className={`ttg-code-tab${tab === 'git' ? ' is-active' : ''}`}
          onClick={() => setTab('git')}
          title="Trạng thái Git"
        >
          <GitBranch size={13} />
          <span>Git</span>
        </button>
      </div>

      {tab === 'files' && (
        <>
          <div className="ttg-code-project-bar">
            <button type="button" className="ttg-code-project-name" onClick={onOpenFolder} title={workspace}>
              <FolderOpen size={13} style={{ color: 'var(--ttg-accent)', flexShrink: 0 }} />
              <span>{workspaceName}</span>
            </button>
            <div className="ttg-code-project-actions">
              <button type="button" className="ttg-sidebar-icon-btn" style={{ width: 22, height: 22 }} onClick={() => { setCreatingType('file'); setNewEntryName(''); }} title="Tạo tệp mới">
                <FilePlus size={13} />
              </button>
              <button type="button" className="ttg-sidebar-icon-btn" style={{ width: 22, height: 22 }} onClick={() => { setCreatingType('folder'); setNewEntryName(''); }} title="Tạo thư mục mới">
                <FolderPlus size={13} />
              </button>
              <button type="button" className="ttg-sidebar-icon-btn" style={{ width: 22, height: 22 }} onClick={() => onRefreshFiles()} title="Làm mới cây thư mục">
                <RefreshCw size={12} />
              </button>
              <button type="button" className="ttg-sidebar-icon-btn" style={{ width: 22, height: 22 }} onClick={() => setOpenFolders({})} title="Thu gọn tất cả thư mục">
                <ChevronsDownUp size={13} />
              </button>
            </div>
          </div>

          {creatingType && (
            <div className="ttg-tree-create-row">
              <input
                autoFocus
                className="ttg-input"
                style={{ width: '100%', minHeight: 26, padding: '3px 8px', fontSize: 12 }}
                placeholder={creatingType === 'file' ? 'đường_dẫn/tệp_mới.ts' : 'tên_thư_mục'}
                value={newEntryName}
                onChange={(e) => setNewEntryName(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') void handleCommitCreate();
                  if (e.key === 'Escape') setCreatingType(null);
                }}
                onBlur={() => setCreatingType(null)}
              />
            </div>
          )}

          <div className="ttg-tree-scroll" role="tree" aria-label="Cây thư mục dự án">
            {files.length === 0 ? (
              <div className="workbench-empty-history">Chưa có tệp nào trong thư mục.</div>
            ) : (
              renderNodes(tree.children)
            )}
          </div>
        </>
      )}

      {tab === 'search' && (
        <div className="ttg-code-pane">
          <input
            className="ttg-input"
            style={{ width: '100%', minHeight: 28, fontSize: 12 }}
            placeholder="Nhập tên hoặc đường dẫn tệp…"
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
            autoFocus
          />
          <div className="ttg-tree-scroll" style={{ marginTop: 8 }}>
            {searchQuery.trim() && matchedFiles.length === 0 && (
              <div className="workbench-empty-history">Không tìm thấy tệp phù hợp.</div>
            )}
            {matchedFiles.map((f) => {
              const name = f.split(/[/\\]/).pop() || f;
              return (
                <button
                  key={f}
                  type="button"
                  className={`ttg-tree-row${activeFile === f ? ' is-active' : ''}`}
                  onClick={() => onSelectFile(f)}
                  title={f}
                >
                  <StandardFileIcon filename={name} size={14} />
                  <span className="ttg-tree-name">{name}</span>
                </button>
              );
            })}
          </div>
        </div>
      )}

      {tab === 'git' && (
        <div className="ttg-code-pane">
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 8 }}>
            <span style={{ fontSize: 11.5, fontWeight: 600, color: 'var(--ttg-text-secondary)' }}>Thay đổi Git</span>
            <button type="button" className="ttg-sidebar-icon-btn" style={{ width: 22, height: 22 }} onClick={() => void loadGitStatus()} title="Làm mới trạng thái Git">
              <RefreshCw size={12} />
            </button>
          </div>
          <pre className="ttg-details-pre" style={{ fontSize: 11, maxHeight: '100%' }}>
            {gitStatus.trim() || 'Working tree sạch — chưa có thay đổi.'}
          </pre>
        </div>
      )}

      {contextMenu && (
        <div
          className="workbench-history-menu ttg-animate-popover"
          style={{ position: 'fixed', left: contextMenu.x, top: contextMenu.y, zIndex: 9999 }}
          onClick={(e) => e.stopPropagation()}
        >
          <button type="button" onClick={() => { navigator.clipboard.writeText(contextMenu.path); setContextMenu(null); }}>
            <Copy size={12} /> Sao chép đường dẫn
          </button>
          <button type="button" onClick={() => { const p = contextMenu.path; setContextMenu(null); void handleRename(p); }}>
            <Edit3 size={12} /> Đổi tên
          </button>
          {!contextMenu.isDir && (
            <button
              type="button"
              style={{ color: 'var(--ttg-danger)' }}
              onClick={() => { const p = contextMenu.path; setContextMenu(null); void handleDelete(p); }}
            >
              <Trash2 size={12} /> Xóa tệp
            </button>
          )}
        </div>
      )}
    </div>
  );
});

CodeSidebarContent.displayName = 'CodeSidebarContent';
