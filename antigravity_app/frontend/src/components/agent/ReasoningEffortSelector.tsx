// ============================================================================
// TỆP: frontend/src/components/agent/ReasoningEffortSelector.tsx
// MỤC ĐÍCH: Bộ chọn mức độ suy nghĩ/lập luận sâu (reasoning effort: low, medium, high) cho các model hỗ trợ thinking.
// LIÊN KẾT: Đặt cạnh ModelSelector trong khung soạn thảo để điều chỉnh tham số tư duy của mô hình AI.
// ============================================================================

import AnchoredPopover from '../common/AnchoredPopover';
import React, { useState, useEffect, useRef } from 'react';
import { ChevronUp, Check } from 'lucide-react';
import { WailsService } from '../../services/wailsBridge';

// [ReasoningEffortSelectorProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho reasoning effort bộ chọn (Selector) props | Liên kết: frontend/src/components/agent/ReasoningEffortSelector.tsx.
export interface ReasoningEffortSelectorProps {
  direction?: 'up' | 'down';
  className?: string;
}

const EFFORT_LEVELS = [
  { id: 'default', label: 'Default' },
  { id: 'none', label: 'None' },
  { id: 'minimal', label: 'Minimal' },
  { id: 'low', label: 'Low' },
  { id: 'medium', label: 'Medium' },
  { id: 'high', label: 'High' },
  { id: 'xhigh', label: 'Extra high' },
  { id: 'max', label: 'Max' },
  { id: 'ultra', label: 'Ultra' },
];

export const ReasoningEffortSelector: React.FC<ReasoningEffortSelectorProps> = ({
  direction = 'up',
  className = '',
}) => {
  const [isOpen, setIsOpen] = useState(false);
  const [effort, setEffort] = useState<string>(() => {
    const raw = localStorage.getItem('ttgide_reasoning_settings');
    if (raw) {
      try {
        const parsed = JSON.parse(raw);
        return parsed.global || 'default';
      } catch (e) {}
    }
    return 'default';
  });

  const popoverRef = useRef<HTMLDivElement>(null);

  const [error,setError] = useState('');
  const [saving,setSaving] = useState(false);
  useEffect(()=>{
    let active=true;
    WailsService.getReasoningSettings().then(settings=>{if(active)setEffort(settings.global||'default');}).catch(reason=>{if(active)setError(String(reason));});
    const sync=(event:any)=>setEffort(event.detail?.global||'default');
    window.addEventListener('ttgide_reasoning_changed',sync);
    return()=>{active=false;window.removeEventListener('ttgide_reasoning_changed',sync);};
  },[]);


  const handleSelectEffort = async (lvl: string) => {
    setSaving(true);
    try {
      const current=await WailsService.getReasoningSettings();
      await WailsService.setReasoningSettings({...current,global:lvl==='default'?'':lvl});
      setEffort(lvl);setError('');setIsOpen(false);
    } catch(reason) {setError(String(reason));} finally {setSaving(false);}
  };

  const currentLevel = EFFORT_LEVELS.find((l) => l.id === effort) || EFFORT_LEVELS[0]; // Medium default

  return (
    <div style={{ position: 'relative', display: 'inline-block' }} ref={popoverRef} className={className}>
      {error && <span role="alert" style={{fontSize:11,color:"#f87171"}}>Không lưu được mức suy luận</span>}
      {/* Trigger Button: chỉ hiển thị tên mức độ (ví dụ Medium ^), không màu mè, không icon */}
      <button
        type="button"
        onClick={() => setIsOpen(!isOpen)}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: '4px',
          height: '26px',
          boxSizing: 'border-box',
          padding: '0 10px',
          background: 'rgba(255, 255, 255, 0.05)',
          border: '1px solid #2e2e34',
          borderRadius: '9999px',
          color: '#d4d4d8',
          fontSize: '11.5px',
          fontWeight: 500,
          cursor: 'pointer',
          transition: 'all 0.15s ease',
          userSelect: 'none',
        }}
        className="hover:bg-zinc-800 hover:text-white"
        disabled={saving} title={error || `Mức độ suy luận đã lưu: ${currentLevel.label}`}
      >
        <span>{currentLevel.label}</span>
        <ChevronUp
          size={12}
          style={{
            transform: isOpen ? 'rotate(180deg)' : 'none',
            transition: 'transform 0.15s ease',
            color: '#71717a',
          }}
        />
      </button>

      {/* Upward Popover Menu: Chỉ hiển thị danh sách tên thuần túy */}
      {isOpen && (
        <AnchoredPopover anchorRef={popoverRef} direction={direction} width={130} onClose={() => setIsOpen(false)}
          style={{
            background: '#18181b',
            border: '1px solid #27272a',
            borderRadius: '8px',
            boxShadow: '0 12px 30px -4px rgba(0, 0, 0, 0.7)',
            padding: '4px',
            zIndex: 60,
            display: 'flex',
            flexDirection: 'column',
            gap: '2px',
          }}
        >
          {EFFORT_LEVELS.map((lvl) => {
            const isSelected = effort === lvl.id || (lvl.id === 'default' && (!effort || effort === 'default'));
            return (
              <button
                key={lvl.id}
                type="button"
                disabled={saving} onClick={() => handleSelectEffort(lvl.id)}
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  padding: '5px 8px',
                  borderRadius: '5px',
                  border: isSelected ? '1px solid rgba(255, 255, 255, 0.2)' : '1px solid transparent',
                  background: isSelected ? 'rgba(255, 255, 255, 0.08)' : 'transparent',
                  color: isSelected ? '#ffffff' : '#a1a1aa',
                  cursor: 'pointer',
                  textAlign: 'left',
                  transition: 'all 0.12s ease',
                  fontSize: '11.5px',
                  fontWeight: isSelected ? 600 : 400,
                }}
                className="hover:bg-zinc-800 hover:text-white"
              >
                <span>{lvl.label}</span>
                {isSelected && <Check size={12} color="#ffffff" />}
              </button>
            );
          })}
        </AnchoredPopover>
      )}
    </div>
  );
};
