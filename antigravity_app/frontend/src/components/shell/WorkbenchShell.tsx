// ============================================================================
// TỆP: frontend/src/components/shell/WorkbenchShell.tsx
// MỤC ĐÍCH: Halyard-faithful 3-column full-height AppFrame shell (Sidebar | Canvas | DetailsDrawer).
//           Hỗ trợ Focus Mode (ẩn hoàn toàn sidebar), resize pointer-capture, auto-collapse 1024px.
//           Adapted from @deepseek-ai/dsh-client-ui-layout (MIT License).
// ============================================================================

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Minus, Square, X } from 'lucide-react';
import { Quit, WindowMinimise, WindowToggleMaximise } from '../../../wailsjs/runtime/runtime';
import './WorkbenchShell.css';

export const SIDEBAR_AUTO_COLLAPSE = 1024;
export const SIDEBAR_RAIL_WIDTH = 56;
export const SIDEBAR_DEFAULT_WIDTH = 264;
export const SIDEBAR_MIN_WIDTH = 224;
export const SIDEBAR_MAX_WIDTH = 420;
export const DETAILS_DEFAULT_WIDTH = 380;
export const DETAILS_MIN_WIDTH = 300;
export const DETAILS_MAX_WIDTH = 560;
export const CENTER_MIN_WIDTH = 540;

function clampWidth(px: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, Math.round(px)));
}

/**
 * Pure 3-column concession solver (ported from Halyard dsh-client-ui-layout).
 * sidebarPref === -1 means Focus Mode (0px hidden sidebar).
 */
export function computeShellColumns(viewport: number, sidebarPref: number, detailsPref: number, detailsMin = DETAILS_MIN_WIDTH) {
  const s =
    sidebarPref < 0
      ? 0
      : sidebarPref === 0
      ? SIDEBAR_RAIL_WIDTH
      : clampWidth(sidebarPref, SIDEBAR_MIN_WIDTH, SIDEBAR_MAX_WIDTH);
  const d0 = detailsPref === 0 ? 0 : clampWidth(detailsPref, detailsMin, DETAILS_MAX_WIDTH);
  if (s + d0 + CENTER_MIN_WIDTH <= viewport) {
    return { sidebar: s, center: viewport - s - d0, details: d0 };
  }
  const d1 = d0 === 0 ? 0 : Math.max(detailsMin, viewport - s - CENTER_MIN_WIDTH);
  if (s + d1 + CENTER_MIN_WIDTH <= viewport) {
    return { sidebar: s, center: CENTER_MIN_WIDTH, details: d1 };
  }
  return { sidebar: s, center: Math.max(0, viewport - s), details: 0 };
}

interface WorkbenchShellProps {
  modeKey: string;
  sidebarCollapsed: boolean;
  focusMode?: boolean;
  onSidebarCollapsedChange: (collapsed: boolean) => void;
  detailsOpen: boolean;
  sidebar: React.ReactNode;
  children: React.ReactNode;
  details?: React.ReactNode;
  overlays?: React.ReactNode;
  wallpaperUrl?: string;
  wallpaperDim?: number;
  glassBlur?: number;
}

export const WorkbenchShell: React.FC<WorkbenchShellProps> = ({
  modeKey,
  sidebarCollapsed,
  focusMode = false,
  onSidebarCollapsedChange,
  detailsOpen,
  sidebar,
  children,
  details,
  overlays,
  wallpaperUrl,
  wallpaperDim = 48,
  glassBlur = 14,
}) => {
  const [viewportWidth, setViewportWidth] = useState<number>(() =>
    typeof window !== 'undefined' ? window.innerWidth : 1440
  );
  const [sidebarWidth, setSidebarWidth] = useState<number>(() => {
    try {
      const saved = Number(localStorage.getItem(`ttg_shell_sidebar_${modeKey}`));
      return saved >= SIDEBAR_MIN_WIDTH && saved <= SIDEBAR_MAX_WIDTH ? saved : SIDEBAR_DEFAULT_WIDTH;
    } catch {
      return SIDEBAR_DEFAULT_WIDTH;
    }
  });
  const chatMode = modeKey === 'vibe' || modeKey === 'assistant';
  const detailsMin = chatMode ? 256 : DETAILS_MIN_WIDTH;
  const detailsMax = chatMode ? 340 : DETAILS_MAX_WIDTH;
  const detailsDefault = chatMode ? 296 : DETAILS_DEFAULT_WIDTH;
  const [detailsWidth, setDetailsWidth] = useState<number>(() => {
    try {
      const saved = Number(localStorage.getItem(`ttg_shell_details_${modeKey}`));
      return saved >= detailsMin ? clampWidth(saved, detailsMin, detailsMax) : detailsDefault;
    } catch {
      return detailsDefault;
    }
  });
  const [draggingSide, setDraggingSide] = useState<'sidebar' | 'details' | null>(null);
  const dragOrigin = useRef({ x: 0, startWidth: 0 });
  const manualExpandBelow = useRef(false);

  // Sync persisted width when mode changes
  useEffect(() => {
    try {
      const s = Number(localStorage.getItem(`ttg_shell_sidebar_${modeKey}`));
      if (s >= SIDEBAR_MIN_WIDTH && s <= SIDEBAR_MAX_WIDTH) setSidebarWidth(s);
      const d = Number(localStorage.getItem(`ttg_shell_details_${modeKey}`));
      setDetailsWidth(d >= detailsMin ? clampWidth(d, detailsMin, detailsMax) : detailsDefault);
    } catch {}
  }, [modeKey, detailsMin, detailsMax, detailsDefault]);

  // Responsive viewport listener + Halyard 1024px auto-collapse
  useEffect(() => {
    const onResize = () => {
      const w = window.innerWidth;
      setViewportWidth(w);
      if (w < SIDEBAR_AUTO_COLLAPSE && !manualExpandBelow.current) {
        onSidebarCollapsedChange(true);
      } else if (w >= SIDEBAR_AUTO_COLLAPSE) {
        manualExpandBelow.current = false;
      }
    };
    window.addEventListener('resize', onResize);
    return () => window.removeEventListener('resize', onResize);
  }, [onSidebarCollapsedChange]);

  const cols = computeShellColumns(
    viewportWidth,
    focusMode ? -1 : sidebarCollapsed ? 0 : sidebarWidth,
    detailsOpen ? clampWidth(detailsWidth, detailsMin, detailsMax) : 0,
    detailsMin
  );

  const startDrag = useCallback(
    (side: 'sidebar' | 'details', e: React.PointerEvent<HTMLDivElement>) => {
      e.preventDefault();
      e.currentTarget.setPointerCapture(e.pointerId);
      setDraggingSide(side);
      dragOrigin.current = {
        x: e.clientX,
        startWidth: side === 'sidebar' ? cols.sidebar : cols.details,
      };
    },
    [cols.sidebar, cols.details]
  );

  const onDragMove = useCallback(
    (side: 'sidebar' | 'details', e: React.PointerEvent<HTMLDivElement>) => {
      if (!e.currentTarget.hasPointerCapture(e.pointerId)) return;
      const dx = e.clientX - dragOrigin.current.x;
      if (side === 'sidebar') {
        const next = clampWidth(dragOrigin.current.startWidth + dx, SIDEBAR_MIN_WIDTH, SIDEBAR_MAX_WIDTH);
        setSidebarWidth(next);
        try { localStorage.setItem(`ttg_shell_sidebar_${modeKey}`, String(next)); } catch {}
      } else {
        const next = clampWidth(dragOrigin.current.startWidth - dx, detailsMin, detailsMax);
        setDetailsWidth(next);
        try { localStorage.setItem(`ttg_shell_details_${modeKey}`, String(next)); } catch {}
      }
    },
    [modeKey, detailsMin, detailsMax]
  );

  const endDrag = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    if (e.currentTarget.hasPointerCapture(e.pointerId)) {
      e.currentTarget.releasePointerCapture(e.pointerId);
    }
    setDraggingSide(null);
  }, []);

  return (
    <div
      className="ttg-shell-frame workbench-shell"
      data-shell="halyard-workbench"
      data-window-controls={'runtime' in window && 'go' in window}
      data-mode={modeKey}
      data-wallpaper={Boolean(wallpaperUrl)}
      data-focus-mode={focusMode ? 'true' : 'false'}
      data-sidebar-collapsed={sidebarCollapsed ? 'true' : 'false'}
      data-details-collapsed={cols.details === 0 ? 'true' : 'false'}
      data-dragging={draggingSide ? 'true' : 'false'}
      style={{
        gridTemplateColumns: `${cols.sidebar}px minmax(0, 1fr) ${cols.details}px`,
        '--ttg-wallpaper': wallpaperUrl ? `url("${wallpaperUrl}")` : 'none',
        '--ttg-wallpaper-dim': `${wallpaperDim}%`,
        '--ttg-glass-blur': `${glassBlur}px`,
      } as React.CSSProperties}
      onPointerMove={event => {
        if (event.pointerType !== 'mouse' || !(event.target instanceof Element)) return;
        const glass = event.target.closest<HTMLElement>('.ttg-liquid-glass');
        if (!glass) return;
        const bounds = glass.getBoundingClientRect();
        if (!bounds.width || !bounds.height) return;
        glass.style.setProperty('--ttg-lens-x', `${(event.clientX - bounds.left) * 100 / bounds.width}%`);
        glass.style.setProperty('--ttg-lens-y', `${(event.clientY - bounds.top) * 100 / bounds.height}%`);
      }}
    >
      {'runtime' in window && 'go' in window && (
        <div className="ttg-window-controls" role="group" aria-label="Điều khiển cửa sổ">
          <button type="button" title="Thu nhỏ" aria-label="Thu nhỏ cửa sổ" onClick={WindowMinimise}><Minus size={14} /></button>
          <button type="button" title="Phóng to hoặc khôi phục" aria-label="Phóng to hoặc khôi phục cửa sổ" onClick={WindowToggleMaximise}><Square size={12} /></button>
          <button type="button" title="Đóng" aria-label="Đóng cửa sổ" onClick={Quit}><X size={14} /></button>
        </div>
      )}
      <aside className="ttg-shell-sidebar-col" aria-label="Thanh điều hướng chính" aria-hidden={focusMode}>
        {sidebar}
      </aside>

      {!sidebarCollapsed && !focusMode && (
        <div
          className="ttg-shell-handle"
          data-side="sidebar"
          data-dragging={draggingSide === 'sidebar' ? 'true' : 'false'}
          style={{ left: `${cols.sidebar}px` }}
          onPointerDown={(e) => startDrag('sidebar', e)}
          onPointerMove={(e) => onDragMove('sidebar', e)}
          onPointerUp={endDrag}
          onPointerCancel={endDrag}
          title="Kéo để thay đổi chiều rộng thanh bên"
        />
      )}

      <main className="ttg-shell-center-col">{children}</main>

      <aside
        className={`ttg-shell-details-col${chatMode && cols.details > 0 ? ' ttg-liquid-glass' : ''}`}
        aria-label="Bảng chi tiết ngữ cảnh"
        aria-hidden={cols.details === 0}
      >
        {details}
      </aside>

      {cols.details > 0 && (
        <div
          className="ttg-shell-handle"
          data-side="details"
          data-dragging={draggingSide === 'details' ? 'true' : 'false'}
          style={{ left: `${viewportWidth - cols.details}px` }}
          onPointerDown={(e) => startDrag('details', e)}
          onPointerMove={(e) => onDragMove('details', e)}
          onPointerUp={endDrag}
          onPointerCancel={endDrag}
          title="Kéo để thay đổi chiều rộng bảng chi tiết"
        />
      )}

      {overlays}
    </div>
  );
};
