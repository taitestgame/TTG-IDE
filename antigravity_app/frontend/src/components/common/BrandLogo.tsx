// ============================================================================
// TỆP: frontend/src/components/common/BrandLogo.tsx
// MỤC ĐÍCH: Thành phần hiển thị biểu tượng thương hiệu (OpenAI, Anthropic, Gemini, DeepSeek, Telegram, Canva, GitHub...).
// LIÊN KẾT: Dùng trong ModelSelector, MCPSettings, AssistantWindow để nhận diện trực quan nhà cung cấp và công cụ.
// ============================================================================

import React, { useState } from 'react';
import { BRAND_LOGOS } from '../../services/brandLogos';

// [BrandLogoProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho brand biểu trưng thương hiệu (Logo) props | Liên kết: frontend/src/components/common/BrandLogo.tsx.
interface BrandLogoProps {
  name: string;
  size?: number;
}

const SLUG_ALIASES: Record<string, string> = {
  huggingface: 'hugging_face',
  'hugging-face': 'hugging_face',
  n8n: 'n8n-official',
  postgres: 'prisma-postgres',
  postgresql: 'prisma-postgres',
  prisma: 'prisma-postgres',
  wordpress: 'wordpress-com',
  twilio: 'twilio-docs',
  microsoft: 'microsoft-learn',
  unreal: 'unreal-engine',
  comfy: 'comfy-cloud',
  comfyui: 'comfy-cloud',
};

const BRAND_COLORS: Record<string, string> = {
  openai: 'linear-gradient(135deg, #10a37f, #0d8a6a)',
  google: 'linear-gradient(135deg, #4285F4, #34A853)',
  gemini: 'linear-gradient(135deg, #4285F4, #8ab4f8)',
  anthropic: 'linear-gradient(135deg, #d97706, #b45309)',
  claude: 'linear-gradient(135deg, #d97706, #f59e0b)',
  deepseek: 'linear-gradient(135deg, #2563eb, #38bdf8)',
  openrouter: 'linear-gradient(135deg, #6366f1, #8b5cf6)',
  github: 'linear-gradient(135deg, #334155, #0f172a)',
  git: 'linear-gradient(135deg, #f97316, #ea580c)',
  telegram: 'linear-gradient(135deg, #0ea5e9, #0284c7)',
  slack: 'linear-gradient(135deg, #ec4899, #8b5cf6)',
  discord: 'linear-gradient(135deg, #5865F2, #4752C4)',
  'agent-desktop': 'linear-gradient(135deg, #3b82f6, #1d4ed8)',
  agent_desktop: 'linear-gradient(135deg, #3b82f6, #1d4ed8)',
  chrome: 'linear-gradient(135deg, #f59e0b, #ea580c)',
  devtools: 'linear-gradient(135deg, #0ea5e9, #2563eb)',
  browser: 'linear-gradient(135deg, #06b6d4, #2563eb)',
  aws: 'linear-gradient(135deg, #f59e0b, #d97706)',
  canva: 'linear-gradient(135deg, #00c4cc, #7d2ae8)',
  postgres: 'linear-gradient(135deg, #3b82f6, #1e40af)',
  ttg: 'linear-gradient(135deg, #38bdf8, #0284c7)',
};

// [BrandLogo] Tác dụng: Component/Hàm giao diện xử lý brand biểu trưng thương hiệu (Logo) | Liên kết: frontend/src/components/common/BrandLogo.tsx.
export function BrandLogo({ name, size = 18 }: BrandLogoProps) {
  const [failed, setFailed] = useState(false);
  const rawKey = (name || '').toLowerCase().trim();
  const normalizedKey = rawKey.replace(/\s+/g, '-');
  const source =
    BRAND_LOGOS[name] ||
    BRAND_LOGOS[rawKey] ||
    BRAND_LOGOS[normalizedKey] ||
    BRAND_LOGOS[SLUG_ALIASES[rawKey] || ''] ||
    BRAND_LOGOS[SLUG_ALIASES[normalizedKey] || ''];

  const matchedColor = Object.entries(BRAND_COLORS).find(([k]) => rawKey.includes(k))?.[1];

  if (source && !failed) {
    const isLightFilledSvg = source.toLowerCase().endsWith('.svg');
    return (
      <span
        className="brand-logo-badge"
        style={{
          width: size,
          height: size,
          minWidth: size,
          minHeight: size,
          maxWidth: size,
          maxHeight: size,
          display: 'inline-flex',
          alignItems: 'center',
          justifyContent: 'center',
          background: isLightFilledSvg
            ? matchedColor || 'linear-gradient(145deg, #1e293b, #0f172a)'
            : 'rgba(255, 255, 255, 0.96)',
          border: isLightFilledSvg
            ? '1px solid rgba(148, 163, 184, 0.28)'
            : '1px solid rgba(255, 255, 255, 0.22)',
          borderRadius: Math.max(5, Math.round(size * 0.24)),
          padding: Math.max(2, Math.round(size * 0.14)),
          boxShadow: 'inset 0 1px 0 rgba(255, 255, 255, 0.1), 0 1px 3px rgba(0, 0, 0, 0.35)',
          flexShrink: 0,
          flexGrow: 0,
        }}
        title={name}
      >
        <img
          src={source}
          alt={name}
          onError={() => setFailed(true)}
          style={{
            width: '100%',
            height: '100%',
            objectFit: 'contain',
            display: 'block',
            filter: isLightFilledSvg ? 'brightness(1.18) contrast(1.1)' : 'none',
          }}
        />
      </span>
    );
  }

  const initials = (name || 'AI')
    .replace(/[^a-zA-Z0-9\s]/g, ' ')
    .trim()
    .split(/\s+/)
    .map((w) => w[0])
    .join('')
    .slice(0, 2)
    .toUpperCase() || 'AI';

  return (
    <span
      className="brand-logo-badge"
      aria-hidden="true"
      title={name}
      style={{
        width: size,
        height: size,
        minWidth: size,
        minHeight: size,
        maxWidth: size,
        maxHeight: size,
        display: 'inline-flex',
        alignItems: 'center',
        justifyContent: 'center',
        background: matchedColor || 'linear-gradient(135deg, #334155, #1e293b)',
        border: '1px solid rgba(255, 255, 255, 0.18)',
        borderRadius: Math.max(5, Math.round(size * 0.24)),
        boxShadow: 'inset 0 1px 0 rgba(255, 255, 255, 0.12), 0 1px 3px rgba(0, 0, 0, 0.35)',
        color: '#ffffff',
        fontSize: Math.max(9, Math.round(size * 0.38)),
        fontWeight: 700,
        letterSpacing: '0.01em',
        flexShrink: 0,
        flexGrow: 0,
      }}
    >
      {initials}
    </span>
  );
}
