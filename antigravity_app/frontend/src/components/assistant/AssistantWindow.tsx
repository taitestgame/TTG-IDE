// ============================================================================
// TỆP: frontend/src/components/assistant/AssistantWindow.tsx
// MỤC ĐÍCH: Cửa sổ Trợ lý TTG IDE toàn hệ thống: điều phối IDE, kết nối MCP Hub, RAG tự động, Telegram và Quantum Lab.
// LIÊN KẾT: Giao tiếp trực tiếp với Go backend qua AssistantCall và đồng bộ ngữ cảnh với toàn bộ dự án.
// ============================================================================

import AnchoredPopover from '../common/AnchoredPopover';
import { sameAssistantResult } from './notchConversation';
import { assistantActivityEvents } from './assistantActivity';
import NotchSettings from '../common/NotchSettings';
import { BrandLogo } from '../common/BrandLogo';
import { PermissionSelector, PermissionMode } from '../common/PermissionSelector';
import { StandardFileIcon } from '../common/StandardFileIcon';
import { ChatImageThumbnail } from '../common/ChatImageThumbnail';
import { ImageViewerModal } from '../common/ImageViewerModal';
import { TelegramLiveChatModal } from '../agent/TelegramLiveChatModal';
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { BrowserOpenURL } from '../../../wailsjs/runtime/runtime';
import {
  Sparkles,
  PanelLeft,
  Search,
  MessageSquare,
  Network,
  Clock3,
  BookOpen,
  Plug,
  Settings2,
  Globe,
  Monitor,
  Code2,
  Image,
  FileText,
  Plus,
  ArrowUp,
  Square,
  X,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  CheckCircle2,
  Shield,
} from 'lucide-react';
import { MarkdownMessage } from '../agent/MarkdownMessage';
import { useModalFocus } from '../common/useModalFocus';
import { useChatAttachments } from '../../services/chatAttachments';
import { ConversationHeader } from '../conversation/ConversationHeader';
import { trackFlow, type Flow } from '../conversation/harnessFlow';
import { ActivityPanel } from '../conversation/ActivityPanel';
import { TimelineActivityEntry } from '../conversation/ConversationTimeline';
import { DetailsDrawer } from '../shell/DetailsDrawer';
import { VI } from '../../services/i18n';
import { Plan, ToolCall, UnifiedMessage } from '../../types';
import './AssistantWindow.css';

// [client] Tác dụng: Component/Hàm giao diện xử lý client | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
const client = () => {
  const app = (window as any).go?.main?.App;
  return {
    Call: app.AssistantCall,
    PickFiles: app.AssistantPickFiles,
    ReadImage: app.AssistantReadSessionImage,
    OpenArtifact: app.AssistantOpenArtifact,
  };
};

// [api] Tác dụng: Component/Hàm giao diện xử lý api | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
async function api(method: string, data: any = {}) {
  const raw = await client().Call(method, JSON.stringify(data));
  return raw ? JSON.parse(raw) : null;
}

type SourcePreview = { title: string; url: string; imageUrl: string };

function openSourceUrl(value: string) {
  try {
    const url = new URL(value);
    if (['http:', 'https:'].includes(url.protocol) && !url.username && !url.password) {
      BrowserOpenURL(url.href);
    }
  } catch {
    // Incomplete URLs in old transcripts are not navigable.
  }
}

function AssistantSourceCard({ sessionId, messageId, source }: {
  sessionId: string;
  messageId: string;
  source: SourcePreview;
}) {
  const card = useRef<HTMLDivElement>(null);
  const [image, setImage] = useState<string | null>(null);

  useEffect(() => {
    const host = card.current;
    if (!sessionId || !host) return;
    let disposed = false;
    const observer = new IntersectionObserver(entries => {
      if (!entries.some(entry => entry.isIntersecting)) return;
      observer.disconnect();
      void api('source_image', { id: sessionId, messageId, url: source.imageUrl }).then(data => {
        if (disposed) return;
        setImage(typeof data === 'string' && /^data:image\/(png|jpeg|webp|gif);base64,/.test(data) ? data : '');
      }).catch(() => {
        if (!disposed) setImage('');
      });
    }, { rootMargin: '120px' });
    observer.observe(host);
    return () => {
      disposed = true;
      observer.disconnect();
    };
  }, [sessionId, messageId, source.imageUrl]);

  return (
    <div ref={card} className="asst-source-card">
      {image ? <img src={image} alt={source.title} onError={() => setImage('')} /> : (
        <div className="asst-source-placeholder">
          <Image size={18} aria-hidden="true" />
          {image === null ? 'Đang tải ảnh nguồn' : 'Không tải được ảnh nguồn'}
        </div>
      )}
      <button type="button" onClick={() => openSourceUrl(source.url)} title="Mở bài gốc">
        <span>{source.title}</span>
        <ExternalLink size={14} aria-hidden="true" />
      </button>
    </div>
  );
}

type Row = { id: string; title: string; updatedAt?: string };
type Message = {
  id: string;
  sender: string;
  content: string;
  toolCallsJSON?: string;
  toolCallsJson?: string;
  toolCalls?: string;
};
type Snapshot = {
  delegations?: {task_id:string;state:string;result:string}[];
  messages: Message[];
  events: any[];
  running: boolean;
  revision?: string;
  messagesUnchanged?: boolean;
  error?: string;
  question?: { question: string; options: string[]; vibeTaskId?: string; choiceOnly?: boolean };
  delegatedApprovals?: Snapshot['events'];
};

const idePresets = [
  {
    name: 'TTG IDE Workspace Bridge',
    command: 'npx',
    args: ['-y', '@modelcontextprotocol/server-filesystem', '.'],
    desc: 'Kết nối & đồng bộ trực tiếp cây thư mục dự án trên TTG IDE',
  },
  {
    name: 'Git & GitHub Bridge',
    command: 'npx',
    args: ['-y', '@modelcontextprotocol/server-github'],
    desc: 'Kết nối kho mã nguồn, PR, Issue và nhánh Git vào TTG IDE',
  },
  {
    name: 'Browser & Web Bridge',
    command: 'npx',
    args: ['-y', '@modelcontextprotocol/server-puppeteer'],
    desc: 'Tự động hóa trình duyệt, kiểm thử giao diện web trên TTG IDE',
  },
  {
    name: 'Postgres / SQLite Bridge',
    command: 'npx',
    args: ['-y', '@modelcontextprotocol/server-postgres'],
    desc: 'Truy vấn và đồng bộ cơ sở dữ liệu trực tiếp trong TTG IDE',
  },
];

// [basename] Tác dụng: Component/Hàm giao diện xử lý basename | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
const basename = (path: string) => path.split(/[\\/]/).pop() || path;
// [fileExt] Tác dụng: Component/Hàm giao diện xử lý tệp tin ext | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
const fileExt = (path: string) => {
  const base = basename(path);
  const parts = base.split('.');
  return parts.length > 1 ? (parts.pop() || 'FILE').toUpperCase() : 'FILE';
};

// [metadata] Tác dụng: Component/Hàm giao diện xử lý metadata | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
function metadata(message: Message): any {
  try {
    return JSON.parse(message.toolCallsJSON || message.toolCallsJson || message.toolCalls || '{}');
  } catch {
    return {};
  }
}

// [Modal] Tác dụng: Component/Hàm giao diện xử lý hộp thoại (Modal) | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
function Modal({ title, wide, close, children }: { title: string; wide?: boolean; close: () => void; children: React.ReactNode }) {
  const ref = useModalFocus(true, close);
  return (
    <div className="asst-modal-backdrop" onClick={e => { if (e.target === e.currentTarget) close(); }}>
      <section className={`asst-modal ${wide ? 'is-wide' : ''}`} role="dialog" aria-modal="true" aria-label={title} ref={ref}>
        <header>
          <h2>{title}</h2>
          <button aria-label="Đóng" onClick={close}><X size={16} /></button>
        </header>
        <div className="asst-modal-body">{children}</div>
      </section>
    </div>
  );
}

// [AssistantWindow] Tác dụng: Component/Hàm giao diện xử lý Trợ lý đa năng cửa sổ giao diện | Liên kết: frontend/src/components/assistant/AssistantWindow.tsx.
export default function AssistantWindow({
  onBack,
  embeddedInShell = false,
  notificationControl,
  activityHost,
  activityOpen = false,
  onActivityOpenChange,
  autoOpenActivity = true,
  onToggleAutoOpenActivity,
  onSessionsSync,
}: {
  onBack: () => void;
  embeddedInShell?: boolean;
  notificationControl?: React.ReactNode;
  activityHost?: HTMLElement | null;
  activityOpen?: boolean;
  onActivityOpenChange?: (open: boolean) => void;
  autoOpenActivity?: boolean;
  onToggleAutoOpenActivity?: (open: boolean) => void;
  onSessionsSync?: (sessions: Row[], currentId: string) => void;
}) {
  const [info, setInfo] = useState<any>(null);
  const [sessions, setSessions] = useState<Row[]>([]);
  const [id, setID] = useState('');
  const [snapshot, setSnapshot] = useState<Snapshot>({ messages: [], events: [], running: false });
  const [text, setText] = useState('');
  const [files, setFiles] = useState<string[]>([]);
  const [previews, setPreviews] = useState<Record<string, string>>({});
  const [previewImage, setPreviewImage] = useState<string | null>(null);
  const [modal, setModal] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [filter, setFilter] = useState('');
  const [toolTab, setToolTab] = useState('all');
  const [data, setData] = useState<any>(null);
  const [form, setForm] = useState<any>({});
  const [showTgConfig, setShowTgConfig] = useState(false);
  const [tgLiveOpen, setTgLiveOpen] = useState(false);
  const [tgStatus, setTgStatus] = useState<any>(null);
  const toolsAnchor = useRef<HTMLDivElement>(null);
  const [toolsOpen, setToolsOpen] = useState(false);
  const [sidebarOpen, setSidebarOpen] = useState(!embeddedInShell);
  const [showJumpLatest, setShowJumpLatest] = useState(false);
  const [activityPinned, setActivityPinned] = useState(false);
  const autoOpenedRun = useRef(false);
  const activitySession = useRef('');
  const input = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    const textarea = input.current;
    if (!textarea) return;
    textarea.style.height = 'auto';
    textarea.style.height = `${textarea.scrollHeight}px`;
  }, [text]);
  const transcriptRef = useRef<HTMLElement>(null);
  const end = useRef<HTMLDivElement>(null);
  const selectedID = useRef('');
  selectedID.current = id;
  const textRef = useRef(text);
  textRef.current = text;
  const filesRef = useRef(files);
  filesRef.current = files;
  const draftsBySessionRef = useRef<Record<string, { text: string; files: string[] }>>({});
  const isNearBottomRef = useRef(true);

  const fail = useCallback((e: any) => setError(String(e?.message || e)), []);
  const addFiles = (chosen: string[]) => {
    const session = id;
    if (!session || selectedID.current !== session) return;
    setFiles(old => Array.from(new Set([...old, ...chosen])).slice(0, 20));
    for (const path of chosen) {
      if (!/\.(png|jpe?g|webp|gif)$/i.test(path)) continue;
      void client().ReadImage(session, path).then((image: string) => {
        if (selectedID.current === session) setPreviews(old => ({ ...old, [path]: image }));
      }).catch(() => {});
    }
  };
  const attachments = useChatAttachments(id, addFiles);
  const sendPending = useRef(false);
  const openArtifact = useCallback((path: string) => {
    void client().OpenArtifact(path).catch(fail);
  }, [fail]);

  const refreshSessions = useCallback(async () => {
    const rows = (await api('sessions')) || [];
    setSessions(rows);
    onSessionsSync?.(rows, selectedID.current);
    return rows;
  }, [onSessionsSync]);

  const loadInfo = useCallback(async () => {
    const value = await api('info');
    setInfo(value);
    try {
      const tg = await api('telegram');
      setTgStatus(tg);
    } catch {
      /* ignore */
    }
    return value;
  }, []);

  const select = useCallback(async (next: string) => {
    const prevId = selectedID.current;
    if (prevId && prevId !== next) {
      draftsBySessionRef.current[prevId] = { text: textRef.current, files: filesRef.current };
    }
    selectedID.current = next;
    setID(next);
    setSnapshot({ messages: [], events: [], running: false });
    setModal('');
    setError('');
    const restored = draftsBySessionRef.current[next];
    setText(restored?.text ?? '');
    setFiles(restored?.files ?? []);
    await api('select', { id: next });
  }, []);

  const newChat = useCallback(async () => {
    try {
      const prevId = selectedID.current;
      if (prevId) {
        draftsBySessionRef.current[prevId] = { text: textRef.current, files: filesRef.current };
      }
      const result = await api('new');
      const nextId = result?.id;
      if (!nextId) throw new Error('Không nhận được mã phiên hội thoại mới từ backend Trợ lý.');
      selectedID.current = nextId;
      setID(nextId);
      setSnapshot({ messages: [], events: [], running: false });
      setText('');
      setFiles([]);
      setError('');
      setModal('');
      draftsBySessionRef.current[nextId] = { text: '', files: [] };
      await api('select', { id: nextId });
      const rows = await refreshSessions();
      onSessionsSync?.(rows, nextId);
      window.setTimeout(() => input.current?.focus(), 20);
    } catch (e) {
      fail(e);
    }
  }, [fail, onSessionsSync, refreshSessions]);

  // Sync active session ID with AppSidebar whenever sessions or id change
  useEffect(() => {
    onSessionsSync?.(sessions, id);
  }, [sessions, id, onSessionsSync]);

  // Bridge events from AppSidebar so "Cuộc hội thoại mới" works cleanly in Assistant mode (BUG-UI-01)
  useEffect(() => {
    const onNew = () => { void newChat(); };
    const onSelect = (ev: Event) => {
      const targetId = (ev as CustomEvent<{ id?: string }>).detail?.id;
      if (targetId) void select(targetId);
    };
    const onDelete = (ev: Event) => {
      const targetId = (ev as CustomEvent<{ id?: string }>).detail?.id;
      if (!targetId) return;
      void (async () => {
        await api('delete_session', { id: targetId });
        delete draftsBySessionRef.current[targetId];
        const rows = await refreshSessions();
        if (selectedID.current !== targetId) return;
        if (rows.length) await select(rows[0].id);
        else await newChat();
      })().catch(fail);
    };
    const onOpenPanel = (ev: Event) => {
      const panel = (ev as CustomEvent<{ panel?: string }>).detail?.panel;
      if (panel) void open(panel);
    };
    window.addEventListener('ttg-assistant-new-chat', onNew);
    window.addEventListener('ttg-assistant-select-session', onSelect);
    window.addEventListener('ttg-assistant-delete-session', onDelete);
    window.addEventListener('ttg-assistant-open-panel', onOpenPanel);
    return () => {
      window.removeEventListener('ttg-assistant-new-chat', onNew);
      window.removeEventListener('ttg-assistant-select-session', onSelect);
      window.removeEventListener('ttg-assistant-delete-session', onDelete);
      window.removeEventListener('ttg-assistant-open-panel', onOpenPanel);
    };
  }, [newChat, select, refreshSessions, fail]);

  useEffect(() => {
    let alive = true;
    (async () => {
      try {
        const value = await loadInfo();
        const rows = await refreshSessions();
        if (!alive) return;
        if (value.currentSessionId && rows.some((r: Row) => r.id === value.currentSessionId)) {
          setID(value.currentSessionId);
        } else {
          await newChat();
        }
      } catch (e) {
        if (alive) fail(e);
      }
    })();
    return () => {
      alive = false;
    };
  }, [loadInfo, refreshSessions, newChat, fail]);

  useEffect(() => {
    if (!id) return;
    let alive = true;
    let inFlight = false;
    let revision = '';
    async function poll() {
      if (!alive || inFlight) return;
      inFlight = true;
      try {
        const value: Snapshot = await api('snapshot', { id, revision });
        if (alive && selectedID.current === id) {
          if (revision && value.revision && revision !== value.revision) void refreshSessions();
          revision = value.revision || '';
          setSnapshot(old => ({
            ...value,
            messages: value.messagesUnchanged ? old.messages : value.messages,
          }));
        }
      } catch (e) {
        if (alive) fail(e);
      } finally {
        inFlight = false;
      }
    }
    void poll();
    const timer = setInterval(poll, 850);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [id, fail, refreshSessions]);

  useEffect(() => {
    if (transcriptRef.current && isNearBottomRef.current) {
      transcriptRef.current.scrollTop = transcriptRef.current.scrollHeight;
    }
  }, [snapshot.messages.length, snapshot.running]);

  const handleTranscriptScroll = () => {
    const el = transcriptRef.current;
    if (!el) return;
    const distance = el.scrollHeight - el.scrollTop - el.clientHeight;
    const near = distance < 72;
    isNearBottomRef.current = near;
    setShowJumpLatest(!near && snapshot.messages.length > 0);
  };

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !modal && !tgLiveOpen) onBack();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [modal, tgLiveOpen, onBack]);

  async function open(name: string) {
    setModal(name);
    setFilter('');
    setData(null);
    setForm({});
    setError('');
    setShowTgConfig(false);
    const sources: Record<string, string> = {
      connections: 'connections',
      schedule: 'schedules',
      telegram: 'telegram',
      tools: 'tools',
    };
    try {
      if (sources[name]) {
        const res = await api(sources[name]);
        setData(res);
        if (name === 'telegram') setTgStatus(res);
      }
      if (name === 'history') await refreshSessions();
    } catch (e) {
      fail(e);
    }
  }

  async function send() {
    const prompt = text.trim();
    if ((!prompt && !files.length) || busy || sendPending.current || attachments.busy || !id) return;
    sendPending.current = true;
    setBusy(true);
    setError('');
    try {
      const latest: Snapshot = await api('snapshot', { id });
      if (selectedID.current !== id) return;
      if ((latest.question || latest.running) && !prompt) return;
      if (latest.question) {
        await api('answer', { id, prompt });
      } else if (latest.running) {
        await api('steer', { id, prompt });
      } else {
        const timeZone = Intl.DateTimeFormat().resolvedOptions().timeZone ?? '';
        await api('send', { id, prompt, files, timeZone });
        if (selectedID.current === id) {
          setSnapshot({ ...latest, events: [], running: true, error: undefined });
          setFiles([]);
        } else {
          draftsBySessionRef.current[id] = { text: '', files: [] };
        }
      }
      if (selectedID.current === id) setText('');
      await refreshSessions();
    } catch (e) {
      fail(e);
    } finally {
      sendPending.current = false;
      setBusy(false);
      input.current?.focus();
    }
  }

  async function pick() {
    try {
      const chosen: string[] = await client().PickFiles();
      if (!chosen?.length) return;
      addFiles(chosen);
    } catch (e) {
      fail(e);
    }
  }

  const activityEvents = assistantActivityEvents(snapshot.events);
  const currentTools = new Map<string, ToolCall>();
  let activityPlan: Plan | null = null;
  let activityStatus: string | null = null;
  let flow: Flow | undefined;
  let lastRunStart = snapshot.events.length - 1;
  while (lastRunStart >= 0 && snapshot.events[lastRunStart].type !== 'run_started') lastRunStart--;
  for (const event of snapshot.events.slice(Math.max(0, lastRunStart))) {
    flow = trackFlow(flow,event.type,event.payload);
    if (event.type === 'plan' && Array.isArray(event.payload?.steps)) activityPlan = event.payload;
    if (event.type === 'status' && typeof event.payload === 'string') activityStatus = event.payload;
    const tool = event.payload;
    if ((event.type === 'tool_start' || event.type === 'tool_end') && tool?.id && tool?.name) {
      currentTools.set(tool.id, event.type==='tool_end' ? {...tool,result:tool.result ?? ''} : tool);
    }
  }
  const hasRunningTask = snapshot.running || snapshot.delegations?.some(task => task.state === 'RUNNING');
  const showStop = hasRunningTask && !text.trim();
  const canSend = !!text.trim() || (files.length > 0 && !snapshot.question && !snapshot.running);
  const composerAction = showStop ? 'Dừng tác vụ' : snapshot.question ? 'Gửi câu trả lời' : snapshot.running ? 'Gửi bổ sung' : 'Gửi yêu cầu';
  const assistantApproval = snapshot.running
    ? [...snapshot.events]
        .reverse()
        .find(
          e =>
            e.type === 'approval_required' &&
            !snapshot.events.some(x => x.type === 'approval_resolved' && x.payload?.requestId === e.payload?.requestId)
        )
    : null;
  const pendingApprovals = [...(assistantApproval ? [assistantApproval] : []), ...(snapshot.delegatedApprovals || [])];
  const pendingApproval = pendingApprovals[0];
  const timelineMessages = useMemo<UnifiedMessage[]>(() => snapshot.messages.map(message => {
    const meta = metadata(message);
    return {
      id: message.id,
      sender: message.sender === 'user' ? 'user' : 'agent',
      text: message.content,
      toolCalls: meta.toolCalls,
      plan: meta.plan,
      runtimeError: message.sender === 'error' ? message.content : undefined,
      providerFailure: meta.providerFailure,
    };
  }), [snapshot.messages]);
  const conversationTitle = (sessions.find(session => session.id === id)?.title || 'Cuộc hội thoại mới') +
    (id.startsWith('tg_chat_') ? ' · Telegram' : '');
  const activityAvailable = currentTools.size > 0 || Boolean(activityPlan) || Boolean(pendingApproval);

  useEffect(() => {
    if (activitySession.current === id) return;
    activitySession.current = id;
    autoOpenedRun.current = false;
    if (!activityPinned) onActivityOpenChange?.(false);
  }, [id, activityPinned, onActivityOpenChange]);

  useEffect(() => {
    if (!snapshot.running) {
      autoOpenedRun.current = false;
    } else if (autoOpenActivity && activityAvailable && !autoOpenedRun.current) {
      autoOpenedRun.current = true;
      onActivityOpenChange?.(true);
    }
  }, [snapshot.running, autoOpenActivity, activityAvailable, onActivityOpenChange]);

  const jumpToActivity = (entry: TimelineActivityEntry, inspect = false) => {
    if (entry.messageId === 'live') return;
    const target = document.getElementById(`asst-msg-${entry.messageId}`);
    if (inspect) target?.querySelector('details')?.setAttribute('open', '');
    target?.scrollIntoView({ behavior: 'smooth', block: 'center' });
  };
  const shownRows = sessions.filter(
    r =>
      (r.id === id || (r.title?.trim() && r.title.trim() !== 'Cuộc trò chuyện mới')) &&
      (r.title || 'Cuộc hội thoại mới').toLowerCase().includes(filter.toLowerCase())
  );

  const titles: Record<string, string> = {
    history: 'Lịch sử trò chuyện',
    activity: 'Công việc & hoạt động',
    models: 'Model & tài khoản',
    connections: 'Trung tâm Kết nối MCP & Ứng dụng',
    schedule: 'Hẹn giờ & tự động hóa',
    settings: 'Cài đặt Trợ lý',
    telegram: 'Kênh Telegram đồng bộ',
    tools: 'Quản lý Công cụ hệ thống',
    media: 'Tạo ảnh & Media AI',
  };


  const toolMenuActions = [
    {
      id: 'files',
      title: 'Đính kèm tệp & Tài liệu',
      desc: 'Đọc PDF, Word, Excel, ảnh & tự nạp vào bộ nhớ RAG',
      Icon: FileText,
      badge: 'Auto-RAG',
      action: () => void pick(),
    },
    {
      id: 'connections',
      title: 'Kết nối MCP & Ứng dụng',
      desc: 'Canva, GitHub, Notion, Figma, Browser, CSDL…',
      Icon: Plug,
      badge: 'MCP Hub',
      action: () => void open('connections'),
    },
    {
      id: 'ide',
      title: 'Điều phối TTG IDE (Code & Vibe)',
      desc: 'Kiểm tra dự án, sửa lỗi và chạy lệnh trong TTG IDE',
      Icon: Code2,
      badge: 'Native',
      action: () => {
        setText('Dùng ide_control kiểm tra dự án hiện tại trên TTG IDE và thực hiện: ');
        input.current?.focus();
      },
    },
    {
      id: 'desktop',
      title: 'Điều khiển Máy tính & Web',
      desc: 'Thao tác ứng dụng máy tính, trình duyệt & tra cứu web',
      Icon: Monitor,
      badge: 'Agent',
      action: () => {
        setText('Giúp tôi thao tác trên máy tính / trình duyệt để: ');
        input.current?.focus();
      },
    },
    {
      id: 'schedule',
      title: 'Đặt lịch & Tự động hóa ngầm',
      desc: 'Lên lịch chạy định kỳ và báo kết quả qua Telegram',
      Icon: Clock3,
      badge: 'Cron',
      action: () => void open('schedule'),
    },
    {
      id: 'media',
      title: 'Tạo ảnh AI & Thiết kế',
      desc: 'Sinh ảnh bằng model AI hoặc công cụ thiết kế đã kết nối',
      Icon: Image,
      badge: 'Media',
      action: () => void open('media'),
    },
    {
      id: 'tools',
      title: 'Quản lý Bật / Tắt Công cụ',
      desc: `Kiểm soát chi tiết ${info?.tools?.length || 'các'} công cụ của Trợ lý`,
      Icon: Settings2,
      badge: `${info?.tools?.length || ''}`,
      action: () => void open('tools'),
    },
  ];

  const rawModelName = info?.models?.find((m: any) => m.id === info.modelId)?.name || 'Chọn model';
  const currentModelName = rawModelName.replace(/\)\)+$/, ')');
  const currentPermission = (info?.permission || 'full') as PermissionMode;

  const parseToolMeta = (tool: any) => {
    const name: string = tool?.name || '';
    const desc: string = tool?.description || '';
    if (name.startsWith('mcp__')) {
      const rest = name.slice(5);
      const parts = rest.split('__');
      const server = parts[0] || 'mcp';
      const shortName = parts.slice(1).join('__') || name;
      const cleanDesc = desc.replace(new RegExp(`^MCP\\s+${server}:\\s*`, 'i'), '');
      return { kind: 'mcp' as const, server, shortName, fullName: name, cleanDesc };
    }
    if (
      tool?.category === 'custom' ||
      name.startsWith('custom_') ||
      ['tool_forge', 'skill_manage', 'skills_list', 'skill_view', 'research_synthesis', 'remember_lesson', 'remember_preference', 'memory'].includes(name)
    ) {
      return { kind: 'evocore' as const, server: 'EvoCore', shortName: name, fullName: name, cleanDesc: desc };
    }
    let sysGroup = 'Điều phối & Nhận thức (Agent Core)';
    if (['fs', 'search', 'git'].includes(tool?.category)) {
      sysGroup = 'Tệp, Mã nguồn & Git (Workspace)';
    } else if (['desktop', 'terminal', 'browser'].includes(tool?.category)) {
      sysGroup = 'Máy tính, Terminal & Trình duyệt';
    } else if (['web', 'mcp'].includes(tool?.category)) {
      sysGroup = 'Web, Media & Cầu nối MCP';
    }
    return { kind: 'system' as const, server: sysGroup, shortName: name, fullName: name, cleanDesc: desc };
  };

  return (
    <div className={`assistant-app ${sidebarOpen ? '' : 'sidebar-hidden'}`}>
      <div className="asst-layout">
        <aside className="asst-sidebar" aria-label="Trợ lý và lịch sử">
          <div className="asst-sidebar-brand">
            <span className="asst-brand"><Sparkles size={14} /></span>
            <div className="asst-brand-copy">
              <strong>Trợ lý TTG IDE</strong>
              <small>Tích hợp RAG & Đa kênh</small>
            </div>
            <button
              className="asst-icon-btn"
              onClick={() => void open('settings')}
              title="Cài đặt Trợ lý"
              aria-label="Cài đặt Trợ lý"
            >
              <Settings2 size={13} />
            </button>
          </div>

          <button className="asst-new-chat" onClick={() => void newChat()}>
            <Plus size={14} />Cuộc trò chuyện mới
          </button>

          <label className="asst-search">
            <Search size={13} />
            <input
              aria-label="Tìm cuộc trò chuyện"
              placeholder="Tìm trong lịch sử…"
              value={filter}
              onChange={e => setFilter(e.target.value)}
            />
          </label>

          <div className="asst-sidebar-section">
            <span>LỊCH SỬ GẦN ĐÂY</span>
            <button onClick={() => void open('history')}>Tất cả</button>
          </div>

          <div className="asst-session-list">
            {shownRows.slice(0, 50).map(row => (
              <button
                className={row.id === id ? 'active' : ''}
                key={row.id}
                onClick={() => void select(row.id)}
                title={row.title}
              >
                <MessageSquare size={12} />
                <span>{row.title}</span>
                {row.id.startsWith('tg_chat_') && <em className="asst-tg-pill">TG</em>}
              </button>
            ))}
            {!shownRows.length && <p>Chưa có cuộc trò chuyện nào.</p>}
          </div>

          <div className="asst-sidebar-dock" aria-label="Điều khiển nhanh">
            <div className="asst-dock-header">TRUNG TÂM ĐIỀU KHIỂN</div>
            <div className="asst-dock-grid">
              <button className="asst-dock-card" onClick={() => void open('connections')} title="Kết nối MCP & Ứng dụng">
                <span className="asst-dock-icon is-cyan"><Plug size={13} /></span>
                <span className="asst-dock-text">
                  <strong>Kết nối Hub</strong>
                  <small>MCP & App</small>
                </span>
              </button>
              <button className="asst-dock-card" onClick={() => void open('schedule')} title="Hẹn giờ & tự động hóa">
                <span className="asst-dock-icon is-amber"><Clock3 size={13} /></span>
                <span className="asst-dock-text">
                  <strong>Hẹn giờ</strong>
                  <small>Tự động hóa</small>
                </span>
              </button>
              <button
                className={`asst-dock-card is-wide ${tgStatus?.running ? 'is-online' : ''}`}
                onClick={() => void open('telegram')}
                title="Kênh Telegram đồng bộ"
              >
                <span className="asst-dock-icon is-sky"><Network size={13} /></span>
                <span className="asst-dock-text">
                  <strong>Telegram Bot</strong>
                  <small>{tgStatus?.running ? `@${tgStatus.bot_username || 'Đang trực tuyến'}` : 'Bấm để kết nối'}</small>
                </span>
                <span className={`asst-live-badge ${tgStatus?.running ? 'is-on' : ''}`}>
                  <i />{tgStatus?.running ? 'Online' : 'Offline'}
                </span>
              </button>
            </div>

            <button
              type="button"
              className={`asst-sidebar-status ${info?.modelId ? 'is-ready' : ''}`}
              onClick={() => void open('models')}
              title="Đổi Model AI cho Trợ lý & Telegram"
            >
              <span className="asst-status-dot" />
              <span className="asst-status-copy">
                <strong>{currentModelName}</strong>
                <small>RAG tự động · {currentPermission === 'ask' ? 'Hỏi trước khi chạy' : currentPermission === 'plan' ? 'Chỉ lập kế hoạch' : 'Auto-Approve'}</small>
              </span>
              <ChevronRight size={13} className="asst-status-chevron" />
            </button>
          </div>
        </aside>

        <main className="asst-main">
          <ConversationHeader
            title={conversationTitle}
            actions={<>
              <button type="button" className="ttg-sidebar-icon-btn"
                aria-label="Cuộc hội thoại mới" title="Cuộc hội thoại mới" onClick={() => void newChat()}>
                <Plus size={15} />
              </button>
              {notificationControl}
            </>}
            detailsOpen={activityOpen}
            isRunning={!!hasRunningTask}
            onToggleTimeline={() => onActivityOpenChange ? onActivityOpenChange(!activityOpen) : void open('activity')}
          />

          <section
            ref={transcriptRef}
            onScroll={handleTranscriptScroll}
            className={`asst-transcript ${snapshot.messages.length ? '' : 'is-empty'}`}
            aria-label="Hội thoại"
          >
            {!snapshot.messages.length && (
              <div className="ttg-conv-empty" data-testid="assistant-empty-state">
                <div className="ttg-mode-emblem">
                  <Sparkles size={18} strokeWidth={1.75} />
                </div>
                <h1>Trợ lý của bạn</h1>
                <p style={{ fontSize: 13 }}>
                  Hỏi về tài liệu, điều phối dự án hoặc chuẩn bị một tác vụ định kỳ.
                </p>
                <div style={{ display: 'flex', flexWrap: 'wrap', justifyContent: 'center', gap: 6, marginTop: 6 }}>
                  {[
                    { label: 'Giao việc cho Vibe', prompt: 'Giao Vibe kiểm tra dự án hiện tại và đề xuất hướng sửa lỗi. Theo dõi và báo kết quả trong hội thoại Trợ lý này. Nếu Vibe hỏi thêm, hãy trả lời từ yêu cầu đã có hoặc chuyển câu hỏi về đây nếu cần tôi quyết định.' },
                    { label: 'Đọc tài liệu & tóm tắt', prompt: 'Đọc tệp đính kèm và tóm tắt các điểm chính.' },
                    { label: 'Đặt lịch chạy định kỳ', prompt: 'Giúp tôi tạo lịch chạy tự động cho công việc: ' },
                  ].map((chip) => (
                    <button
                      key={chip.label}
                      type="button"
                      className="ttg-btn"
                      onClick={() => {
                        setText(chip.prompt);
                        input.current?.focus();
                      }}
                    >
                      {chip.label}
                    </button>
                  ))}
                </div>
              </div>
            )}

            {!!snapshot.delegations?.length && <section className="asst-message" aria-label="Giám sát Coding Agent">
              <strong>Công việc giao cho Vibe</strong>
              {snapshot.delegations.map(task => {
                const relay = snapshot.events.filter(event => event.payload?.task_id === task.task_id);
                const questions = relay.filter(event => event.type === 'delegated_question');
                const question = questions[questions.length - 1];
                const reply = question && relay.slice(relay.lastIndexOf(question) + 1).find(event => event.type === 'delegated_answer');
                let summary = '';
                let reportPath = '';
                try {
                  const result = JSON.parse(task.result || '{}');
                  summary = typeof result.summary === 'string' ? result.summary : '';
                  reportPath = typeof result.report?.path === 'string' ? result.report.path : '';
                } catch {}
                return (
                  <div key={task.task_id}>
                    {({DISPATCHING:'Đang đối soát việc giao',RUNNING:'Vibe đang thực hiện',SUCCEEDED:'Đã hoàn tất theo kết quả Vibe',FAILED:'Vibe gặp lỗi',CANCELLED:'Đã hủy',UNVERIFIED:'Chưa xác minh hoàn tất',INTERRUPTED_UNKNOWN:'Cần đối soát tác vụ bị gián đoạn'} as Record<string,string>)[task.state] || task.state}
                    {question?.payload?.question && <p><strong>Vibe hỏi</strong> {question.payload.question}</p>}
                    {reply?.payload?.answer && <p><strong>{reply.payload.by === 'assistant' ? 'Trợ lý đã trả lời' : 'Bạn đã trả lời'}</strong> {reply.payload.answer}</p>}
                    {reportPath && <button type="button" onClick={() => void openArtifact(reportPath)}>Mở báo cáo Markdown</button>}
                    {summary && <details><summary>Kết quả từ Vibe</summary><MarkdownMessage content={summary} preserveContent linkBareFiles={false} /></details>}
                  </div>
                );
              })}
            </section>}

            {snapshot.messages.map(message => {
              const meta = metadata(message);
              return (
                <article
                  id={`asst-msg-${message.id}`}
                  className={`asst-message${message.sender === 'user' ? ' asst-user' : ''}${message.sender === 'error' ? ' asst-message-error' : ''}`}
                  key={message.id}
                >
                  {message.sender === 'error' && <small>Lỗi</small>}
                  {message.sender === 'error' && meta.providerFailure ? (
                    <div className="ttg-assistant-error">
                      <p>{message.content}</p>
                      <details><summary>Chi tiết kỹ thuật</summary><pre>{[
                        meta.providerFailure.provider,
                        meta.providerFailure.httpStatus ? `HTTP ${meta.providerFailure.httpStatus}` : '',
                        meta.providerFailure.reason,
                        meta.providerFailure.stopReason,
                        meta.providerFailure.message,
                      ].filter(Boolean).join('\n')}</pre></details>
                    </div>
                  ) : message.sender === 'error' && /Lỗi gọi Model AI|upstream_failed|HTTP [45]\d\d/i.test(message.content) ? (
                    <div className="ttg-assistant-error">
                      <strong>Mô hình chưa trả lời được</strong>
                      <p>Nhà cung cấp trả về lỗi. Bạn có thể thử lại hoặc chọn mô hình khác.</p>
                      <details><summary>Chi tiết kỹ thuật</summary><pre>{message.content}</pre></details>
                    </div>
                  ) : (
                    <MarkdownMessage content={message.content} allowRemoteImages linkBareFiles={false} onOpenFile={openArtifact} onOpenUrl={openSourceUrl}
                      sender={message.sender === 'user' ? 'user' : 'agent'} preserveContent />
                  )}
                  {meta.images?.length > 0 && (
                    <div className="asst-images">
                      {meta.images.map((src: string, i: number) => (
                        <img src={src} key={i} alt="Ảnh trong hội thoại" />
                      ))}
                    </div>
                  )}
                  {meta.sourcePreviews?.length > 0 && (
                    <section className="asst-source-previews" aria-label="Ảnh từ nguồn đã đọc">
                      <strong>Ảnh từ nguồn đã đọc</strong>
                      <div className="asst-source-grid">
                        {(meta.sourcePreviews as SourcePreview[]).map(source => (
                          <AssistantSourceCard key={source.imageUrl} sessionId={id} messageId={message.id} source={source} />
                        ))}
                      </div>
                    </section>
                  )}
                  {meta.files?.length > 0 && (
                    <div className="asst-files">
                      {meta.files.map((path: string) => (
                        <button
                          key={path}
                          className="asst-file-card"
                          onClick={() => void client().OpenArtifact(path).catch(fail)}
                          title={`Mở tệp ${path}`}
                        >
                          <StandardFileIcon filename={basename(path)} size={20} />
                          <span className="asst-file-card-info">
                            <strong>{basename(path)}</strong>
                            <small>Bấm để mở trực tiếp</small>
                          </span>
                          <span className="asst-file-ext">{fileExt(path)}</span>
                          <ExternalLink size={13} className="asst-file-open-icon" />
                        </button>
                      ))}
                    </div>
                  )}
                </article>
              );
            })}

            {hasRunningTask && !snapshot.question && !pendingApproval && (
              <div className="asst-working" role="status">
                <span className="asst-status-dot" aria-hidden="true" />
                <span>Trợ lý đang xử lý…</span>
              </div>
            )}

            {(error || (snapshot.error && !sameAssistantResult(snapshot.messages[snapshot.messages.length - 1]?.content || '', snapshot.error))) && (
              <div className="asst-error" role="alert">
                {error || snapshot.error}
                <button onClick={() => setError('')} aria-label="Đóng thông báo">×</button>
              </div>
            )}
            <div ref={end} />
          </section>

          <div className="asst-composer-area">
            <div className="asst-composer ttg-liquid-glass" data-chat-panel
              onDragOver={e => {
                if (!e.dataTransfer.types.includes('Files')) return;
                e.preventDefault();
                e.stopPropagation();
              }}
              onDrop={e => {
                if (!e.dataTransfer.files.length) return;
                e.preventDefault();
                e.stopPropagation();
                if (id && !sendPending.current) void attachments.attach(Array.from(e.dataTransfer.files));
              }}>
              {snapshot.question && (
                <div className="asst-question" role="group" aria-label={snapshot.question.question}>
                  {snapshot.question.vibeTaskId && <small>Câu hỏi từ Vibe</small>}
                  <strong>{snapshot.question.question}</strong>
                  <div>
                    {snapshot.question.options?.map(option => (
                      <button type="button" key={option} onClick={() => void api('answer', { id, prompt: option }).catch(fail)}>
                        {option}
                      </button>
                    ))}
                  </div>
                  <small>{snapshot.question.choiceOnly ? 'Chọn một phương án để Vibe tiếp tục.' : 'Chọn đáp án hoặc nhập câu trả lời bên dưới.'}</small>
                </div>
              )}
              {pendingApprovals.map(({ payload }) => (
                <div key={payload.requestId} className="asst-question" role="group" aria-label="Xác nhận thực thi">
                  <strong>{payload.vibeTaskId ? 'Vibe · ' : ''}{payload.toolName} cần phê duyệt</strong>
                  {payload.reason && <p>{payload.reason}</p>}
                  <div>
                    {[true, false].map(approved => (
                      <button
                        type="button"
                        key={String(approved)}
                        onClick={() =>
                          void api('approval', { id: payload.requestId, sessionId: id, enabled: approved }).catch(fail)
                        }
                      >
                        {approved ? 'Cho phép' : 'Từ chối'}
                      </button>
                    ))}
                  </div>
                </div>
              ))}
              {attachments.error && <div className="asst-error" role="alert">{attachments.error}</div>}
              {files.length > 0 && (
                <div className="asst-attached">
                  {files.map(path => previews[path] ? (
                    <ChatImageThumbnail
                      key={path}
                      src={previews[path]}
                      name={basename(path)}
                      onPreview={() => setPreviewImage(previews[path])}
                      onRemove={() => setFiles(v => v.filter(x => x !== path))}
                    />
                  ) : (
                    <span key={path} className="asst-attached-chip">
                      <StandardFileIcon filename={basename(path)} size={15} />
                      <span>{basename(path)}</span>
                      <em className="asst-file-ext">{fileExt(path)}</em>
                      <button
                        aria-label={`Bỏ ${basename(path)}`}
                        onClick={() => setFiles(v => v.filter(x => x !== path))}
                      >
                        ×
                      </button>
                    </span>
                  ))}
                </div>
              )}

              <textarea
                ref={input}
                rows={1}
                aria-label="Nhắn cho trợ lý"
                placeholder={
                  snapshot.question
                    ? 'Nhập câu trả lời…'
                    : snapshot.running
                      ? 'Bổ sung hoặc đổi hướng công việc…'
                      : 'Nhắn cho trợ lý… (Mọi tệp đính kèm sẽ tự động nạp vào RAG)'
                }
                value={text}
                onChange={e => setText(e.target.value)}
                onPaste={e => {
                  const images = Array.from(e.clipboardData.items)
                    .filter(item => item.kind === 'file' && item.type.startsWith('image/'))
                    .map(item => item.getAsFile())
                    .filter((file): file is File => file !== null);
                  if (!images.length) return;
                  e.preventDefault();
                  if (id && !sendPending.current) void attachments.attach(images);
                }}
                onKeyDown={e => {
                  if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                    e.preventDefault();
                    void send();
                  }
                }}
              />

              <div className="asst-composer-bar">
                <button
                  type="button"
                  className="asst-attach-pill"
                  aria-label="Đính kèm tệp"
                  disabled={!id || busy || attachments.busy}
                  title="Đính kèm PDF, Word, Excel, Ảnh (Tự động nạp RAG)"
                  onClick={() => void pick()}
                >
                  <Plus size={15} />
                </button>

                <div ref={toolsAnchor} className="asst-tools-anchor">
                  <button
                    type="button"
                    className={`asst-tools-trigger ${toolsOpen ? 'is-open' : ''}`}
                    aria-expanded={toolsOpen}
                    onClick={() => setToolsOpen(v => !v)}
                  >
                    <Sparkles size={13} />
                    <span>Công cụ</span>
                    <ChevronDown size={11} />
                  </button>
                  {toolsOpen && (
                    <AnchoredPopover
                      anchorRef={toolsAnchor}
                      direction="up"
                      width={340}
                      onClose={() => setToolsOpen(false)}
                      style={{
                        background: 'rgba(24, 24, 27, 0.98)',
                        backdropFilter: 'blur(24px)',
                        WebkitBackdropFilter: 'blur(24px)',
                        border: '1px solid rgba(255, 255, 255, 0.12)',
                        borderRadius: 16,
                        padding: 8,
                        boxShadow: '0 22px 54px rgba(0, 0, 0, 0.72), inset 0 1px 0 rgba(255, 255, 255, 0.08)',
                      }}
                    >
                      <div className="asst-tools-menu" aria-label="Công cụ và năng lực">
                        <div className="asst-tools-menu-header">
                          <span>CÔNG CỤ & KẾT NỐI TRỰC TIẾP</span>
                          <small>RAG Tự động</small>
                        </div>
                        {toolMenuActions.map(item => (
                          <button
                            type="button"
                            key={item.id}
                            className="asst-tools-menu-item"
                            onClick={() => {
                              setToolsOpen(false);
                              item.action();
                            }}
                          >
                            <span className="asst-tools-item-icon">
                              <item.Icon size={15} />
                            </span>
                            <span className="asst-tools-item-body">
                              <strong>{item.title}</strong>
                              <small>{item.desc}</small>
                            </span>
                            {item.badge && <em className="asst-tools-item-badge">{item.badge}</em>}
                          </button>
                        ))}
                      </div>
                    </AnchoredPopover>
                  )}
                </div>

                <PermissionSelector
                  mode={currentPermission}
                  onChangeMode={async nextMode => {
                    try {
                      await api('permission', { name: nextMode });
                      await loadInfo();
                    } catch (e) {
                      fail(e);
                    }
                  }}
                  direction="up"
                  compact
                />

                <span className="asst-spacer" />

                <button
                  type="button"
                  className="asst-send"
                  aria-label={composerAction}
                  title={composerAction}
                  disabled={!id || (!showStop && (busy || attachments.busy || !canSend))}
                  onClick={() => {
                    if (showStop) void api('cancel', { id }).catch(fail);
                    else void send();
                  }}
                >
                  {showStop ? <Square size={11} fill="currentColor" /> : <ArrowUp size={16} />}
                </button>
              </div>
            </div>

            <div className="asst-composer-note">
              <span>TTG IDE Assistant · Bộ nhớ RAG tự động gắn liền với Trợ lý & Telegram</span>
              <button type="button" onClick={() => setTgLiveOpen(true)}>
                {tgStatus?.running ? `● Telegram @${tgStatus.bot_username || 'Online'}` : 'Mở Telegram'}
              </button>
            </div>
          </div>
        </main>
      </div>

      {activityHost && activityOpen && createPortal(
        <DetailsDrawer
          payload={{ kind: 'trajectory', title: VI.timeline.title, subtitle: conversationTitle }}
          pinned={activityPinned}
          onTogglePin={() => setActivityPinned(value => !value)}
          onClose={() => onActivityOpenChange?.(false)}
        >
          <ActivityPanel
            flow={flow}
            sessionId={id}
            messages={timelineMessages}
            liveToolCalls={snapshot.running ? Array.from(currentTools.values()) : []}
            livePlan={snapshot.running ? activityPlan : null}
            liveStatus={snapshot.running ? activityStatus : null}
            loading={!!hasRunningTask}
            modifiedFiles={[]}
            pendingApproval={pendingApproval?.payload}
            autoOpenActivity={autoOpenActivity}
            onToggleAutoOpen={value => onToggleAutoOpenActivity?.(value)}
            onJumpToEntry={jumpToActivity}
            onInspectEntry={entry => jumpToActivity(entry, true)}
          />
        </DetailsDrawer>,
        activityHost,
      )}

      <TelegramLiveChatModal
        isOpen={tgLiveOpen}
        onClose={() => setTgLiveOpen(false)}
        onOpenFile={openArtifact}
      />

      {modal && (
        <Modal title={titles[modal] || modal} close={() => setModal('')}>
          {modal === 'history' && (
            <>
              <input
                placeholder="Tìm cuộc trò chuyện…"
                value={filter}
                onChange={e => setFilter(e.target.value)}
              />
              <button className="asst-primary" onClick={() => void newChat()}>
                ＋ Chat mới
              </button>
              {shownRows.map(row => (
                <button
                  className="asst-list-row"
                  key={row.id}
                  onClick={() => void select(row.id).catch(fail)}
                >
                  <MessageSquare size={17} />
                  <div className="asst-row-main">
                    <strong>{row.title}</strong>
                    <small>{row.id.startsWith('tg_chat_') ? 'Đồng bộ từ Telegram' : 'Phiên làm việc trên TTG IDE'}</small>
                  </div>
                </button>
              ))}
            </>
          )}

          {modal === 'activity' && (
            <>
              <p>
                {snapshot.running ? 'Đang thực hiện' : 'Không có tác vụ đang chạy trong phiên này'} · {id}
              </p>
              {activityEvents
                .map((event, i) => (
                  <details key={i} className="asst-event">
                    <summary>
                      {event.type}
                      {typeof event.payload === 'string'
                        ? ' · ' + event.payload.slice(0, 120)
                        : event.payload?.name
                          ? ' · ' + event.payload.name
                          : ''}
                    </summary>
                    <pre>
                      {typeof event.payload === 'string'
                        ? event.payload
                        : JSON.stringify(event.payload, null, 2)}
                    </pre>
                  </details>
                ))}
              {!activityEvents.length && (
                <p className="asst-empty">
                  Plan, tool, terminal, MCP, skill và agent sẽ hiện khi được gọi thực tế.
                </p>
              )}
            </>
          )}

          {modal === 'models' && (
            <>
              <p>Desktop và Telegram dùng chung model Trợ lý. Cài đặt xoay model nằm trong Cài đặt IDE → Xoay Model.</p>
              {info?.models?.map((model: any) => (
                <button
                  className="asst-list-row"
                  key={model.id}
                  onClick={async () => {
                    try {
                      await api('model', { modelId: model.id });
                      await loadInfo();
                      setModal('');
                    } catch (e) {
                      fail(e);
                    }
                  }}
                >
                  <BrandLogo name={model.name || model.id} size={24} />
                  <div className="asst-row-main">
                    <strong>{model.name}</strong>
                    <small>{model.id}</small>
                  </div>
                  <span className={info.modelId === model.id ? 'asst-badge-active' : 'asst-badge-muted'}>
                    {info.modelId === model.id ? 'Đang dùng' : 'Chọn'}
                  </span>
                </button>
              ))}
              <h3>Thêm model từ API của anh</h3>
              <div className="asst-form">
                {[
                  { key: 'name', title: 'Tên hiển thị' },
                  { key: 'model', title: 'Model ID' },
                  { key: 'url', title: 'Base URL' },
                  { key: 'apiKey', title: 'API key' },
                ].map(field => (
                  <label key={field.key}>
                    {field.title}
                    <input
                      type={field.key === 'apiKey' ? 'password' : 'text'}
                      autoComplete="off"
                      value={form[field.key] || ''}
                      onChange={e => setForm({ ...form, [field.key]: e.target.value })}
                    />
                  </label>
                ))}
              </div>
              <button
                className="asst-primary"
                onClick={async () => {
                  try {
                    await api('add_model', form);
                    await loadInfo();
                    setForm({});
                    setModal('');
                  } catch (e) {
                    fail(e);
                  }
                }}
              >
                Lưu & dùng cho Trợ lý / Telegram
              </button>
            </>
          )}

          {modal === 'connections' && (
            <>
              <p>
                Tích hợp trực tiếp các MCP Server (Canva, GitHub, Notion, Figma…), cơ sở dữ liệu và trình duyệt vào TTG IDE.
              </p>
              <div className="asst-inline-actions">
                <button onClick={() => void open('tools')}>
                  Quản lý công cụ ({info?.tools?.length || 'Tất cả'})
                </button>
                <button onClick={() => void open('telegram')}>Cổng Telegram</button>
                <button onClick={onBack}>Chuyển sang TTG Code</button>
              </div>

              <h3>Các kết nối đang hoạt động</h3>
              {data?.servers?.map((server: any) => {
                const isConnected = server.status === 'connected' || (server.toolCount ?? 0) > 0;
                return (
                  <div className="asst-list-row" key={server.name}>
                    <BrandLogo name={server.name} size={28} />
                    <div className="asst-row-main">
                      <strong>{server.name}</strong>
                      <small style={{ color: isConnected ? '#34d399' : '#94a3b8' }}>
                        {isConnected
                          ? `● Đã kết nối${server.toolCount ? ` · ${server.toolCount} công cụ` : ''}`
                          : server.status}
                      </small>
                      <small>{server.transport || 'stdio'} · {server.url || server.command || 'Lệnh cục bộ'}</small>
                    </div>
                    <div className="asst-row-actions">
                      <button
                        onClick={() =>
                          void api('check_connection', { name: server.name })
                            .then(async n => {
                              setError(`Đã kết nối và nạp ${n} công cụ của ${server.name}`);
                              await open('connections');
                            })
                            .catch(fail)
                        }
                      >
                        {isConnected ? 'Làm mới' : 'Kết nối'}
                      </button>
                      <button
                        className="asst-danger"
                        onClick={() =>
                          void api('remove_connection', { name: server.name })
                            .then(() => open('connections'))
                            .catch(fail)
                        }
                      >
                        Gỡ
                      </button>
                    </div>
                  </div>
                );
              })}

              <h3>Cầu nối nhanh cho TTG IDE (1-Click Preset)</h3>
              <div className="asst-app-grid">
                {idePresets.map(p => (
                  <button
                    key={p.name}
                    onClick={() => setForm({ name: p.name, command: p.command, argsText: JSON.stringify(p.args) })}
                  >
                    <div className="asst-app-card-head">
                      <BrandLogo name={p.name} size={28} />
                      <div>
                        <strong>{p.name}</strong>
                        <span>Điền sẵn cấu hình Bridge</span>
                      </div>
                    </div>
                    <small>{p.desc}</small>
                  </button>
                ))}
              </div>

              <h3>Thêm kết nối IDE / MCP / Giao thức riêng</h3>
              <div className="asst-form">
                {[
                  { key: 'name', title: 'Tên cầu nối / IDE / App' },
                  { key: 'url', title: 'URL HTTP/SSE (nếu kết nối qua mạng)' },
                  { key: 'command', title: 'Hoặc lệnh thực thi trên máy (npx, uvx, python, go…)' },
                  { key: 'argsText', title: 'Tham số (JSON array, VD: ["-y", "server"])' },
                ].map(field => (
                  <label key={field.key}>
                    {field.title}
                    <input
                      value={form[field.key] || ''}
                      onChange={e => setForm({ ...form, [field.key]: e.target.value })}
                    />
                  </label>
                ))}
              </div>
              <button
                className="asst-primary"
                onClick={async () => {
                  try {
                    const targetName = form.name;
                    await api('connect', { ...form, args: form.argsText ? JSON.parse(form.argsText) : [] });
                    if (targetName) {
                      const n = await api('check_connection', { name: targetName });
                      setError(`Đã kết nối và nạp ${n} công cụ của ${targetName}`);
                    }
                    await open('connections');
                  } catch (e) {
                    fail(e);
                  }
                }}
              >
                Lưu & Kích hoạt kết nối
              </button>

              <h3>Kho ứng dụng & dịch vụ phổ biến</h3>
              <input
                value={filter}
                onChange={e => setFilter(e.target.value)}
                placeholder="Tìm Canva, Notion, Figma, Linear, GitHub, Slack, Supabase…"
              />
              <div className="asst-app-grid">
                {data?.catalog
                  ?.filter((x: any) =>
                    (x.name + ' ' + x.description).toLowerCase().includes(filter.toLowerCase())
                  )
                  .map((item: any) => {
                    const srv = data?.servers?.find(
                      (s: any) => s.name?.toLowerCase() === item.name?.toLowerCase()
                    );
                    const isConnected = srv?.status === 'connected' || (srv?.toolCount ?? 0) > 0;
                    return (
                      <button
                        key={item.name}
                        className={isConnected ? 'is-connected-card' : ''}
                        onClick={async () => {
                          if (item.transport === 'stdio' || (item.url && !item.url.includes('${'))) {
                            try {
                              setError(`Đang kết nối ${item.name}…`);
                              await api(
                                'connect',
                                item.transport === 'stdio'
                                  ? { name: item.name, command: 'agent-desktop', args: ['mcp'], url: '' }
                                  : { name: item.name, url: item.url, command: '', args: [] }
                              );
                              const n = await api('check_connection', { name: item.name });
                              setError(`Đã kết nối và nạp ${n} công cụ của ${item.name}`);
                              await open('connections');
                            } catch (e) {
                              fail(e);
                            }
                          } else {
                            setForm({ name: item.name, url: item.url, command: '', argsText: '' });
                          }
                        }}
                      >
                        <div className="asst-app-card-head">
                          <BrandLogo name={item.name} size={28} />
                          <div>
                            <strong>{item.name}</strong>
                            <span style={isConnected ? { color: '#34d399' } : undefined}>
                              {isConnected
                                ? `● Đã kết nối${srv?.toolCount ? ` (${srv.toolCount} công cụ)` : ''}`
                                : 'Kết nối 1 chạm'}
                            </span>
                          </div>
                        </div>
                        <small>{item.description}</small>
                      </button>
                    );
                  })}
              </div>

              <h3>Kỹ năng chuyên môn (Skills)</h3>
              {info?.skills?.map((skill: any) => (
                <div className="asst-list-row" key={skill.name}>
                  <BookOpen size={16} />
                  <div className="asst-row-main">
                    <strong>{skill.name}</strong>
                    <small>{skill.description}</small>
                  </div>
                </div>
              ))}
            </>
          )}

          {modal === 'tools' && (() => {
            const allTools: any[] = (data?.tools || []).filter((t: any) =>
              (t.name + ' ' + t.description).toLowerCase().includes(filter.toLowerCase())
            );
            const enriched = allTools.map(t => ({ ...t, meta: parseToolMeta(t) }));
            const systemList = enriched.filter(t => t.meta.kind === 'system');
            const evoList = enriched.filter(t => t.meta.kind === 'evocore');
            const mcpByServer: Record<string, any[]> = {};
            for (const t of enriched) {
              if (t.meta.kind === 'mcp') {
                if (!mcpByServer[t.meta.server]) mcpByServer[t.meta.server] = [];
                mcpByServer[t.meta.server].push(t);
              }
            }
            const mcpServers = Object.keys(mcpByServer).sort();

            const renderToolRow = (tool: any) => (
              <div className="asst-list-row" key={tool.name}>
                {tool.meta.kind === 'mcp' ? (
                  <BrandLogo name={tool.meta.server} size={22} />
                ) : (
                  <span className={`asst-tool-cat-dot is-${tool.meta.kind}`} />
                )}
                <div className="asst-row-main">
                  <div className="asst-tool-title-line">
                    <strong>{tool.meta.shortName}</strong>
                    <span className="asst-tool-tag">
                      {tool.meta.kind === 'mcp' ? `MCP · ${tool.meta.server}` : tool.category}
                    </span>
                    {tool.meta.shortName !== tool.name && (
                      <code className="asst-tool-id">{tool.name}</code>
                    )}
                  </div>
                  <small>{tool.meta.cleanDesc}</small>
                </div>
                {tool.required ? (
                  <span className="asst-badge-muted">Bắt buộc</span>
                ) : (
                  <label className="asst-toggle-label">
                    <input
                      type="checkbox"
                      checked={tool.enabled}
                      onChange={async e => {
                        try {
                          await api('tool_toggle', { name: tool.name, enabled: e.target.checked });
                          setData(await api('tools'));
                          await loadInfo();
                        } catch (e) {
                          fail(e);
                        }
                      }}
                    />
                    <span>Bật</span>
                  </label>
                )}
              </div>
            );

            return (
              <>
                <div className="asst-evo-banner">
                  <div className="asst-row-main">
                    <strong>TTG EvoCore · Tự chế tạo Tool, Tạo Skill & Tự sửa sai (Auto-Reflexion)</strong>
                    <small>Trợ lý có thể tự tạo công cụ mới (tool_forge), đúc kết kỹ năng (skill_manage) và ghi nhớ lỗi để không lặp lại.</small>
                  </div>
                  <div className="asst-inline-actions">
                    <button
                      onClick={() => {
                        setModal('');
                        setText('Dùng tool_forge tạo một công cụ (custom tool) mới cho TTG IDE để: ');
                        input.current?.focus();
                      }}
                    >
                      ＋ Chế tạo Tool mới
                    </button>
                    <button
                      onClick={() => {
                        setModal('');
                        setText('Dùng skill_manage tạo một kỹ năng (Skill) tái sử dụng mới về: ');
                        input.current?.focus();
                      }}
                    >
                      ＋ Tạo Skill mới
                    </button>
                    <button
                      onClick={() => {
                        setModal('');
                        setText('Nghiên cứu chuyên sâu, kiểm chứng đa nguồn và lưu vào research_synthesis về chủ đề: ');
                        input.current?.focus();
                      }}
                    >
                      Ma trận Nghiên cứu
                    </button>
                  </div>
                </div>

                <input
                  placeholder="Tìm công cụ hệ thống, Canva, EvoCore, MCP…"
                  value={filter}
                  onChange={e => setFilter(e.target.value)}
                />

                <div className="asst-tool-tabs" role="tablist">
                  <button
                    type="button"
                    className={toolTab === 'all' ? 'is-active' : ''}
                    onClick={() => setToolTab('all')}
                  >
                    Tất cả <span>{enriched.length}</span>
                  </button>
                  <button
                    type="button"
                    className={toolTab === 'system' ? 'is-active' : ''}
                    onClick={() => setToolTab('system')}
                  >
                    Hệ thống TTG IDE <span>{systemList.length}</span>
                  </button>
                  <button
                    type="button"
                    className={toolTab === 'evocore' ? 'is-active' : ''}
                    onClick={() => setToolTab('evocore')}
                  >
                    Tự tiến hóa & Skill <span>{evoList.length}</span>
                  </button>
                  {mcpServers.map(srv => (
                    <button
                      type="button"
                      key={srv}
                      className={toolTab === `mcp:${srv}` ? 'is-active' : ''}
                      onClick={() => setToolTab(`mcp:${srv}`)}
                    >
                      <BrandLogo name={srv} size={14} />
                      {srv} <span>{mcpByServer[srv].length}</span>
                    </button>
                  ))}
                </div>

                {(toolTab === 'all' || toolTab === 'evocore') && evoList.length > 0 && (
                  <div className="asst-tool-section">
                    <div className="asst-tool-section-head">
                      <strong>⚡ Công cụ Tự tiến hóa, Kỹ năng & Nghiên cứu (TTG EvoCore)</strong>
                      <span>{evoList.length} công cụ</span>
                    </div>
                    {evoList.map(renderToolRow)}
                  </div>
                )}

                {mcpServers.map(srv => {
                  if (toolTab !== 'all' && toolTab !== `mcp:${srv}`) return null;
                  const list = mcpByServer[srv] || [];
                  if (!list.length) return null;
                  return (
                    <div className="asst-tool-section" key={srv}>
                      <div className="asst-tool-section-head">
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                          <BrandLogo name={srv} size={20} />
                          <strong>Ứng dụng MCP: {srv.toUpperCase()}</strong>
                        </div>
                        <span>{list.length} công cụ</span>
                      </div>
                      {list.map(renderToolRow)}
                    </div>
                  );
                })}

                {(toolTab === 'all' || toolTab === 'system') && systemList.length > 0 && (
                  <>
                    {[
                      'Điều phối & Nhận thức (Agent Core)',
                      'Tệp, Mã nguồn & Git (Workspace)',
                      'Máy tính, Terminal & Trình duyệt',
                      'Web, Media & Cầu nối MCP',
                    ].map(groupName => {
                      const groupItems = systemList.filter(t => t.meta.server === groupName);
                      if (!groupItems.length) return null;
                      return (
                        <div className="asst-tool-section" key={groupName}>
                          <div className="asst-tool-section-head">
                            <strong>{groupName}</strong>
                            <span>{groupItems.length} công cụ</span>
                          </div>
                          {groupItems.map(renderToolRow)}
                        </div>
                      );
                    })}
                  </>
                )}
              </>
            );
          })()}

          {modal === 'schedule' && (
            <>
              <p>
                Đặt lịch chạy tự động định kỳ hoặc hẹn giờ một lần. Kết quả và tệp báo cáo sẽ được gửi vào Trợ lý và Telegram.
              </p>
              <button
                className="asst-primary"
                onClick={() => {
                  setText('Hẹn giờ thực hiện công việc sau: ');
                  setModal('');
                  input.current?.focus();
                }}
              >
                ＋ Tạo lịch hẹn mới qua Trợ lý
              </button>
              {data?.map((job: any) => (
                <div className="asst-list-row" key={job.ID || job.id}>
                  <Clock3 size={17} />
                  <div className="asst-row-main">
                    <strong>{job.Name || job.name || job.Prompt || job.prompt}</strong>
                    <small>{job.Schedule || job.schedule || job.NextRun || job.nextRun}</small>
                  </div>
                  <button
                    onClick={() => {
                      setText(`Kiểm tra và quản lý lịch có ID ${job.ID || job.id}: `);
                      setModal('');
                    }}
                  >
                    Quản lý
                  </button>
                </div>
              ))}
              {(!data || data.length === 0) && (
                <p className="asst-empty">Chưa có lịch hẹn nào đang chạy.</p>
              )}
            </>
          )}

          {modal === 'settings' && (
            <>
              <NotchSettings />
              <div className="asst-list-row">
                <div className="asst-row-main">
                  <strong>Phím gọi toàn hệ thống</strong>
                  <small>{info?.hotkeyError || 'Gọi lại đúng cửa sổ chat hiện tại'}</small>
                </div>
                <kbd>Ctrl+Space</kbd>
              </div>
              <div className="asst-list-row">
                <div className="asst-row-main">
                  <strong>Bộ nhớ RAG tích hợp</strong>
                  <small>Tự động đồng bộ tài liệu đính kèm, lịch sử phiên và bộ nhớ dài hạn</small>
                </div>
                <span className="asst-badge-active">{info?.workspace ? 'Khả dụng (theo workspace)' : 'Chưa mở workspace'}</span>
              </div>
              <div className="asst-list-row">
                <div className="asst-row-main">
                  <strong>Dự án đang mở trên TTG IDE</strong>
                  <small>{info?.workspace}</small>
                </div>
                <button onClick={onBack}>Về Code</button>
              </div>
              <div className="asst-inline-actions">
                <button onClick={() => void open('telegram')}>Kênh Telegram</button>
                <button onClick={() => void open('models')}>Model & Tài khoản</button>
                <button className="asst-danger" onClick={() => void api('quit').catch(fail)}>
                  Thoát TTG IDE
                </button>
              </div>
            </>
          )}

          {modal === 'telegram' && (
            <>
              <p>
                Dùng chung Model, công cụ MCP, bộ nhớ RAG và hiển thị trực tiếp các tệp PDF, Word (.docx), Excel ngay trong giao diện.
              </p>
              <div className={`asst-tg-status-card ${data?.running ? 'is-connected' : ''}`}>
                <div className="asst-tg-status-left">
                  <BrandLogo name="telegram" size={32} />
                  <div className="asst-row-main">
                    <strong>{data?.running ? 'Đã kết nối & Đang trực tuyến' : 'Chưa kết nối Telegram Bot'}</strong>
                    <small>
                      {data?.bot_username ? `@${data.bot_username}` : 'Nhập Bot Token hoặc dùng cấu hình đã lưu'}
                      {data?.last_error ? ` · ${data.last_error}` : ''}
                    </small>
                  </div>
                </div>
                <div className="asst-row-actions">
                  {data?.running && (
                    <button
                      className="asst-primary"
                      onClick={() => {
                        setModal('');
                        setTgLiveOpen(true);
                      }}
                    >
                      Mở khung chat & tệp
                    </button>
                  )}
                  <button
                    onClick={() =>
                      void api(data?.running ? 'telegram_stop' : 'telegram_start')
                        .then(() => open('telegram'))
                        .catch(fail)
                    }
                  >
                    {data?.running ? 'Dừng bot' : 'Kết nối lại'}
                  </button>
                </div>
              </div>

              {sessions.some(s => s.id.startsWith('tg_chat_')) && (
                <>
                  <h3>Phiên hội thoại Telegram đã đồng bộ (Hiển thị đầy đủ PDF, Word, Ảnh)</h3>
                  {sessions
                    .filter(s => s.id.startsWith('tg_chat_'))
                    .map(row => (
                      <button
                        className="asst-list-row"
                        key={row.id}
                        onClick={() => void select(row.id)}
                      >
                        <BrandLogo name="telegram" size={22} />
                        <div className="asst-row-main">
                          <strong>{row.title}</strong>
                          <small>Bấm để mở hội thoại & xem các tệp PDF/DOCX đã tạo ngay trong Trợ lý</small>
                        </div>
                        <CheckCircle2 size={15} color="#34d399" />
                      </button>
                    ))}
                </>
              )}

              {(!data?.running || showTgConfig) ? (
                <>
                  <h3>Cấu hình Bot Token & Quyền truy cập</h3>
                  <div className="asst-form">
                    <label>
                      Bot token
                      <input
                        type="password"
                        autoComplete="off"
                        placeholder="Nhập token từ @BotFather…"
                        value={form.apiKey || ''}
                        onChange={e => setForm({ ...form, apiKey: e.target.value })}
                      />
                    </label>
                    <label>
                      Telegram user ID được phép
                      <input
                        value={form.name || ''}
                        onChange={e => setForm({ ...form, name: e.target.value })}
                        placeholder="ID, ID… (Để trống nếu cho phép mọi ID)"
                      />
                    </label>
                  </div>
                  <button
                    className="asst-primary"
                    onClick={() =>
                      void api('telegram_start', form)
                        .then(() => open('telegram'))
                        .catch(fail)
                    }
                  >
                    Lưu & Kết nối Bot
                  </button>
                </>
              ) : (
                <button
                  type="button"
                  style={{ alignSelf: 'flex-start' }}
                  onClick={() => setShowTgConfig(true)}
                >
                  <Settings2 size={13} /> Đổi Bot Token hoặc danh sách User ID
                </button>
              )}
            </>
          )}


          {modal === 'media' && (
            <>
              <p>
                Tạo ảnh thật qua endpoint ảnh đã cấu hình hoặc dùng công cụ thiết kế (Canva, ComfyUI, Figma) qua MCP.
              </p>
              <label>
                Model tạo ảnh
                <select
                  value={form.modelId || ''}
                  onChange={e => setForm({ ...form, modelId: e.target.value })}
                >
                  <option value="">Chọn model ảnh đã thêm</option>
                  {info?.models?.map((m: any) => (
                    <option key={m.id} value={m.id}>{m.name}</option>
                  ))}
                </select>
              </label>
              <div className="asst-inline-actions">
                <button
                  className="asst-primary"
                  onClick={() =>
                    void api('image_model', { modelId: form.modelId || '' })
                      .then(() => {
                        setModal('');
                        setText('Tạo ảnh bằng generate_image theo mô tả: ');
                        input.current?.focus();
                      })
                      .catch(fail)
                  }
                >
                  Dùng model ảnh
                </button>
                <button onClick={() => void open('models')}>Thêm model / tài khoản</button>
                <button onClick={() => void open('connections')}>Kết nối MCP Thiết kế</button>
              </div>
            </>
          )}

          {error && (
            <div
              className="asst-error"
              role="alert"
              style={
                error.startsWith('Đã ') || error.startsWith('Đang kết nối')
                  ? {
                      background: 'rgba(16, 185, 129, 0.14)',
                      borderColor: 'rgba(52, 211, 153, 0.38)',
                      color: '#a7f3d0',
                    }
                  : undefined
              }
            >
              {error}
            </div>
          )}
        </Modal>
      )}
      <ImageViewerModal src={previewImage} onClose={() => setPreviewImage(null)} />
    </div>
  );
}
