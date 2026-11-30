// ============================================================================
// TỆP: frontend/src/components/common/useModalFocus.ts
// MỤC ĐÍCH: Hook tiện ích quản lý tiêu điểm bàn phím (focus trap) khi mở các hộp thoại modal.
// LIÊN KẾT: Đảm bảo trải nghiệm bàn phím mượt mà và đóng hộp thoại chuẩn khi nhấn Esc.
// ============================================================================

import { useEffect, useRef } from 'react';

// [useModalFocus] Tác dụng: Component/Hàm giao diện xử lý use hộp thoại (Modal) focus | Liên kết: frontend/src/components/common/useModalFocus.ts.
export function useModalFocus(open: boolean, onClose: () => void) {
  const ref = useRef<HTMLDivElement>(null);
  const close = useRef(onClose);
  close.current = onClose;
  useEffect(() => {
    const root = ref.current;
    if (!open || !root) return;
    const previous = document.activeElement as HTMLElement | null;
    const controls = () => Array.from(root.querySelectorAll<HTMLElement>('button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), a[href], [tabindex="0"]')).filter((element) => element.getClientRects().length > 0);
    (root.querySelector<HTMLElement>('[aria-current="page"]') || controls()[0])?.focus();
    const handleKey = (event: KeyboardEvent) => {
      const dialogs = document.querySelectorAll('[aria-modal="true"]');
      if (dialogs[dialogs.length - 1] !== root) return;
      if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close.current(); }
      if (event.key === 'Tab') {
        const elements = controls();
        const first = elements[0];
        const last = elements[elements.length - 1];
        if (event.shiftKey && (document.activeElement === first || !root.contains(document.activeElement))) { event.preventDefault(); last?.focus(); }
        else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus(); }
      }
    };
    document.addEventListener('keydown', handleKey, true);
    return () => { document.removeEventListener('keydown', handleKey, true); if (previous?.isConnected) previous.focus(); };
  }, [open]);
  return ref;
}
