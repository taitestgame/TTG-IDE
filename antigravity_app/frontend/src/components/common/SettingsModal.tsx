// ============================================================================
// TỆP: frontend/src/components/common/SettingsModal.tsx
// MỤC ĐÍCH: Cửa sổ Cài đặt tổng thể của TTG IDE: quản lý Model, Xoay Model, MCP, Phím tắt, Giao diện và Dữ liệu.
// LIÊN KẾT: Tập trung toàn bộ cấu hình hệ thống và chia thành các tab chuyên biệt.
// ============================================================================

import NotchSettings from './NotchSettings';
import { WallpaperSettings } from './WallpaperSettings';
import type { WallpaperControls } from '../../services/wallpaper';
import { THEME_PRESETS } from '../../services/themes';
import React, { useState, useEffect, useRef } from 'react';
const DeveloperResearchTools = React.lazy(() => import('../experiments/DeveloperResearchTools'));
import {
  X,
  Cpu,
  Sliders,
  Palette,
  FileCode,
  Shield,
  Layers,
  Wrench,
  Terminal,
  GitBranch,
  Database,
  Keyboard,
  Check,
  RefreshCw,
  Plus,
  Trash2,
  ExternalLink,
  Search,
  Server,
  Globe,
  Radio,
  Download,
  Zap,
  CheckCircle2,
  AlertCircle,
  Edit2,
  Filter,
  Send,
  BarChart3,
  Activity,
  Smartphone,
  ChevronDown,
} from 'lucide-react';
import { MultiAIConfig, AIProviderConfig } from '../../types';
import { WailsService } from '../../services/wailsBridge';
import { getProviderNameForModel } from '../../services/providerUtils';
import ToggleSwitch from './ToggleSwitch';
import './WorkspaceDialogs.css';
import { useModalFocus } from './useModalFocus';
import { HarnessMonitor } from './HarnessMonitor';
import { ExtensionsSettings } from './ExtensionsSettings';
import { ToolsSettings } from './ToolsSettings';
import { MCPSettings } from './MCPSettings';
import { ModelRotationSettings } from './ModelRotationSettings';
import { BrandLogo } from './BrandLogo';

// [SettingsModalProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho bộ cài đặt hộp thoại (Modal) props | Liên kết: frontend/src/components/common/SettingsModal.tsx.
interface SettingsModalProps {
  isOpen: boolean;
  onClose: () => void;
  onRefreshModels?: () => void;
  selectedModel?: string;
  onSelectModel?: (modelId: string) => void;
  initialTab?: string;
  asWorkspace?: boolean;
  workspace?: string;
  wallpaper?: WallpaperControls;
}

type SettingsTab =
  | 'rotation'
  | 'providers'
  | 'appearance'
  | 'vibe'
  | 'mcp'
  | 'general'
  | 'editor'
  | 'agent'
  | 'multi_ai'
  | 'tools'
  | 'terminal'
  | 'git'
  | 'storage'
  | 'shortcuts'
  | 'usage'
  | 'telegram'
  | 'harness'
  | 'extensions';

// [PresetProvider] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho preset nhà cung cấp AI (Provider) | Liên kết: frontend/src/components/common/SettingsModal.tsx.
export interface PresetProvider {
  name: string;
  baseUrl: string;
  apiKey: string;
  desc: string;
  category: 'recommended' | 'local' | 'lpu' | 'global' | 'custom';
  badge: string;
  badgeColor: string;
  keyUrl?: string;
  keyUrlLabel?: string;
  recommendedModels?: string[];
}

const PRESET_PROVIDERS: PresetProvider[] = [
  // --- Khuyên Dùng (Recommended / Cline Standards) ---
  {
    name: 'OpenAI Compatible (Mặc định)',
    baseUrl: 'https://api.openai.com/v1',
    apiKey: '',
    desc: 'Cấu hình cho các endpoint hỗ trợ giao thức OpenAI.',
    category: 'recommended',
    badge: 'Mặc định',
    badgeColor: '#0ea5e9',
    keyUrl: 'https://platform.openai.com/api-keys',
    keyUrlLabel: 'OpenAI Platform',
    recommendedModels: ['gpt-4o', 'gpt-4o-mini', 'o3-mini'],
  },
  {
    name: 'Xingchi API (Responses)',
    baseUrl: 'https://api.xingchiapi.com/v1/responses',
    apiKey: '',
    desc: 'Gọi Xingchi qua OpenAI Responses API.',
    category: 'recommended',
    badge: 'Responses',
    badgeColor: '#0ea5e9',
  },
  {
    name: 'Google Gemini (Native AI Studio)',
    baseUrl: 'https://generativelanguage.googleapis.com/v1beta',
    apiKey: '',
    desc: 'API native của Google AI Studio. Sử dụng endpoint /v1beta.',
    category: 'recommended',
    badge: 'Google Native',
    badgeColor: '#4285F4',
    keyUrl: 'https://aistudio.google.com/apikey',
    keyUrlLabel: 'Google AI Studio',
    recommendedModels: ['gemini-2.5-flash', 'gemini-2.5-pro', 'gemini-2.0-flash'],
  },
  {
    name: 'Google Gemini (OpenAI Compat)',
    baseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai',
    apiKey: '',
    desc: 'Kết nối Gemini qua lớp tương thích OpenAI, với endpoint /v1beta/openai.',
    category: 'recommended',
    badge: 'Google OpenAI',
    badgeColor: '#34A853',
    keyUrl: 'https://aistudio.google.com/apikey',
    keyUrlLabel: 'Google AI Studio',
    recommendedModels: ['gemini-2.5-flash', 'gemini-2.0-flash'],
  },
  {
    name: 'Anthropic Claude (Official API)',
    baseUrl: 'https://api.anthropic.com/v1',
    apiKey: '',
    desc: 'Kết nối API Messages của Anthropic bằng API key của bạn.',
    category: 'recommended',
    badge: 'Claude Native',
    badgeColor: '#d97706',
    keyUrl: 'https://console.anthropic.com/settings/keys',
    keyUrlLabel: 'Anthropic Console',
    recommendedModels: ['claude-3-7-sonnet-20250219', 'claude-3-5-sonnet-20241022', 'claude-3-5-haiku-20241022'],
  },
  {
    name: 'DeepSeek Official API',
    baseUrl: 'https://api.deepseek.com/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'recommended',
    badge: 'DeepSeek',
    badgeColor: '#2563eb',
    keyUrl: 'https://platform.deepseek.com/api_keys',
    keyUrlLabel: 'DeepSeek Platform',
    recommendedModels: ['deepseek-chat', 'deepseek-reasoner'],
  },
  {
    name: 'OpenAI API Official',
    baseUrl: 'https://api.openai.com/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'recommended',
    badge: 'OpenAI',
    badgeColor: '#10b981',
    keyUrl: 'https://platform.openai.com/api-keys',
    keyUrlLabel: 'OpenAI Platform',
    recommendedModels: ['gpt-4o', 'gpt-4o-mini', 'o3-mini'],
  },
  {
    name: 'OpenRouter Gateway',
    baseUrl: 'https://openrouter.ai/api/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'recommended',
    badge: 'Gateway',
    badgeColor: '#8b5cf6',
    keyUrl: 'https://openrouter.ai/keys',
    keyUrlLabel: 'OpenRouter Keys',
  },

  // --- Chạy Cục Bộ (Local & Offline) ---
  {
    name: 'Ollama Local (:11434)',
    baseUrl: 'http://localhost:11434/v1',
    apiKey: 'ollama',
    desc: 'Kết nối máy chủ chạy trên máy tính. Khởi động dịch vụ trước khi sử dụng.',
    category: 'local',
    badge: 'Local Offline',
    badgeColor: '#22c55e',
  },
  {
    name: 'LM Studio Local (:1234)',
    baseUrl: 'http://localhost:1234/v1',
    apiKey: 'lm-studio',
    desc: 'Kết nối máy chủ chạy trên máy tính. Khởi động dịch vụ trước khi sử dụng.',
    category: 'local',
    badge: 'LM Studio',
    badgeColor: '#22c55e',
  },
  {
    name: 'vLLM / LocalAI (:8000)',
    baseUrl: 'http://localhost:8000/v1',
    apiKey: 'free',
    desc: 'Kết nối máy chủ chạy trên máy tính. Khởi động dịch vụ trước khi sử dụng.',
    category: 'local',
    badge: 'Local Server',
    badgeColor: '#10b981',
  },
  {
    name: 'LiteLLM Proxy (:4000)',
    baseUrl: 'http://localhost:4000/v1',
    apiKey: 'sk-litellm',
    desc: 'Kết nối máy chủ chạy trên máy tính. Khởi động dịch vụ trước khi sử dụng.',
    category: 'local',
    badge: 'Proxy',
    badgeColor: '#6366f1',
  },
  {
    name: 'OpenCode Free Bridge (:5050)',
    baseUrl: 'http://127.0.0.1:5050/v1',
    apiKey: 'free',
    desc: 'Kết nối máy chủ chạy trên máy tính. Khởi động dịch vụ trước khi sử dụng.',
    category: 'local',
    badge: 'Built-in Free',
    badgeColor: '#14b8a6',
  },

  // --- Siêu Tốc LPUs (High Speed Cloud) ---
  {
    name: 'Groq Cloud LPU',
    baseUrl: 'https://api.groq.com/openai/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'lpu',
    badge: '500+ t/s',
    badgeColor: '#f97316',
    keyUrl: 'https://console.groq.com/keys',
    keyUrlLabel: 'Groq Console',
  },
  {
    name: 'Cerebras Cloud',
    baseUrl: 'https://api.cerebras.ai/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'lpu',
    badge: '2000 t/s',
    badgeColor: '#e11d48',
    keyUrl: 'https://cloud.cerebras.ai',
    keyUrlLabel: 'Cerebras Cloud',
  },
  {
    name: 'Together AI',
    baseUrl: 'https://api.together.xyz/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'lpu',
    badge: 'Together',
    badgeColor: '#06b6d4',
    keyUrl: 'https://api.together.ai/settings/api-keys',
    keyUrlLabel: 'Together AI',
  },
  {
    name: 'SiliconFlow (SiliconCloud)',
    baseUrl: 'https://api.siliconflow.cn/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'lpu',
    badge: 'SiliconFlow',
    badgeColor: '#3b82f6',
    keyUrl: 'https://cloud.siliconflow.cn/account/ak',
    keyUrlLabel: 'SiliconCloud',
  },
  {
    name: 'Fireworks AI',
    baseUrl: 'https://api.fireworks.ai/inference/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'lpu',
    badge: 'Fireworks',
    badgeColor: '#ec4899',
    keyUrl: 'https://fireworks.ai/account/api-keys',
    keyUrlLabel: 'Fireworks Console',
  },

  // --- Quốc Tế & Doanh Nghiệp (Global & Enterprise) ---
  {
    name: 'xAI Grok API',
    baseUrl: 'https://api.x.ai/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'global',
    badge: 'xAI Grok',
    badgeColor: '#e2e8f0',
    keyUrl: 'https://console.x.ai',
    keyUrlLabel: 'xAI Console',
  },
  {
    name: 'Mistral AI',
    baseUrl: 'https://api.mistral.ai/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'global',
    badge: 'Mistral',
    badgeColor: '#f59e0b',
    keyUrl: 'https://console.mistral.ai/api-keys',
    keyUrlLabel: 'Mistral Console',
  },
  {
    name: 'Perplexity AI',
    baseUrl: 'https://api.perplexity.ai',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'global',
    badge: 'Perplexity',
    badgeColor: '#0284c7',
    keyUrl: 'https://www.perplexity.ai/settings/api',
    keyUrlLabel: 'Perplexity Settings',
  },
  {
    name: 'Alibaba Qwen (DashScope)',
    baseUrl: 'https://dashscope-intl.aliyuncs.com/compatible-mode/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'global',
    badge: 'Alibaba Qwen',
    badgeColor: '#ea580c',
    keyUrl: 'https://dashscope.console.aliyun.com',
    keyUrlLabel: 'DashScope Console',
  },
  {
    name: 'Moonshot Kimi',
    baseUrl: 'https://api.moonshot.cn/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'global',
    badge: 'Moonshot Kimi',
    badgeColor: '#38bdf8',
    keyUrl: 'https://platform.moonshot.cn/console/api-keys',
    keyUrlLabel: 'Moonshot Console',
  },
  {
    name: 'Cloudflare Workers AI',
    baseUrl: 'https://api.cloudflare.com/client/v4/accounts/{account_id}/ai/v1',
    apiKey: '',
    desc: 'Kết nối bằng endpoint và API key của nhà cung cấp.',
    category: 'global',
    badge: 'Cloudflare',
    badgeColor: '#f97316',
    keyUrl: 'https://dash.cloudflare.com',
    keyUrlLabel: 'Cloudflare Dash',
  },
  {
    name: 'Custom Endpoint',
    baseUrl: '',
    apiKey: '',
    desc: 'Nhập endpoint và thông tin xác thực của hạ tầng bạn đang dùng.',
    category: 'custom',
    badge: 'Tùy chỉnh',
    badgeColor: '#a1a1aa',
  },
];

function WorkspaceTerminalAccess({ workspace }: { workspace: string }) {
  const [trusted, setTrusted] = useState<boolean | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    let active = true;
    void WailsService.getVibeExecutionMode(workspace).then((mode) => {
      if (active) setTrusted(mode === 'trusted_developer');
    }).catch(() => {
      if (active) setError('Không đọc được quyền terminal của workspace.');
    });
    return () => { active = false; };
  }, [workspace]);

  const setTerminalAccess = async (enabled: boolean) => {
    setSaving(true);
    setError('');
    try {
      await WailsService.setVibeExecutionMode(workspace, enabled ? 'trusted_developer' : 'sandbox');
      setTrusted(enabled);
    } catch (err) {
      setError(String(err));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section style={{ marginBottom: 20 }}>
      <ToggleSwitch
        checked={trusted !== true}
        disabled={trusted === null || saving}
        label="Sandbox cho terminal Vibe"
        description="Tắt để cho Vibe chạy bằng quyền tài khoản Windows của bạn, kể cả truy cập mạng và tệp ngoài workspace. Bật lại sẽ dừng các tiến trình được mở bằng quyền này."
        onChange={(sandboxEnabled) => { void setTerminalAccess(!sandboxEnabled); }}
      />
      <p>{workspace}</p>
      {error && <p role="alert">{error}</p>}
    </section>
  );
}

export const SettingsModal: React.FC<SettingsModalProps> = ({
  isOpen,
  onClose,
  onRefreshModels,
  selectedModel,
  onSelectModel,
  initialTab = 'providers',
  asWorkspace = false,
  workspace,
  wallpaper,
}) => {
  const [activeTab, setActiveTab] = useState<SettingsTab>(
    (initialTab === 'vibe' ? 'appearance' : initialTab as SettingsTab) || 'providers'
  );
  const [developerMode, setDeveloperMode] = useState(false);

  useEffect(() => {
    if (initialTab) {
      setActiveTab((initialTab === 'vibe' ? 'appearance' : initialTab) as SettingsTab);
    }
  }, [initialTab, isOpen]);

  // AI Providers & Models State
  const [models, setModels] = useState<MultiAIConfig[]>([]);
  const [providers, setProviders] = useState<AIProviderConfig[]>([]);
  const [selectedProviderId, setSelectedProviderId] = useState<string>('active_models'); // 'active_models' or provider.id

  // Search & Filter in Models Pane
  const [modelSearchQuery, setModelSearchQuery] = useState('');
  const [modelTypeFilter, setModelTypeFilter] = useState<'all' | 'free' | 'added' | 'not_added'>('all');

  // Scanning State (per provider)
  const [scanningId, setScanningId] = useState<string | null>(null);
  const [scannedMap, setScannedMap] = useState<Record<string, string[]>>({});
  const [scanErrorMap, setScanErrorMap] = useState<Record<string, string>>({});

  // Add / Edit Provider Modal State
  const [showAddProvider, setShowAddProvider] = useState(false);
  const [providerSaving, setProviderSaving] = useState(false);
  const [providerSaveError, setProviderSaveError] = useState('');
  const [editingProviderObj, setEditingProviderObj] = useState<AIProviderConfig | null>(null);
  const [providerPreset, setProviderPreset] = useState(PRESET_PROVIDERS[0].name);
  const [provName, setProvName] = useState(PRESET_PROVIDERS[0].name);
  const [provBaseUrl, setProvBaseUrl] = useState(PRESET_PROVIDERS[0].baseUrl);
  const [provApiKey, setProvApiKey] = useState(PRESET_PROVIDERS[0].apiKey);
  const [provDesc, setProvDesc] = useState(PRESET_PROVIDERS[0].desc);
  const [presetSearch, setPresetSearch] = useState('');
  const [isPresetDropdownOpen, setIsPresetDropdownOpen] = useState(false);

  // Edit Provider Name State
  const [editingProviderId, setEditingProviderId] = useState<string | null>(null);
  const [editProvName, setEditProvName] = useState('');

  const [ragError,setRagError] = useState('');
  const [tgRagEnabled, setTgRagEnabled] = useState(true);
  // Telegram Bot Gateway State with Persistence
  const [tgBotToken, setTgBotToken] = useState<string>(() => localStorage.getItem('ttgide_telegram_token') || '');
  const [tgAllowedUsers, setTgAllowedUsers] = useState<string>(() => localStorage.getItem('ttgide_telegram_allowed_users') || '');
  const [tgSelectedModel, setTgSelectedModel] = useState<string>(() => localStorage.getItem('ttgide_telegram_model') || '');
  const [tgAutoStart, setTgAutoStart] = useState<boolean>(() => localStorage.getItem('ttgide_telegram_auto_start') !== 'false');
  const [tgStatus, setTgStatus] = useState<{ running: boolean; botUsername?: string; authorizedUsers?: string[]; lastError?: string }>({ running: false });
  const [isTgLoading, setIsTgLoading] = useState(false);

  // Persistent Toggle States for General and Editor Tabs
  const [autoScroll, setAutoScroll] = useState<boolean>(() => localStorage.getItem('ttgide_auto_scroll') !== 'false');
  const [soundEnabled, setSoundEnabled] = useState<boolean>(() => localStorage.getItem('ttgide_sound_enabled') === 'true');
  const [quickCopy, setQuickCopy] = useState<boolean>(() => localStorage.getItem('ttgide_quick_copy') !== 'false');

  // Daily Model Usage State (Hermes Token Tracking)
  const [dailyUsage, setDailyUsage] = useState<Array<{ provider: string; model: string; requests: number; promptTokens: number; completionTokens: number; totalTokens?: number; costUsd?: number; date?: string }>>([]);
  const [isLoadingUsage, setIsLoadingUsage] = useState(false);

  // Add Manual Model Form State
  const [showAddManualModel, setShowAddManualModel] = useState(false);

  const [manualModelName, setManualModelName] = useState('');
  const [manualDisplayName, setManualDisplayName] = useState('');
  const [manualModelId, setManualModelId] = useState('');

  // General Settings
  const [startupMode, setStartupMode] = useState('vibe');
  const [activeThemeId, setActiveThemeId] = useState<string>(() => {
    return localStorage.getItem('ttgide_theme_color') || 'obsidian';
  });
  const [customBg, setCustomBg] = useState<string>(() => {
    return localStorage.getItem('ttgide_custom_bg') || '#141415';
  });
  const [customSurface, setCustomSurface] = useState<string>(() => {
    return localStorage.getItem('ttgide_custom_surface') || '#18181b';
  });
  const [customBorder, setCustomBorder] = useState<string>(() => {
    return localStorage.getItem('ttgide_custom_border') || '#27272a';
  });
  const [customAccent, setCustomAccent] = useState<string>(() => {
    return localStorage.getItem('ttgide_custom_accent') || '#38bdf8';
  });
  const [themeError,setThemeError] = useState('');
  const themeSaving=useRef(false);
  const [themeApplied, setThemeApplied] = useState(false);

  // Nạp cấu hình chủ đề bền vững từ SQLite backend khi mở Modal
  useEffect(() => {
    const loadFromDb = async () => {
      try {
        const [dbTheme, dbBg, dbSurface, dbBorder, dbAccent] = await Promise.all([
          WailsService.getSetting('ttgide_theme_color'),
          WailsService.getSetting('ttgide_custom_bg'),
          WailsService.getSetting('ttgide_custom_surface'),
          WailsService.getSetting('ttgide_custom_border'),
          WailsService.getSetting('ttgide_custom_accent'),
        ]);
        if (dbTheme) setActiveThemeId(dbTheme);
        if (dbBg) setCustomBg(dbBg);
        if (dbSurface) setCustomSurface(dbSurface);
        if (dbBorder) setCustomBorder(dbBorder);
        if (dbAccent) setCustomAccent(dbAccent);
      } catch (e) {}
    };
    loadFromDb();
  }, []);

  const autoHarmonizeColors = (baseBgHex: string) => {
    const res = /^#?([a-f\d]{2})([a-f\d]{2})([a-f\d]{2})$/i.exec(baseBgHex);
    if (!res) return null;
    const r = parseInt(res[1], 16);
    const g = parseInt(res[2], 16);
    const b = parseInt(res[3], 16);
    const lum = (0.299 * r + 0.587 * g + 0.114 * b) / 255;
    const clamp = (v: number) => Math.max(0, Math.min(255, Math.round(v)));
    const toHex = (cr: number, cg: number, cb: number) =>
      '#' + [cr, cg, cb].map((x) => clamp(x).toString(16).padStart(2, '0')).join('').toUpperCase();

    let surface: string;
    let border: string;
    let accent: string;

    if (lum > 0.4) {
      surface = toHex(r * 0.92, g * 0.92, b * 0.92);
      border = toHex(r * 0.78, g * 0.78, b * 0.78);
      accent = '#0284C7';
    } else {
      surface = toHex(Math.min(255, r * 1.35 + 10), Math.min(255, g * 1.35 + 10), Math.min(255, b * 1.35 + 10));
      border = toHex(Math.min(255, r * 1.75 + 20), Math.min(255, g * 1.75 + 20), Math.min(255, b * 1.75 + 20));
      accent = toHex(Math.min(255, 255 - r * 0.4), Math.min(255, 180 + g * 0.3), 255);
    }
    return { surface, border, accent };
  };

  const handleApplyTheme = async (
    themeIdToApply?: string,
    bgVal?: string,
    surfaceVal?: string,
    borderVal?: string,
    accentVal?: string
  ) => {
    const targetThemeId = (themeIdToApply && themeIdToApply !== 'undefined') ? themeIdToApply : (activeThemeId || 'obsidian');
    const targetBg = bgVal || customBg;
    const targetSurface = surfaceVal || customSurface;
    const targetBorder = borderVal || customBorder;
    const targetAccent = accentVal || customAccent;

    if(themeSaving.current)return;
    themeSaving.current=true;setThemeError('');
    try {
    // 2. Lưu vào SQLite qua Wails Service để không bao giờ bị mất khi khởi động lại ứng dụng
    await Promise.all([
      WailsService.saveSetting('ttgide_theme_color', targetThemeId),
      WailsService.saveSetting('ttgide_custom_bg', targetBg),
      WailsService.saveSetting('ttgide_custom_surface', targetSurface),
      WailsService.saveSetting('ttgide_custom_border', targetBorder),
      WailsService.saveSetting('ttgide_custom_accent', targetAccent),
    ]);

    // 1. Lưu vào localStorage
    localStorage.setItem('ttgide_theme_color', targetThemeId);
    localStorage.setItem('ttgide_custom_bg', targetBg);
    localStorage.setItem('ttgide_custom_surface', targetSurface);
    localStorage.setItem('ttgide_custom_border', targetBorder);
    localStorage.setItem('ttgide_custom_accent', targetAccent);

    setActiveThemeId(targetThemeId);setCustomBg(targetBg);setCustomSurface(targetSurface);setCustomBorder(targetBorder);setCustomAccent(targetAccent);
    document.documentElement.style.setProperty('--ag-bg-base', targetBg);
    document.documentElement.style.setProperty('--ag-bg-surface', targetSurface);
    document.documentElement.style.setProperty('--ag-bg-sidebar', targetSurface);
    document.documentElement.style.setProperty('--ag-bg-activity', targetBg);
    document.documentElement.style.setProperty('--ag-bg-card', targetSurface);
    document.documentElement.style.setProperty('--ag-bg-input', targetSurface);
    document.documentElement.style.setProperty('--ag-border', targetBorder);
    document.documentElement.style.setProperty('--ag-border-subtle', targetBorder);
    document.documentElement.style.setProperty('--ag-border-strong', targetBorder);
    document.documentElement.style.setProperty('--ag-blue', targetAccent);
    document.documentElement.style.setProperty('--ag-blue-light', targetAccent);
    document.documentElement.style.setProperty('--ag-blue-hover', targetAccent);
    document.body.style.backgroundColor = targetBg;

    window.dispatchEvent(
      new CustomEvent('ttgide_theme_updated', {
        detail: {
          id: targetThemeId,
          bg: targetBg,
          surface: targetSurface,
          border: targetBorder,
          accent: targetAccent,
        },
      })
    );

    setThemeApplied(true);
    setTimeout(() => setThemeApplied(false), 2500);
    } catch(error) {setThemeError(String(error));} finally {themeSaving.current=false;}
  };
  const [tabSize, setTabSize] = useState('2');
  const [wordWrap, setWordWrap] = useState('on');
  const [multiAIStrategy, setMultiAIStrategy] = useState('sequential');
  const [concurrencyLimit, setConcurrencyLimit] = useState('3');
  const [savedNotice, setSavedNotice] = useState<string | null>(null);
  const [isTestingBridge, setIsTestingBridge] = useState(false);
  const [isRefreshingAll, setIsRefreshingAll] = useState(false);
  const [vibeToolbarEnabled, setVibeToolbarEnabled] = useState<boolean>(() => {
    return localStorage.getItem('ttgide_show_vibe_toolbar') !== 'false';
  });

  // Load models, providers & settings on mount / open
  useEffect(() => {
    if (!isOpen) return;

    const loadSettings = async () => {
      try {
        const [loadedModels, loadedProviders] = await Promise.all([
          WailsService.getAIModels(),
          WailsService.getAIProviders(),
        ]);
        setModels(loadedModels);
        setProviders(loadedProviders);

        // Load cached scanned models from localStorage
        const cachedScans = localStorage.getItem('ttgide_scanned_models');
        if (cachedScans) {
          try {
            setScannedMap(JSON.parse(cachedScans));
          } catch (e) {}
        }

        const savedMode = await WailsService.getSetting('startup_mode');
        if (savedMode) setStartupMode(savedMode);

        const savedStrat = await WailsService.getSetting('multi_ai_strategy');
        if (savedStrat) setMultiAIStrategy(savedStrat);

        const savedConc = await WailsService.getSetting('concurrency_limit');
        if (savedConc) setConcurrencyLimit(savedConc);

        const savedTgToken = await WailsService.getSetting('telegram_bot_token');
        if (savedTgToken) setTgBotToken(savedTgToken);
        const savedTgUsers = await WailsService.getSetting('telegram_allowed_users');
        if (savedTgUsers) setTgAllowedUsers(savedTgUsers);
        const savedRag = await WailsService.getSetting('telegram_rag_enabled');
        setTgRagEnabled(savedRag !== 'false');
        const savedTgModel = await WailsService.getSetting('telegram_model_id');
        if (savedTgModel) setTgSelectedModel(savedTgModel);
        const savedTgAutoStart = await WailsService.getSetting('telegram_auto_start');
        if (savedTgAutoStart !== null && savedTgAutoStart !== undefined && savedTgAutoStart !== '') {
          setTgAutoStart(savedTgAutoStart !== 'false');
        }

        const savedVibeToolbar = await WailsService.getSetting('vibe_toolbar');
        if (savedVibeToolbar) setVibeToolbarEnabled(savedVibeToolbar !== 'false');
        const savedAutoScroll = await WailsService.getSetting('auto_scroll');
        if (savedAutoScroll) setAutoScroll(savedAutoScroll !== 'false');
        const savedSound = await WailsService.getSetting('sound_enabled');
        if (savedSound) setSoundEnabled(savedSound === 'true');
        const savedQuickCopy = await WailsService.getSetting('quick_copy');
        if (savedQuickCopy) setQuickCopy(savedQuickCopy !== 'false');
      } catch (e) {
        console.error('Lỗi nạp cài đặt:', e);
      }
    };

    loadSettings();
  }, [isOpen]);

  useEffect(() => {
    if (activeTab === 'telegram') {
      WailsService.getTelegramGatewayStatus().then(st => setTgStatus(st || { running: false })).catch(() => {});
    }
    if (activeTab === 'usage') {
      setIsLoadingUsage(true);
      WailsService.getDailyModelUsage().then(u => {
        setDailyUsage(u || []);
        setIsLoadingUsage(false);
      }).catch(() => setIsLoadingUsage(false));
    }
  }, [activeTab]);

  const dialogRef = useModalFocus(isOpen, onClose);
  const providerDialogRef = useModalFocus(isOpen && showAddProvider, () => setShowAddProvider(false));
  const modelDialogRef = useModalFocus(isOpen && showAddManualModel, () => setShowAddManualModel(false));
  if (!isOpen) return null;

  const notifySave = (msg: string) => {
    setSavedNotice(msg);
    setTimeout(() => setSavedNotice(null), 3500);
  };

  const handleStartTelegram = async () => {
    if (!tgBotToken.trim()) {
      notifySave('Vui lòng nhập Bot Token từ @BotFather');
      return;
    }
    if (!tgSelectedModel.trim()) {
      notifySave('Vui lòng chọn model riêng cho Telegram');
      return;
    }
    // Save to localStorage & SQLite immediately so it never resets
    localStorage.setItem('ttgide_telegram_token', tgBotToken);
    localStorage.setItem('ttgide_telegram_allowed_users', tgAllowedUsers);
    localStorage.setItem('ttgide_telegram_model', tgSelectedModel);
    await Promise.all([
      WailsService.saveSetting('telegram_bot_token', tgBotToken),
      WailsService.saveSetting('telegram_allowed_users', tgAllowedUsers),
      WailsService.saveSetting('telegram_model_id', tgSelectedModel),
    ]);

    setIsTgLoading(true);
    try {
      const users = tgAllowedUsers.split(',').map(s => s.trim()).filter(Boolean);
      const res = await WailsService.startTelegramGateway(tgBotToken, users);
      notifySave(res || 'Đã khởi động Telegram Bot Gateway!');
      const st = await WailsService.getTelegramGatewayStatus();
      setTgStatus(st || { running: true });
    } catch (err: any) {
      notifySave(`Lỗi: ${err?.message || err}`);
    } finally {
      setIsTgLoading(false);
    }
  };

  const handleStopTelegram = async () => {
    setIsTgLoading(true);
    try {
      await WailsService.stopTelegramGateway();
      notifySave('Đã dừng Telegram Bot Gateway');
      const st = await WailsService.getTelegramGatewayStatus();
      setTgStatus(st || { running: false });
    } catch (err: any) {
      notifySave(`Lỗi: ${err?.message || err}`);
    } finally {
      setIsTgLoading(false);
    }
  };

  // Test OpenCode local bridge connection (:5050)
  const handleTestBridge = async () => {
    setIsTestingBridge(true);
    try {
      const fetched = await WailsService.fetchAvailableModels('http://127.0.0.1:5050/v1');
      notifySave(`✅ Kết nối thành công! Nhận diện ${fetched.length} model từ Free Bridge (:5050)`);
    } catch (e: any) {
      notifySave(`❌ Lỗi kết nối Bridge: ${e?.message || e}`);
    } finally {
      setIsTestingBridge(false);
    }
  };

  // Preset Selection for Add Provider
  const handleSelectPreset = (presetName: string) => {
    setProviderPreset(presetName);
    const p = PRESET_PROVIDERS.find((item) => item.name === presetName);
    if (p) {
      setProvName(p.name);
      setProvBaseUrl(p.baseUrl);
      setProvApiKey(p.apiKey);
      setProvDesc(p.desc);
    }
  };

  // Open Edit Provider Modal
  const handleOpenEditProvider = (p: AIProviderConfig) => {
    setIsPresetDropdownOpen(false);
    setPresetSearch('');
    setEditingProviderObj(p);
    setProviderPreset(PRESET_PROVIDERS.find((preset) => preset.baseUrl === p.baseUrl)?.name || 'Custom Endpoint');
    setProvName(p.name);
    setProvBaseUrl(p.baseUrl);
    setProvApiKey(p.apiKey && p.apiKey !== 'free' ? p.apiKey : '');
    setProvDesc(p.description || '');
    setProviderSaveError('');
    setShowAddProvider(true);
  };

  // Save new or edited Provider
  const handleSaveProvider = async (scanAfterSave: boolean = true) => {
    if (providerSaving || !provName.trim() || !provBaseUrl.trim()) return;
    setProviderSaving(true);
    setProviderSaveError('');
    try {
      const targetProv: AIProviderConfig = {
        ...(editingProviderObj || { id: `prov_${Date.now()}` }),
        name: provName.trim(),
        baseUrl: provBaseUrl.trim().replace(/\/+$/, '').replace(/\/models\/?$/i, ''),
        apiKey: provApiKey.trim() || 'free',
        description: provDesc.trim(),
      };
      let endpoint: URL;
      try { endpoint = new URL(targetProv.baseUrl); }
      catch { throw new Error('Endpoint không hợp lệ. Hãy nhập địa chỉ http:// hoặc https:// đầy đủ.'); }
      if (endpoint.protocol !== 'http:' && endpoint.protocol !== 'https:') throw new Error('Endpoint phải bắt đầu bằng http:// hoặc https://');
      const updated = editingProviderObj
        ? providers.map((provider) => provider.id === editingProviderObj.id ? targetProv : provider)
        : [...providers.filter((provider) => provider.baseUrl !== targetProv.baseUrl), targetProv];
      await WailsService.saveAIProviders(updated);
      setProviders(updated);
      notifySave(`Đã lưu nhà cung cấp: ${targetProv.name}`);
      setShowAddProvider(false);
      setSelectedProviderId(targetProv.id);
      setEditingProviderObj(null);
      if (scanAfterSave) void handleScanProvider(targetProv);
    } catch (error: any) {
      setProviderSaveError(`Không lưu được cấu hình: ${error?.message || error}`);
    } finally {
      setProviderSaving(false);
    }
  };

  // Rename Provider
  const handleSaveRenameProvider = async (providerId: string) => {
    if (!editProvName.trim()) return;
    const updated = providers.map((p) => (p.id === providerId ? { ...p, name: editProvName.trim() } : p));
    setProviders(updated);
    await WailsService.saveAIProviders(updated);
    setEditingProviderId(null);
    notifySave('Đã đổi tên Provider thành công!');
  };

  // Delete Provider
  const handleDeleteProvider = async (id: string) => {
    const provToDelete = providers.find((p) => p.id === id);
    const updated = providers.filter((p) => p.id !== id);
    setProviders(updated);
    await WailsService.saveAIProviders(updated);

    // Xóa toàn bộ model thuộc về Provider đã xóa này để không bị rác danh sách
    if (provToDelete) {
      const remainingModels = models.filter(
        (m) =>
          m.providerId !== id &&
          (!m.baseUrl || m.baseUrl.replace(/\/+$/, '') !== provToDelete.baseUrl.replace(/\/+$/, ''))
      );
      if (remainingModels.length !== models.length) {
        await WailsService.saveAIModels(remainingModels);
        setModels(remainingModels);
        onRefreshModels?.();
      }
    }

    if (selectedProviderId === id) {
      setSelectedProviderId('active_models');
    }
    notifySave(`Đã xóa Provider: ${provToDelete?.name || id}`);
  };

  // Scan models from a Provider endpoint
  const handleScanProvider = async (provider: AIProviderConfig) => {
    setScanningId(provider.id);
    setScanErrorMap((prev) => ({ ...prev, [provider.id]: '' }));
    try {
      const cleanUrl = provider.baseUrl.trim().replace(/\/+$/, '').replace(/\/models\/?$/i, '');
      const fetched = await WailsService.fetchAvailableModels(cleanUrl, provider.apiKey);
      if (!fetched || fetched.length === 0) {
        setScanErrorMap((prev) => ({ ...prev, [provider.id]: 'Không tìm thấy model nào từ API endpoint này.' }));
      } else {
        const nextScanned = { ...scannedMap, [provider.id]: fetched };
        setScannedMap(nextScanned);
        localStorage.setItem('ttgide_scanned_models', JSON.stringify(nextScanned));
        notifySave(`Đã quét được ${fetched.length} model từ ${provider.name}!`);
      }
    } catch (err: any) {
      setScanErrorMap((prev) => ({ ...prev, [provider.id]: `Lỗi: ${err?.message || err}` }));
    } finally {
      setScanningId(null);
    }
  };

  // Import single model from scanned list (tạo ID riêng theo Provider để không bị đè nhau)
  const handleImportSingleModel = async (provider: AIProviderConfig, modelName: string) => {
    const cleanModel = modelName.trim();
    const cleanUrl = provider.baseUrl.trim().replace(/\/+$/, '').replace(/\/models\/?$/i, '');
    const uniqueId = `${provider.id}_${cleanModel}`;
    const cfg: MultiAIConfig = {
      id: uniqueId,
      name: `${cleanModel} (${provider.name})`,
      baseUrl: cleanUrl,
      apiKey: provider.apiKey || 'free',
      model: cleanModel,
      providerId: provider.id,
      providerName: provider.name,
    };

    const updated = await WailsService.addAIModel(cfg);
    setModels(updated);
    notifySave(`Đã thêm model: ${cleanModel} từ ${provider.name}`);
    onRefreshModels?.();
  };

  // Import all filtered/scanned models from provider
  const handleImportModelsList = async (provider: AIProviderConfig, list: string[]) => {
    if (list.length === 0) return;

    const cleanUrl = provider.baseUrl.trim().replace(/\/+$/, '').replace(/\/models\/?$/i, '');
    const newItems: MultiAIConfig[] = list.map((mName) => {
      const cleanModel = mName.trim();
      return {
        id: `${provider.id}_${cleanModel}`,
        name: `${cleanModel} (${provider.name})`,
        baseUrl: cleanUrl,
        apiKey: provider.apiKey || 'free',
        model: cleanModel,
        providerId: provider.id,
        providerName: provider.name,
      };
    });

    const map = new Map<string, MultiAIConfig>();
    models.forEach((m) => map.set(m.id, m));
    newItems.forEach((m) => map.set(m.id, m));
    const merged = Array.from(map.values());

    const updated = await WailsService.saveAIModels(merged);
    setModels(updated);
    notifySave(`Đã thêm ${newItems.length} model từ ${provider.name} vào IDE!`);
    onRefreshModels?.();
  };

  // Manual Add Model (with autofill)
  const handleManualModelChange = (raw: string) => {
    setManualModelName(raw);
    if (!manualDisplayName || manualDisplayName === manualModelName) {
      setManualDisplayName(raw);
    }
    if (!manualModelId || manualModelId === manualModelName.replace(/[^a-zA-Z0-9_-]/g, '-')) {
      setManualModelId(raw.replace(/[^a-zA-Z0-9_-]/g, '-'));
    }
  };

  const handleSaveManualModel = async () => {
    if (!manualModelName.trim()) {
      notifySave('⚠️ Vui lòng nhập tên Model');
      return;
    }

    const currentProv = providers.find((p) => p.id === selectedProviderId) || providers[0] || {
      id: 'default',
      baseUrl: 'http://127.0.0.1:5050/v1',
      apiKey: 'free',
      name: 'Bridge',
    };

    const finalId = (manualModelId.trim() || manualModelName.trim()).replace(/[^a-zA-Z0-9_-]/g, '-');
    const finalName = manualDisplayName.trim() || manualModelName.trim();

    const cfg: MultiAIConfig = {
      id: finalId,
      name: finalName,
      baseUrl: currentProv.baseUrl,
      apiKey: currentProv.apiKey || 'free',
      model: manualModelName.trim(),
      providerId: currentProv.id,
    };

    const updated = await WailsService.addAIModel(cfg);
    setModels(updated);
    setShowAddManualModel(false);
    setManualModelName('');
    setManualDisplayName('');
    setManualModelId('');
    notifySave(`Đã thêm model: ${cfg.name}`);
    onRefreshModels?.();
  };

  // Delete model
  const handleDeleteModel = async (id: string) => {
    const updated = await WailsService.removeAIModel(id);
    setModels(updated);
    notifySave(`Đã gỡ model khỏi IDE`);
    onRefreshModels?.();
  };

  // General Settings Save
  const handleSaveGeneralSetting = async (key: string, val: string) => {
    await WailsService.saveSetting(key, val);
    notifySave(`Đã lưu thiết lập ${key}`);
  };

  // Currently selected Provider in left sub-list
  const activeProvider = providers.find((p) => p.id === selectedProviderId);
  const activeScannedList = activeProvider ? scannedMap[activeProvider.id] || [] : [];
  const activeScanError = activeProvider ? scanErrorMap[activeProvider.id] : '';
  const isCurrentlyScanning = activeProvider ? scanningId === activeProvider.id : false;

  // Filtered Scanned Models
  const filteredScannedModels = activeScannedList.filter((mId) => {
    const q = modelSearchQuery.toLowerCase();
    const matchesSearch = !q || mId.toLowerCase().includes(q);
    const isAdded = models.some((m) => m.id === mId || m.model === mId);
    const isFree = mId.toLowerCase().includes(':free') || mId.toLowerCase().includes('free');

    if (modelTypeFilter === 'added') return matchesSearch && isAdded;
    if (modelTypeFilter === 'not_added') return matchesSearch && !isAdded;
    if (modelTypeFilter === 'free') return matchesSearch && isFree;
    return matchesSearch;
  });

  // Filtered Active Models
  const filteredActiveModels = models.filter((m) => {
    const q = modelSearchQuery.toLowerCase();
    const matchesSearch =
      !q ||
      m.name.toLowerCase().includes(q) ||
      m.id.toLowerCase().includes(q) ||
      m.model.toLowerCase().includes(q) ||
      m.baseUrl.toLowerCase().includes(q);

    const isFree = m.baseUrl.includes('5050') || m.apiKey === 'free' || m.id.includes('free');
    if (modelTypeFilter === 'free') return matchesSearch && isFree;
    return matchesSearch;
  });

  return (
    <div
      className={asWorkspace ? 'settings-workspace-host' : 'workspace-dialog-backdrop settings-backdrop'}
      data-testid={asWorkspace ? 'settings-workspace' : 'settings-modal'}
      style={asWorkspace ? { width: '100%', height: '100%', display: 'flex', flexDirection: 'column', background: 'var(--ttg-bg-base)', overflow: 'hidden' } : { position: 'fixed', inset: 0, zIndex: 10000, display: 'flex', alignItems: 'center', justifyContent: 'center', background: 'var(--ttg-bg-backdrop)' }}
    >
      <div
        ref={asWorkspace ? undefined : dialogRef}
        className="settings-workspace"
        role={asWorkspace ? "region" : "dialog"}
        aria-modal={asWorkspace ? undefined : "true"}
        aria-labelledby="settings-title"
        style={asWorkspace ? { width: '100%', height: '100%', background: 'var(--ttg-bg-base)', display: 'flex', flexDirection: 'column', overflow: 'hidden', color: 'var(--ttg-text-primary)' } : { width: 'min(1320px, 100%)', maxWidth: '96vw', height: 'min(860px, 100%)', maxHeight: '94vh', background: 'var(--ttg-bg-surface)', border: '1px solid var(--ttg-border-default)', borderRadius: '10px', boxShadow: 'var(--ttg-shadow-lg)', display: 'flex', flexDirection: 'column', overflow: 'hidden', color: 'var(--ttg-text-primary)' }}
      >
        <div className="workspace-dialog-header" style={{ padding: '14px 20px', borderBottom: '1px solid var(--ttg-border-subtle)', display: 'flex', alignItems: 'center', justifyContent: 'space-between', background: 'var(--ttg-bg-base)', flexShrink: 0 }}>
          <h2 id="settings-title" style={{ margin: 0, fontSize: 15, fontWeight: 600 }}>Cài đặt</h2>
          <button type="button" className="ttg-btn ttg-btn-ghost" onClick={onClose} aria-label={asWorkspace ? 'Quay lại không gian trước' : 'Đóng cài đặt'}>
            {asWorkspace ? <span>Quay lại</span> : <X size={15} />}
          </button>
        </div>

                {/* Modal Body */}
        <div className="settings-body" style={{ display: 'flex', flex: 1, overflow: 'hidden' }}>
          {/* Main Left Sidebar */}
          <nav className="settings-navigation" aria-label="Nhóm cài đặt"
            style={{
              width: '210px',
              borderRight: '1px solid rgba(255, 255, 255, 0.08)',
              background: 'var(--ag-bg-base, rgba(20, 20, 22, 0.6))',
              padding: '12px 8px',
              display: 'flex',
              flexDirection: 'column',
              gap: '4px',
              overflowY: 'auto',
            }}
          >
            {[
              { group: 'MÔ HÌNH & KẾT NỐI', tabs: [{ id: 'providers', label: 'Nhà cung cấp & model', detail: `${models.length}` }, { id: 'usage', label: 'Sử dụng & chi phí' }, { id: 'telegram', label: 'Telegram' }, { id: 'mcp', label: 'Máy chủ MCP' }, { id: 'extensions', label: 'Gói mở rộng' }, { id: 'tools', label: 'Công cụ' }, { id: 'rotation', label: 'Xoay Model' }, { id: 'multi_ai', label: 'Điều phối nhiều model' }] },
              { group: 'KHÔNG GIAN LÀM VIỆC', tabs: [{ id: 'harness', label: 'Harness & khả năng học' }, { id: 'appearance', label: 'Giao diện' }, { id: 'general', label: 'Khởi động & hành vi' }, { id: 'editor', label: 'Trình soạn thảo' }, { id: 'shortcuts', label: 'Phím tắt' }, { id: 'storage', label: 'Dữ liệu & lưu trữ' }] },
            ].map((section) => <div className="settings-nav-group" key={section.group}>
              <span className="dialog-eyebrow">{section.group}</span>
              {section.tabs.map((tab) => <button type="button" key={tab.id} onClick={() => setActiveTab(tab.id as SettingsTab)} aria-current={activeTab === tab.id || (activeTab === 'vibe' && tab.id === 'appearance') ? 'page' : undefined}><span style={{display:"flex",alignItems:"center",gap:10}}>{React.createElement(({providers:Server,usage:BarChart3,telegram:Smartphone,mcp:Globe,extensions:Layers,tools:Wrench,multi_ai:GitBranch,rotation:RefreshCw,harness:Activity,appearance:Palette,general:Sliders,editor:FileCode,shortcuts:Keyboard,storage:Database} as Record<string, typeof Server>)[tab.id] || Sliders,{size:16,"aria-hidden":true})}{tab.label}</span>{'detail' in tab && <small>{tab.detail}</small>}</button>)}
            </div>)}
            <div className="settings-nav-footer">TTG IDE<span>Thiết lập cho workspace hiện tại</span></div>
          </nav>

          {/* Right Content Area */}
          <div className="settings-content" style={{ flex: 1, display: 'flex', flexDirection: 'column', overflow: 'hidden', background: 'var(--ag-bg-base)' }}>
            {activeTab === 'rotation' && <ModelRotationSettings />}
            {activeTab === 'harness' && <HarnessMonitor />}
            {activeTab === 'extensions' && <ExtensionsSettings />}
            {activeTab === 'tools' && <ToolsSettings onNavigate={tab=>setActiveTab(tab as SettingsTab)} />}
            {savedNotice && (
              <div
                style={{
                  background: 'rgba(34, 197, 94, 0.15)',
                  border: '1px solid #22c55e',
                  color: '#4ade80',
                  padding: '7px 14px',
                  margin: '12px 16px 0 16px',
                  borderRadius: '6px',
                  fontSize: '12px',
                  display: 'flex',
                  alignItems: 'center',
                  gap: '8px',
                }}
              >
                <Check size={14} />
                <span>{savedNotice}</span>
              </div>
            )}

            {/* TAB: AI PROVIDERS & MODELS (2-PANE WORKSPACE) */}
            {activeTab === 'providers' && (
              <div className="settings-provider-workspace" style={{ display: 'flex', flex: 1, overflow: 'hidden' }}>
                {/* 1. Left Sub-Pane: List of Providers & Active Category */}
                <div className="settings-provider-list"
                  style={{
                    width: '236px',
                    borderRight: '1px solid rgba(255, 255, 255, 0.08)',
                    background: 'rgba(24, 24, 26, 0.5)',
                    display: 'flex',
                    flexDirection: 'column',
                    overflow: 'hidden',
                  }}
                >
                  {/* Top Action: Add Provider */}
                  <div style={{ padding: '12px', borderBottom: '1px solid rgba(255, 255, 255, 0.08)', display: 'flex', gap: '8px' }}>
                    <button
                      onClick={() => {
                        setEditingProviderObj(null);
                        handleSelectPreset(PRESET_PROVIDERS[0].name);
                        setIsPresetDropdownOpen(false);
                        setPresetSearch('');
                        setProviderSaveError('');
                        setShowAddProvider(true);
                      }}
                      style={{
                        flex: 1,
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        gap: '6px',
                        background: 'rgba(255, 255, 255, 0.1)',
                        border: '1px solid rgba(255, 255, 255, 0.12)',
                        color: 'var(--ag-text-primary)',
                        borderRadius: '9999px',
                        padding: '7px 12px',
                        fontSize: '11.5px',
                        fontWeight: 500,
                        cursor: 'pointer',
                        transition: 'all 0.15s ease',
                      }}
                      className="hover:bg-white/15"
                    >
                      <Plus size={13} />
                      Thêm nhà cung cấp
                    </button>
                    <button
                      onClick={async () => {
                        setIsRefreshingAll(true);
                        try {
                          if (onRefreshModels) onRefreshModels();
                          await handleTestBridge();
                          const [fetchedModels, fetchedProviders] = await Promise.all([
                            WailsService.getAIModels(),
                            WailsService.getAIProviders(),
                          ]);
                          if (fetchedModels) setModels(fetchedModels);
                          if (fetchedProviders) setProviders(fetchedProviders);
                        } finally {
                          setTimeout(() => setIsRefreshingAll(false), 700);
                        }
                      }}
                      disabled={isRefreshingAll || isTestingBridge}
                      title="Làm mới toàn bộ Providers & Models"
                      style={{
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        background: 'rgba(255, 255, 255, 0.06)',
                        border: '1px solid rgba(255, 255, 255, 0.1)',
                        color: 'var(--ag-text-primary)',
                        borderRadius: '9999px',
                        padding: '7px 11px',
                        cursor: 'pointer',
                        transition: 'all 0.2s ease',
                      }}
                      className="hover:bg-white/12 group"
                    >
                      <RefreshCw
                        size={13}
                        style={{
                          transition: 'transform 0.4s ease',
                        }}
                        className={(isRefreshingAll || isTestingBridge) ? 'animate-spin' : 'group-hover:rotate-180'}
                      />
                    </button>
                  </div>

                  {/* List of Provider Buttons */}
                  <div style={{ flex: 1, overflowY: 'auto', padding: '10px 8px' }}>
                    {/* Item 1: Active Models in IDE */}
                    <div
                      onClick={() => {
                        setSelectedProviderId('active_models');
                        setModelSearchQuery('');
                        setModelTypeFilter('all');
                      }}
                      style={{
                        padding: '10px 12px',
                        borderRadius: '14px',
                        cursor: 'pointer',
                        marginBottom: '10px',
                        background: selectedProviderId === 'active_models' ? 'rgba(255, 255, 255, 0.1)' : 'rgba(255, 255, 255, 0.04)',
                        border: `1px solid ${selectedProviderId === 'active_models' ? 'rgba(255, 255, 255, 0.2)' : 'rgba(255, 255, 255, 0.08)'}`,
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        transition: 'all 0.15s ease',
                      }}
                      className="hover:border-white/20"
                    >
                      <div>
                        <div style={{ fontSize: '12.5px', fontWeight: 600, color: 'var(--ag-text-primary)' }}>Model trong workspace</div>
                        <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', marginTop: '1px' }}>Đang dùng trong chat & agent</div>
                      </div>
                      <span
                        style={{
                          fontSize: '11px',
                          fontWeight: 600,
                          background: 'rgba(255, 255, 255, 0.12)',
                          color: 'var(--ag-text-primary)',
                          padding: '2px 8px',
                          borderRadius: '9999px',
                        }}
                      >
                        {models.length}
                      </span>
                    </div>

                    <div style={{ fontSize: '10.5px', fontWeight: 600, color: 'var(--ag-text-secondary)', textTransform: 'uppercase', letterSpacing: '0.04em', padding: '6px 6px 4px' }}>
                      Cổng API Providers ({providers.length})
                    </div>

                    {/* Providers Items */}
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '3px' }}>
                      {providers.map((p) => {
                        const isSelected = selectedProviderId === p.id;
                        const count = (scannedMap[p.id] || []).length;
                        const isEditing = editingProviderId === p.id;
                        return (
                          <div
                            key={p.id}
                            onClick={() => {
                              setSelectedProviderId(p.id);
                              setModelSearchQuery('');
                              setModelTypeFilter('all');
                            }}
                            style={{
                              padding: '9px 10px',
                              borderRadius: '11px',
                              cursor: 'pointer',
                              background: isSelected ? 'linear-gradient(90deg, rgba(99, 102, 241, 0.2), rgba(56, 189, 248, 0.08))' : 'transparent',
                              border: isSelected ? '1px solid rgba(99, 102, 241, 0.35)' : '1px solid transparent',
                              display: 'flex',
                              alignItems: 'center',
                              justifyContent: 'space-between',
                              gap: '8px',
                              transition: 'all 0.14s ease',
                            }}
                            className="hover:bg-white/5"
                          >
                            <div style={{ display: 'flex', alignItems: 'center', gap: '9px', overflow: 'hidden', flex: 1, minWidth: 0 }}>
                              <BrandLogo name={p.name} size={26} />
                              <div style={{ overflow: 'hidden', flex: 1, minWidth: 0 }}>
                              {isEditing ? (
                                <div style={{ display: 'flex', gap: '4px' }} onClick={(e) => e.stopPropagation()}>
                                  <input
                                    type="text"
                                    value={editProvName}
                                    onChange={(e) => setEditProvName(e.target.value)}
                                    style={{ width: '120px', background: 'rgba(255, 255, 255, 0.08)', border: '1px solid rgba(255, 255, 255, 0.2)', color: '#fff', fontSize: '11px', padding: '3px 6px', borderRadius: '6px' }}
                                  />
                                  <button
                                    onClick={() => handleSaveRenameProvider(p.id)}
                                    style={{ background: 'rgba(255, 255, 255, 0.15)', border: 'none', color: '#fff', fontSize: '10px', padding: '3px 8px', borderRadius: '9999px', cursor: 'pointer' }}
                                  >
                                    Lưu
                                  </button>
                                </div>
                              ) : (
                                <>
                                  <div style={{ fontSize: '12px', fontWeight: isSelected ? 600 : 500, color: isSelected ? '#ffffff' : 'var(--ag-text-primary)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                                    {p.name}
                                  </div>
                                  <div style={{ fontSize: '10.5px', color: 'var(--ag-text-secondary)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis', marginTop: '1px' }}>
                                    {p.baseUrl}
                                  </div>
                                </>
                              )}
                              </div>
                            </div>

                            <div style={{ display: 'flex', alignItems: 'center', gap: '4px', flexShrink: 0 }}>
                              {count > 0 && (
                                <span style={{ fontSize: '10px', color: 'var(--ag-text-secondary)', background: 'rgba(255, 255, 255, 0.08)', padding: '1px 6px', borderRadius: '9999px' }}>
                                  {count}
                                </span>
                              )}
                              <button
                                onClick={(e) => {
                                  e.stopPropagation();
                                  handleOpenEditProvider(p);
                                }}
                                style={{ background: 'none', border: 'none', color: 'var(--ag-text-muted)', cursor: 'pointer', padding: '3px' }}
                                title="Chỉnh sửa Provider"
                                className="hover:text-white"
                              >
                                <Edit2 size={11} />
                              </button>
                              <button
                                onClick={(e) => {
                                  e.stopPropagation();
                                  handleDeleteProvider(p.id);
                                }}
                                style={{ background: 'none', border: 'none', color: 'var(--ag-text-muted)', cursor: 'pointer', padding: '3px' }}
                                title={`Xóa Provider ${p.name}`}
                                className="hover:text-red-400"
                              >
                                <Trash2 size={12} />
                              </button>
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                </div>

                {/* 2. Right Sub-Pane: Search & Models View */}
                <div className="settings-models" style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', overflow: 'hidden', padding: '24px' }}>
                  {/* Top Bar of Right Pane */}
                  <div className="settings-models-heading" style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', marginBottom: '20px' }}>
                    <div>
                      {selectedProviderId === 'active_models' ? (
                        <>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>

                            <h3 style={{ fontSize: '16px', fontWeight: 700, margin: 0 }}>Model trong workspace ({models.length})</h3>
                          </div>
                          <p style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', margin: '3px 0 0' }}>
                            Các model đang được nạp vào IDE để bạn chọn và sử dụng trong cửa sổ chat / Agent.
                          </p>
                        </>
                      ) : (
                        <>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>

                            <h3 style={{ fontSize: '16px', fontWeight: 700, margin: 0 }}>{activeProvider?.name}</h3>
                          </div>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '8px', margin: '3px 0 0' }}>
                            <div style={{ fontSize: '11.5px', color: 'var(--ag-text-muted)', fontFamily: 'monospace', maxWidth: '420px', textOverflow: 'ellipsis', overflow: 'hidden', whiteSpace: 'nowrap' }}>
                              Endpoint: <span style={{ color: 'var(--ag-text-primary)' }}>{activeProvider?.baseUrl}</span>
                            </div>
                          </div>
                        </>
                      )}
                    </div>

                    <div style={{ display: 'flex', gap: '8px' }}>
                      {selectedProviderId === 'active_models' ? (
                        <button
                          onClick={() => setShowAddManualModel(true)}
                          style={{
                            display: 'flex',
                            alignItems: 'center',
                            gap: '5px',
                            background: 'var(--ag-border)',
                            border: '1px solid #3f3f46',
                            color: 'var(--ag-text-primary)',
                            borderRadius: '6px',
                            padding: '6px 12px',
                            fontSize: '11.5px',
                            fontWeight: 500,
                            cursor: 'pointer',
                          }}
                          className="hover:bg-white/10"
                        >
                          <Plus size={13} />
                          Thêm model
                        </button>
                      ) : (
                        activeProvider && (
                          <>
                            <button
                              onClick={() => handleScanProvider(activeProvider)}
                              disabled={isCurrentlyScanning}
                              style={{
                                display: 'flex',
                                alignItems: 'center',
                                gap: '6px',
                                background: isCurrentlyScanning ? 'rgba(255, 255, 255, 0.08)' : 'linear-gradient(135deg, #4f46e5 0%, #0ea5e9 100%)',
                                border: '1px solid rgba(255, 255, 255, 0.2)',
                                color: '#ffffff',
                                borderRadius: '8px',
                                padding: '7px 14px',
                                fontSize: '12px',
                                fontWeight: 600,
                                cursor: isCurrentlyScanning ? 'default' : 'pointer',
                                boxShadow: '0 4px 14px rgba(79, 70, 229, 0.35)',
                              }}
                              className={isCurrentlyScanning ? '' : 'hover:brightness-110'}
                            >
                              <RefreshCw size={13} className={isCurrentlyScanning ? 'animate-spin' : ''} />
                              {isCurrentlyScanning ? 'Đang kết nối API...' : 'Tải danh sách model'}
                            </button>
                            {activeScannedList.length > 0 && (
                              <button
                                onClick={() => handleImportModelsList(activeProvider, filteredScannedModels)}
                                style={{
                                  display: 'flex',
                                  alignItems: 'center',
                                  gap: '5px',
                                  background: 'var(--ag-border)',
                                  border: '1px solid #3f3f46',
                                  color: 'var(--ag-text-primary)',
                                  borderRadius: '6px',
                                  padding: '6px 12px',
                                  fontSize: '11.5px',
                                  fontWeight: 600,
                                  cursor: 'pointer',
                                }}
                                className="hover:bg-sky-500/10"
                              >
                                <Download size={13} />
                                Kéo {filteredScannedModels.length} model về IDE
                              </button>
                            )}
                          </>
                        )
                      )}
                    </div>
                  </div>

                  {/* Quick Provider Configuration Bar */}
                  {selectedProviderId !== 'active_models' && activeProvider && (
                    <div
                      style={{
                        background: 'rgba(24, 24, 27, 0.8)',
                        border: '1px solid rgba(56, 189, 248, 0.25)',
                        borderRadius: '8px',
                        padding: '10px 14px',
                        marginBottom: '12px',
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        gap: '12px',
                      }}
                    >
                      <div style={{ display: 'flex', alignItems: 'center', gap: '16px', flex: 1, overflow: 'hidden' }}>
                        <div style={{ display: 'flex', flexDirection: 'column', gap: '2px', minWidth: '180px' }}>
                          <span style={{ fontSize: '10.5px', color: 'var(--ag-text-muted)', textTransform: 'uppercase', letterSpacing: '0.5px', fontWeight: 600 }}>Endpoint / Base URL</span>
                          <span style={{ fontSize: '12px', color: 'var(--ag-text-primary)', fontFamily: 'monospace', textOverflow: 'ellipsis', overflow: 'hidden', whiteSpace: 'nowrap' }} title={activeProvider.baseUrl}>
                            {activeProvider.baseUrl || '(Chưa cấu hình URL)'}
                          </span>
                        </div>
                        <div style={{ width: '1px', height: '24px', background: 'var(--ag-border)' }} />
                        <div style={{ display: 'flex', flexDirection: 'column', gap: '2px' }}>
                          <span style={{ fontSize: '10.5px', color: 'var(--ag-text-muted)', textTransform: 'uppercase', letterSpacing: '0.5px', fontWeight: 600 }}>API Key</span>
                          <span style={{ fontSize: '12px', color: activeProvider.apiKey ? '#4ade80' : '#f87171', fontFamily: 'monospace' }}>
                            {activeProvider.apiKey ? '••••••••••••••••' : '(Trống - Nhấn Sửa để nhập)'}
                          </span>
                        </div>
                      </div>
                      <button
                        onClick={() => handleOpenEditProvider(activeProvider)}
                        style={{
                          display: 'flex',
                          alignItems: 'center',
                          gap: '6px',
                          background: 'rgba(56, 189, 248, 0.15)',
                          border: '1px solid rgba(56, 189, 248, 0.4)',
                          color: 'var(--ag-text-primary)',
                          borderRadius: '6px',
                          padding: '6px 12px',
                          fontSize: '11.5px',
                          fontWeight: 600,
                          cursor: 'pointer',
                          whiteSpace: 'nowrap',
                        }}
                        className="hover:bg-sky-500/25 transition-colors"
                      >
                        <Edit2 size={12} /> Cấu Hình API Key & URL
                      </button>
                    </div>
                  )}

                  {/* PROMINENT SEARCH BAR & FILTERS */}
                  <div style={{ display: 'flex', gap: '8px', marginBottom: '12px' }}>
                    <div style={{ position: 'relative', flex: 1 }}>
                      <Search size={14} style={{ position: 'absolute', left: '10px', top: '10px', color: 'var(--ag-text-muted)' }} />
                      <input
                        type="text"
                        value={modelSearchQuery}
                        onChange={(e) => setModelSearchQuery(e.target.value)}
                        placeholder={
                          selectedProviderId === 'active_models'
                            ? '🔍 Tìm kiếm model theo tên, ID, nhà cung cấp... (VD: gemini, deepseek, claude)'
                            : `🔍 Tìm kiếm trong ${activeScannedList.length} model từ API... (VD: free, deepseek, claude, llama, gpt)`
                        }
                        style={{
                          width: '100%',
                          background: '#141416',
                          border: '1px solid #27272a',
                          borderRadius: '6px',
                          padding: '7px 10px 7px 32px',
                          color: 'var(--ag-text-primary)',
                          fontSize: '12.5px',
                        }}
                      />
                      {modelSearchQuery && (
                        <button
                          onClick={() => setModelSearchQuery('')}
                          style={{ position: 'absolute', right: '8px', top: '7px', background: 'none', border: 'none', color: 'var(--ag-text-muted)', cursor: 'pointer' }}
                        >
                          <X size={14} />
                        </button>
                      )}
                    </div>

                    {/* Filter Pills */}
                    <div style={{ display: 'flex', gap: '4px' }}>
                      <button
                        onClick={() => setModelTypeFilter('all')}
                        style={{
                          background: modelTypeFilter === 'all' ? 'var(--ag-border)' : '#141416',
                          border: `1px solid ${modelTypeFilter === 'all' ? 'var(--ag-text-primary)' : 'var(--ag-border)'}`,
                          color: modelTypeFilter === 'all' ? 'var(--ag-text-primary)' : 'var(--ag-text-secondary)',
                          borderRadius: '6px',
                          padding: '0 10px',
                          fontSize: '11px',
                          fontWeight: 500,
                          cursor: 'pointer',
                        }}
                      >
                        Tất cả
                      </button>
                      <button
                        onClick={() => setModelTypeFilter('free')}
                        style={{
                          background: modelTypeFilter === 'free' ? 'rgba(34, 197, 94, 0.15)' : '#141416',
                          border: `1px solid ${modelTypeFilter === 'free' ? '#22c55e' : 'var(--ag-border)'}`,
                          color: modelTypeFilter === 'free' ? '#4ade80' : 'var(--ag-text-secondary)',
                          borderRadius: '6px',
                          padding: '0 10px',
                          fontSize: '11px',
                          fontWeight: 500,
                          cursor: 'pointer',
                        }}
                      >
                        Chỉ Free
                      </button>
                      {selectedProviderId !== 'active_models' && (
                        <>
                          <button
                            onClick={() => setModelTypeFilter('added')}
                            style={{
                              background: modelTypeFilter === 'added' ? 'var(--ag-border)' : '#141416',
                              border: `1px solid ${modelTypeFilter === 'added' ? 'var(--ag-text-primary)' : 'var(--ag-border)'}`,
                              color: modelTypeFilter === 'added' ? 'var(--ag-text-primary)' : 'var(--ag-text-secondary)',
                              borderRadius: '6px',
                              padding: '0 10px',
                              fontSize: '11px',
                              fontWeight: 500,
                              cursor: 'pointer',
                            }}
                          >
                            Đã có
                          </button>
                          <button
                            onClick={() => setModelTypeFilter('not_added')}
                            style={{
                              background: modelTypeFilter === 'not_added' ? 'var(--ag-border)' : '#141416',
                              border: `1px solid ${modelTypeFilter === 'not_added' ? 'var(--ag-text-primary)' : 'var(--ag-border)'}`,
                              color: modelTypeFilter === 'not_added' ? 'var(--ag-text-primary)' : 'var(--ag-text-secondary)',
                              borderRadius: '6px',
                              padding: '0 10px',
                              fontSize: '11px',
                              fontWeight: 500,
                              cursor: 'pointer',
                            }}
                          >
                            Chưa thêm
                          </button>
                        </>
                      )}
                    </div>
                  </div>

                  {/* Scan Error Message */}
                  {activeScanError && (
                    <div style={{ background: 'rgba(239, 68, 68, 0.1)', border: '1px solid #ef4444', borderRadius: '8px', padding: '12px 16px', fontSize: '12px', color: '#fca5a5', marginBottom: '14px' }}>
                      <div style={{ display: 'flex', alignItems: 'flex-start', gap: '8px', marginBottom: activeProvider?.baseUrl?.toLowerCase().includes('googleapis.com') ? '8px' : '0' }}>
                        <AlertCircle size={16} color="#ef4444" style={{ flexShrink: 0, marginTop: '2px' }} />
                        <div style={{ flex: 1, lineHeight: '1.5' }}>{activeScanError}</div>
                      </div>
                      {activeProvider?.baseUrl?.toLowerCase().includes('googleapis.com') && (
                        <div style={{ borderTop: '1px solid rgba(239, 68, 68, 0.2)', paddingTop: '10px', marginTop: '6px', display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: '8px' }}>
                          <span style={{ fontSize: '11.5px', color: '#e2e8f0' }}>
                            Bạn có thể nạp ngay danh sách Model Gemini chuẩn để thêm vào IDE:
                          </span>
                          <button
                            onClick={() => {
                              const geminiDefaults = [
                                'gemini-2.5-flash',
                                'gemini-2.5-pro',
                                'gemini-2.0-flash',
                                'gemini-2.0-flash-lite',
                                'gemini-1.5-flash',
                                'gemini-1.5-pro',
                              ];
                              const nextScanned = { ...scannedMap, [activeProvider.id]: geminiDefaults };
                              setScannedMap(nextScanned);
                              localStorage.setItem('ttgide_scanned_models', JSON.stringify(nextScanned));
                              setScanErrorMap((prev) => ({ ...prev, [activeProvider.id]: '' }));
                              notifySave('Đã nạp danh sách Model Google Gemini đề xuất!');
                            }}
                            style={{
                              background: 'rgba(56, 189, 248, 0.2)',
                              border: '1px solid rgba(56, 189, 248, 0.4)',
                              color: 'var(--ag-text-primary)',
                              padding: '5px 12px',
                              borderRadius: '6px',
                              fontSize: '11.5px',
                              fontWeight: 600,
                              cursor: 'pointer',
                            }}
                            className="hover:bg-sky-500/30"
                          >
                            + Nạp 6 Model Gemini Chuẩn
                          </button>
                        </div>
                      )}
                    </div>
                  )}

                  {/* CONTENT: ACTIVE MODELS LIST (If active_models tab) */}
                  {selectedProviderId === 'active_models' && (
                    <div style={{ flex: 1, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: '14px', paddingRight: '14px' }}>
                      {filteredActiveModels.length === 0 ? (
                        <div style={{ padding: '30px', textAlign: 'center', background: '#141416', border: '1px dashed #27272a', borderRadius: '8px', color: 'var(--ag-text-muted)' }}>

                          <div style={{ fontSize: '13px', fontWeight: 600, color: 'var(--ag-text-secondary)' }}>Không tìm thấy model nào</div>
                          <div style={{ fontSize: '11.5px', marginTop: '4px' }}>
                            Chọn một Provider ở cột bên trái để quét và kéo thêm model về IDE!
                          </div>
                        </div>
                      ) : (
                        (() => {
                          // Gom nhóm theo Nhà cung cấp (Provider)
                          const groupsMap = new Map<string, { providerName: string; baseUrl?: string; list: MultiAIConfig[] }>();
                          filteredActiveModels.forEach((m) => {
                            const pName = getProviderNameForModel(m, providers);
                            if (!groupsMap.has(pName)) {
                              groupsMap.set(pName, {
                                providerName: pName,
                                baseUrl: m.baseUrl,
                                list: [],
                              });
                            }
                            groupsMap.get(pName)!.list.push(m);
                          });

                          return Array.from(groupsMap.values()).map((grp) => (
                            <div key={grp.providerName} style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                              {/* Tiêu đề in tên nhà cung cấp trên cùng mỗi bộ model */}
                              <div
                                style={{
                                  display: 'flex',
                                  alignItems: 'center',
                                  justifyContent: 'space-between',
                                  padding: '8px 12px',
                                  background: 'rgba(39, 39, 42, 0.7)',
                                  borderRadius: '6px',
                                  borderLeft: '4px solid #0284c7',
                                  marginRight: '6px',
                                }}
                              >
                                <div style={{ display: 'flex', alignItems: 'center', gap: '8px', minWidth: 0, flex: 1, overflow: 'hidden' }}>
                                  <BrandLogo name={grp.providerName} size={22} />
                                  <span style={{ fontSize: '13px', fontWeight: 700, color: 'var(--ag-text-primary)', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                                    {grp.providerName}
                                  </span>
                                </div>
                                <span
                                  style={{
                                    fontSize: '11px',
                                    color: 'var(--ag-text-secondary)',
                                    background: 'rgba(255, 255, 255, 0.08)',
                                    border: '1px solid rgba(255, 255, 255, 0.1)',
                                    padding: '2px 8px',
                                    borderRadius: '12px',
                                    fontWeight: 600,
                                    whiteSpace: 'nowrap',
                                    flexShrink: 0,
                                    marginLeft: '8px',
                                    marginRight: '4px',
                                  }}
                                >
                                  {grp.list.length} model
                                </span>
                              </div>

                              {/* Danh sách các model thuộc nhà cung cấp này */}
                              <div style={{ display: 'flex', flexDirection: 'column', gap: '6px', paddingLeft: '4px' }}>
                                {grp.list.map((m) => {
                                  const isSelected = selectedModel === m.id || selectedModel === m.model;
                                  const isFree = m.baseUrl.includes('5050') || m.apiKey === 'free' || m.id.includes('free');
                                  return (
                                    <div
                                      key={m.id}
                                      style={{
                                        background: isSelected ? 'rgba(255, 255, 255, 0.04)' : 'var(--ag-bg-card)',
                                        border: `1px solid ${isSelected ? 'var(--ag-border-strong)' : 'var(--ag-border)'}`,
                                        borderRadius: '8px',
                                        padding: '9px 12px',
                                        display: 'flex',
                                        alignItems: 'center',
                                        justifyContent: 'space-between',
                                      }}
                                      className="hover:border-zinc-500"
                                    >
                                      <div style={{ flex: 1, minWidth: 0, paddingRight: '12px', overflow: 'hidden' }}>
                                        <div style={{ display: 'flex', alignItems: 'center', gap: '8px', marginBottom: '2px', overflow: 'hidden' }}>
                                          <span style={{ fontSize: '13px', fontWeight: 600, color: 'var(--ag-text-primary)', textOverflow: 'ellipsis', overflow: 'hidden', whiteSpace: 'nowrap' }}>{m.name}</span>
                                          {isFree && (
                                            <span style={{ fontSize: '9.5px', background: 'rgba(255, 255, 255, 0.06)', border: '1px solid rgba(255, 255, 255, 0.1)', color: 'var(--ag-text-secondary)', padding: '1px 5px', borderRadius: '4px', fontWeight: 500 }}>
                                              Free Bridge
                                            </span>
                                          )}
                                          {isSelected && (
                                            <span style={{ fontSize: '9.5px', background: 'rgba(255, 255, 255, 0.08)', border: '1px solid #3f3f46', color: 'var(--ag-text-primary)', padding: '1px 5px', borderRadius: '4px', fontWeight: 500, display: 'flex', alignItems: 'center', gap: '3px' }}>
                                              <CheckCircle2 size={10} /> Đang dùng trong Chat
                                            </span>
                                          )}
                                        </div>
                                        <div style={{ fontSize: '11px', color: 'var(--ag-text-muted)', fontFamily: 'monospace', textOverflow: 'ellipsis', overflow: 'hidden', whiteSpace: 'nowrap' }}>
                                          ID: <span style={{ color: 'var(--ag-text-secondary)' }}>{m.id}</span> | Model: <span style={{ color: 'var(--ag-text-secondary)' }}>{m.model}</span> | Endpoint: <span style={{ color: 'var(--ag-text-secondary)' }}>{m.baseUrl}</span>
                                        </div>
                                      </div>

                                      <div style={{ display: 'flex', alignItems: 'center', gap: '8px', flexShrink: 0 }}>
                                        {!isSelected && onSelectModel && (
                                          <button
                                            onClick={() => {
                                              onSelectModel(m.id);
                                              notifySave(`Đã kích hoạt model: ${m.name}`);
                                            }}
                                            style={{
                                              background: 'rgba(255, 255, 255, 0.08)',
                                              border: '1px solid rgba(255, 255, 255, 0.16)',
                                              color: 'var(--ag-text-primary)',
                                              borderRadius: '8px',
                                              padding: '6px 14px',
                                              fontSize: '11.5px',
                                              fontWeight: 600,
                                              cursor: 'pointer',
                                              whiteSpace: 'nowrap',
                                              flexShrink: 0,
                                              transition: 'all 0.15s ease',
                                            }}
                                            className="hover:bg-sky-500/20 hover:border-sky-400 hover:text-sky-300 active:scale-95"
                                          >
                                            Dùng model này
                                          </button>
                                        )}
                                        <button
                                          onClick={() => handleDeleteModel(m.id)}
                                          style={{ background: 'none', border: 'none', color: 'var(--ag-text-muted)', cursor: 'pointer', padding: '5px' }}
                                          className="hover:text-red-400"
                                          title="Gỡ model này khỏi IDE"
                                        >
                                          <Trash2 size={14} />
                                        </button>
                                      </div>
                                    </div>
                                  );
                                })}
                              </div>
                            </div>
                          ));
                        })()
                      )}
                    </div>
                  )}

                  {/* CONTENT: SCANNED MODELS OF SELECTED PROVIDER */}
                  {selectedProviderId !== 'active_models' && activeProvider && (
                    <div style={{ flex: 1, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: '6px' }}>
                      {activeScannedList.length === 0 ? (
                        <div style={{ padding: '36px', textAlign: 'center', background: '#141416', border: '1px dashed #27272a', borderRadius: '8px', color: 'var(--ag-text-muted)' }}>

                          <div style={{ fontSize: '13px', fontWeight: 600, color: 'var(--ag-text-secondary)' }}>Chưa có danh sách model</div>
                          <div style={{ fontSize: '11.5px', marginTop: '6px', color: 'var(--ag-text-secondary)' }}>
                            Nhấn nút <strong>"Tải danh sách model"</strong> ở góc trên bên phải để kết nối tới{' '}
                            <code>{activeProvider.baseUrl.trim().replace(/\/+$/, '').replace(/\/models\/?$/i, '')}/models</code> và tải về danh sách model.
                          </div>
                          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', gap: '10px', marginTop: '14px', flexWrap: 'wrap' }}>
                            <button
                              onClick={() => handleScanProvider(activeProvider)}
                              disabled={isCurrentlyScanning}
                              style={{
                                display: 'inline-flex',
                                alignItems: 'center',
                                gap: '6px',
                                background: 'var(--ag-bg-card)',
                                border: 'none',
                                color: '#fff',
                                borderRadius: '6px',
                                padding: '8px 16px',
                                fontSize: '12px',
                                fontWeight: 600,
                                cursor: 'pointer',
                              }}
                            >
                              <RefreshCw size={13} className={isCurrentlyScanning ? 'animate-spin' : ''} />
                              Tải danh sách model
                            </button>
                            {activeProvider.baseUrl.toLowerCase().includes('googleapis.com') && (
                              <button
                                onClick={() => {
                                  const geminiDefaults = [
                                    'gemini-2.5-flash',
                                    'gemini-2.5-pro',
                                    'gemini-2.0-flash',
                                    'gemini-2.0-flash-lite',
                                    'gemini-1.5-flash',
                                    'gemini-1.5-pro',
                                  ];
                                  const nextScanned = { ...scannedMap, [activeProvider.id]: geminiDefaults };
                                  setScannedMap(nextScanned);
                                  localStorage.setItem('ttgide_scanned_models', JSON.stringify(nextScanned));
                                  notifySave('Đã nạp danh sách Model Google Gemini đề xuất!');
                                }}
                                style={{
                                  display: 'inline-flex',
                                  alignItems: 'center',
                                  gap: '6px',
                                  background: 'rgba(56, 189, 248, 0.15)',
                                  border: '1px solid rgba(56, 189, 248, 0.35)',
                                  color: 'var(--ag-text-primary)',
                                  borderRadius: '6px',
                                  padding: '8px 16px',
                                  fontSize: '12px',
                                  fontWeight: 600,
                                  cursor: 'pointer',
                                }}
                                className="hover:bg-sky-500/25"
                              >

                                Nạp Model Gemini Có Sẵn
                              </button>
                            )}
                          </div>
                        </div>
                      ) : filteredScannedModels.length === 0 ? (
                        <div style={{ padding: '24px', textAlign: 'center', color: 'var(--ag-text-muted)', fontSize: '12px' }}>
                          Không tìm thấy model nào khớp với bộ lọc "{modelSearchQuery}". Hãy thử từ khóa khác!
                        </div>
                      ) : (
                        filteredScannedModels.map((mName) => {
                          const existingModel = models.find(
                            (m) =>
                              (m.providerId === activeProvider.id ||
                                (m.baseUrl &&
                                  activeProvider.baseUrl &&
                                  m.baseUrl.replace(/\/+$/, '') === activeProvider.baseUrl.replace(/\/+$/, ''))) &&
                              (m.model === mName || m.id === `${activeProvider.id}_${mName}`)
                          );
                          const isAdded = Boolean(existingModel);
                          const isFree = mName.toLowerCase().includes(':free') || mName.toLowerCase().includes('free');
                          return (
                            <div
                              key={mName}
                              style={{
                                background: isAdded ? 'rgba(34, 197, 94, 0.05)' : 'var(--ag-bg-card)',
                                border: `1px solid ${isAdded ? 'rgba(34, 197, 94, 0.3)' : 'var(--ag-border)'}`,
                                borderRadius: '6px',
                                padding: '8px 12px',
                                display: 'flex',
                                alignItems: 'center',
                                justifyContent: 'space-between',
                              }}
                              className="hover:border-zinc-500"
                            >
                              <div style={{ display: 'flex', alignItems: 'center', gap: '8px', overflow: 'hidden' }}>
                                <span style={{ fontFamily: 'monospace', fontSize: '12.5px', color: isAdded ? '#86efac' : 'var(--ag-text-primary)' }}>
                                  {mName}
                                </span>
                                {isFree && (
                                  <span style={{ fontSize: '9px', background: 'rgba(34, 197, 94, 0.18)', color: '#4ade80', padding: '1px 5px', borderRadius: '3px', fontWeight: 600 }}>
                                    Free
                                  </span>
                                )}
                              </div>

                              <div style={{ display: 'flex', alignItems: 'center', gap: '6px', flexShrink: 0 }}>
                                {isAdded ? (
                                  <>
                                    <span style={{ fontSize: '11px', color: '#22c55e', fontWeight: 600, display: 'flex', alignItems: 'center', gap: '3px' }}>
                                      <CheckCircle2 size={12} /> Đã có trong IDE
                                    </span>
                                    {onSelectModel && selectedModel !== (existingModel?.id || mName) && (
                                      <button
                                        onClick={() => {
                                          const targetId = existingModel ? existingModel.id : mName;
                                          onSelectModel(targetId);
                                          notifySave(`Đã kích hoạt model: ${existingModel?.name || mName}`);
                                        }}
                                        style={{
                                          background: 'var(--ag-border)',
                                          border: '1px solid #3f3f46',
                                          color: 'var(--ag-text-primary)',
                                          borderRadius: '4px',
                                          padding: '3px 8px',
                                          fontSize: '10.5px',
                                          cursor: 'pointer',
                                        }}
                                        className="hover:border-sky-500"
                                      >
                                        Dùng ngay
                                      </button>
                                    )}
                                  </>
                                ) : (
                                  <button
                                    onClick={() => handleImportSingleModel(activeProvider, mName)}
                                    style={{
                                      display: 'flex',
                                      alignItems: 'center',
                                      gap: '4px',
                                      background: 'var(--ag-bg-card)',
                                      border: 'none',
                                      color: 'var(--ag-text-primary)',
                                      borderRadius: '4px',
                                      padding: '4px 10px',
                                      fontSize: '11px',
                                      fontWeight: 600,
                                      cursor: 'pointer',
                                    }}
                                    className="hover:bg-sky-600"
                                  >
                                    <Plus size={12} />
                                    Thêm vào IDE
                                  </button>
                                )}
                              </div>
                            </div>
                          );
                        })
                      )}
                    </div>
                  )}
                </div>
              </div>
            )}

            {activeTab === 'mcp' && <MCPSettings />}

            {/* TAB: TELEGRAM BOT GATEWAY */}
            {activeTab === 'telegram' && (
              <div className="settings-page" style={{ padding: '20px', overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: '16px' }}>
                <div>
                  <h3 style={{ fontSize: '15px', fontWeight: 700, margin: '0 0 4px 0', color: 'var(--ag-text-primary)' }}>Kết nối Telegram cho Trợ lý</h3>
                  <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', margin: 0 }}>
                    Cấu hình Bot Telegram để điều khiển và trò chuyện với Trợ lý từ điện thoại.
                  </p>
                </div>

                <div style={{ background: 'var(--ag-bg-card)', border: '1px solid var(--ag-border)', borderRadius: '8px', padding: '16px', display: 'flex', flexDirection: 'column', gap: '14px' }}>
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '12px' }}>
                    <div>
                      <div style={{ fontSize: '13px', fontWeight: 600, color: 'var(--ag-text-primary)' }}>
                        Trạng thái Gateway: {tgStatus.running ? <span style={{ color: '#10b981' }}>Đang hoạt động {tgStatus.botUsername ? `(@${tgStatus.botUsername})` : ''}</span> : <span style={{ color: 'var(--ag-text-muted)' }}>Đang dừng</span>}
                      </div>
                      {tgStatus.lastError && <div style={{ fontSize: '11.5px', color: '#ef4444', marginTop: '3px' }}>{tgStatus.lastError}</div>}
                    </div>
                    <div style={{ display: 'flex', gap: '8px' }}>
                      {tgStatus.running ? (
                        <button
                          type="button"
                          onClick={handleStopTelegram}
                          disabled={isTgLoading}
                          style={{ padding: '6px 14px', borderRadius: '6px', border: '1px solid rgba(239, 68, 68, 0.4)', background: 'rgba(239, 68, 68, 0.14)', color: '#fca5a5', fontSize: '12px', fontWeight: 600, cursor: 'pointer' }}
                        >
                          Dừng Bot
                        </button>
                      ) : (
                        <button
                          type="button"
                          onClick={handleStartTelegram}
                          disabled={isTgLoading}
                          style={{ padding: '6px 14px', borderRadius: '6px', border: '1px solid var(--ag-blue)', background: 'var(--ag-blue)', color: '#ffffff', fontSize: '12px', fontWeight: 600, cursor: 'pointer' }}
                        >
                          {isTgLoading ? 'Đang kết nối…' : 'Lưu & Bật Bot'}
                        </button>
                      )}
                    </div>
                  </div>

                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', paddingTop: '10px', borderTop: '1px solid var(--ag-border)' }}>
                    <div>
                      <div style={{ fontSize: '12.5px', fontWeight: 600, color: 'var(--ag-text-primary)' }}>Tự động kết nối Telegram khi mở ứng dụng</div>
                      <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)' }}>Khởi động Bot ngầm ngay khi bật TTG IDE</div>
                    </div>
                    <input
                      type="checkbox"
                      checked={tgAutoStart}
                      onChange={async (e) => {
                        const val = e.target.checked;
                        setTgAutoStart(val);
                        localStorage.setItem('ttgide_telegram_auto_start', String(val));
                        await WailsService.saveSetting('telegram_auto_start', String(val));
                        notifySave(val ? 'Đã bật tự động kết nối Telegram' : 'Đã tắt tự động kết nối Telegram');
                      }}
                    />
                  </div>

                  <div>
                    <label style={{ fontSize: '11.5px', fontWeight: 600, color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px' }}>Model sử dụng trên Telegram & Trợ lý</label>
                    <select
                      value={tgSelectedModel}
                      onChange={async (e) => {
                        const val = e.target.value;
                        setTgSelectedModel(val);
                        localStorage.setItem('ttgide_telegram_model', val);
                        await WailsService.saveSetting('telegram_model_id', val);
                        notifySave('Đã lưu model cho Telegram & Trợ lý');
                      }}
                      style={{ width: '100%', padding: '8px 10px', borderRadius: '6px', border: '1px solid var(--ag-border)', background: 'var(--ag-bg-base)', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                    >
                      <option value="">-- Chọn model --</option>
                      {models.map((m) => (
                        <option key={m.id} value={m.id}>{m.name} ({m.model})</option>
                      ))}
                    </select>
                  </div>

                  <div>
                    <label style={{ fontSize: '11.5px', fontWeight: 600, color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px' }}>Telegram Bot Token</label>
                    <input
                      type="password"
                      value={tgBotToken}
                      onChange={(e) => {
                        setTgBotToken(e.target.value);
                        localStorage.setItem('ttgide_telegram_token', e.target.value);
                      }}
                      onBlur={() => void WailsService.saveSetting('telegram_bot_token', tgBotToken)}
                      placeholder="Nhập token từ @BotFather..."
                      style={{ width: '100%', padding: '8px 10px', borderRadius: '6px', border: '1px solid var(--ag-border)', background: 'var(--ag-bg-base)', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                    />
                  </div>

                  <div>
                    <label style={{ fontSize: '11.5px', fontWeight: 600, color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px' }}>User ID được phép điều khiển (cách nhau bởi dấu phẩy)</label>
                    <input
                      type="text"
                      value={tgAllowedUsers}
                      onChange={(e) => {
                        setTgAllowedUsers(e.target.value);
                        localStorage.setItem('ttgide_telegram_allowed_users', e.target.value);
                      }}
                      onBlur={() => void WailsService.saveSetting('telegram_allowed_users', tgAllowedUsers)}
                      placeholder="Ví dụ: 1465019588"
                      style={{ width: '100%', padding: '8px 10px', borderRadius: '6px', border: '1px solid var(--ag-border)', background: 'var(--ag-bg-base)', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                    />
                  </div>

                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', paddingTop: '10px', borderTop: '1px solid var(--ag-border)' }}>
                    <div>
                      <div style={{ fontSize: '12.5px', fontWeight: 600, color: 'var(--ag-text-primary)' }}>Tự truy xuất ngữ cảnh cùng phiên (RAG hội thoại)</div>
                      <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)' }}>Tìm đoạn lịch sử liên quan bằng FTS5/BM25 trong phiên Telegram đang chọn</div>
                    </div>
                    <input
                      type="checkbox"
                      checked={tgRagEnabled}
                      onChange={async (e) => {
                        const next = e.target.checked;
                        setTgRagEnabled(next);
                        setRagError('');
                        try {
                          await WailsService.saveSetting('telegram_rag_enabled', String(next));
                          notifySave(next ? 'Đã bật RAG hội thoại Telegram' : 'Đã tắt RAG hội thoại Telegram');
                        } catch (err: any) {
                          setRagError(String(err));
                        }
                      }}
                    />
                  </div>
                  {ragError && <p role="alert" style={{ fontSize: '11.5px', color: '#ef4444' }}>{ragError}</p>}
                </div>
              </div>
            )}

            {/* TAB: MULTI-AI ORCHESTRATION */}
            {activeTab === 'multi_ai' && (
              <div className="settings-page" style={{ padding: '20px', overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: '16px' }}>
                <div>
                  <h3 style={{ fontSize: '15px', fontWeight: 700, margin: '0 0 4px 0', color: 'var(--ag-text-primary)' }}>Điều phối Multi-AI trong Vibe</h3>
                  <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', margin: 0 }}>
                    Cấu hình cách chạy đồng thời nhiều model khi bật chế độ Multi-AI ở Vibe.
                  </p>
                </div>
                <div style={{ background: 'var(--ag-bg-card)', border: '1px solid var(--ag-border)', borderRadius: '8px', padding: '16px', display: 'flex', flexDirection: 'column', gap: '14px' }}>
                  <div>
                    <label style={{ fontSize: '11.5px', fontWeight: 600, color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px' }}>Chiến lược chạy</label>
                    <select
                      value={multiAIStrategy}
                      onChange={(e) => {
                        setMultiAIStrategy(e.target.value);
                        void handleSaveGeneralSetting('multi_ai_strategy', e.target.value);
                      }}
                      style={{ width: '100%', padding: '8px 10px', borderRadius: '6px', border: '1px solid var(--ag-border)', background: 'var(--ag-bg-base)', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                    >
                      <option value="parallel">Song song (Parallel Sandbox)</option>
                      <option value="sequential">Tuần tự (Sequential)</option>
                    </select>
                  </div>
                  <div>
                    <label style={{ fontSize: '11.5px', fontWeight: 600, color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px' }}>Số model chạy tối đa cùng lúc</label>
                    <select
                      value={concurrencyLimit}
                      onChange={(e) => {
                        setConcurrencyLimit(e.target.value);
                        void handleSaveGeneralSetting('concurrency_limit', e.target.value);
                      }}
                      style={{ width: '100%', padding: '8px 10px', borderRadius: '6px', border: '1px solid var(--ag-border)', background: 'var(--ag-bg-base)', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                    >
                      <option value="2">2 models</option>
                      <option value="3">3 models</option>
                      <option value="4">4 models</option>
                    </select>
                  </div>
                </div>
              </div>
            )}

            {/* TAB: GENERAL */}
            {(activeTab === 'appearance' || (activeTab as any) === 'vibe') && (
              <div className="settings-page" style={{ padding: '20px', overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: '20px' }}>
                {wallpaper && <WallpaperSettings wallpaper={wallpaper} />}
                <NotchSettings />
                <div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '8px', marginBottom: '6px' }}>
                    <Palette size={18} color="#a1a1aa" />
                    <h3 style={{ fontSize: '15px', fontWeight: 700, margin: 0, color: 'var(--ag-text-primary)' }}>
                      Tùy Biến Màu Sắc & Giao Diện UI
                    </h3>
                  </div>
                  <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', margin: 0, lineHeight: 1.5 }}>
                    Chọn chủ đề màu sắc yêu thích cho IDE và Vibe Coding. Bấm vào bất kỳ bảng màu nào dưới đây hoặc tự do tùy chỉnh cả 4 tông màu (Nền, Bề mặt, Viền, Điểm nhấn).
                  </p>
                </div>

                {/* Danh sách Theme Presets */}
                <div style={{ display: 'flex', flexDirection: 'column', gap: '10px' }}>
                  <span style={{ fontSize: '13px', fontWeight: 700, color: 'var(--ag-text-primary)' }}>
                    Bảng Màu Chủ Đạo (Theme Presets)
                  </span>

                  <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fill, minmax(280px, 1fr))', gap: '10px' }}>
                    {themeError && <p role="alert" className="harness-error">{themeError}</p>}
                    {THEME_PRESETS.map((th) => {
                      const isSel = activeThemeId === th.id;
                      return (
                        <div
                          key={th.id}
                          role="button" tabIndex={0} aria-pressed={isSel} onKeyDown={event=>{if(event.key==='Enter'||event.key===' '){event.preventDefault();event.currentTarget.click();}}}
                          onClick={() => {void handleApplyTheme(th.id,th.bg,th.surface,th.border,th.accent);}}
                          style={{
                            padding: '12px 14px',
                            background: isSel ? 'rgba(255, 255, 255, 0.12)' : 'var(--ag-bg-base, #1c1c1f)',
                            border: isSel ? '1.5px solid var(--ag-blue, #ffffff)' : '1px solid var(--ag-border, #2e2e33)',
                            borderRadius: '10px',
                            cursor: 'pointer',
                            display: 'flex',
                            flexDirection: 'column',
                            gap: '8px',
                            transition: 'all 0.15s ease',
                          }}
                          className="hover:border-zinc-400"
                        >
                          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                            <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                              <span style={{ fontSize: '13px', fontWeight: 700, color: isSel ? 'var(--ag-text-primary)' : 'var(--ag-text-primary)' }}>
                                {th.name}
                              </span>
                              <span style={{ fontSize: '10px', padding: '2px 6px', borderRadius: '4px', background: 'rgba(255, 255, 255, 0.08)', color: 'var(--ag-text-secondary)' }}>
                                {th.tag}
                              </span>
                            </div>
                            {isSel && <Check size={14} color="#ffffff" />}
                          </div>

                          {/* Color palette preview strip */}
                          <div style={{ display: 'flex', alignItems: 'center', gap: '6px', marginTop: '2px' }}>
                            <div style={{ width: '24px', height: '16px', borderRadius: '4px', background: th.bg, border: '1px solid #3f3f46' }} title="Màu nền" />
                            <div style={{ width: '24px', height: '16px', borderRadius: '4px', background: th.surface, border: '1px solid #3f3f46' }} title="Màu thẻ / Sidebar" />
                            <div style={{ width: '24px', height: '16px', borderRadius: '4px', background: th.border, border: '1px solid #52525b' }} title="Màu viền" />
                            <div style={{ width: '24px', height: '16px', borderRadius: '4px', background: th.accent }} title="Màu nhấn (Accent)" />
                          </div>

                          <span style={{ fontSize: '11px', color: 'var(--ag-text-muted)', lineHeight: 1.3 }}>
                            {th.desc}
                          </span>
                        </div>
                      );
                    })}
                  </div>
                </div>

                {/* Tùy chỉnh chi tiết 4 tông màu (Full Palette Customization) */}
                <div style={{ padding: '16px', background: 'var(--ag-bg-base, #1c1c1f)', border: '1px solid var(--ag-border, #2e2e33)', borderRadius: '10px', display: 'flex', flexDirection: 'column', gap: '14px' }}>
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: '8px' }}>
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '2px' }}>
                      <span style={{ fontSize: '13px', fontWeight: 700, color: 'var(--ag-text-primary)' }}>
                        Tùy Chỉnh 4 Tông Màu (Custom Palette)
                      </span>
                      <span style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)' }}>
                        Tự do chọn màu cho từng phần hoặc bấm tự động phối màu để giao diện đổi đồng bộ đẹp mắt.
                      </span>
                    </div>

                    <button
                      type="button"
                      onClick={() => {
                        const harmonized = autoHarmonizeColors(customBg);
                        if (harmonized) {
                          setCustomSurface(harmonized.surface);
                          setCustomBorder(harmonized.border);
                          setCustomAccent(harmonized.accent);
                          setActiveThemeId('custom');
                          handleApplyTheme('custom', customBg, harmonized.surface, harmonized.border, harmonized.accent);
                        }
                      }}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: '6px',
                        padding: '5px 12px',
                        borderRadius: '6px',
                        background: 'rgba(56, 189, 248, 0.15)',
                        border: '1px solid var(--ag-blue, #38bdf8)',
                        color: 'var(--ag-blue, #38bdf8)',
                        fontSize: '11.5px',
                        fontWeight: 600,
                        cursor: 'pointer',
                      }}
                      className="hover:bg-sky-500/25"
                      title="Tự động tính toán màu Bề mặt, Viền và Điểm nhấn hài hòa với Màu nền chính bạn đã chọn"
                    >
                      Tự động phối màu theo nền
                    </button>
                  </div>

                  <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(130px, 1fr))', gap: '12px' }}>
                    {/* 1. Nền chính */}
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                      <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500 }}>1. Màu nền chính</span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                        <input
                          type="color"
                          value={customBg}
                          onChange={(e) => {
                            const col = e.target.value;
                            setCustomBg(col);
                            setActiveThemeId('custom');
                            const harmonized = autoHarmonizeColors(col);
                            const nextSurface = harmonized ? harmonized.surface : customSurface;
                            const nextBorder = harmonized ? harmonized.border : customBorder;
                            const nextAccent = harmonized ? harmonized.accent : customAccent;
                            setCustomSurface(nextSurface);
                            setCustomBorder(nextBorder);
                            setCustomAccent(nextAccent);
                            handleApplyTheme('custom', col, nextSurface, nextBorder, nextAccent);
                          }}
                          style={{ width: '34px', height: '34px', borderRadius: '6px', border: '1px solid #3f3f46', cursor: 'pointer', background: 'transparent', padding: '2px' }}
                        />
                        <span style={{ fontSize: '11px', fontFamily: 'monospace', color: '#e4e4e7' }}>{customBg.toUpperCase()}</span>
                      </div>
                    </div>

                    {/* 2. Bề mặt / Sidebar */}
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                      <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500 }}>2. Bề mặt / Thẻ</span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                        <input
                          type="color"
                          value={customSurface}
                          onChange={(e) => {
                            const col = e.target.value;
                            setCustomSurface(col);
                            setActiveThemeId('custom');
                            handleApplyTheme('custom', customBg, col, customBorder, customAccent);
                          }}
                          style={{ width: '34px', height: '34px', borderRadius: '6px', border: '1px solid #3f3f46', cursor: 'pointer', background: 'transparent', padding: '2px' }}
                        />
                        <span style={{ fontSize: '11px', fontFamily: 'monospace', color: '#e4e4e7' }}>{customSurface.toUpperCase()}</span>
                      </div>
                    </div>

                    {/* 3. Đường viền */}
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                      <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500 }}>3. Đường viền</span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                        <input
                          type="color"
                          value={customBorder}
                          onChange={(e) => {
                            const col = e.target.value;
                            setCustomBorder(col);
                            setActiveThemeId('custom');
                            handleApplyTheme('custom', customBg, customSurface, col, customAccent);
                          }}
                          style={{ width: '34px', height: '34px', borderRadius: '6px', border: '1px solid #3f3f46', cursor: 'pointer', background: 'transparent', padding: '2px' }}
                        />
                        <span style={{ fontSize: '11px', fontFamily: 'monospace', color: '#e4e4e7' }}>{customBorder.toUpperCase()}</span>
                      </div>
                    </div>

                    {/* 4. Điểm nhấn Accent */}
                    <div style={{ display: 'flex', flexDirection: 'column', gap: '6px' }}>
                      <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500 }}>4. Màu nhấn</span>
                      <div style={{ display: 'flex', alignItems: 'center', gap: '6px' }}>
                        <input
                          type="color"
                          value={customAccent}
                          onChange={(e) => {
                            const col = e.target.value;
                            setCustomAccent(col);
                            setActiveThemeId('custom');
                            handleApplyTheme('custom', customBg, customSurface, customBorder, col);
                          }}
                          style={{ width: '34px', height: '34px', borderRadius: '6px', border: '1px solid #3f3f46', cursor: 'pointer', background: 'transparent', padding: '2px' }}
                        />
                        <span style={{ fontSize: '11px', fontFamily: 'monospace', color: '#e4e4e7' }}>{customAccent.toUpperCase()}</span>
                      </div>
                    </div>
                  </div>
                </div>

                {/* NÚT ÁP DỤNG THAY ĐỔI GIAO DIỆN (APPLY THEME CHANGES) */}
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    padding: '14px 18px',
                    background: 'var(--ag-bg-base, #18181b)',
                    border: '1px solid var(--ag-border, #2e2e34)',
                    borderRadius: '10px',
                    marginTop: '4px',
                  }}
                >
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '2px' }}>
                    <span style={{ fontSize: '13px', fontWeight: 600, color: 'var(--ag-text-primary)' }}>
                      Xác nhận áp dụng giao diện
                    </span>
                    <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)' }}>
                      Lưu cài đặt màu sắc và áp dụng tức thì cho toàn bộ không gian làm việc IDE & Vibe Mode.
                    </span>
                  </div>

                  <button
                    type="button"
                    onClick={() => handleApplyTheme(activeThemeId, customBg, customSurface, customBorder, customAccent)}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '6px',
                      padding: '8px 20px',
                      background: themeApplied ? '#10b981' : 'var(--ag-text-primary)',
                      color: themeApplied ? 'var(--ag-text-primary)' : '#09090b',
                      border: 'none',
                      borderRadius: '8px',
                      fontSize: '12.5px',
                      fontWeight: 600,
                      cursor: 'pointer',
                      transition: 'all 0.18s ease',
                      boxShadow: '0 2px 8px rgba(0, 0, 0, 0.35)',
                    }}
                    className="hover:opacity-90 active:scale-95"
                  >
                    <Check size={14} />
                    <span>{themeApplied ? 'Đã áp dụng thành công!' : 'Áp dụng giao diện'}</span>
                  </button>
                </div>
              </div>
            )}

            {activeTab === 'general' && (
              <div className="settings-page" style={{ padding: '24px', overflowY: 'auto' }}>
                <h3 style={{ fontSize: '16px', fontWeight: 700, margin: '0 0 4px 0', color: 'var(--ag-text-primary)' }}>Khởi động & Hành vi Ứng dụng</h3>
                <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', marginBottom: '20px' }}>Tùy biến hành vi khởi động, công cụ tương tác và trải nghiệm người dùng trong IDE.</p>

                {workspace && <WorkspaceTerminalAccess key={workspace} workspace={workspace} />}

                <div style={{ marginBottom: 20 }}>
                  <label style={{ display: 'inline-flex', gap: 8, alignItems: 'center' }}>
                    <input type="checkbox" checked={developerMode} onChange={event => setDeveloperMode(event.target.checked)} />
                    Chế độ nhà phát triển
                  </label>
                  {developerMode && <React.Suspense fallback={<p>Đang tải công cụ kiểm thử…</p>}><DeveloperResearchTools /></React.Suspense>}
                </div>

                <div style={{ marginBottom: '20px', background: 'rgba(255, 255, 255, 0.03)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '14px', padding: '16px' }}>
                  <label style={{ fontSize: '12.5px', color: 'var(--ag-text-primary)', display: 'block', marginBottom: '8px', fontWeight: 600 }}>
                    Chế độ khởi động mặc định (Startup Workspace)
                  </label>
                  <select
                    value={startupMode}
                    onChange={(e) => {
                      setStartupMode(e.target.value);
                      handleSaveGeneralSetting('startup_mode', e.target.value);
                    }}
                    style={{ background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px', width: '100%' }}
                  >
                    <option value="vibe">Vibe Workspace — Giao diện hội thoại lập trình</option>
                    <option value="ide">IDE Workspace — Giao diện Monaco Code Editor & Terminal</option>
                    <option value="assistant">Trợ lý Workspace — Trợ lý cá nhân & điều phối đa nền tảng</option>
                  </select>
                </div>

                <div style={{ display: 'flex', flexDirection: 'column', gap: '12px' }}>
                  {/* Toggle 1: Vibe Toolbar */}
                  <div style={{ padding: '14px 18px', background: 'rgba(255, 255, 255, 0.03)', borderRadius: '14px', border: '1px solid rgba(255, 255, 255, 0.08)', display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <div style={{ paddingRight: '16px' }}>
                      <div style={{ fontSize: '13px', color: 'var(--ag-text-primary)', fontWeight: 600, marginBottom: '2px' }}>
                        Thanh tiến độ tác vụ Vibe Coding (Plan, CMD, Code, Browser)
                      </div>
                      <div style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)' }}>
                        Hiển thị thanh theo dõi trạng thái các bước kế hoạch và công cụ chạy ngầm ở đáy khung hội thoại.
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={vibeToolbarEnabled}
                      onChange={(next) => {
                        setVibeToolbarEnabled(next);
                        localStorage.setItem('ttgide_show_vibe_toolbar', String(next));
                        WailsService.saveSetting('vibe_toolbar', String(next));
                        window.dispatchEvent(new Event('ttgide_toggle_toolbar'));
                        notifySave(`Đã ${next ? 'bật' : 'tắt'} thanh công cụ Vibe`);
                      }}
                    />
                  </div>

                  {/* Toggle 2: Smooth Auto Scroll */}
                  <div style={{ padding: '14px 18px', background: 'rgba(255, 255, 255, 0.03)', borderRadius: '14px', border: '1px solid rgba(255, 255, 255, 0.08)', display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <div style={{ paddingRight: '16px' }}>
                      <div style={{ fontSize: '13px', color: 'var(--ag-text-primary)', fontWeight: 600, marginBottom: '2px' }}>
                        Tự động cuộn theo luồng phản hồi AI (Auto Scroll)
                      </div>
                      <div style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)' }}>
                        Tự động cuộn trang khi AI sinh mã hoặc in kết quả terminal mà không làm giật màn hình.
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={autoScroll}
                      onChange={(next) => {
                        setAutoScroll(next);
                        localStorage.setItem('ttgide_auto_scroll', String(next));
                        WailsService.saveSetting('auto_scroll', String(next));
                        notifySave(`Đã ${next ? 'bật' : 'tắt'} tự động cuộn`);
                      }}
                    />
                  </div>

                  {/* Toggle 3: Sound on completion */}
                  <div style={{ padding: '14px 18px', background: 'rgba(255, 255, 255, 0.03)', borderRadius: '14px', border: '1px solid rgba(255, 255, 255, 0.08)', display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <div style={{ paddingRight: '16px' }}>
                      <div style={{ fontSize: '13px', color: 'var(--ag-text-primary)', fontWeight: 600, marginBottom: '2px' }}>
                        Âm thanh thông báo khi hoàn thành tác vụ
                      </div>
                      <div style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)' }}>
                        Phát âm thanh nhẹ khi AI xử lý xong nhiệm vụ lập trình dài để bạn quay lại xem kết quả.
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={soundEnabled}
                      onChange={(next) => {
                        setSoundEnabled(next);
                        localStorage.setItem('ttgide_sound_enabled', String(next));
                        WailsService.saveSetting('sound_enabled', String(next));
                        notifySave(`Đã ${next ? 'bật' : 'tắt'} âm thanh thông báo`);
                      }}
                    />
                  </div>
                </div>
              </div>
            )}

            {/* TAB: EDITOR */}
            {activeTab === 'editor' && (
              <div className="settings-page" style={{ padding: '24px', overflowY: 'auto' }}>
                <h3 style={{ fontSize: '16px', fontWeight: 700, margin: '0 0 4px 0', color: 'var(--ag-text-primary)' }}>Monaco Code Editor</h3>
                <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', marginBottom: '20px' }}>Tùy chỉnh thụt lề, ngắt dòng và trải nghiệm viết mã trong trình biên tập.</p>

                <div style={{ marginBottom: '18px', background: 'rgba(255, 255, 255, 0.03)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '14px', padding: '16px' }}>
                  <label style={{ fontSize: '12.5px', color: 'var(--ag-text-primary)', display: 'block', marginBottom: '8px', fontWeight: 600 }}>Kích thước Tab (Indentation Size)</label>
                  <select
                    value={tabSize}
                    onChange={(e) => {
                      setTabSize(e.target.value);
                      handleSaveGeneralSetting('editor_tab_size', e.target.value);
                      notifySave('Đã lưu Tab size');
                    }}
                    style={{ background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px', width: '100%' }}
                  >
                    <option value="2">2 Spaces (Chuẩn Frontend / Web)</option>
                    <option value="4">4 Spaces (Chuẩn Python / Go / Backend)</option>
                  </select>
                </div>

                <div style={{ display: 'flex', flexDirection: 'column', gap: '12px' }}>
                  {/* Toggle: Word Wrap */}
                  <div style={{ padding: '14px 18px', background: 'rgba(255, 255, 255, 0.03)', borderRadius: '14px', border: '1px solid rgba(255, 255, 255, 0.08)', display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <div>
                      <div style={{ fontSize: '13px', color: 'var(--ag-text-primary)', fontWeight: 600, marginBottom: '2px' }}>
                        Tự động ngắt dòng mã nguồn (Word Wrap)
                      </div>
                      <div style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)' }}>
                        Tự động xuống dòng khi nội dung vượt quá chiều ngang cửa sổ trình soạn thảo.
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={wordWrap === 'on'}
                      onChange={(next) => {
                        const val = next ? 'on' : 'off';
                        setWordWrap(val);
                        handleSaveGeneralSetting('editor_word_wrap', val);
                        notifySave(`Đã ${next ? 'bật' : 'tắt'} tự động ngắt dòng`);
                      }}
                    />
                  </div>

                  {/* Toggle: One Click Copy */}
                  <div style={{ padding: '14px 18px', background: 'rgba(255, 255, 255, 0.03)', borderRadius: '14px', border: '1px solid rgba(255, 255, 255, 0.08)', display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
                    <div>
                      <div style={{ fontSize: '13px', color: 'var(--ag-text-primary)', fontWeight: 600, marginBottom: '2px' }}>
                        Sao chép mã 1-Click (One-Click Code Copy)
                      </div>
                      <div style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)' }}>
                        Hiển thị nút sao chép nhanh trên mọi khối mã nguồn được sinh ra.
                      </div>
                    </div>
                    <ToggleSwitch
                      checked={quickCopy}
                      onChange={(next) => {
                        setQuickCopy(next);
                        localStorage.setItem('ttgide_quick_copy', String(next));
                        WailsService.saveSetting('quick_copy', String(next));
                        notifySave(`Đã ${next ? 'bật' : 'tắt'} sao chép 1-click`);
                      }}
                    />
                  </div>
                </div>

                <div style={{ background: 'rgba(255, 255, 255, 0.03)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '12px', padding: '14px 18px', marginTop: '16px' }}>
                  <div style={{ fontSize: '12px', color: 'var(--ag-text-secondary)' }}>
                    Cài đặt Monaco Editor được lưu tự động và áp dụng tức thì cho mọi tệp tin đang mở.
                  </div>
                </div>
              </div>
            )}

            {/* TAB: THEO DÕI TOKEN & CHI PHÍ (HERMES TOKEN TRACKING) */}
            {activeTab === 'usage' && (
              <div className="settings-page" style={{ padding: '24px', overflowY: 'auto' }}>
                <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: '18px' }}>
                  <div>
                    <h3 style={{ fontSize: '16px', fontWeight: 700, margin: '0 0 4px 0', color: 'var(--ag-text-primary)' }}>Theo dõi Token & Chi phí</h3>
                    <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', margin: 0 }}>Thống kê chi tiết số lượt gọi, token tiêu thụ và chi phí ước tính theo từng model.</p>
                  </div>
                  <button
                    onClick={() => {
                      setIsLoadingUsage(true);
                      WailsService.getDailyModelUsage().then(u => {
                        setDailyUsage(u || []);
                        setIsLoadingUsage(false);
                      }).catch(() => setIsLoadingUsage(false));
                    }}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      gap: '6px',
                      background: 'rgba(255, 255, 255, 0.08)',
                      border: '1px solid rgba(255, 255, 255, 0.12)',
                      color: 'var(--ag-text-primary)',
                      padding: '6px 14px',
                      borderRadius: '8px',
                      fontSize: '12px',
                      cursor: 'pointer',
                    }}
                    className="hover:bg-white/15"
                  >
                    <RefreshCw size={13} className={isLoadingUsage ? 'animate-spin' : ''} />
                    Làm mới
                  </button>
                </div>

                {/* Dashboard Metrics Cards */}
                <div style={{ display: 'grid', gridTemplateColumns: 'repeat(4, 1fr)', gap: '12px', marginBottom: '20px' }}>
                  <div style={{ background: 'rgba(255, 255, 255, 0.04)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '12px', padding: '14px' }}>
                    <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500, textTransform: 'uppercase' }}>Tổng Requests</div>
                    <div style={{ fontSize: '20px', fontWeight: 700, color: 'var(--ag-text-primary)', marginTop: '4px' }}>
                      {dailyUsage.reduce((acc, curr) => acc + (curr.requests || 0), 0).toLocaleString()}
                    </div>
                  </div>
                  <div style={{ background: 'rgba(255, 255, 255, 0.04)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '12px', padding: '14px' }}>
                    <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500, textTransform: 'uppercase' }}>Input Tokens</div>
                    <div style={{ fontSize: '20px', fontWeight: 700, color: 'var(--ag-text-primary)', marginTop: '4px' }}>
                      {dailyUsage.reduce((acc, curr) => acc + (curr.promptTokens || 0), 0).toLocaleString()}
                    </div>
                  </div>
                  <div style={{ background: 'rgba(255, 255, 255, 0.04)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '12px', padding: '14px' }}>
                    <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500, textTransform: 'uppercase' }}>Output Tokens</div>
                    <div style={{ fontSize: '20px', fontWeight: 700, color: '#4ade80', marginTop: '4px' }}>
                      {dailyUsage.reduce((acc, curr) => acc + (curr.completionTokens || 0), 0).toLocaleString()}
                    </div>
                  </div>
                  <div style={{ background: 'rgba(255, 255, 255, 0.04)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '12px', padding: '14px' }}>
                    <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', fontWeight: 500, textTransform: 'uppercase' }}>Ước tính Chi phí ($)</div>
                    <div style={{ fontSize: '20px', fontWeight: 700, color: '#facc15', marginTop: '4px' }}>
                      ${dailyUsage.reduce((acc, curr) => acc + (curr.costUsd || 0), 0).toFixed(4)}
                    </div>
                  </div>
                </div>

                {/* Table of Daily Usage */}
                <div style={{ background: 'rgba(255, 255, 255, 0.03)', border: '1px solid rgba(255, 255, 255, 0.08)', borderRadius: '14px', overflow: 'hidden' }}>
                  <div style={{ padding: '12px 16px', borderBottom: '1px solid rgba(255, 255, 255, 0.08)', fontSize: '13px', fontWeight: 600, color: 'var(--ag-text-primary)' }}>
                    Nhật ký tiêu thụ Model gần đây
                  </div>
                  {dailyUsage.length === 0 ? (
                    <div style={{ padding: '36px', textAlign: 'center', color: 'var(--ag-text-muted)', fontSize: '12.5px' }}>
                      Chưa ghi nhận lượt gọi nào trong ngày hôm nay. Dữ liệu sẽ tự động tích lũy khi bạn chat hoặc chạy tác vụ.
                    </div>
                  ) : (
                    <div style={{ overflowX: 'auto' }}>
                      <table style={{ width: '100%', borderCollapse: 'collapse', fontSize: '12px', textAlign: 'left' }}>
                        <thead>
                          <tr style={{ borderBottom: '1px solid rgba(255, 255, 255, 0.06)', color: 'var(--ag-text-secondary)' }}>
                            <th style={{ padding: '10px 16px', fontWeight: 500 }}>Ngày</th>
                            <th style={{ padding: '10px 16px', fontWeight: 500 }}>Provider</th>
                            <th style={{ padding: '10px 16px', fontWeight: 500 }}>Model</th>
                            <th style={{ padding: '10px 16px', fontWeight: 500, textAlign: 'right' }}>Requests</th>
                            <th style={{ padding: '10px 16px', fontWeight: 500, textAlign: 'right' }}>Input</th>
                            <th style={{ padding: '10px 16px', fontWeight: 500, textAlign: 'right' }}>Output</th>
                            <th style={{ padding: '10px 16px', fontWeight: 500, textAlign: 'right' }}>Chi phí</th>
                          </tr>
                        </thead>
                        <tbody>
                          {dailyUsage.map((row, idx) => (
                            <tr key={idx} style={{ borderBottom: '1px solid rgba(255, 255, 255, 0.04)', color: 'var(--ag-text-secondary)' }}>
                              <td style={{ padding: '10px 16px', fontFamily: 'monospace', color: 'var(--ag-text-secondary)' }}>{row.date || 'Hôm nay'}</td>
                              <td style={{ padding: '10px 16px', fontWeight: 600 }}>{row.provider}</td>
                              <td style={{ padding: '10px 16px', fontFamily: 'monospace', color: 'var(--ag-text-primary)' }}>{row.model}</td>
                              <td style={{ padding: '10px 16px', textAlign: 'right' }}>{row.requests}</td>
                              <td style={{ padding: '10px 16px', textAlign: 'right', fontFamily: 'monospace' }}>{row.promptTokens?.toLocaleString()}</td>
                              <td style={{ padding: '10px 16px', textAlign: 'right', fontFamily: 'monospace' }}>{row.completionTokens?.toLocaleString()}</td>
                              <td style={{ padding: '10px 16px', textAlign: 'right', color: '#facc15', fontFamily: 'monospace' }}>${row.costUsd?.toFixed(4)}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              </div>
            )}

            {/* TAB: SHORTCUTS */}
            {activeTab === 'shortcuts' && (
              <div className="settings-page" style={{ padding: '20px' }}>
                <h3 style={{ fontSize: '15px', fontWeight: 700, margin: '0 0 4px 0' }}>Bảng Phím Tắt Toàn Cục</h3>
                <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', marginBottom: '16px' }}>Tăng tốc độ làm việc với các tổ hợp phím tắt chuẩn.</p>

                <div style={{ display: 'flex', flexDirection: 'column', gap: '8px' }}>
                  {[
                    { key: 'Ctrl + M', desc: 'Chuyển đổi tức thì giữa IDE ↔ AI Workspace ↔ Multi-AI' },
                    { key: 'Ctrl + 1 / 2 / 3', desc: 'Chuyển trực tiếp tới IDE (1), AI Workspace (2), Multi-AI (3)' },
                    { key: 'Ctrl + Shift + P', desc: 'Mở Command Palette tìm kiếm lệnh nhanh' },
                    { key: 'Ctrl + ,', desc: 'Mở Cài đặt hệ thống & AI Providers' },
                    { key: 'Ctrl + O', desc: 'Mở thư mục dự án (Open Workspace Folder)' },
                    { key: 'Ctrl + S', desc: 'Lưu tệp tin hiện tại' },
                    { key: 'Ctrl + Enter', desc: 'Gửi prompt hoặc Chạy toàn bộ pipeline Multi-AI' },
                    { key: 'Ctrl + Z', desc: 'Khôi phục về Checkpoint gần nhất (1-Click Rollback)' },
                  ].map((sc) => (
                    <div
                      key={sc.key}
                      style={{
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'space-between',
                        padding: '8px 12px',
                        background: 'var(--ag-bg-card)',
                        border: '1px solid #27272a',
                        borderRadius: '6px',
                      }}
                    >
                      <span style={{ fontSize: '13px', color: 'var(--ag-text-secondary)' }}>{sc.desc}</span>
                      <span style={{ fontFamily: 'monospace', fontSize: '11px', background: '#141416', border: '1px solid #333338', padding: '3px 8px', borderRadius: '4px', color: 'var(--ag-text-primary)' }}>
                        {sc.key}
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {/* TAB: STORAGE */}
            {activeTab === 'storage' && (
              <div className="settings-page" style={{ padding: '20px' }}>
                <h3 style={{ fontSize: '15px', fontWeight: 700, margin: '0 0 4px 0' }}>Cơ sở dữ liệu SQLite & Lưu trữ</h3>
                <p style={{ fontSize: '12px', color: 'var(--ag-text-secondary)', marginBottom: '16px' }}>Dữ liệu lưu trữ cục bộ tại <code>.ttgide/ttgide.db</code> và cấu hình toàn cục tại <code>%APPDATA%\TaitestgameIDE</code>.</p>
                <div style={{ background: 'var(--ag-bg-card)', border: '1px solid #27272a', borderRadius: '8px', padding: '14px', fontSize: '12px' }}>
                  <div style={{ marginBottom: '8px' }}>
                    <span style={{ color: 'var(--ag-text-muted)' }}>Vị trí SQLite: </span>
                    <span style={{ color: 'var(--ag-text-primary)', fontFamily: 'monospace' }}>.ttgide/ttgide.db</span>
                  </div>
                  <div style={{ marginBottom: '8px' }}>
                    <span style={{ color: 'var(--ag-text-muted)' }}>Cấu hình Toàn Cục: </span>
                    <span style={{ color: 'var(--ag-text-primary)', fontFamily: 'monospace' }}>%APPDATA%/TaitestgameIDE/models.json</span>
                  </div>
                  <div style={{ marginBottom: '8px' }}>
                    <span style={{ color: 'var(--ag-text-muted)' }}>Trạng thái: </span>
                    <span style={{ color: '#a1a1aa', fontWeight: 600 }}>Local SQLite (kiểm chứng khi mở workspace)</span>
                  </div>
                  <div style={{ color: 'var(--ag-text-muted)' }}>
                    Tự động lưu toàn bộ AI models, providers, phiên hội thoại, lịch sử Multi-AI runs, checkpoints, và memory dự án.
                  </div>
                </div>

                <div style={{ display: 'flex', gap: '10px', marginTop: '16px' }}>
                  <button
                    onClick={async () => {
                      try {
                        await WailsService.saveSetting('model_credential_cooldowns', '{}');
                        notifySave('Đã xóa toàn bộ Cooldowns của Models!');
                      } catch (err: any) {
                        notifySave('Lỗi khi xóa cooldowns: ' + err);
                      }
                    }}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      gap: '8px',
                      background: 'rgba(255, 255, 255, 0.08)',
                      border: '1px solid rgba(255, 255, 255, 0.12)',
                      color: 'var(--ag-text-primary)',
                      padding: '8px 16px',
                      borderRadius: '10px',
                      fontSize: '12px',
                      fontWeight: 500,
                      cursor: 'pointer',
                    }}
                    className="hover:bg-white/15"
                  >
                    <RefreshCw size={13} />
                    Xóa Cache Cooldowns
                  </button>
                </div>
              </div>
            )}
          </div>
        </div>

        {/* MODAL OVERLAY: Thêm nhà cung cấp Mới - Thiết kế Glassmorphism hiện đại */}
        {showAddProvider && (
          <div className="workspace-dialog-backdrop settings-subdialog-backdrop"
            style={{
              position: 'fixed',
              inset: 0,
              zIndex: 10001,
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              background: 'rgba(0, 0, 0, 0.75)',
              backdropFilter: 'blur(8px)',
            }}
          >
            <div ref={providerDialogRef} className="settings-subdialog" role="dialog" aria-modal="true" aria-label="Cấu hình nhà cung cấp"
              style={{
                width: '560px',
                background: 'rgba(24, 24, 28, 0.98)',
                border: '1px solid rgba(255, 255, 255, 0.12)',
                borderRadius: '18px',
                padding: '24px',
                boxShadow: '0 24px 60px rgba(0, 0, 0, 0.75), 0 0 0 1px rgba(255, 255, 255, 0.05)',
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '16px' }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: '10px' }}>

                  <div>
                    <span style={{ fontWeight: 700, fontSize: '15px', color: 'var(--ag-text-primary)', display: 'block' }}>
                      {editingProviderObj ? 'Chỉnh sửa nhà cung cấp' : 'Kết nối nhà cung cấp'}
                    </span>
                    <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)' }}>Chọn cấu hình mẫu, nhập endpoint và thông tin xác thực.</span>
                  </div>
                </div>
                <button
                  onClick={() => setShowAddProvider(false)}
                  aria-label="Đóng cấu hình nhà cung cấp"
                  style={{ background: 'rgba(255, 255, 255, 0.06)', border: 'none', color: 'var(--ag-text-secondary)', cursor: 'pointer', width: '28px', height: '28px', borderRadius: '6px', display: 'flex', alignItems: 'center', justifyContent: 'center' }}
                  className="hover:bg-white/10 hover:text-white"
                >
                  <X size={15} />
                </button>
              </div>

              <div className="provider-template">
                <label>Cấu hình mẫu <span>{PRESET_PROVIDERS.length} lựa chọn</span></label>
                <button type="button" className="provider-template-trigger" aria-expanded={isPresetDropdownOpen} onClick={() => setIsPresetDropdownOpen(!isPresetDropdownOpen)}><span>{providerPreset}</span><ChevronDown size={14} /></button>
                {isPresetDropdownOpen && <div className="provider-template-picker">
                  <input aria-label="Tìm cấu hình nhà cung cấp" autoFocus placeholder="Tìm theo tên, endpoint hoặc nền tảng…" value={presetSearch} onChange={(e) => setPresetSearch(e.target.value)} />
                  <div className="provider-template-options">
                    {PRESET_PROVIDERS.filter((preset) => !presetSearch.trim() || `${preset.name} ${preset.desc} ${preset.baseUrl}`.toLowerCase().includes(presetSearch.toLowerCase().trim())).map((preset) => <button type="button" key={preset.name} aria-pressed={providerPreset === preset.name} onClick={() => { handleSelectPreset(preset.name); setIsPresetDropdownOpen(false); setPresetSearch(''); }}><div style={{display:'flex',alignItems:'center',gap:8}}><BrandLogo name={preset.name} size={22}/><strong>{preset.name}</strong></div><span>{preset.desc}</span><small>{preset.baseUrl}</small></button>)}
                    {!PRESET_PROVIDERS.some((preset) => `${preset.name} ${preset.desc} ${preset.baseUrl}`.toLowerCase().includes(presetSearch.toLowerCase().trim())) && <p className="dialog-muted">Không tìm thấy cấu hình. Chọn cấu hình mặc định để nhập endpoint riêng.</p>}
                  </div>
                </div>}
                {(() => { const preset = PRESET_PROVIDERS.find((item) => item.name === providerPreset); return preset?.keyUrl ? <button type="button" className="provider-key-link" onClick={() => WailsService.openBrowserURL(preset.keyUrl!)}>Tạo API key tại {preset.keyUrlLabel || preset.name} <ExternalLink size={11} /></button> : <p className="dialog-muted">Nhập endpoint đang chạy và thông tin xác thực nếu được yêu cầu.</p>; })()}
              </div>

              <div style={{ marginBottom: '14px' }}>
                <label htmlFor="provider-name" style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px', fontWeight: 600 }}>Tên hiển thị</label>
                <input
                  id="provider-name"
                  type="text"
                  value={provName}
                  onChange={(e) => setProvName(e.target.value)}
                  placeholder="ví dụ: OpenRouter Gateway"
                  style={{ width: '100%', background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                />
              </div>

              <div style={{ marginBottom: '14px' }}>
                <label htmlFor="provider-api-style" style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px', fontWeight: 600 }}>Giao thức API</label>
                <select id="provider-api-style"
                  value={/\/responses\/?(?:[?#].*)?$/.test(provBaseUrl.trim()) ? 'responses' : 'auto'}
                  onChange={(e) => {
                    const url = provBaseUrl.trim();
                    try {
                      const endpoint = new URL(url);
                      const path = endpoint.pathname.replace(/\/+$/, '').replace(/\/responses$/, '');
                      endpoint.pathname = e.target.value === 'responses'
                        ? path.replace(/\/(chat\/completions|models)$/, '').replace(/(?:\/v1)?$/, '/v1') + '/responses'
                        : path || '/';
                      setProvBaseUrl(endpoint.toString());
                      setProviderSaveError('');
                    } catch {
                      setProviderSaveError('Nhập Base URL hợp lệ trước khi chọn giao thức.');
                    }
                  }}>
                  <option value="auto">Compatible / Tự động</option>
                  <option value="responses">OpenAI Responses API</option>
                </select>
              </div>

              <div style={{ marginBottom: '14px' }}>
                <label htmlFor="provider-endpoint" style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px', fontWeight: 600 }}>Endpoint / Base URL</label>
                <input
                  id="provider-endpoint"
                  type="text"
                  value={provBaseUrl}
                  onChange={(e) => setProvBaseUrl(e.target.value)}
                  placeholder="https://openrouter.ai/api/v1"
                  style={{ width: '100%', background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px', fontFamily: 'monospace' }}
                />
                <div style={{ fontSize: '11px', color: 'var(--ag-text-secondary)', marginTop: '5px', display: 'flex', alignItems: 'center', gap: '4px' }}>
                  <span>Dùng endpoint của nhà cung cấp; Gemini native dùng <code>/v1beta</code>. Không thêm <code>/models</code>.</span>
                </div>
              </div>

              <div style={{ marginBottom: '20px' }}>
                <label htmlFor="provider-api-key" style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px', fontWeight: 600 }}>API key</label>
                <input
                  id="provider-api-key"
                  type="password"
                  value={provApiKey}
                  onChange={(e) => setProvApiKey(e.target.value)}
                  placeholder="sk-... hoặc 'free' nếu là local bridge"
                  style={{ width: '100%', background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                />
              </div>

              {providerSaveError && <p className="dialog-notice is-error" role="alert">{providerSaveError}</p>}
              <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '10px' }}>
                <button
                  onClick={() => setShowAddProvider(false)}
                  style={{ background: 'rgba(255, 255, 255, 0.08)', border: '1px solid rgba(255, 255, 255, 0.1)', color: 'var(--ag-text-secondary)', borderRadius: '10px', padding: '8px 16px', fontSize: '12px', cursor: 'pointer' }}
                  className="hover:bg-white/12"
                >
                  Hủy
                </button>
                <button
                  className="dialog-secondary-action"
                  onClick={() => handleSaveProvider(false)}
                  disabled={providerSaving || !provName.trim() || !provBaseUrl.trim()}
                >{providerSaving ? 'Đang lưu…' : 'Lưu cấu hình'}</button>
                <button
                  onClick={() => handleSaveProvider(true)}
                  disabled={providerSaving || !provName.trim() || !provBaseUrl.trim()}
                  style={{ background: 'var(--ag-bg-card)', border: 'none', color: 'var(--ag-text-primary)', borderRadius: '10px', padding: '8px 18px', fontSize: '12px', fontWeight: 600, cursor: 'pointer', display: 'flex', alignItems: 'center', gap: '6px' }}
                  className="hover:opacity-95 active:scale-95"
                >
                  <Download size={13} />
                  Lưu & tải danh sách model
                </button>
              </div>
            </div>
          </div>
        )}

        {/* MODAL OVERLAY: Thêm Model Lẻ Thủ Công - Thiết kế Glassmorphism hiện đại */}
        {showAddManualModel && (
          <div className="workspace-dialog-backdrop settings-subdialog-backdrop"
            style={{
              position: 'fixed',
              inset: 0,
              zIndex: 10001,
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              background: 'rgba(0, 0, 0, 0.75)',
              backdropFilter: 'blur(8px)',
            }}
          >
            <div ref={modelDialogRef} className="settings-subdialog" role="dialog" aria-modal="true" aria-label="Thêm model"
              style={{
                width: '560px',
                background: 'rgba(24, 24, 28, 0.98)',
                border: '1px solid rgba(255, 255, 255, 0.12)',
                borderRadius: '18px',
                padding: '24px',
                boxShadow: '0 24px 60px rgba(0, 0, 0, 0.75), 0 0 0 1px rgba(255, 255, 255, 0.05)',
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '16px' }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: '10px' }}>
                  <div style={{ width: '32px', height: '32px', borderRadius: '10px', background: 'rgba(56, 189, 248, 0.15)', display: 'flex', alignItems: 'center', justifyContent: 'center' }}>

                  </div>
                  <div>
                    <span style={{ fontWeight: 700, fontSize: '15px', color: 'var(--ag-text-primary)', display: 'block' }}>Thêm Model Lẻ Vào IDE</span>
                    <span style={{ fontSize: '11px', color: 'var(--ag-text-secondary)' }}>Tự định nghĩa model từ Cổng Provider đã chọn</span>
                  </div>
                </div>
                <button
                  onClick={() => setShowAddManualModel(false)}
                  style={{ background: 'rgba(255, 255, 255, 0.06)', border: 'none', color: 'var(--ag-text-secondary)', cursor: 'pointer', width: '28px', height: '28px', borderRadius: '6px', display: 'flex', alignItems: 'center', justifyContent: 'center' }}
                  className="hover:bg-white/10 hover:text-white"
                >
                  <X size={15} />
                </button>
              </div>

              <div style={{ marginBottom: '14px' }}>
                <label style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px', fontWeight: 600 }}>
                  Mã Model (Model API Name) <span style={{ color: '#ef4444' }}>*</span>
                </label>
                <input
                  type="text"
                  value={manualModelName}
                  onChange={(e) => handleManualModelChange(e.target.value)}
                  placeholder="ví dụ: deepseek-chat, gpt-4o, qwen-2.5-coder..."
                  style={{ width: '100%', background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px', fontFamily: 'monospace' }}
                />
              </div>

              <div style={{ marginBottom: '20px' }}>
                <label style={{ fontSize: '11.5px', color: 'var(--ag-text-secondary)', display: 'block', marginBottom: '6px', fontWeight: 600 }}>Tên hiển thị trong IDE (Tự động điền)</label>
                <input
                  type="text"
                  value={manualDisplayName}
                  onChange={(e) => setManualDisplayName(e.target.value)}
                  placeholder="ví dụ: DeepSeek Chat (V3)"
                  style={{ width: '100%', background: 'rgba(0, 0, 0, 0.35)', border: '1px solid rgba(255, 255, 255, 0.12)', borderRadius: '10px', padding: '9px 12px', color: 'var(--ag-text-primary)', fontSize: '12px' }}
                />
              </div>

              <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '10px' }}>
                <button
                  onClick={() => setShowAddManualModel(false)}
                  style={{ background: 'rgba(255, 255, 255, 0.08)', border: '1px solid rgba(255, 255, 255, 0.1)', color: 'var(--ag-text-secondary)', borderRadius: '10px', padding: '8px 16px', fontSize: '12px', cursor: 'pointer' }}
                  className="hover:bg-white/12"
                >
                  Hủy
                </button>
                <button
                  onClick={handleSaveManualModel}
                  style={{ background: 'var(--ag-bg-card)', border: 'none', color: 'var(--ag-text-primary)', borderRadius: '10px', padding: '8px 18px', fontSize: '12px', fontWeight: 600, cursor: 'pointer' }}
                  className="hover:opacity-95 active:scale-95"
                >
                  Lưu Model Vào IDE
                </button>
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  );
};
