// ============================================================================
// TỆP: frontend/src/components/common/AnchoredPopover.tsx
// MỤC ĐÍCH: Thành phần Popover định vị theo phần tử neo (anchor) hỗ trợ tự căn lề thông minh, đóng khi click ra ngoài.
// LIÊN KẾT: Dùng cho toàn bộ menu thả xuống (ModelSelector, SlashCommandsMenu, ReasonEffortSelector).
// ============================================================================

import React, { useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';

// [popoverPosition] Tác dụng: Component/Hàm giao diện xử lý popover position | Liên kết: frontend/src/components/common/AnchoredPopover.tsx.
export function popoverPosition(anchor: { top: number; bottom: number; left: number }, viewportWidth: number, viewportHeight: number, width: number, direction: 'up' | 'down') {
  const above = Math.max(0, anchor.top - 16), below = Math.max(0, viewportHeight - anchor.bottom - 16);
  const up = direction === 'up' ? above >= 180 || above >= below : below < 180 && above > below;
  const fittedWidth = Math.min(width, Math.max(1, viewportWidth - 16));
  return { left: Math.max(8, Math.min(anchor.left, viewportWidth - fittedWidth - 8)), width: fittedWidth, maxHeight: Math.max(1, up ? above : below), ...(up ? { bottom: viewportHeight - anchor.top + 8 } : { top: anchor.bottom + 8 }) };
}

// [AnchoredPopover] Tác dụng: Component/Hàm giao diện xử lý anchored popover | Liên kết: frontend/src/components/common/AnchoredPopover.tsx.
export default function AnchoredPopover({ anchorRef, direction = 'up', width, onClose, children, style }: {
  anchorRef: React.RefObject<HTMLElement>; direction?: 'up' | 'down'; width: number; onClose: () => void; children: React.ReactNode; style?: React.CSSProperties;
}) {
  const menu = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState<React.CSSProperties>();
  useLayoutEffect(() => {
    const update = () => { const anchor = anchorRef.current; if (anchor) setPosition(popoverPosition(anchor.getBoundingClientRect(), window.innerWidth, window.innerHeight, width, direction)); };
    const outside = (event: MouseEvent) => { if (!anchorRef.current?.contains(event.target as Node) && !menu.current?.contains(event.target as Node)) onClose(); };
    const escape = (event: KeyboardEvent) => { if (event.key === 'Escape') { event.stopPropagation(); onClose(); anchorRef.current?.querySelector('button')?.focus(); } };
    update();
    window.addEventListener('resize', update); window.addEventListener('scroll', update, true);
    document.addEventListener('mousedown', outside); document.addEventListener('keydown', escape, true);
    return () => { window.removeEventListener('resize', update); window.removeEventListener('scroll', update, true); document.removeEventListener('mousedown', outside); document.removeEventListener('keydown', escape, true); };
  }, [anchorRef, direction, width, onClose]);
  return createPortal(<div ref={menu} data-ttg-popover style={{ ...style, ...position, position: 'fixed', zIndex: 10000, overflowY: 'auto', boxSizing: 'border-box', visibility: position ? 'visible' : 'hidden' }}>{children}</div>, document.body);
}
