import { useCallback, useEffect, useId, useRef, useState } from 'react';
import { Bell, CheckCheck, Info, RefreshCw, Trash2, X } from 'lucide-react';
import AnchoredPopover from './AnchoredPopover';
import type { NotificationEntry } from '../../services/notifications';
import './NotificationCenter.css';

const timeFormat = new Intl.DateTimeFormat('vi-VN', { hour: '2-digit', minute: '2-digit' });

export function NotificationCenter({ entries, onMarkRead, onClear, onDismiss }: {
  entries: NotificationEntry[];
  onMarkRead: () => void;
  onClear: () => void;
  onDismiss: (id: number) => void;
}) {
  const [open, setOpen] = useState(false);
  const anchor = useRef<HTMLDivElement>(null);
  const keyboardOpen = useRef(false);
  const panel = useRef<HTMLElement>(null);
  const panelId = useId();
  const close = useCallback(() => setOpen(false), []);
  const unread = entries.filter(entry => entry.unread).length;

  useEffect(() => {
    if (!open || !keyboardOpen.current) return;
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
        onClick={event => {
          keyboardOpen.current = event.detail === 0;
          setOpen(value => !value);
        }}
      >
        <Bell size={16} strokeWidth={1.75} />
        {unread > 0 && <span className="ttg-notifications-badge" aria-hidden="true">{unread > 99 ? '99+' : unread}</span>}
      </button>
      {open && (
        <AnchoredPopover anchorRef={anchor} direction="down" align="end" width={342} onClose={close} className="ttg-notifications-flyout">
          <section id={panelId} ref={panel} tabIndex={-1} className="ttg-notifications-panel" aria-label="Thông báo">
            <header className="ttg-notifications-heading">
              <div>
                <h2>Thông báo</h2>
                {unread > 0 && <p>{unread} chưa đọc</p>}
              </div>
              <div className="ttg-notifications-actions">
                {unread > 0 && (
                  <button type="button" className="ttg-notifications-read" onClick={onMarkRead}>
                    <CheckCheck size={14} aria-hidden="true" /> Đọc hết
                  </button>
                )}
                {entries.length > 0 && (
                  <button type="button" className="ttg-notifications-read" onClick={() => {
                    onClear();
                    panel.current?.focus();
                  }}>
                    <Trash2 size={14} aria-hidden="true" /> Xóa hết
                  </button>
                )}
                <button type="button" className="ttg-icon-action" aria-label="Đóng thông báo" onClick={() => {
                  close();
                  if (keyboardOpen.current) anchor.current?.querySelector('button')?.focus();
                }}><X size={15} aria-hidden="true" /></button>
              </div>
            </header>
            {entries.length === 0 ? (
              <p className="ttg-notifications-empty"><Bell size={18} aria-hidden="true" />Chưa có thông báo</p>
            ) : (
              <ul className="ttg-notifications-list">
                {entries.map(entry => (
                  <li key={entry.id} className={entry.unread ? 'is-unread' : undefined}>
                    <span className="ttg-notifications-entry-icon" aria-hidden="true">
                      {entry.rotation ? <RefreshCw size={15} /> : <Info size={15} />}
                    </span>
                    <div className="ttg-notifications-copy">
                      <div className="ttg-notifications-entry-heading">
                        <strong>{entry.rotation && entry.rotation.count > 1 ? `Đã thử đổi mô hình · ${entry.rotation.count} lần` : entry.title}</strong>
                        <time dateTime={entry.time.toISOString()}>{timeFormat.format(entry.time)}</time>
                      </div>
                      {entry.rotation ? (
                        <p className="ttg-notifications-route" title={[entry.rotation.from, entry.rotation.to].filter(Boolean).join(' → ')}>
                          {entry.rotation.from && <><span>{entry.rotation.from}</span><span aria-label="sang">→</span></>}
                          <span>{entry.rotation.to}</span>
                        </p>
                      ) : <p>{entry.message}</p>}
                    </div>
                    <button type="button" className="ttg-icon-action ttg-notifications-dismiss" title="Xóa mục" aria-label={`Xóa thông báo: ${entry.title}`} onClick={() => onDismiss(entry.id)}><X size={13} aria-hidden="true" /></button>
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
