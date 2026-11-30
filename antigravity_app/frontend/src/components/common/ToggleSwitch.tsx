// ============================================================================
// TỆP: frontend/src/components/common/ToggleSwitch.tsx
// MỤC ĐÍCH: Công tắc gạt bật/tắt (Toggle Switch) chuẩn thiết kế hiện đại hỗ trợ hiệu ứng mượt.
// LIÊN KẾT: Dùng trong toàn bộ các bảng cài đặt công cụ và tùy chọn.
// ============================================================================

import React from 'react';

// [ToggleSwitchProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho toggle switch props | Liên kết: frontend/src/components/common/ToggleSwitch.tsx.
interface ToggleSwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  size?: 'sm' | 'md' | 'lg';
  label?: string;
  ariaLabel?: string;
  description?: string;
  className?: string;
}

export const ToggleSwitch: React.FC<ToggleSwitchProps> = ({
  checked,
  onChange,
  disabled = false,
  size = 'md',
  label,
  ariaLabel,
  description,
  className = '',
}) => {
  // Compact switches use the IDE theme without a glow or spring animation.
  const dimensions = {
    sm: { trackW: 36, trackH: 20, knobSize: 14, travel: 16, pad: 3 },
    md: { trackW: 46, trackH: 26, knobSize: 18, travel: 20, pad: 4 },
    lg: { trackW: 56, trackH: 30, knobSize: 22, travel: 26, pad: 4 },
  }[size];

  const handleClick = (e: React.MouseEvent) => {
    e.stopPropagation();
    if (!disabled) {
      onChange(!checked);
    }
  };

  return (
    <div
      onClick={handleClick}
      className={`inline-flex items-center gap-3 select-none ${disabled ? 'opacity-50 cursor-not-allowed' : 'cursor-pointer'} ${className}`}
      style={{ display: 'inline-flex', alignItems: 'center', gap: '8px' }}
    >
      {/* The Track */}
      <div
        role="switch"
        aria-checked={checked}
        aria-label={ariaLabel || label || 'Bật hoặc tắt tuỳ chọn'}
        aria-disabled={disabled}
        tabIndex={disabled ? -1 : 0}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            if (!disabled) onChange(!checked);
          }
        }}
        style={{
          width: `${dimensions.trackW}px`,
          height: `${dimensions.trackH}px`,
          borderRadius: '9999px',
          backgroundColor: checked ? 'var(--ag-text-primary)' : 'var(--ag-bg-card)',
          border: '1px solid var(--ag-border-strong)',
          position: 'relative',
          padding: `${dimensions.pad}px`,
          boxSizing: 'border-box',
          transition: 'background-color 0.25s cubic-bezier(0.4, 0, 0.2, 1), border-color 0.25s cubic-bezier(0.4, 0, 0.2, 1), box-shadow 0.25s ease',
          boxShadow: 'none',
          flexShrink: 0,
        }}
      >
        {/* Thumb */}
        <div
          style={{
            width: `${dimensions.knobSize}px`,
            height: `${dimensions.knobSize}px`,
            borderRadius: '50%',
            backgroundColor: checked ? 'var(--ag-bg-base)' : 'var(--ag-text-primary)',
            transform: checked ? `translateX(${dimensions.travel}px)` : 'translateX(0)',
            transition: 'transform 0.15s ease',
            boxShadow: '0 2px 5px rgba(0, 0, 0, 0.45)',
          }}
        />
      </div>

      {/* Optional Label & Description */}
      {(label || description) && (
        <div style={{ display: 'flex', flexDirection: 'column' }}>
          {label && (
            <span style={{ fontSize: size === 'sm' ? '12px' : '13px', fontWeight: 600, color: '#f4f4f5' }}>
              {label}
            </span>
          )}
          {description && (
            <span style={{ fontSize: '11px', color: '#a1a1aa', marginTop: '1px' }}>
              {description}
            </span>
          )}
        </div>
      )}
    </div>
  );
};

export default ToggleSwitch;

