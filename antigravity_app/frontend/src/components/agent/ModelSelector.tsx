// ============================================================================
// TỆP: frontend/src/components/agent/ModelSelector.tsx
// MỤC ĐÍCH: Dropdown chọn Model AI (gom theo nhà cung cấp) dùng trong khung chat Code/Vibe/Multi-AI.
// GHI CHÚ: Cài đặt xoay model (tự xoay khi limit, khóa/ghim model) nằm ở Cài đặt → Xoay Model
//          (components/common/ModelRotationSettings.tsx), KHÔNG nằm trong khung chat.
// ============================================================================
import React, { useState, useRef, useEffect, useMemo } from 'react';
import AnchoredPopover from '../common/AnchoredPopover';
import { ChevronDown, Check } from 'lucide-react';
import { MultiAIConfig, AIProviderConfig } from '../../types';
import { WailsService } from '../../services/wailsBridge';
import { getProviderNameForModel } from '../../services/providerUtils';

interface ModelSelectorProps {
  selectedModelId: string;
  onSelectModel: (modelId: string) => void;
  direction?: 'up' | 'down';
  onOpenSettings?: () => void;
  maxWidth?: string | number;
  compact?: boolean;
}

// formatCleanModelName: bỏ dấu ngoặc đóng bị lặp ')))' trong tên hiển thị.
const formatCleanModelName = (rawName?: string): string =>
  rawName ? rawName.replace(/\)\)+/g, ')').trim() : 'Chọn Model AI';

// ModelSelector: nút chọn model + popover danh sách. Gọi từ VibeMode, AgentChatPanel, MultiAIMode.
export const ModelSelector: React.FC<ModelSelectorProps> = ({
  selectedModelId,
  onSelectModel,
  direction = 'down',
  onOpenSettings,
  maxWidth,
  compact = false,
}) => {
  const [isOpen, setIsOpen] = useState(false);
  const [models, setModels] = useState<MultiAIConfig[]>([]);
  const [providers, setProviders] = useState<AIProviderConfig[]>([]);
  const [loaded, setLoaded] = useState(false);
  const dropdownRef = useRef<HTMLDivElement>(null);

  // loadData: nạp danh sách model và provider từ backend.
  const loadData = async () => {
    try {
      const [list, provs] = await Promise.all([WailsService.getAIModels(), WailsService.getAIProviders()]);
      setModels(list);
      setProviders(provs);
      setLoaded(true);
    } catch (e) {
      console.error('Lỗi nạp model:', e);
    }
  };

  useEffect(() => {
    loadData();
    const handleUpdate = () => loadData();
    window.addEventListener('ttgide_models_updated', handleUpdate);
    return () => window.removeEventListener('ttgide_models_updated', handleUpdate);
  }, []);

  const currentModel = useMemo(() => {
    if (!selectedModelId) return models[0] || { id: '', name: 'Chọn Model AI' };
    const found = models.find((m) => m.id === selectedModelId || m.model === selectedModelId);
    return found || { id: selectedModelId, name: loaded ? 'Chọn model khác' : selectedModelId };
  }, [models, selectedModelId, loaded]);

  const unavailable = loaded && selectedModelId && !models.some((m) => m.id === selectedModelId || m.model === selectedModelId);

  // groupedModels: gom model theo tên nhà cung cấp.
  const groupedModels = useMemo(() => {
    const groups = new Map<string, { providerName: string; list: MultiAIConfig[] }>();
    models.forEach((m) => {
      const pName = getProviderNameForModel(m, providers);
      if (!groups.has(pName)) groups.set(pName, { providerName: pName, list: [] });
      groups.get(pName)!.list.push(m);
    });
    return Array.from(groups.values());
  }, [models, providers]);

  return (
    <div ref={dropdownRef} style={{ position: 'relative', display: 'inline-flex', alignItems: 'center', maxWidth: maxWidth || '100%', minWidth: 0 }}>
      <button
        type="button"
        onClick={() => {
          if (!isOpen) loadData();
          setIsOpen(!isOpen);
        }}
        style={{
          display: 'inline-flex', alignItems: 'center', gap: '4px', height: '24px', boxSizing: 'border-box', padding: '0 8px',
          background: 'var(--ag-bg-surface, #18181b)', border: '1px solid var(--ag-border, #2e2e34)', borderRadius: '5px',
          color: '#d4d4d8', fontSize: '11px', fontWeight: 500, cursor: 'pointer', transition: 'all 0.12s ease', maxWidth: '100%', minWidth: 0,
        }}
        className="hover:bg-white/5"
        title={formatCleanModelName(currentModel.name)}
      >
        <span style={{ maxWidth: compact ? '110px' : '150px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1, minWidth: 0, textAlign: 'left' }}>
          {formatCleanModelName(currentModel.name)}
        </span>
        <ChevronDown size={compact ? 10 : 11} style={{ opacity: 0.65, flexShrink: 0 }} />
      </button>

      {isOpen && (
        <AnchoredPopover
          anchorRef={dropdownRef}
          direction={direction}
          width={264}
          onClose={() => setIsOpen(false)}
          style={{
            background: 'var(--ag-bg-surface, #18181b)', border: '1px solid var(--ag-border, #2e2e34)', borderRadius: '7px',
            boxShadow: '0 12px 28px rgba(0, 0, 0, 0.6)', padding: '5px', zIndex: 9999, display: 'flex', flexDirection: 'column', gap: '2px',
          }}
        >
          <div style={{ padding: '4px 8px 5px', fontSize: '10px', fontWeight: 600, color: '#71717a', textTransform: 'uppercase', letterSpacing: '0.05em', borderBottom: '1px solid var(--ag-border, #27272a)', marginBottom: '2px' }}>
            Mô hình AI
          </div>
          {unavailable && <div style={{ padding: '4px 8px', fontSize: '10.5px', color: '#a1a1aa' }}>Model đã chọn không còn trong cấu hình. Hãy chọn lại.</div>}

          <div style={{ maxHeight: '250px', minHeight: 0, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: '4px' }}>
            {groupedModels.length === 0 ? (
              <div style={{ padding: '12px', fontSize: '11.5px', color: '#71717a', textAlign: 'center' }}>Chưa có model nào trong IDE</div>
            ) : (
              groupedModels.map((grp) => (
                <div key={grp.providerName} style={{ display: 'flex', flexDirection: 'column', gap: '1px' }}>
                  <div style={{ padding: '3px 7px', fontSize: '10px', fontWeight: 600, color: '#71717a', display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <span>{grp.providerName}</span>
                    <span style={{ fontSize: '9.5px', color: '#52525b' }}>{grp.list.length}</span>
                  </div>
                  {grp.list.map((m) => {
                    const isSelected = m.id === selectedModelId || m.model === selectedModelId;
                    const isFree = m.baseUrl?.includes('5050') || m.apiKey === 'free' || m.apiKey === 'dummy' || m.id.includes('free');
                    return (
                      <div
                        key={m.id}
                        onClick={() => {
                          try { localStorage.setItem('ttgide_selected_model', m.id); } catch (_) {}
                          onSelectModel(m.id);
                          setIsOpen(false);
                        }}
                        style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', padding: '5px 8px', borderRadius: '5px', cursor: 'pointer', background: isSelected ? 'rgba(255, 255, 255, 0.08)' : 'transparent', color: '#f4f4f5', fontSize: '11.5px' }}
                        className="hover:bg-white/5"
                      >
                        <div style={{ display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '5px' }}>
                            <span style={{ fontWeight: isSelected ? 600 : 400, whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>{formatCleanModelName(m.name)}</span>
                            {isFree && <span style={{ fontSize: '9px', background: 'rgba(255, 255, 255, 0.06)', color: '#a1a1aa', padding: '0 5px', borderRadius: '4px', fontWeight: 500 }}>Free</span>}
                          </div>
                          <span style={{ fontSize: '10px', color: '#71717a', fontFamily: 'monospace' }}>{m.model}</span>
                        </div>
                        {isSelected && <Check size={12} color="var(--ag-blue, #38bdf8)" />}
                      </div>
                    );
                  })}
                </div>
              ))
            )}
          </div>

          {onOpenSettings && (
            <div style={{ borderTop: '1px solid var(--ag-border, #27272a)', marginTop: '3px', paddingTop: '3px' }}>
              <button
                type="button"
                onClick={() => { setIsOpen(false); onOpenSettings(); }}
                style={{ width: '100%', display: 'flex', alignItems: 'center', gap: '6px', padding: '5px 8px', borderRadius: '5px', background: 'transparent', border: 'none', color: '#a1a1aa', fontSize: '11px', fontWeight: 500, cursor: 'pointer', textAlign: 'left' }}
                className="hover:text-white hover:bg-white/5"
              >
                <span>Quản lý & Thêm API trong Cài đặt...</span>
              </button>
            </div>
          )}
        </AnchoredPopover>
      )}
    </div>
  );
};
