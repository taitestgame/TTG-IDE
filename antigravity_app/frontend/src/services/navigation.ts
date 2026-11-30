// ============================================================================
// TỆP: frontend/src/services/navigation.ts
// MỤC ĐÍCH: Nguồn trạng thái điều hướng duy nhất (Single Source of Truth) cho toàn bộ
//           workspace, tiêu đề, phím tắt, icon danh mục Lab và chính sách inspector.
// ============================================================================

import { AppMode } from '../types';
import { VI } from './i18n';

export type ResearchSubLabId = 'experiments' | 'living' | 'causal' | 'resumable';

export interface WorkspaceRouteMeta {
  id: AppMode;
  label: string;
  title: string;
  subtitle: string;
  shortcut?: string;
  supportsInspector: boolean;
  defaultFocus: 'conversation' | 'editor' | 'research' | 'comparison' | 'settings';
}

export const WORKSPACE_ROUTES: Record<AppMode, WorkspaceRouteMeta> = {
  vibe: {
    id: 'vibe',
    label: VI.nav.vibe,
    title: 'Không gian Vibe',
    subtitle: 'Hội thoại và lập trình cộng tác cùng Agent',
    shortcut: 'Ctrl+2',
    supportsInspector: true,
    defaultFocus: 'conversation',
  },
  ide: {
    id: 'ide',
    label: VI.nav.ide,
    title: 'Trình soạn thảo mã nguồn',
    subtitle: 'Monaco Editor, Terminal, Git và AI Chat tích hợp',
    shortcut: 'Ctrl+1',
    supportsInspector: true,
    defaultFocus: 'editor',
  },
  assistant: {
    id: 'assistant',
    label: VI.nav.assistant,
    title: 'Trợ lý cá nhân',
    subtitle: 'Hội thoại, công cụ, lịch chạy và kết nối hệ thống',
    shortcut: 'Ctrl+Space',
    supportsInspector: true,
    defaultFocus: 'conversation',
  },
  research: {
    id: 'research',
    label: VI.nav.research,
    title: VI.research.title,
    subtitle: VI.research.subtitle,
    shortcut: 'Ctrl+4',
    supportsInspector: true,
    defaultFocus: 'research',
  },
  'multi-ai': {
    id: 'multi-ai',
    label: VI.nav.multiAi,
    title: VI.multiAi.title,
    subtitle: VI.multiAi.subtitle,
    shortcut: 'Ctrl+3',
    supportsInspector: false,
    defaultFocus: 'comparison',
  },
  settings: {
    id: 'settings',
    label: VI.nav.settings,
    title: VI.nav.settings,
    subtitle: 'Cấu hình mô hình, giao diện, bố cục, công cụ và bảo mật',
    shortcut: 'Ctrl+,',
    supportsInspector: false,
    defaultFocus: 'settings',
  },
};

export const PRIMARY_NAV_ORDER: AppMode[] = ['vibe', 'ide', 'assistant', 'research', 'multi-ai'];

export interface ResearchSubLabMeta {
  id: ResearchSubLabId;
  label: string;
  shortDesc: string;
  iconKey: 'experiments' | 'living' | 'causal' | 'resumable';
}

export const RESEARCH_SUB_LABS: ResearchSubLabMeta[] = [
  {
    id: 'experiments',
    label: VI.research.labs.experiments,
    shortDesc: 'Thử nghiệm có kiểm soát, lập trình kiểm chứng và đối chiếu nhánh',
    iconKey: 'experiments',
  },
  {
    id: 'living',
    label: VI.research.labs.living,
    shortDesc: 'Lập chỉ mục AST, đồ thị ký hiệu và kiểm thử liên quan',
    iconKey: 'living',
  },
  {
    id: 'causal',
    label: VI.research.labs.causal,
    shortDesc: 'Truy vết nguyên nhân gốc từ stack trace và thay đổi gần nhất',
    iconKey: 'causal',
  },
  {
    id: 'resumable',
    label: VI.research.labs.resumable,
    shortDesc: 'Khôi phục tác vụ gián đoạn và học từ kết quả đã kiểm chứng',
    iconKey: 'resumable',
  },
];

export function getWorkspaceRoute(mode: AppMode): WorkspaceRouteMeta {
  return WORKSPACE_ROUTES[mode] || WORKSPACE_ROUTES.vibe;
}

export function getResearchSubLabMeta(sub: ResearchSubLabId): ResearchSubLabMeta {
  return RESEARCH_SUB_LABS.find((item) => item.id === sub) || RESEARCH_SUB_LABS[0];
}
