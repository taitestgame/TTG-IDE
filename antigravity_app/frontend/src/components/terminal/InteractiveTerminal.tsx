import { useEffect, useRef, useState } from 'react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import '@xterm/xterm/css/xterm.css';

type TerminalOutput = {
  data: string | null;
  dropped: boolean;
  finished: boolean;
  exitCode: number;
  error?: string;
};

type TerminalBridge = {
  OpenUserTerminal(workspace: string, cols: number, rows: number): Promise<string>;
  ReadUserTerminal(id: string): Promise<TerminalOutput>;
  WriteUserTerminal(id: string, data: string): Promise<void>;
  ResizeUserTerminal(id: string, cols: number, rows: number): Promise<void>;
  CloseUserTerminal(id: string): Promise<void>;
};

export function InteractiveTerminal({ workspace }: { workspace: string }) {
  const host = useRef<HTMLDivElement>(null);
  const [error, setError] = useState('');
  useEffect(() => {
    const api = (window as Window & { go?: { main?: { App?: TerminalBridge } } }).go?.main?.App;
    if (!api?.OpenUserTerminal || !host.current) {
      setError('Terminal tương tác cần bản TTG IDE trên Windows.');
      return;
    }
    setError('');
    const term = new Terminal({ cursorBlink: true, scrollback: 2000, fontSize: 13 });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host.current);
    fit.fit();
    // Shell output may change the title or display escape sequences. Ignore clipboard writes.
    const clipboard = term.parser.registerOscHandler(52, () => true);
    let disposed = false;
    let finished = false;
    let id = '';
    let timer: ReturnType<typeof setTimeout> | undefined;
    let resizing = false;
    let sentSize = '';

    const resize = async () => {
      fit.fit();
      if (!id || finished || resizing || disposed) return;
      resizing = true;
      try {
        while (!disposed && !finished) {
          const cols = Math.min(term.cols, 500);
          const rows = Math.min(term.rows, 300);
          const size = cols + 'x' + rows;
          if (cols < 2 || rows < 2 || size === sentSize) break;
          await api.ResizeUserTerminal(id, cols, rows);
          sentSize = size;
        }
      } catch (err) {
        if (!disposed && !finished) setError(String(err));
      } finally {
        resizing = false;
      }
    };
    const observer = new ResizeObserver(() => { void resize(); });
    observer.observe(host.current);

    let writes = Promise.resolve();
    let pendingInputs = 0;
    const input = term.onData((data) => {
      if (!id || disposed || finished) return;
      if (pendingInputs >= 32) {
        setError('Hàng đợi nhập liệu đầy. Hãy gửi lại phần chưa được nhận.');
        return;
      }
      pendingInputs++;
      writes = writes.then(async () => {
        if (!disposed && !finished) await api.WriteUserTerminal(id, data);
      }).catch((err) => {
        if (!disposed) setError(String(err));
      }).finally(() => { pendingInputs--; });
    });

    const poll = async () => {
      try {
        const { data, dropped, finished: ended, exitCode, error: reason } = await api.ReadUserTerminal(id);
        if (disposed) return;
        if (dropped) {
          term.reset();
          term.writeln('[Một phần đầu ra đã vượt bộ đệm terminal.]');
        }
        if (data) term.write(Uint8Array.from(atob(data), (char) => char.charCodeAt(0)));
        if (ended) {
          finished = true;
          term.writeln('\r\n[PowerShell đã thoát, mã ' + exitCode + '.]');
          if (reason) setError(reason);
          await api.CloseUserTerminal(id);
          return;
        }
        timer = setTimeout(() => { void poll(); }, 65);
      } catch (err) {
        finished = true;
        if (!disposed) setError(String(err));
      }
    };
    const initialCols = Math.max(2, Math.min(term.cols, 500));
    const initialRows = Math.max(2, Math.min(term.rows, 300));
    const openTimer = setTimeout(() => {
      void api.OpenUserTerminal(workspace, initialCols, initialRows).then(async (opened) => {
        id = opened;
        if (disposed) {
          await api.CloseUserTerminal(id);
          return;
        }
        sentSize = initialCols + 'x' + initialRows;
        void resize();
        term.focus();
        void poll();
      }).catch((err) => {
        if (!disposed) setError(String(err));
      });
    }, 0);
    return () => {
      disposed = true;
      clearTimeout(openTimer);
      clearTimeout(timer);
      observer.disconnect();
      input.dispose();
      clipboard.dispose();
      term.dispose();
      if (id) void api.CloseUserTerminal(id).catch(() => {});
    };
  }, [workspace]);
  return <div style={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
    {error && <div role="alert" className="dialog-notice is-error">{error}</div>}
    <div ref={host} aria-label="PowerShell tương tác" style={{ flex: 1, minHeight: 0, overflow: 'hidden' }} />
  </div>;
}
