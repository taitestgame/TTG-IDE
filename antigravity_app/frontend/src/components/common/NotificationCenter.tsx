import { useCallback, useEffect, useId, useRef, useState } from 'react';
import { Bell, CheckCheck, Info, RefreshCw } from 'lucide-react';
import AnchoredPopover from './AnchoredPopover';
import './NotificationCenter.css';

export interface NotificationEntry {
  id: number;
  title: string;
  message: string;
  time: Date;
  kind: 'info' | 'model';
  unread: boolean;
}

const timeFormat = new Intl.DateTimeFormat('vi-VN', { hour: '2-digit', minute: '2-digit' });

export function NotificationCenter({ entries, onMarkRead }: {
  entries: NotificationEntry[];
  onMarkRead: () => void;
}) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLDivElement>(null);
  const panel = useRef<HTMLElement>(null);
  const panelId = useId();
  const close = useCallback(() => setOpen(false), []);
  const unread = entries.filter(entry => entry.unread).length;

  useEffect(() => {
    if (!open) return;
    const frame = requestAnimationFrame(() => panel.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, [open]);

  return (
    <div className="ttg-notifications-anchor" ref={anchor}>
      <button
        type="button"
        className={`ttg-sidebar-icon-btn ttg-notifications-toggle${open ? ' is-pinned' : ''}`}
        aria-label={unread ? `Thông báo, ${unread} chưa đọc` : 'Thông báo'}
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        title="Thông báo"
        onClick={() => setOpen(!open)}
      >
        <Bell size={16} strokeWidth={1.75} />
        {unread > 0 && <span className="ttg-notifications-badge" aria-hidden="true">{unread > 99 ? '99+' : unread}</span>}
      </button>
      {open && (
        <AnchoredPopover anchorRef={anchor} direction="down" width={360} onClose={close} style={{ borderRadius: 12 }}>
          <section id={panelId} ref={panel} tabIndex={-1} className="ttg-notifications-panel" aria-label="Thông báo">
            <header className="ttg-notifications-heading">
              <h2>Thông báo</h2>
              {entries.length > 0 && (
                <button type="button" className="ttg-notifications-read" onClick={onMarkRead} disabled={!unread}>
                  <CheckCheck size={14} />
                  Đánh dấu đã đọc
                </button>
              )}
            </header>
            {entries.length === 0 ? (
              <p className="ttg-notifications-empty"><Bell size={18} aria-hidden="true" />Chưa có thông báo</p>
            ) : (
              <ul className="ttg-notifications-list">
                {entries.map(entry => (
                  <li key={entry.id} className={entry.unread ? 'is-unread' : undefined}>
                    <span className="ttg-notifications-entry-icon" aria-hidden="true">
                      {entry.kind === 'model' ? <RefreshCw size={15} /> : <Info size={15} />}
                    </span>
                    <div className="ttg-notifications-copy">
                      <div className="ttg-notifications-entry-heading">
                        <strong>{entry.title}</strong>
                        <time dateTime={entry.time.toISOString()}>{timeFormat.format(entry.time)}</time>
                      </div>
                      <p>{entry.message}</p>
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </AnchoredPopover>
      )}
    </div>
  );
}
