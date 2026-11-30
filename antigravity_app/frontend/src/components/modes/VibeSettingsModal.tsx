// ============================================================================
// TỆP: frontend/src/components/modes/VibeSettingsModal.tsx
// MỤC ĐÍCH: Hộp thoại cài đặt chế độ Vibe; định nghĩa VibeSettingsConfig, giá trị mặc định và lưu/đọc cấu hình lưu trữ.
// LIÊN KẾT: Được VibeMode.tsx dùng; xuất DEFAULT_VIBE_CONFIG, getStoredVibeConfig, saveVibeConfig; gọi WailsService.
// ============================================================================

import React, { useState, useEffect } from 'react';
import { WailsService } from '../../services/wailsBridge';

// [VibeSettingsConfig] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho vibe bộ cài đặt cấu hình hệ thống | Liên kết: frontend/src/components/modes/VibeSettingsModal.tsx.
export interface VibeSettingsConfig {
  // 1. Bo cuc & Khung lam viec
  sidebarWidth: number; // 220, 260, 300, 340
  autoCollapseSidebar: boolean;
  showProjectsList: boolean;
  recentSessionsCount: number; // 5, 10, 20, 50
  showVibeToolbar: boolean;
  toolbarPosition: 'pinned' | 'floating';

  // 2. Trai nghiem Hoi thoai & Hien thi chu
  chatDensity: 'compact' | 'normal' | 'spacious';
  chatFontSize: number; // 13, 14, 15, 16
  chatLineHeight: 'tight' | 'normal' | 'relaxed';
  messageBubbleStyle: 'card' | 'flat' | 'bordered';
  smoothAutoScroll: boolean;

  // 3. Khoi suy luan Reasoning / Thinking
  thinkingDisplay: 'collapsed' | 'always-expand' | 'hidden';
  showThinkingDuration: boolean;
  defaultReasoningEffort: 'default' | 'none' | 'minimal' | 'low' | 'medium' | 'high' | 'xhigh' | 'max' | 'ultra';

  // 4. Cong cu & Trajectory
  trajectoryDetail: 'summary' | 'full' | 'minimal';
  autoCollapseFinishedTools: boolean;
  showToolDurationBadge: boolean;
  showToolArgumentsDetail: boolean;

  // 5. Trinh xem Ma nguon & Diff
  diffViewMode: 'unified' | 'split';
  codeBlockWordWrap: boolean;
  codeBlockLineNumbers: boolean;
  oneClickCodeCopy: boolean;

  // 6. Co che Nhap lieu & Phim tat
  sendKeyBinding: 'enter' | 'ctrl-enter';
  autoFocusInput: boolean;
  enableSlashCommands: boolean;
  enableAtMentionFiles: boolean;
  soundOnCompletion: boolean;
  soundOnApprovalRequired: boolean;
}

export const DEFAULT_VIBE_CONFIG: VibeSettingsConfig = {
  sidebarWidth: 260,
  autoCollapseSidebar: true,
  showProjectsList: true,
  recentSessionsCount: 10,
  showVibeToolbar: true,
  toolbarPosition: 'pinned',

  chatDensity: 'normal',
  chatFontSize: 14,
  chatLineHeight: 'normal',
  messageBubbleStyle: 'card',
  smoothAutoScroll: true,

  thinkingDisplay: 'collapsed',
  showThinkingDuration: true,
  defaultReasoningEffort: 'default',

  trajectoryDetail: 'summary',
  autoCollapseFinishedTools: true,
  showToolDurationBadge: true,
  showToolArgumentsDetail: false,

  diffViewMode: 'unified',
  codeBlockWordWrap: true,
  codeBlockLineNumbers: true,
  oneClickCodeCopy: true,

  sendKeyBinding: 'enter',
  autoFocusInput: true,
  enableSlashCommands: true,
  enableAtMentionFiles: true,
  soundOnCompletion: false,
  soundOnApprovalRequired: true,
};

// [getStoredVibeConfig] Tác dụng: Component/Hàm giao diện xử lý get stored vibe cấu hình hệ thống | Liên kết: frontend/src/components/modes/VibeSettingsModal.tsx.
export function getStoredVibeConfig(): VibeSettingsConfig {
  try {
    const raw = localStorage.getItem('ttgide_vibe_config');
    if (!raw) return DEFAULT_VIBE_CONFIG;
    return { ...DEFAULT_VIBE_CONFIG, ...JSON.parse(raw) };
  } catch {
    return DEFAULT_VIBE_CONFIG;
  }
}

// [saveVibeConfig] Tác dụng: Component/Hàm giao diện xử lý save vibe cấu hình hệ thống | Liên kết: frontend/src/components/modes/VibeSettingsModal.tsx.
export function saveVibeConfig(cfg: VibeSettingsConfig): void {
  try {
    localStorage.setItem('ttgide_vibe_config', JSON.stringify(cfg));
    // Dong bo cho cac flag doc lap cu de dam bao tuong thich nguoc
    localStorage.setItem('ttgide_show_vibe_toolbar', String(cfg.showVibeToolbar));
    window.dispatchEvent(new CustomEvent('ttgide_vibe_config_updated', { detail: cfg }));
    window.dispatchEvent(new Event('ttgide_toggle_toolbar'));
  } catch (err) {
    console.error('Loi luu Vibe config:', err);
  }
}

// [VibeSettingsModalProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho vibe bộ cài đặt hộp thoại (Modal) props | Liên kết: frontend/src/components/modes/VibeSettingsModal.tsx.
interface VibeSettingsModalProps {
  isOpen: boolean;
  onClose: () => void;
}

type VibeTab = 'layout' | 'chat' | 'thinking' | 'tools' | 'code' | 'shortcuts';

// Modern iOS-style Toggle Switch Component
const ToggleSwitch: React.FC<{
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
}> = ({ checked, onChange, disabled }) => (
  <button
    type="button"
    role="switch"
    aria-checked={checked}
    disabled={disabled}
    onClick={() => !disabled && onChange(!checked)}
    style={{
      width: '40px',
      height: '22px',
      borderRadius: '9999px',
      background: checked ? '#0284c7' : 'rgba(255, 255, 255, 0.16)',
      border: `1px solid ${checked ? '#38bdf8' : 'rgba(255, 255, 255, 0.22)'}`,
      position: 'relative',
      cursor: disabled ? 'not-allowed' : 'pointer',
      transition: 'all 0.22s cubic-bezier(0.4, 0, 0.2, 1)',
      padding: 0,
      outline: 'none',
      flexShrink: 0,
      display: 'inline-flex',
      alignItems: 'center',
      opacity: disabled ? 0.5 : 1,
    }}
  >
    <div
      style={{
        width: '16px',
        height: '16px',
        borderRadius: '50%',
        background: '#ffffff',
        position: 'absolute',
        top: '2px',
        left: checked ? '20px' : '3px',
        transition: 'all 0.22s cubic-bezier(0.4, 0, 0.2, 1)',
        boxShadow: '0 1px 3px rgba(0, 0, 0, 0.45)',
      }}
    />
  </button>
);

// [VibeSettingsModal] Tác dụng: Component/Hàm giao diện xử lý vibe bộ cài đặt hộp thoại (Modal) | Liên kết: frontend/src/components/modes/VibeSettingsModal.tsx.
export const VibeSettingsModal: React.FC<VibeSettingsModalProps> = ({ isOpen, onClose }) => {
  const [activeTab, setActiveTab] = useState<VibeTab>('layout');
  const [cfg, setCfg] = useState<VibeSettingsConfig>(getStoredVibeConfig);
  const [savedNotice, setSavedNotice] = useState<string | null>(null);

  useEffect(() => {
    if (isOpen) {
      setCfg(getStoredVibeConfig());
      setSavedNotice(null);
    }
  }, [isOpen]);

  if (!isOpen) return null;

  const update = <K extends keyof VibeSettingsConfig>(key: K, val: VibeSettingsConfig[K]) => {
    setCfg((prev) => ({ ...prev, [key]: val }));
  };

  const handleSave = () => {
    saveVibeConfig(cfg);
    setSavedNotice('Đã lưu và áp dụng thiết lập giao diện Vibe!');
    setTimeout(() => {
      setSavedNotice(null);
      onClose();
    }, 600);
  };

  const handleReset = () => {
    setCfg(DEFAULT_VIBE_CONFIG);
    saveVibeConfig(DEFAULT_VIBE_CONFIG);
    setSavedNotice('Đã khôi phục toàn bộ thiết lập về mặc định.');
    setTimeout(() => setSavedNotice(null), 2000);
  };

  return (
    <div
      style={{
        position: 'fixed',
        top: 0,
        left: 0,
        right: 0,
        bottom: 0,
        backgroundColor: 'rgba(0, 0, 0, 0.75)',
        backdropFilter: 'blur(4px)',
        zIndex: 9999,
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        padding: '20px',
      }}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        style={{
          width: '840px',
          maxWidth: '96vw',
          height: '620px',
          maxHeight: '90vh',
          backgroundColor: '#121215',
          border: '1px solid #27272a',
          borderRadius: '10px',
          display: 'flex',
          flexDirection: 'column',
          overflow: 'hidden',
          boxShadow: '0 20px 50px rgba(0,0,0,0.6)',
          color: '#f4f4f5',
          fontFamily: 'ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif',
        }}
      >
        {/* HEADER (THIET KE TYPOGRAPHY THUAN TUNG, KO DUNG ICON) */}
        <div
          style={{
            padding: '16px 20px',
            borderBottom: '1px solid #27272a',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            backgroundColor: '#18181c',
          }}
        >
          <div>
            <div style={{ fontSize: '14px', fontWeight: 700, letterSpacing: '0.05em', color: '#f4f4f5' }}>
              [ THIẾT LẬP GIAO DIỆN VIBE WORKSPACE ]
            </div>
            <div style={{ fontSize: '11.5px', color: '#71717a', marginTop: '2px' }}>
              Tùy chỉnh bố cục, mật độ hiển thị, luồng suy luận và phím tắt — hoàn toàn độc lập với phiên chat
            </div>
          </div>
          <button
            onClick={onClose}
            style={{
              padding: '6px 14px',
              backgroundColor: '#27272a',
              border: '1px solid #3f3f46',
              borderRadius: '6px',
              color: '#f4f4f5',
              fontSize: '11px',
              fontWeight: 600,
              cursor: 'pointer',
              letterSpacing: '0.03em',
            }}
          >
            [ ĐÓNG ]
          </button>
        </div>

        {/* BODY: TABS + CONTENT */}
        <div style={{ display: 'flex', flex: 1, overflow: 'hidden' }}>
          {/* LEFT TAB LIST (TEXT ONLY, KHONG DUNG ICON) */}
          <div
            style={{
              width: '180px',
              borderRight: '1px solid #27272a',
              backgroundColor: '#151518',
              padding: '12px 8px',
              display: 'flex',
              flexDirection: 'column',
              gap: '4px',
            }}
          >
            {[
              { id: 'layout', label: 'BỐ CỤC' },
              { id: 'chat', label: 'HIỂN THỊ CHAT' },
              { id: 'thinking', label: 'SUY LUẬN' },
              { id: 'tools', label: 'CÔNG CỤ' },
              { id: 'code', label: 'MÃ NGUỒN & DIFF' },
              { id: 'shortcuts', label: 'PHÍM TẮT & HÀNH VI' },
            ].map((tab) => {
              const isActive = activeTab === tab.id;
              return (
                <button
                  key={tab.id}
                  onClick={() => setActiveTab(tab.id as VibeTab)}
                  style={{
                    textAlign: 'left',
                    padding: '9px 12px',
                    borderRadius: '6px',
                    fontSize: '11px',
                    fontWeight: isActive ? 700 : 500,
                    letterSpacing: '0.04em',
                    backgroundColor: isActive ? 'rgba(56, 189, 248, 0.12)' : 'transparent',
                    color: isActive ? '#38bdf8' : '#a1a1aa',
                    border: isActive ? '1px solid rgba(56, 189, 248, 0.3)' : '1px solid transparent',
                    cursor: 'pointer',
                    transition: 'all 0.15s ease',
                  }}
                >
                  {tab.label}
                </button>
              );
            })}
          </div>

          {/* RIGHT SETTINGS PANEL */}
          <div style={{ flex: 1, padding: '24px', overflowY: 'auto', backgroundColor: '#121215' }}>
            {savedNotice && (
              <div
                style={{
                  padding: '10px 14px',
                  backgroundColor: 'rgba(34, 197, 94, 0.12)',
                  border: '1px solid rgba(34, 197, 94, 0.3)',
                  borderRadius: '6px',
                  color: '#4ade80',
                  fontSize: '12px',
                  fontWeight: 600,
                  marginBottom: '16px',
                }}
              >
                {savedNotice}
              </div>
            )}

            {/* TAB 1: BO CUC */}
            {activeTab === 'layout' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>
                <div style={{ borderBottom: '1px solid #27272a', paddingBottom: '8px' }}>
                  <div style={{ fontSize: '13px', fontWeight: 700, color: '#f4f4f5' }}>BỐ CỤC KHUNG LÀM VIỆC</div>
                  <div style={{ fontSize: '11.5px', color: '#71717a' }}>Kích thước thanh bên và thanh tác vụ theo dõi</div>
                </div>

                {/* Sidebar Width */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Độ rộng Sidebar điều hướng</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Độ rộng mặc định của cột danh sách phiên và dự án</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[220, 260, 300, 340].map((w) => (
                      <button
                        key={w}
                        onClick={() => update('sidebarWidth', w)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.sidebarWidth === w ? '#38bdf8' : '#27272a',
                          color: cfg.sidebarWidth === w ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {w}px
                      </button>
                    ))}
                  </div>
                </div>

                {/* Auto collapse sidebar on small screen */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Tự động thu gọn Sidebar khi màn hình nhỏ</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Ẩn thanh bên khi độ rộng cửa sổ hẹp để mở rộng không gian đọc</div>
                  </div>
                  <ToggleSwitch checked={cfg.autoCollapseSidebar} onChange={(val) => update('autoCollapseSidebar', val)} />
                </div>

                {/* Show Projects List */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Hiển thị danh mục Dự án trong Sidebar</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Liệt kê các thư mục dự án và tệp tin liên quan</div>
                  </div>
                  <ToggleSwitch checked={cfg.showProjectsList} onChange={(val) => update('showProjectsList', val)} />
                </div>

                {/* Recent sessions count */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Số lượng phiên gần đây hiển thị</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Giới hạn số phiên hiển thị trực tiếp để thanh bên gọn gàng</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[5, 10, 20, 50].map((cnt) => (
                      <button
                        key={cnt}
                        onClick={() => update('recentSessionsCount', cnt)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.recentSessionsCount === cnt ? '#38bdf8' : '#27272a',
                          color: cfg.recentSessionsCount === cnt ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {cnt}
                      </button>
                    ))}
                  </div>
                </div>

                {/* Show Vibe Toolbar */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Thanh công cụ tác vụ (Plan, CMD, Code, Browser)</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Thanh theo dõi tiến độ kế hoạch và công cụ chạy trên khung chat</div>
                  </div>
                  <ToggleSwitch checked={cfg.showVibeToolbar} onChange={(val) => update('showVibeToolbar', val)} />
                </div>
              </div>
            )}

            {/* TAB 2: HIEN THI CHAT */}
            {activeTab === 'chat' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>
                <div style={{ borderBottom: '1px solid #27272a', paddingBottom: '8px' }}>
                  <div style={{ fontSize: '13px', fontWeight: 700, color: '#f4f4f5' }}>MẬT ĐỘ & HIỂN THỊ CHAT</div>
                  <div style={{ fontSize: '11.5px', color: '#71717a' }}>Cỡ chữ, khoảng cách tin nhắn và kiểu khung nội dung</div>
                </div>

                {/* Chat Density */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Mật độ hiển thị tin nhắn</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Khoảng cách dọc giữa các tin nhắn trong luồng hội thoại</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[
                      { id: 'compact', label: 'Gọn gàng' },
                      { id: 'normal', label: 'Tiêu chuẩn' },
                      { id: 'spacious', label: 'Rộng rãi' },
                    ].map((item) => (
                      <button
                        key={item.id}
                        onClick={() => update('chatDensity', item.id as any)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.chatDensity === item.id ? '#38bdf8' : '#27272a',
                          color: cfg.chatDensity === item.id ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </div>

                {/* Chat Font Size */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Cỡ chữ nội dung chat</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Áp dụng trực tiếp vào văn bản hội thoại và Markdown</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[13, 14, 15, 16].map((sz) => (
                      <button
                        key={sz}
                        onClick={() => update('chatFontSize', sz)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.chatFontSize === sz ? '#38bdf8' : '#27272a',
                          color: cfg.chatFontSize === sz ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {sz}px
                      </button>
                    ))}
                  </div>
                </div>

                {/* Chat Line Height */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Chiều cao dòng (Line Height)</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Độ giãn dòng cho văn bản đoạn văn và câu trả lời dài</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[
                      { id: 'tight', label: '1.4 Chặt' },
                      { id: 'normal', label: '1.6 Chuẩn' },
                      { id: 'relaxed', label: '1.8 Thoáng' },
                    ].map((item) => (
                      <button
                        key={item.id}
                        onClick={() => update('chatLineHeight', item.id as any)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.chatLineHeight === item.id ? '#38bdf8' : '#27272a',
                          color: cfg.chatLineHeight === item.id ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </div>

                {/* Smooth Auto Scroll */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Tự động bám cuộn mượt mà khi đang Stream</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Luôn hiển thị từ mới nhất mà không gây giật màn hình</div>
                  </div>
                  <ToggleSwitch checked={cfg.smoothAutoScroll} onChange={(val) => update('smoothAutoScroll', val)} />
                </div>
              </div>
            )}

            {/* TAB 3: SUY LUAN (REASONING & THINKING) */}
            {activeTab === 'thinking' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>
                <div style={{ borderBottom: '1px solid #27272a', paddingBottom: '8px' }}>
                  <div style={{ fontSize: '13px', fontWeight: 700, color: '#f4f4f5' }}>SUY LUẬN & REASONING BLOCKS</div>
                  <div style={{ fontSize: '11.5px', color: '#71717a' }}>Khối suy nghĩ DeepSeek R1 / OpenAI o-series / Claude Adaptive</div>
                </div>

                {/* Thinking Display Mode */}
                <div>
                  <div style={{ fontSize: '12.5px', fontWeight: 600, marginBottom: '6px' }}>Chế độ hiển thị khối suy luận</div>
                  <div style={{ display: 'grid', gridTemplateColumns: 'repeat(3, 1fr)', gap: '8px' }}>
                    {[
                      { id: 'collapsed', label: 'Thu gọn mặc định', desc: 'Hiện tiêu đề số giây, click để xem chi tiết' },
                      { id: 'always-expand', label: 'Luôn mở rộng', desc: 'Mở sẵn toàn bộ văn bản suy luận' },
                      { id: 'hidden', label: 'Ẩn hoàn toàn', desc: 'Chỉ hiển thị câu trả lời cuối' },
                    ].map((item) => (
                      <button
                        key={item.id}
                        onClick={() => update('thinkingDisplay', item.id as any)}
                        style={{
                          padding: '10px',
                          textAlign: 'left',
                          borderRadius: '6px',
                          backgroundColor: cfg.thinkingDisplay === item.id ? 'rgba(56, 189, 248, 0.15)' : '#1e1e24',
                          border: cfg.thinkingDisplay === item.id ? '1px solid #38bdf8' : '1px solid #2e2e34',
                          cursor: 'pointer',
                        }}
                      >
                        <div style={{ fontSize: '12px', fontWeight: 700, color: cfg.thinkingDisplay === item.id ? '#38bdf8' : '#f4f4f5' }}>
                          {item.label}
                        </div>
                        <div style={{ fontSize: '10.5px', color: '#71717a', marginTop: '4px' }}>{item.desc}</div>
                      </button>
                    ))}
                  </div>
                </div>

                {/* Default Reasoning Effort */}
                <div>
                  <div style={{ fontSize: '12.5px', fontWeight: 600, marginBottom: '6px' }}>Mức độ suy luận</div>
                  <div style={{ display: 'flex', gap: '6px', flexWrap: 'wrap' }}>
                    {[
                      { id: 'default', label: 'Default' },
                      { id: 'none', label: 'None' },
                      { id: 'minimal', label: 'Minimal' },
                      { id: 'low', label: 'Low' },
                      { id: 'medium', label: 'Medium' },
                      { id: 'high', label: 'High' },
                      { id: 'max', label: 'Max' },
                      { id: 'ultra', label: 'Ultra' },
                    ].map((item) => (
                      <button
                        key={item.id}
                        onClick={() => {
                          update('defaultReasoningEffort', item.id as any);
                          WailsService.setReasoningSettings({ global: item.id === 'default' ? '' : item.id }).catch(console.warn);
                        }}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.defaultReasoningEffort === item.id ? '#38bdf8' : '#27272a',
                          color: cfg.defaultReasoningEffort === item.id ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </div>

                {/* Show Thinking Duration */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Hiển thị thời gian suy luận (giây)</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Đo đạc và in thời gian model hoàn thành khối suy nghĩ</div>
                  </div>
                  <ToggleSwitch checked={cfg.showThinkingDuration} onChange={(val) => update('showThinkingDuration', val)} />
                </div>
              </div>
            )}

            {/* TAB 4: CONG CU & TRAJECTORY */}
            {activeTab === 'tools' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>
                <div style={{ borderBottom: '1px solid #27272a', paddingBottom: '8px' }}>
                  <div style={{ fontSize: '13px', fontWeight: 700, color: '#f4f4f5' }}>CÔNG CỤ & TIẾN ĐỘ THỰC THI (TRAJECTORY)</div>
                  <div style={{ fontSize: '11.5px', color: '#71717a' }}>Cách hiển thị các lượt gọi công cụ đọc/ghi file và lệnh shell</div>
                </div>

                {/* Auto collapse finished tools */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Tự động thu gọn Tool Calls khi đã xong</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Thu gọn kết quả dài của read_file/run_command để tránh tràn khung chat</div>
                  </div>
                  <ToggleSwitch checked={cfg.autoCollapseFinishedTools} onChange={(val) => update('autoCollapseFinishedTools', val)} />
                </div>

                {/* Show Tool Duration Badge */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Hiển thị thời gian chạy của từng công cụ</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>In nhãn thời gian phản hồi (ví dụ: 0.24s) bên cạnh tên công cụ</div>
                  </div>
                  <ToggleSwitch checked={cfg.showToolDurationBadge} onChange={(val) => update('showToolDurationBadge', val)} />
                </div>

                {/* Show Arguments Detail */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Hiển thị chi tiết toàn bộ tham số JSON</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Tắt: chỉ hiện đường dẫn chính. Bật: in toàn bộ arguments payload</div>
                  </div>
                  <ToggleSwitch checked={cfg.showToolArgumentsDetail} onChange={(val) => update('showToolArgumentsDetail', val)} />
                </div>
              </div>
            )}

            {/* TAB 5: MA NGUON & DIFF */}
            {activeTab === 'code' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>
                <div style={{ borderBottom: '1px solid #27272a', paddingBottom: '8px' }}>
                  <div style={{ fontSize: '13px', fontWeight: 700, color: '#f4f4f5' }}>KHỐI MÃ NGUỒN & SO SÁNH DIFF</div>
                  <div style={{ fontSize: '11.5px', color: '#71717a' }}>Hiển thị diff thay đổi file và định dạng code block</div>
                </div>

                {/* Diff View Mode */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Chế độ xem Diff sửa file</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Gộp dòng (Unified) hoặc tách hai cột song song (Split)</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[
                      { id: 'unified', label: 'Gộp dòng (Unified)' },
                      { id: 'split', label: 'Tách cột (Split)' },
                    ].map((item) => (
                      <button
                        key={item.id}
                        onClick={() => update('diffViewMode', item.id as any)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.diffViewMode === item.id ? '#38bdf8' : '#27272a',
                          color: cfg.diffViewMode === item.id ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </div>

                {/* Word Wrap in Code Blocks */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Tự động ngắt dòng trong khối code (Word Wrap)</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Ngắt dòng tự động để không phải cuộn ngang đoạn mã dài</div>
                  </div>
                  <ToggleSwitch checked={cfg.codeBlockWordWrap} onChange={(val) => update('codeBlockWordWrap', val)} />
                </div>

                {/* Line Numbers */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Đánh số dòng trong đoạn mã nguồn</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Hiển thị cột số thứ tự dòng bên trái các khối code</div>
                  </div>
                  <ToggleSwitch checked={cfg.codeBlockLineNumbers} onChange={(val) => update('codeBlockLineNumbers', val)} />
                </div>

                {/* One Click Copy */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Nút sao chép mã một chạm</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Cho phép sao chép nhanh khối code vào clipboard</div>
                  </div>
                  <ToggleSwitch checked={cfg.oneClickCodeCopy} onChange={(val) => update('oneClickCodeCopy', val)} />
                </div>
              </div>
            )}

            {/* TAB 6: PHIM TAT & HANH VI */}
            {activeTab === 'shortcuts' && (
              <div style={{ display: 'flex', flexDirection: 'column', gap: '20px' }}>
                <div style={{ borderBottom: '1px solid #27272a', paddingBottom: '8px' }}>
                  <div style={{ fontSize: '13px', fontWeight: 700, color: '#f4f4f5' }}>PHÍM TẮT & HÀNH VI NHẬP LIỆU</div>
                  <div style={{ fontSize: '11.5px', color: '#71717a' }}>Quy tắc gửi tin nhắn và thông báo âm thanh</div>
                </div>

                {/* Send Key Binding */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Quy tắc phím gửi tin nhắn</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Phím dùng để kích hoạt gửi yêu cầu cho agent</div>
                  </div>
                  <div style={{ display: 'flex', gap: '6px' }}>
                    {[
                      { id: 'enter', label: 'Enter để Gửi (Shift+Enter xuống dòng)' },
                      { id: 'ctrl-enter', label: 'Ctrl+Enter để Gửi (Enter xuống dòng)' },
                    ].map((item) => (
                      <button
                        key={item.id}
                        onClick={() => update('sendKeyBinding', item.id as any)}
                        style={{
                          padding: '6px 12px',
                          borderRadius: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          backgroundColor: cfg.sendKeyBinding === item.id ? '#38bdf8' : '#27272a',
                          color: cfg.sendKeyBinding === item.id ? '#09090b' : '#a1a1aa',
                          border: 'none',
                          cursor: 'pointer',
                        }}
                      >
                        {item.label}
                      </button>
                    ))}
                  </div>
                </div>

                {/* Auto Focus Input */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Tự động Focus vào ô nhập khi chuyển phiên</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Sẵn sàng gõ văn bản ngay khi mở phiên mới</div>
                  </div>
                  <ToggleSwitch checked={cfg.autoFocusInput} onChange={(val) => update('autoFocusInput', val)} />
                </div>

                {/* Enable Slash Commands */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Gợi ý lệnh tắt Slash Commands khi gõ dấu /</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Bật menu chọn /plan, /goal, /compact, /browser...</div>
                  </div>
                  <ToggleSwitch checked={cfg.enableSlashCommands} onChange={(val) => update('enableSlashCommands', val)} />
                </div>

                {/* Sound on Completion */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Âm báo chuông khi Agent hoàn tất lượt chạy</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Phát âm thanh nhẹ khi hoàn thành tác vụ nền</div>
                  </div>
                  <ToggleSwitch checked={cfg.soundOnCompletion} onChange={(val) => update('soundOnCompletion', val)} />
                </div>

                {/* Sound on Approval Required */}
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <div style={{ fontSize: '12.5px', fontWeight: 600 }}>Cảnh báo âm thanh khi cần phê duyệt (HITL)</div>
                    <div style={{ fontSize: '11px', color: '#71717a' }}>Nhắc nhở người dùng khi có thao tác nhạy cảm đang chờ quyết định</div>
                  </div>
                  <ToggleSwitch checked={cfg.soundOnApprovalRequired} onChange={(val) => update('soundOnApprovalRequired', val)} />
                </div>
              </div>
            )}
          </div>
        </div>

        {/* FOOTER ACTIONS (TEXT ONLY, KHONG ICON) */}
        <div
          style={{
            padding: '14px 20px',
            borderTop: '1px solid #27272a',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            backgroundColor: '#18181c',
          }}
        >
          <button
            onClick={handleReset}
            style={{
              padding: '7px 16px',
              backgroundColor: 'transparent',
              border: '1px solid #3f3f46',
              borderRadius: '6px',
              color: '#a1a1aa',
              fontSize: '11.5px',
              fontWeight: 600,
              cursor: 'pointer',
            }}
          >
            [ KHÔI PHỤC MẶC ĐỊNH ]
          </button>

          <div style={{ display: 'flex', gap: '10px' }}>
            <button
              onClick={onClose}
              style={{
                padding: '7px 18px',
                backgroundColor: '#27272a',
                border: '1px solid #3f3f46',
                borderRadius: '6px',
                color: '#f4f4f5',
                fontSize: '11.5px',
                fontWeight: 600,
                cursor: 'pointer',
              }}
            >
              [ HỦY ]
            </button>
            <button
              onClick={handleSave}
              style={{
                padding: '7px 20px',
                backgroundColor: '#38bdf8',
                border: 'none',
                borderRadius: '6px',
                color: '#09090b',
                fontSize: '11.5px',
                fontWeight: 700,
                cursor: 'pointer',
                letterSpacing: '0.02em',
              }}
            >
              [ LƯU & ÁP DỤNG ]
            </button>
          </div>
        </div>
      </div>
    </div>
  );
};

