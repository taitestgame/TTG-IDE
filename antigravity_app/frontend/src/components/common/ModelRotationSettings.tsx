// ============================================================================
// TỆP: frontend/src/components/common/ModelRotationSettings.tsx
// MỤC ĐÍCH: Bảng "Xoay Model" trong Cài đặt: bật/tắt tự xoay khi model bị Limit/Lỗi,
//           khóa từng model không cho xoay tới, và ghim thứ tự model ưu tiên.
// LIÊN KẾT: SettingsModal.tsx (tab 'rotation') -> WailsService.get/saveModelRotationConfig
//           (services/wailsBridge.ts) -> app.go (GetModelRotationConfig / SaveModelRotationConfig)
//           -> configuredFallbackModels -> internal/agent/providers.go (callModelWithRecoveryRoute).
// ============================================================================

import React, { useEffect, useMemo, useState } from 'react';
import { RefreshCw, Star, Ban, CheckCircle2, Search, ShieldCheck, ArrowUp, ArrowDown } from 'lucide-react';
import { MultiAIConfig } from '../../types';
import { WailsService } from '../../services/wailsBridge';

// [getModelBadge] Tác dụng: Tạo nhãn viết tắt và màu sắc nhận diện gọn đẹp cho từng dòng model.
const getModelBadge = (name: string, modelId: string): { code: string; bg: string; fg: string; border: string } => {
  const s = `${name} ${modelId}`.toLowerCase();
  if (s.includes('gemini') || s.includes('google')) {
    return { code: 'GM', bg: 'rgba(56, 189, 248, 0.12)', fg: '#38bdf8', border: 'rgba(56, 189, 248, 0.28)' };
  }
  if (s.includes('deepseek')) {
    return { code: 'DS', bg: 'rgba(99, 102, 241, 0.14)', fg: '#818cf8', border: 'rgba(99, 102, 241, 0.3)' };
  }
  if (s.includes('claude') || s.includes('anthropic')) {
    return { code: 'CL', bg: 'rgba(251, 146, 60, 0.14)', fg: '#fb923c', border: 'rgba(251, 146, 60, 0.3)' };
  }
  if (s.includes('nemotron') || s.includes('nvidia')) {
    return { code: 'NV', bg: 'rgba(34, 197, 94, 0.14)', fg: '#4ade80', border: 'rgba(34, 197, 94, 0.3)' };
  }
  if (s.includes('gpt') || s.includes('openai') || s.includes('o1') || s.includes('o3')) {
    return { code: 'OA', bg: 'rgba(16, 185, 129, 0.14)', fg: '#34d399', border: 'rgba(16, 185, 129, 0.3)' };
  }
  if (s.includes('qwen') || s.includes('glm') || s.includes('minimax') || s.includes('mimo')) {
    return { code: 'AI', bg: 'rgba(168, 85, 247, 0.14)', fg: '#c084fc', border: 'rgba(168, 85, 247, 0.3)' };
  }
  const clean = (modelId || name || 'MD').replace(/[^a-zA-Z0-9]/g, '').toUpperCase();
  return {
    code: clean.slice(0, 2) || 'MD',
    bg: 'rgba(255, 255, 255, 0.06)',
    fg: '#d4d4d8',
    border: 'rgba(255, 255, 255, 0.12)',
  };
};

// ModelRotationSettings: Component bảng cài đặt xoay model có hỗ trợ cuộn dọc mượt, tìm kiếm nhanh và nút bấm chuẩn Dark UI.
export const ModelRotationSettings: React.FC = () => {
  const [models, setModels] = useState<MultiAIConfig[]>([]);
  const [enabled, setEnabled] = useState(true);
  const [disabled, setDisabled] = useState<string[]>([]);
  const [priority, setPriority] = useState<string[]>([]);
  const [searchQuery, setSearchQuery] = useState('');
  const [filterMode, setFilterMode] = useState<'all' | 'pinned' | 'allowed' | 'blocked'>('all');

  useEffect(() => {
    void Promise.all([WailsService.getAIModels(), WailsService.getModelRotationConfig()]).then(([list, cfg]) => {
      setModels(list || []);
      setEnabled(cfg.enabled !== false);
      setDisabled(cfg.disabledModelIds || []);
      setPriority(cfg.priorityModelIds || []);
    });
  }, []);

  // save: Cập nhật state và ghi xuống backend SQLite ngay lập tức.
  const save = (nextEnabled: boolean, nextDisabled: string[], nextPriority: string[]) => {
    setEnabled(nextEnabled);
    setDisabled(nextDisabled);
    setPriority(nextPriority);
    void WailsService.saveModelRotationConfig({
      enabled: nextEnabled,
      disabledModelIds: nextDisabled,
      priorityModelIds: nextPriority,
    });
  };

  // toggle: thêm/bớt id khỏi danh sách.
  const toggle = (list: string[], id: string) =>
    list.includes(id) ? list.filter((x) => x !== id) : [...list, id];

  // movePriority: Dịch chuyển thứ tự ưu tiên lên/xuống.
  const movePriority = (id: string, dir: -1 | 1) => {
    const idx = priority.indexOf(id);
    if (idx === -1) return;
    const targetIdx = idx + dir;
    if (targetIdx < 0 || targetIdx >= priority.length) return;
    const next = [...priority];
    const tmp = next[idx];
    next[idx] = next[targetIdx];
    next[targetIdx] = tmp;
    save(enabled, disabled, next);
  };

  const filteredModels = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return models.filter((m) => {
      const isBlocked = disabled.includes(m.id);
      const isPinned = priority.includes(m.id);
      if (filterMode === 'pinned' && !isPinned) return false;
      if (filterMode === 'allowed' && isBlocked) return false;
      if (filterMode === 'blocked' && !isBlocked) return false;
      if (!q) return true;
      return `${m.name} ${m.model} ${m.providerId || ''}`.toLowerCase().includes(q);
    });
  }, [models, disabled, priority, searchQuery, filterMode]);

  const allowedCount = models.filter((m) => !disabled.includes(m.id)).length;
  const blockedCount = models.filter((m) => disabled.includes(m.id)).length;

  return (
    <div
      style={{
        flex: 1,
        minHeight: 0,
        overflowY: 'auto',
        padding: '22px 26px 32px 26px',
        display: 'flex',
        flexDirection: 'column',
        gap: '16px',
        color: '#e4e4e7',
      }}
    >
      {/* Header & Công tắc tổng */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: '14px',
          padding: '16px 18px',
          background: 'rgba(24, 24, 27, 0.75)',
          border: '1px solid rgba(255, 255, 255, 0.08)',
          borderRadius: '12px',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'flex-start', gap: '12px', flex: 1, minWidth: '260px' }}>
          <div
            style={{
              width: '38px',
              height: '38px',
              borderRadius: '10px',
              background: enabled ? 'rgba(56, 189, 248, 0.14)' : 'rgba(255, 255, 255, 0.05)',
              border: enabled ? '1px solid rgba(56, 189, 248, 0.32)' : '1px solid rgba(255, 255, 255, 0.1)',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              color: enabled ? '#38bdf8' : '#71717a',
              flexShrink: 0,
            }}
          >
            <RefreshCw size={18} />
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: '4px' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: '8px', flexWrap: 'wrap' }}>
              <h2 style={{ margin: 0, fontSize: '15px', fontWeight: 600, color: '#f4f4f5' }}>
                Xoay Model Tự Động khi Limit / Lỗi
              </h2>
              <span
                style={{
                  fontSize: '11px',
                  fontWeight: 600,
                  padding: '2px 8px',
                  borderRadius: '9999px',
                  background: enabled ? 'rgba(34, 197, 94, 0.14)' : 'rgba(113, 113, 122, 0.2)',
                  color: enabled ? '#4ade80' : '#a1a1aa',
                  border: enabled ? '1px solid rgba(34, 197, 94, 0.3)' : '1px solid rgba(255, 255, 255, 0.08)',
                }}
              >
                {enabled ? `Đang bật (${allowedCount}/${models.length} model được phép)` : 'Đang tắt'}
              </span>
            </div>
            <p style={{ margin: 0, fontSize: '12.5px', color: '#a1a1aa', lineHeight: 1.45 }}>
              Khi model đang chat gặp giới hạn (429 Rate Limit), hết quota hoặc lỗi máy chủ, hệ thống sẽ tự động xoay sang model được phép kế tiếp (ưu tiên các model đã ghim) và tiếp tục phiên chat không gián đoạn.
            </p>
          </div>
        </div>

        {/* Nút gạt Toggle Switch hiện đại */}
        <button
          type="button"
          role="switch"
          aria-checked={enabled}
          onClick={() => save(!enabled, disabled, priority)}
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: '10px',
            padding: '7px 14px',
            borderRadius: '9999px',
            background: enabled ? 'rgba(56, 189, 248, 0.15)' : 'rgba(255, 255, 255, 0.05)',
            border: enabled ? '1px solid rgba(56, 189, 248, 0.4)' : '1px solid rgba(255, 255, 255, 0.12)',
            color: enabled ? '#e0f2fe' : '#a1a1aa',
            fontSize: '12.5px',
            fontWeight: 600,
            cursor: 'pointer',
            transition: 'all 0.15s ease',
          }}
        >
          <span
            style={{
              width: '32px',
              height: '18px',
              borderRadius: '9999px',
              background: enabled ? '#0284c7' : '#3f3f46',
              position: 'relative',
              display: 'inline-block',
              transition: 'background 0.15s ease',
            }}
          >
            <span
              style={{
                width: '14px',
                height: '14px',
                borderRadius: '50%',
                background: '#ffffff',
                position: 'absolute',
                top: '2px',
                left: enabled ? '16px' : '2px',
                transition: 'left 0.15s ease',
              }}
            />
          </span>
          <span>{enabled ? 'Tự động xoay: BẬT' : 'Tự động xoay: TẮT'}</span>
        </button>
      </div>

      {/* Thanh tìm kiếm & Bộ lọc nhanh */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: '10px',
        }}
      >
        <div
          style={{
            position: 'relative',
            flex: '1 1 240px',
            maxWidth: '380px',
          }}
        >
          <Search
            size={14}
            style={{
              position: 'absolute',
              left: '11px',
              top: '50%',
              transform: 'translateY(-50%)',
              color: '#71717a',
              pointerEvents: 'none',
            }}
          />
          <input
            type="text"
            value={searchQuery}
            onChange={(e) => setSearchQuery(e.target.value)}
            placeholder="Tìm kiếm theo tên model hoặc nhà cung cấp..."
            style={{
              width: '100%',
              padding: '7px 12px 7px 32px',
              borderRadius: '8px',
              background: 'rgba(24, 24, 27, 0.9)',
              border: '1px solid rgba(255, 255, 255, 0.1)',
              color: '#f4f4f5',
              fontSize: '12.5px',
              outline: 'none',
            }}
          />
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: '6px', flexWrap: 'wrap' }}>
          {[
            { id: 'all', label: `Tất cả (${models.length})` },
            { id: 'pinned', label: `Đã ghim (${priority.length})` },
            { id: 'allowed', label: `Cho phép (${allowedCount})` },
            { id: 'blocked', label: `Đã khóa (${blockedCount})` },
          ].map((tab) => {
            const active = filterMode === tab.id;
            return (
              <button
                key={tab.id}
                type="button"
                onClick={() => setFilterMode(tab.id as any)}
                style={{
                  padding: '5px 11px',
                  borderRadius: '7px',
                  fontSize: '12px',
                  fontWeight: active ? 600 : 500,
                  background: active ? 'rgba(255, 255, 255, 0.12)' : 'rgba(255, 255, 255, 0.04)',
                  border: active ? '1px solid rgba(255, 255, 255, 0.24)' : '1px solid rgba(255, 255, 255, 0.07)',
                  color: active ? '#ffffff' : '#a1a1aa',
                  cursor: 'pointer',
                }}
              >
                {tab.label}
              </button>
            );
          })}

          {disabled.length > 0 && (
            <button
              type="button"
              disabled={!enabled}
              onClick={() => save(enabled, [], priority)}
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: '5px',
                padding: '5px 11px',
                borderRadius: '7px',
                fontSize: '12px',
                fontWeight: 500,
                background: 'rgba(34, 197, 94, 0.1)',
                border: '1px solid rgba(34, 197, 94, 0.25)',
                color: '#4ade80',
                cursor: enabled ? 'pointer' : 'not-allowed',
              }}
              title="Cho phép xoay lại toàn bộ model"
            >
              <ShieldCheck size={13} />
              <span>Mở khóa tất cả</span>
            </button>
          )}
        </div>
      </div>

      {/* Danh sách Model */}
      <div
        style={{
          opacity: enabled ? 1 : 0.45,
          pointerEvents: enabled ? 'auto' : 'none',
          display: 'flex',
          flexDirection: 'column',
          gap: '8px',
        }}
      >
        {filteredModels.length === 0 && (
          <div
            style={{
              padding: '28px',
              textAlign: 'center',
              color: '#71717a',
              background: 'rgba(24, 24, 27, 0.5)',
              border: '1px dashed rgba(255, 255, 255, 0.1)',
              borderRadius: '10px',
              fontSize: '13px',
            }}
          >
            {models.length === 0
              ? 'Chưa có model nào. Hãy thêm ở tab "Nhà cung cấp & model".'
              : 'Không tìm thấy model nào khớp với bộ lọc hiện tại.'}
          </div>
        )}

        {filteredModels.map((m) => {
          const blocked = disabled.includes(m.id);
          const pri = priority.indexOf(m.id);
          const isPinned = pri !== -1;
          const badge = getModelBadge(m.name, m.model);
          const cleanName = (m.name || m.model).replace(/\)\)+/g, ')');

          return (
            <div
              key={m.id}
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: '12px',
                padding: '10px 14px',
                background: blocked
                  ? 'rgba(24, 24, 27, 0.4)'
                  : isPinned
                  ? 'rgba(245, 158, 11, 0.05)'
                  : 'rgba(24, 24, 27, 0.85)',
                border: blocked
                  ? '1px solid rgba(255, 255, 255, 0.05)'
                  : isPinned
                  ? '1px solid rgba(245, 158, 11, 0.3)'
                  : '1px solid rgba(255, 255, 255, 0.08)',
                borderRadius: '10px',
                transition: 'all 0.14s ease',
              }}
            >
              {/* Left: Icon Badge + Tên Model */}
              <div style={{ display: 'flex', alignItems: 'center', gap: '12px', flex: 1, minWidth: 0 }}>
                <div
                  style={{
                    width: '32px',
                    height: '32px',
                    borderRadius: '8px',
                    background: blocked ? 'rgba(255, 255, 255, 0.04)' : badge.bg,
                    border: `1px solid ${blocked ? 'rgba(255, 255, 255, 0.08)' : badge.border}`,
                    color: blocked ? '#71717a' : badge.fg,
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'center',
                    fontSize: '11px',
                    fontWeight: 700,
                    letterSpacing: '0.03em',
                    flexShrink: 0,
                  }}
                >
                  {badge.code}
                </div>

                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '8px', flexWrap: 'wrap' }}>
                    <span
                      style={{
                        fontWeight: 600,
                        fontSize: '13px',
                        color: blocked ? '#71717a' : '#f4f4f5',
                        textDecoration: blocked ? 'line-through' : 'none',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                    >
                      {cleanName}
                    </span>

                    {isPinned && (
                      <span
                        style={{
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: '4px',
                          fontSize: '11px',
                          fontWeight: 600,
                          padding: '1px 7px',
                          borderRadius: '9999px',
                          background: 'rgba(245, 158, 11, 0.15)',
                          border: '1px solid rgba(245, 158, 11, 0.35)',
                          color: '#fbbf24',
                        }}
                      >
                        ★ Ưu tiên #{pri + 1}
                      </span>
                    )}
                  </div>

                  <div
                    style={{
                      fontSize: '11.5px',
                      color: '#71717a',
                      fontFamily: 'monospace',
                      overflow: 'hidden',
                      textOverflow: 'ellipsis',
                      whiteSpace: 'nowrap',
                    }}
                  >
                    {m.model}
                  </div>
                </div>
              </div>

              {/* Right: Các nút điều khiển chuẩn Dark UI */}
              <div style={{ display: 'flex', alignItems: 'center', gap: '6px', flexShrink: 0 }}>
                {isPinned && priority.length > 1 && (
                  <div style={{ display: 'inline-flex', alignItems: 'center', gap: '3px', marginRight: '2px' }}>
                    <button
                      type="button"
                      disabled={pri === 0}
                      onClick={() => movePriority(m.id, -1)}
                      style={{
                        padding: '5px',
                        borderRadius: '6px',
                        background: 'rgba(255, 255, 255, 0.05)',
                        border: '1px solid rgba(255, 255, 255, 0.1)',
                        color: pri === 0 ? '#52525b' : '#d4d4d8',
                        cursor: pri === 0 ? 'default' : 'pointer',
                        display: 'inline-flex',
                        alignItems: 'center',
                      }}
                      title="Tăng mức ưu tiên lên trên"
                    >
                      <ArrowUp size={12} />
                    </button>
                    <button
                      type="button"
                      disabled={pri === priority.length - 1}
                      onClick={() => movePriority(m.id, 1)}
                      style={{
                        padding: '5px',
                        borderRadius: '6px',
                        background: 'rgba(255, 255, 255, 0.05)',
                        border: '1px solid rgba(255, 255, 255, 0.1)',
                        color: pri === priority.length - 1 ? '#52525b' : '#d4d4d8',
                        cursor: pri === priority.length - 1 ? 'default' : 'pointer',
                        display: 'inline-flex',
                        alignItems: 'center',
                      }}
                      title="Giảm mức ưu tiên xuống dưới"
                    >
                      <ArrowDown size={12} />
                    </button>
                  </div>
                )}

                <button
                  type="button"
                  disabled={!enabled}
                  onClick={() =>
                    save(
                      enabled,
                      disabled.filter((x) => x !== m.id),
                      toggle(priority, m.id)
                    )
                  }
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: '6px',
                    padding: '6px 11px',
                    borderRadius: '7px',
                    fontSize: '12px',
                    fontWeight: isPinned ? 600 : 500,
                    background: isPinned ? 'rgba(245, 158, 11, 0.16)' : 'rgba(255, 255, 255, 0.05)',
                    border: isPinned
                      ? '1px solid rgba(245, 158, 11, 0.4)'
                      : '1px solid rgba(255, 255, 255, 0.1)',
                    color: isPinned ? '#fbbf24' : '#d4d4d8',
                    cursor: 'pointer',
                    transition: 'all 0.14s ease',
                  }}
                  title={isPinned ? 'Bỏ ghim ưu tiên model này' : 'Ghim model này lên đầu danh sách xoay'}
                >
                  <Star size={13} fill={isPinned ? '#fbbf24' : 'none'} color={isPinned ? '#fbbf24' : '#a1a1aa'} />
                  <span>{isPinned ? 'Đã ghim' : 'Ghim ưu tiên'}</span>
                </button>

                <button
                  type="button"
                  disabled={!enabled}
                  onClick={() =>
                    save(
                      enabled,
                      toggle(disabled, m.id),
                      blocked ? priority : priority.filter((x) => x !== m.id)
                    )
                  }
                  style={{
                    display: 'inline-flex',
                    alignItems: 'center',
                    gap: '6px',
                    padding: '6px 11px',
                    borderRadius: '7px',
                    fontSize: '12px',
                    fontWeight: 500,
                    background: blocked ? 'rgba(239, 68, 68, 0.12)' : 'rgba(34, 197, 94, 0.1)',
                    border: blocked
                      ? '1px solid rgba(239, 68, 68, 0.32)'
                      : '1px solid rgba(34, 197, 94, 0.28)',
                    color: blocked ? '#f87171' : '#4ade80',
                    cursor: 'pointer',
                    transition: 'all 0.14s ease',
                  }}
                  title={blocked ? 'Đang khóa xoay tới model này — bấm để cho phép lại' : 'Đang cho phép xoay tới model này — bấm để khóa'}
                >
                  {blocked ? <Ban size={13} color="#f87171" /> : <CheckCircle2 size={13} color="#4ade80" />}
                  <span>{blocked ? 'Đã khóa xoay' : 'Cho phép xoay'}</span>
                </button>
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
};
