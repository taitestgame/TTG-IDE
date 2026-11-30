// ============================================================================
// TỆP: frontend/src/services/themes.ts
// MỤC ĐÍCH: Danh sách chủ đề giao diện chuẩn hóa theo TTG Unified Design System (Halyard).
// LIÊN KẾT: Được App.tsx và SettingsModal.tsx sử dụng.
// ============================================================================

export type ThemeAppearance = 'dark' | 'light' | 'system';

export interface ThemePreset {
  id: string;
  name: string;
  tag: string;
  mode: ThemeAppearance;
  bg: string;
  surface: string;
  border: string;
  accent: string;
  desc: string;
}

export const THEME_PRESETS: ThemePreset[] = [
  {
    id: 'halyard-dark',
    name: 'Halyard Dark',
    tag: 'Mặc định',
    mode: 'dark',
    bg: '#151517',
    surface: '#1b1b1c',
    border: 'rgba(255, 255, 255, 0.11)',
    accent: '#679efe',
    desc: 'Chuẩn Halyard Dark: trung tính xanh lam sâu, viền mảnh tinh gọn, tương phản cao',
  },
  {
    id: 'halyard-light',
    name: 'Halyard Light',
    tag: 'Sáng chuẩn',
    mode: 'light',
    bg: '#ffffff',
    surface: '#f9fafb',
    border: 'rgba(0, 0, 0, 0.10)',
    accent: '#4176e6',
    desc: 'Chuẩn Halyard Light: nền trắng tinh khiết, sidebar xám nhạt, chữ đen sắc nét',
  },
  {
    id: 'halyard-system',
    name: 'Halyard System',
    tag: 'Theo hệ thống',
    mode: 'system',
    bg: '#151517',
    surface: '#1b1b1c',
    border: 'rgba(255, 255, 255, 0.11)',
    accent: '#679efe',
    desc: 'Tự động đồng bộ Light / Dark theo cài đặt hệ điều hành (prefers-color-scheme)',
  },
  {
    id: 'obsidian',
    name: 'Obsidian Neutral',
    tag: 'Tối sâu',
    mode: 'dark',
    bg: '#111214',
    surface: '#18191c',
    border: 'rgba(255, 255, 255, 0.10)',
    accent: '#5686fe',
    desc: 'Tông than đậm tập trung tối đa cho phiên lập trình dài',
  },
  {
    id: 'emerald',
    name: 'Emerald Studio',
    tag: 'Dịu mắt',
    mode: 'dark',
    bg: '#121715',
    surface: '#181f1c',
    border: 'rgba(255, 255, 255, 0.10)',
    accent: '#4ed17e',
    desc: 'Xanh ngọc dịu mắt kết hợp cấu trúc bề mặt phẳng chuẩn Halyard',
  },
  {
    id: 'amber',
    name: 'Warm Paper Dark',
    tag: 'Ấm áp',
    mode: 'dark',
    bg: '#171513',
    surface: '#1f1c19',
    border: 'rgba(255, 255, 255, 0.10)',
    accent: '#f7ad31',
    desc: 'Tông ấm trầm giảm mỏi mắt vào ban đêm',
  },
  {
    id: 'carbon',
    name: 'Pure Carbon',
    tag: 'Tối giản',
    mode: 'dark',
    bg: '#141415',
    surface: '#1b1b1d',
    border: 'rgba(255, 255, 255, 0.10)',
    accent: '#cfd3d6',
    desc: 'Đơn sắc tối giản tuyệt đối không phân tâm',
  },
];

export function resolveEffectiveAppearance(mode: ThemeAppearance): 'dark' | 'light' {
  if (mode === 'light') return 'light';
  if (mode === 'dark') return 'dark';
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  }
  return 'dark';
}
