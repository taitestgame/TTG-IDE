// ============================================================================
// TỆP: frontend/src/components/layout/StatusBar.tsx
// MỤC ĐÍCH: Thanh trạng thái cuối cửa sổ: hiển thị workspace, tệp đang mở và số checkpoint.
// LIÊN KẾT: Được App.tsx render; dùng PermissionMode (PermissionSelector) và isBinaryFile (fileKinds).
// ============================================================================

import React from 'react';
import { PermissionMode } from '../common/PermissionSelector';
import { isBinaryFile } from '../../services/fileKinds';
import './Workbench.css';

// [StatusBarProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho status bar props | Liên kết: frontend/src/components/layout/StatusBar.tsx.
interface StatusBarProps {
  workspace: string;
  activeFile?: string;
  checkpointCount?: number;
  permissionMode?: PermissionMode;
  onSelectPermissionMode?: (mode: PermissionMode) => void;
}

// [StatusBar] Tác dụng: Component/Hàm giao diện xử lý status bar | Liên kết: frontend/src/components/layout/StatusBar.tsx.
export const StatusBar: React.FC<StatusBarProps> = ({ workspace, activeFile = '', checkpointCount = 0 }) => {
  const extension = activeFile.split('.').pop()?.toLowerCase() || '';
  const languages: Record<string, string> = { py: 'Python', go: 'Go', ts: 'TypeScript', tsx: 'TypeScript React', js: 'JavaScript', jsx: 'JavaScript React', json: 'JSON', md: 'Markdown', css: 'CSS', html: 'HTML', yaml: 'YAML', yml: 'YAML' };
  return <footer className="workbench-status"><span title={workspace}>{workspace || 'Chưa mở dự án'}</span><div>{activeFile && <><span>{activeFile.split(/[/\\]/).pop()}</span><span>{isBinaryFile(activeFile) ? 'Tệp nhị phân' : languages[extension] || 'Văn bản'}</span></>}<span>{checkpointCount} checkpoint</span><span>TTG IDE</span></div></footer>;
};
