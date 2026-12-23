// ============================================================================
// TỆP: frontend/src/components/terminal/VSCodeTerminal.tsx
// MỤC ĐÍCH: Terminal kiểu VS Code: nhập lệnh, hiển thị đầu ra và lịch sử trong workspace.
// LIÊN KẾT: Được IDEMode.tsx dùng; gọi WailsService.
// ============================================================================

import React, { useState, useEffect, useRef } from 'react';
import {
  AlertCircle,
  Terminal as TerminalIcon,
  Plus,
  Trash2,
  Maximize2,
  Minimize2,
  X,
} from 'lucide-react';
import { WailsService } from '../../services/wailsBridge';
import { InteractiveTerminal } from './InteractiveTerminal';

// [VSCodeTerminalProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho vs code cửa sổ dòng lệnh Terminal props | Liên kết: frontend/src/components/terminal/VSCodeTerminal.tsx.
interface VSCodeTerminalProps {
  workspace?: string;
  height?: number;
  onClose?: () => void;
}

// [TermEntry] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho term entry | Liên kết: frontend/src/components/terminal/VSCodeTerminal.tsx.
interface TermEntry {
  cmd: string;
  output?: string;
  error?: boolean;
}

export const VSCodeTerminal: React.FC<VSCodeTerminalProps> = ({
  workspace = '',
  height = 260,
  onClose,
}) => {
  const [activeTab, setActiveTab] = useState<'terminal' | 'problems'>('terminal');
  const [history, setHistory] = useState<TermEntry[]>([]);
  const [inputVal, setInputVal] = useState('');
  const [cmdHistory, setCmdHistory] = useState<string[]>([]);
  const [historyIdx, setHistoryIdx] = useState<number>(-1);
  const [isRunning, setIsRunning] = useState(false);
  const [isMaximized, setIsMaximized] = useState(false);
  const [interactive, setInteractive] = useState(false);

  const containerRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  // Chuẩn hóa đường dẫn hiển thị theo chuẩn Windows PowerShell
  const displayWs = workspace
    ? workspace.replace(/\//g, '\\')
    : 'Workspace';

  // Tự động cuộn xuống dòng mới nhất khi có kết quả
  useEffect(() => {
    if (containerRef.current) {
      containerRef.current.scrollTop = containerRef.current.scrollHeight;
    }
  }, [history, isRunning]);

  // Focus input khi click vào bất kỳ vùng nào trong terminal
  const handleTerminalClick = () => {
    if (inputRef.current) {
      inputRef.current.focus();
    }
  };

  // Thực thi câu lệnh dòng lệnh
  const handleRunCommand = async (rawCmd: string) => {
    const cmd = rawCmd.trim();
    if (!cmd) {
      setHistory((prev) => [...prev, { cmd: '' }]);
      return;
    }

    // Xử lý lệnh clear/cls ngay lập tức
    if (cmd.toLowerCase() === 'cls' || cmd.toLowerCase() === 'clear') {
      setHistory([]);
      setInputVal('');
      setHistoryIdx(-1);
      return;
    }

    setCmdHistory((prev) => [cmd, ...prev]);
    setHistoryIdx(-1);
    setInputVal('');
    setIsRunning(true);

    try {
      const out = await WailsService.runCommand(cmd);
      setHistory((prev) => [
        ...prev,
        {
          cmd,
          output: out || '',
          error: false,
        },
      ]);
    } catch (err: any) {
      setHistory((prev) => [
        ...prev,
        {
          cmd,
          output: err?.message || String(err),
          error: true,
        },
      ]);
    } finally {
      setIsRunning(false);
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      handleRunCommand(inputVal);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      if (cmdHistory.length === 0) return;
      const nextIdx = Math.min(historyIdx + 1, cmdHistory.length - 1);
      setHistoryIdx(nextIdx);
      setInputVal(cmdHistory[nextIdx]);
    } else if (e.key === 'ArrowDown') {
      e.preventDefault();
      if (historyIdx > 0) {
        const nextIdx = historyIdx - 1;
        setHistoryIdx(nextIdx);
        setInputVal(cmdHistory[nextIdx]);
      } else if (historyIdx === 0) {
        setHistoryIdx(-1);
        setInputVal('');
      }
    }
  };

  return (
    <div
      style={{
        display: 'flex',
        flexDirection: 'column',
        height: isMaximized ? '100%' : `${height}px`,
        background: 'var(--ag-bg-base, #141415)',
        borderTop: '1px solid var(--ag-border, #27272a)',
        fontFamily: "'Cascadia Code', 'Consolas', 'Courier New', monospace",
        fontSize: '12px',
        overflow: 'hidden',
        userSelect: 'text',
      }}
    >
      <div className="ttg-terminal-header">
        <div className="ttg-terminal-tabs" role="group" aria-label="Bảng điều khiển IDE">
          <button type="button" className="ttg-terminal-tab" aria-pressed={activeTab === 'problems'} onClick={() => setActiveTab('problems')}>
            <AlertCircle size={14} strokeWidth={1.7} />
            <span>Vấn đề</span>
          </button>
          <button type="button" className="ttg-terminal-tab" aria-pressed={activeTab === 'terminal'} onClick={() => setActiveTab('terminal')}>
            <TerminalIcon size={14} strokeWidth={1.7} />
            <span>Terminal</span>
          </button>
        </div>
        <div className="ttg-terminal-toolbar" role="group" aria-label="Điều khiển Terminal">
          <button type="button" className="ttg-terminal-tab" aria-pressed={interactive}
            title="Terminal người dùng với quyền của tài khoản Windows"
            onClick={() => { setActiveTab('terminal'); setInteractive((value) => !value); }}>
            PTY
          </button>
          <span className="ttg-terminal-shell" title="Windows PowerShell">
            <TerminalIcon size={14} strokeWidth={1.7} />
            PowerShell
          </span>
          <button
            type="button"
            className="ttg-sidebar-icon-btn"
            onClick={() => {
              setHistory([]);
              setInputVal('');
              inputRef.current?.focus();
            }}
            title="Đặt lại Terminal"
            aria-label="Đặt lại Terminal"
          >
            <Plus size={15} strokeWidth={1.7} />
          </button>
          <button type="button" className="ttg-sidebar-icon-btn" onClick={() => setHistory([])} title="Xóa đầu ra" aria-label="Xóa đầu ra">
            <Trash2 size={15} strokeWidth={1.7} />
          </button>
          <button
            type="button"
            className="ttg-sidebar-icon-btn"
            onClick={() => setIsMaximized(prev => !prev)}
            aria-pressed={isMaximized}
            title={isMaximized ? 'Thu nhỏ Terminal' : 'Phóng to Terminal'}
            aria-label={isMaximized ? 'Thu nhỏ Terminal' : 'Phóng to Terminal'}
          >
            {isMaximized ? <Minimize2 size={15} strokeWidth={1.7} /> : <Maximize2 size={15} strokeWidth={1.7} />}
          </button>
          {onClose && (
            <button type="button" className="ttg-sidebar-icon-btn" onClick={onClose} title="Đóng Terminal" aria-label="Đóng Terminal">
              <X size={15} strokeWidth={1.7} />
            </button>
          )}
        </div>
      </div>

      {/* 2. TAB BODY */}
      {activeTab === 'problems' ? (
        <div
          style={{
            flex: 1,
            padding: '16px',
            display: 'flex',
            flexDirection: 'column',
            alignItems: 'center',
            justifyContent: 'center',
            color: '#71717a',
            gap: '8px',
          }}
        >
          <AlertCircle size={32} color="#0284c7" />
          <div style={{ color: '#e4e4e7', fontSize: '13px', fontWeight: 600 }}>
            Chưa kết nối bộ kiểm tra chẩn đoán tĩnh (Diagnostics unverified)
          </div>
          <div style={{ fontSize: '11px', color: '#71717a' }}>
            Chạy lệnh build/test hoặc linter trong Terminal để kiểm chứng lỗi thực tế của workspace.
          </div>
        </div>
      ) : interactive ? (
        <InteractiveTerminal workspace={workspace} />
      ) : (
        /* Real Interactive PowerShell Terminal (Exact match to screenshot) */
        <div
          ref={containerRef}
          onClick={handleTerminalClick}
          style={{
            flex: 1,
            overflowY: 'auto',
            padding: '8px 12px',
            lineHeight: '1.6',
            color: '#e4e4e7',
            cursor: 'text',
          }}
        >
          {/* History lines */}
          {history.map((entry, idx) => (
            <div key={idx} style={{ marginBottom: '6px' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                <span style={{ color: '#64748b', fontSize: '10px' }}>○</span>
                <span style={{ color: '#f1f5f9', fontWeight: 500 }}>
                  PS {displayWs}&gt; {entry.cmd}
                </span>
              </div>
              {entry.output && (
                <pre
                  style={{
                    margin: '3px 0 6px 18px',
                    whiteSpace: 'pre-wrap',
                    fontFamily: 'inherit',
                    fontSize: '12px',
                    color: entry.error ? '#f87171' : '#cbd5e1',
                    lineHeight: '1.5',
                  }}
                >
                  {entry.output}
                </pre>
              )}
            </div>
          ))}

          {/* Currently running indicator */}
          {isRunning && (
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                gap: '8px',
                color: '#38bdf8',
                marginBottom: '4px',
              }}
            >
              <span style={{ color: '#38bdf8' }}>○</span>
              <span style={{ fontStyle: 'italic', fontSize: '11px' }}>
                [PowerShell đang thực thi lệnh...]
              </span>
            </div>
          )}

          {/* Active Prompt Line */}
          <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
            <span style={{ color: '#64748b', fontSize: '10px' }}>○</span>
            <span style={{ color: '#f1f5f9', fontWeight: 500, whiteSpace: 'nowrap' }}>
              PS {displayWs}&gt;
            </span>
            <input
              ref={inputRef}
              type="text"
              autoFocus
              value={inputVal}
              disabled={isRunning}
              onChange={(e) => setInputVal(e.target.value)}
              onKeyDown={handleKeyDown}
              spellCheck={false}
              autoComplete="off"
              style={{
                flex: 1,
                background: 'transparent',
                border: 'none',
                outline: 'none',
                color: '#ffffff',
                fontFamily: 'inherit',
                fontSize: '12px',
                caretColor: '#38bdf8',
                padding: 0,
                margin: 0,
              }}
            />
          </div>
        </div>
      )}
    </div>
  );
};
