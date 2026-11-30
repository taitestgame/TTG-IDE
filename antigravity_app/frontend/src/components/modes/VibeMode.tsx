// ============================================================================
// TỆP: frontend/src/components/modes/VibeMode.tsx
// MỤC ĐÍCH: Giao diện chế độ Vibe (chat với agent): tin nhắn, kế hoạch, tool call, đa mô hình, chọn quyền và mô hình.
// LIÊN KẾT: Được App.tsx dùng; ghép SoloAgentCard, MultiModelArenaCard, ToolCallCard, PlanCard, QuestionTimelineRail, VibeSettingsModal và gọi WailsService.
// ============================================================================

import AnchoredPopover from '../common/AnchoredPopover';
import { extractFileMentions } from '../../services/fileMentions';
import { ReferencedImages } from '../agent/ReferencedImages';
import React, { useState, useEffect, useRef } from 'react';
import {
  Plus,
  History,
  Clock,
  Folder,
  Settings,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Mic,
  ArrowRight,
  Square,
  Sparkles,
  SlidersHorizontal,
  FolderOpen,
  CheckCircle2,
  XCircle,
  RotateCcw,
  Brain,
  Trash2,
  MoreHorizontal,
  FileText,
  Bot,
  Wrench,
  Terminal,
  FileCode,
  Copy,
  Check,
  Undo2,
  Image as ImageIcon,
  ArrowUp,
  Paperclip,
  Eye,
  EyeOff,
  X,
  PanelLeft,
  PanelLeftClose,
  Send,
  Smartphone,
  MessageCircle,
  Split,
} from 'lucide-react';
import { MultiModelArenaCard } from '../agent/MultiModelArenaCard';
import { SoloAgentCard } from '../agent/SoloAgentCard';
import { Plan, ToolCall, UnifiedMessage, TrajectoryItem } from '../../types';
import { ModelSelector } from '../agent/ModelSelector';
import { ReasoningEffortSelector } from '../agent/ReasoningEffortSelector';
import { TelegramLiveChatModal } from '../agent/TelegramLiveChatModal';
import { PermissionSelector, PermissionMode } from '../common/PermissionSelector';
import { WailsService } from '../../services/wailsBridge';
import { SafetyGateModal } from '../agent/SafetyGateModal';
import { ToolCallCard } from '../agent/ToolCallCard';
import { PlanCard } from '../agent/PlanCard';
import { TrajectoryStream, WorkingIndicator, getFileIcon } from '../agent/TrajectoryStream';
import { StandardFileIcon } from '../common/StandardFileIcon';
import { MessageActionBar, MessageViewMode } from '../agent/MessageActionBar';
import { MarkdownMessage } from '../agent/MarkdownMessage';
import { ImageViewerModal } from '../common/ImageViewerModal';
import { SlashCommandsMenu, SlashCommandItem } from '../common/SlashCommandsMenu';
import { QuestionCard, PendingQuestionData, extractOptionsFromText, extractQuestionPrompt } from '../agent/QuestionCard';
import { VibeSettingsConfig, getStoredVibeConfig } from './VibeSettingsModal';
import { QuestionTimelineRail } from './QuestionTimelineRail';
import { ConversationHeader } from '../conversation/ConversationHeader';
import { ConversationEmptyState } from '../conversation/ConversationEmptyState';
import { DetailsDrawerPayload } from '../shell/DetailsDrawer';
import '../conversation/Conversation.css';
import './VibeMode.css';
import '../layout/Workbench.css';
import { isBinaryFile } from '../../services/fileKinds';

// [VibeModeProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho vibe mode props | Liên kết: frontend/src/components/modes/VibeMode.tsx.
interface VibeModeProps {
  onTriggerAgent?: (prompt: string, verifyCmd?: string, sessionId?: string) => Promise<Plan>;
  onRollback: () => void;
  onAnswerQuestion?: (answer: string) => void;
  pendingQuestion?: PendingQuestionData | null;
  workspace?: string;
  activeFile?: string;
  files?: string[];
  toolCount?: number;
  skillCount?: number;
  onSelectFile?: (file: string) => void;
  onOpenFile?: (file: string, lineOrRange?: any) => void;
  onAcceptChange?: (file?: string) => void;
  onOpenFolder?: () => void;
  onOpenSettings?: (tab?: string) => void;

  permissionMode?: PermissionMode;
  onSelectPermissionMode?: (mode: PermissionMode) => void | Promise<void>;

  // Shared Chat State & Handlers
  currentSessionId?: string;
  runningSessionId?: string | null;
  activeConversationTitle?: string;
  conversationMessages?: UnifiedMessage[];
  sessions?: { id: string; title: string; createdAt?: string; updatedAt?: string }[];
  loading?: boolean;
  liveStatus?: string | null;
  liveThinking?: string | null;
  livePlan?: Plan | null;
  liveToolCalls?: ToolCall[];
  liveTrajectory?: TrajectoryItem[];
  liveAnswer?: string | null;
  liveSeconds?: number;
  selectedModel?: string;
  onSelectModel?: (m: string) => void;
  onSendMessage?: (text: string, images?: string[], files?: string[], intent?: 'execute_plan' | 'quantum_lab', arenaModels?: string[]) => void | Promise<void>;
  onCancelChat?: () => void;
  onSelectSession?: (sess: { id: string; title: string }) => void;
  onNewConversation?: () => void;
  onDeleteSession?: (e: React.MouseEvent, id: string) => void;
  onSummarizeSession?: (id: string) => void | Promise<void>;
  onUndoMessage?: (msg: UnifiedMessage) => Promise<void> | void;
  modifiedFiles?: string[];
  showDiffCard?: boolean;
  onCloseDiffCard?: () => void;
  onClearPlan?: () => void;
  pendingApproval?: { requestId: string; toolName: string; args: any; reason: string } | null;
  onApproveTool?: () => void;
  onDenyTool?: () => void;
  isArenaOpen?: boolean;
  onToggleArena?: (open?: boolean) => void;
  onSelectArenaResponse?: (msgId: string, modelId: string, output: string, thinking?: string) => void;
  onArenaModelChange?: (msgId: string, modelIdx: number, newModelId: string) => void;
  onSendArenaFollowUp?: (msgId: string, text: string, targetColId: string | string[]) => void;
  onRemoveArenaCol?: (msgId: string, colId: string) => void;
  onAnswerArenaQuestion?: (msgId: string, modelId: string, questionSessionId: string, answer: string) => void;
  detailsOpen?: boolean;
  activeResearchSession?: {
    researchId: string;
    chatSessionId?: string;
    lab?: string;
    toolName?: string;
    status: string;
    summary?: string;
    experimentId?: string;
    oracleDigest?: string;
    winner?: string;
  } | null;
  onOpenResearchSession?: (ev: any) => void;
  onInspectDetails?: (payload: DetailsDrawerPayload | null) => void;
  onToggleDetails?: () => void;
  onToggleTimeline?: () => void;
}

export const VibeMode: React.FC<VibeModeProps> = ({
  onTriggerAgent,
  onRollback,
  onAnswerQuestion,
  onClearPlan,
  pendingQuestion = null,
  workspace,
  activeFile = '',
  files = [],
  toolCount = 0,
  skillCount = 0,
  onSelectFile,
  onOpenFile,
  onAcceptChange,
  onOpenFolder,
  onOpenSettings,
  currentSessionId = '',
  runningSessionId = null,
  activeConversationTitle = 'Cuộc hội thoại hiện tại',
  conversationMessages = [],
  sessions = [],
  loading = false,
  liveStatus = null,
  liveThinking = null,
  livePlan = null,
  liveToolCalls = [],
  liveTrajectory = [],
  liveAnswer = null,
  liveSeconds = 1,
  selectedModel = (typeof window !== 'undefined' && localStorage.getItem('ttgide_selected_model')) || 'nemotron-3.5-lightning-free',
  onSelectModel,
  onSendMessage,
  onCancelChat,
  onSelectSession,
  onNewConversation,
  onDeleteSession,
  onSummarizeSession,
  onUndoMessage,
  modifiedFiles = [],
  showDiffCard = false,
  onCloseDiffCard,
  permissionMode = 'full',
  onSelectPermissionMode,
  pendingApproval = null,
  onApproveTool,
  onDenyTool,
  isArenaOpen,
  onToggleArena,
  onSelectArenaResponse,
  onArenaModelChange,
  onSendArenaFollowUp,
  onRemoveArenaCol,
  onAnswerArenaQuestion,
  detailsOpen = false,
  activeResearchSession = null,
  onOpenResearchSession,
  onInspectDetails,
  onToggleDetails,
  onToggleTimeline,
}) => {
  const [prompt, setPrompt] = useState('');
  const [showJumpLatest, setShowJumpLatest] = useState(false);
  const [internalArenaOpen, setInternalArenaOpen] = useState(false);
  const [isQuantumActive, setIsQuantumActive] = useState(false);
  const isArenaActive = isArenaOpen !== undefined ? isArenaOpen : internalArenaOpen;
  const toggleArena = () => {
    const next = !isArenaActive;
    if (next) setIsQuantumActive(false);
    if (onToggleArena) {
      onToggleArena(next);
    } else {
      setInternalArenaOpen(next);
    }
  };
  const toggleQuantum = () => {
    setIsQuantumActive((prev) => {
      const next = !prev;
      if (next && isArenaActive) {
        if (onToggleArena) onToggleArena(false);
        else setInternalArenaOpen(false);
      }
      return next;
    });
  };

  const [arenaModelList, setArenaModelList] = useState<string[]>(() => [
    selectedModel || 'deepseek-v4.1-flash-free',
    'models/gemini-3.5-flash-lite',
  ]);
  const [isArenaPanelCollapsed, setIsArenaPanelCollapsed] = useState(false);
  const [isPlusMenuOpen, setIsPlusMenuOpen] = useState(false);
  const plusMenuRef = useRef<HTMLDivElement>(null);



  useEffect(() => {
    if (selectedModel) {
      setArenaModelList((prev) => {
        if (prev[0] === selectedModel) return prev;
        const next = [...prev];
        next[0] = selectedModel;
        return next;
      });
    }
  }, [selectedModel]);

  useEffect(() => {
    if (isArenaActive) {
      setIsArenaPanelCollapsed(false);
    }
  }, [isArenaActive]);

  const currentProjectName = workspace
    ? workspace.split(/[/\\]/).pop() || 'Anchuyennganh'
    : 'Anchuyennganh';

  const [vibeConfig, setVibeConfig] = useState<VibeSettingsConfig>(getStoredVibeConfig);
  const [sidebarWidth, setSidebarWidth] = useState(() => getStoredVibeConfig().sidebarWidth || 216);

  useEffect(() => {
    const handleVibeUpdate = (e: any) => {
      if (e.detail) {
        setVibeConfig(e.detail);
        if (e.detail.sidebarWidth) setSidebarWidth(e.detail.sidebarWidth);
      } else {
        const c = getStoredVibeConfig();
        setVibeConfig(c);
        if (c.sidebarWidth) setSidebarWidth(c.sidebarWidth);
      }
    };
    window.addEventListener('ttgide_vibe_config_updated', handleVibeUpdate);
    return () => window.removeEventListener('ttgide_vibe_config_updated', handleVibeUpdate);
  }, []);
  const [sidebarCollapsed, setSidebarCollapsed] = useState<boolean>(() => {
    return localStorage.getItem('ttgide_sidebar_collapsed') === 'true';
  });
  const [sidebarTab, setSidebarTab] = useState<'chats' | 'files'>('chats');
  const [sessionMenuId, setSessionMenuId] = useState<string | null>(null);
  const [historyQuery, setHistoryQuery] = useState('');
  const [showTelegramLiveChat, setShowTelegramLiveChat] = useState(false);
  const [hasTelegramUnread, setHasTelegramUnread] = useState(false);
  const [telegramOnline, setTelegramOnline] = useState(false);

  useEffect(() => {
    const checkTgStatus = async () => {
      try {
        const app = (window as any).go?.main?.App;
        if (app?.GetTelegramGatewayStatus) {
          const st = await app.GetTelegramGatewayStatus();
          setTelegramOnline(Boolean(st?.running));
        }
      } catch (e) { }
    };
    checkTgStatus();
    const statusTimer = window.setInterval(checkTgStatus, 15000);

    const wails = (window as any).runtime;
    let unsubAct: any;
    let unsubSess: any;
    if (wails?.EventsOn) {
      unsubAct = wails.EventsOn('telegram:activity', () => {
        setTelegramOnline(true);
        if (!showTelegramLiveChat) {
          setHasTelegramUnread(true);
        }
      });
      unsubSess = wails.EventsOn('session:updated', (sId: string) => {
        if (typeof sId === 'string' && sId.startsWith('tg_chat_')) {
          setTelegramOnline(true);
          if (!showTelegramLiveChat) {
            setHasTelegramUnread(true);
          }
        }
      });
    }

    return () => {
      window.clearInterval(statusTimer);
      if (unsubAct) unsubAct();
      if (unsubSess) unsubSess();
    };
  }, [showTelegramLiveChat]);
  const ideSessions = React.useMemo(() => sessions.filter((s) => !s.id.startsWith('tg_')), [sessions]);
  const [isDragging, setIsDragging] = useState(false);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [showHistoryModal, setShowHistoryModal] = useState(false);
  const [showArenaDetails, setShowArenaDetails] = useState<Record<string, boolean>>({});
  const [focusedArenaCols, setFocusedArenaCols] = useState<{
    msgId: string;
    cols: { colId: string; modelName: string }[];
  } | null>(null);

  const handleToggleArenaCol = (msgId: string, colId: string, modelName: string) => {
    setFocusedArenaCols((prev) => {
      if (!prev || prev.msgId !== msgId) {
        return { msgId, cols: [{ colId, modelName }] };
      }
      const exists = prev.cols.some((c) => c.colId === colId);
      if (exists) {
        const nextCols = prev.cols.filter((c) => c.colId !== colId);
        if (nextCols.length === 0) return null;
        return { msgId, cols: nextCols };
      } else {
        return { msgId, cols: [...prev.cols, { colId, modelName }] };
      }
    });
  };

  const handleToggleAllArenaCols = (msgId: string, allModels: any[]) => {
    setFocusedArenaCols((prev) => {
      if (prev && prev.msgId === msgId && prev.cols.length === allModels.length) {
        return null;
      }
      return {
        msgId,
        cols: allModels.map((m) => ({ colId: m.id, modelName: m.model })),
      };
    });
  };

  const handleRemoveArenaCol = (msgId: string, colId: string) => {
    setFocusedArenaCols((prev) => {
      if (!prev || prev.msgId !== msgId) return prev;
      const nextCols = prev.cols.filter((c) => c.colId !== colId);
      if (nextCols.length === 0) return null;
      return { ...prev, cols: nextCols };
    });
    onRemoveArenaCol?.(msgId, colId);
  };

  const handleApplyArenaResponse = (msg: UnifiedMessage, modelId: string, output: string, thinking?: string) => {
    // Đã áp dụng câu trả lời vào phiên chat: giải phóng focus cột và tự động gập gọn bảng Arena để câu trả lời được áp dụng hiển thị nổi bật
    setFocusedArenaCols(null);
    setDismissedQuestionMsg(null);
    setShowArenaDetails((prev) => ({ ...prev, [msg.id]: false }));
    onSelectArenaResponse?.(msg.id, modelId, output, thinking);
  };
  const [expandedThinking, setExpandedThinking] = useState<Record<string, boolean>>({});
  const [attachedImages, setAttachedImages] = useState<string[]>([]);
  const [attachedFiles, setAttachedFiles] = useState<string[]>([]);
  const [previewImage, setPreviewImage] = useState<string | null>(null);
  const [showMentionMenu, setShowMentionMenu] = useState(false);
  const [mentionFilter, setMentionFilter] = useState('');
  const [showSlashMenu, setShowSlashMenu] = useState(false);
  const [slashFilter, setSlashFilter] = useState('');
  const [localFileList, setLocalFileList] = useState<string[]>([]);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const [messageActiveViews, setMessageActiveViews] = useState<Record<string, 'all' | 'none' | 'plan' | 'cmd' | 'code' | 'web' | 'activity'>>({});
  const imageInputRef = useRef<HTMLInputElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const messagesEndRef = useRef<HTMLDivElement>(null);
  const chatScrollContainerRef = useRef<HTMLDivElement>(null);

  const [showVibeToolbar, setShowVibeToolbar] = useState<boolean>(() => {
    return localStorage.getItem('ttgide_show_vibe_toolbar') !== 'false';
  });

  useEffect(() => {
    const handleSyncToolbar = () => {
      setShowVibeToolbar(localStorage.getItem('ttgide_show_vibe_toolbar') !== 'false');
    };
    window.addEventListener('storage', handleSyncToolbar);
    window.addEventListener('ttgide_toggle_toolbar', handleSyncToolbar);
    return () => {
      window.removeEventListener('storage', handleSyncToolbar);
      window.removeEventListener('ttgide_toggle_toolbar', handleSyncToolbar);
    };
  }, []);

  useEffect(() => {
    if (files && files.length > 0) {
      setLocalFileList(files);
    } else {
      WailsService.listFiles()
        .then((res) => {
          if (typeof res === 'string') {
            const parsed = res.split('\n').map((f) => f.trim()).filter(Boolean);
            setLocalFileList(parsed);
          } else if (Array.isArray(res)) {
            setLocalFileList(res);
          }
        })
        .catch(() => { });
    }
  }, [files]);

  const [expandedLiveThinking, setExpandedLiveThinking] = useState(true);
  const [reviewCardOpen, setReviewCardOpen] = useState(false);
  const [topBarActiveView, setTopBarActiveView] = useState<MessageViewMode>('all');
  const [isDraggingOverChat, setIsDraggingOverChat] = useState(false);
  const [dismissedQuestionMsg, setDismissedQuestionMsg] = useState<string | null>(null);

  const formatMessageTime = (id?: string, ts?: string): string => {
    if (ts) {
      const d = new Date(ts);
      if (!isNaN(d.getTime())) {
        return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', hour12: true });
      }
    }
    if (id) {
      const match = id.match(/_(\d+)/);
      if (match) {
        const d = new Date(parseInt(match[1]));
        if (!isNaN(d.getTime())) {
          return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', hour12: true });
        }
      }
    }
    return new Date().toLocaleTimeString([], { hour: 'numeric', minute: '2-digit', hour12: true });
  };

  const handleCopyText = (text: string, id: string) => {
    if (!text) return;
    navigator.clipboard.writeText(text);
    setCopiedId(id);
    setTimeout(() => setCopiedId(null), 1800);
  };

  const handleUndo = async (msg: UnifiedMessage) => {
    setPrompt(msg.text || '');
    if (msg.images && msg.images.length > 0) {
      setAttachedImages(msg.images);
    }
    if (msg.files && msg.files.length > 0) {
      setAttachedFiles(msg.files);
    }
    if (onUndoMessage) {
      await onUndoMessage(msg);
    }
    setTimeout(() => {
      if (textareaRef.current) {
        textareaRef.current.focus();
        textareaRef.current.select();
      }
    }, 50);
  };

  useEffect(() => {
    const handleRestorePrompt = (e: any) => {
      if (e?.detail?.text) {
        setPrompt(e.detail.text);
        setTimeout(() => {
          textareaRef.current?.focus();
          textareaRef.current?.select();
        }, 50);
      }
    };
    window.addEventListener('ttgide-restore-prompt', handleRestorePrompt);
    return () => window.removeEventListener('ttgide-restore-prompt', handleRestorePrompt);
  }, []);

  // Tự động co giãn vừa phải (52px -> tối đa 160px) khi dán hoặc gõ văn bản dài
  useEffect(() => {
    if (textareaRef.current) {
      textareaRef.current.style.height = 'auto';
      const targetHeight = Math.min(Math.max(textareaRef.current.scrollHeight, 52), 160);
      textareaRef.current.style.height = `${targetHeight}px`;
    }
  }, [prompt]);

  // Luôn tự động cuộn mượt xuống đáy hội thoại khi có tin nhắn mới hoặc agent đang stream phản hồi
  useEffect(() => {
    if (chatScrollContainerRef.current) {
      chatScrollContainerRef.current.scrollTo({
        top: chatScrollContainerRef.current.scrollHeight,
        behavior: 'smooth',
      });
    } else if (messagesEndRef.current) {
      messagesEndRef.current.scrollIntoView({ behavior: 'smooth' });
    }
  }, [conversationMessages, loading, liveTrajectory.length, liveStatus]);

  const handleChatDragOver = (e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    if (!isDraggingOverChat) setIsDraggingOverChat(true);
  };

  const handleChatDragLeave = (e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    if (e.currentTarget.contains(e.relatedTarget as Node)) return;
    setIsDraggingOverChat(false);
  };

  const handleChatDrop = (e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    setIsDraggingOverChat(false);

    // 1. Tệp kéo từ Sidebar IDE hoặc thanh Explorer
    const sidebarFile = e.dataTransfer.getData('application/x-ttgide-file');
    if (sidebarFile) {
      const fName = sidebarFile.split(/[/\\]/).pop() || sidebarFile;
      setPrompt((prev) => (prev ? `${prev} @${fName} ` : `@${fName} `));
      return;
    }

    // 2. Tệp kéo từ Windows Explorer
    const droppedFiles = Array.from(e.dataTransfer.files || []);
    if (droppedFiles.length > 0) {
      for (const file of droppedFiles) {
        if (file.type.startsWith('image/')) {
          const reader = new FileReader();
          reader.onload = (ev) => {
            const b64 = ev.target?.result as string;
            if (b64) setAttachedImages((prev) => [...prev, b64]);
          };
          reader.readAsDataURL(file);
        } else {
          setPrompt((prev) => (prev ? `${prev} @${file.name} ` : `@${file.name} `));
        }
      }
      return;
    }

    // 3. Khối mã nguồn hoặc đường dẫn kéo từ editor
    const draggedText = e.dataTransfer.getData('text/plain');
    if (draggedText && draggedText.trim()) {
      const clean = draggedText.trim().replace(/^@/, '');
      if (clean.includes('.') && !clean.includes('\n') && clean.length < 120) {
        const fName = clean.split(/[/\\]/).pop() || clean;
        setPrompt((prev) => (prev ? `${prev} @${fName} ` : `@${fName} `));
      } else {
        setPrompt((prev) => (prev ? `${prev} ${draggedText}` : draggedText));
      }
    }
  };

  useEffect(() => {
    const handleNativeChatDrop = async (e: any) => {
      const detail = e.detail;
      if (!detail?.path) return;
      const p = detail.path as string;
      const ext = p.split('.').pop()?.toLowerCase() || '';
      const imgExts = ['png', 'jpg', 'jpeg', 'webp', 'gif', 'bmp'];
      if (imgExts.includes(ext)) {
        const dataURL = await WailsService.readImageDataURL(p).catch(() => '');
        if (dataURL) setAttachedImages((prev) => [...prev, dataURL]);
        else setPrompt((prev) => (prev ? `${prev} [Ảnh: ${p}]` : `[Ảnh: ${p}]`));
      } else {
        const fName = p.split(/[/\\]/).pop() || p;
        setPrompt((prev) => (prev ? `${prev} @${fName} ` : `@${fName} `));
      }
    };
    window.addEventListener('ttgide-chat-drop', handleNativeChatDrop);
    return () => window.removeEventListener('ttgide-chat-drop', handleNativeChatDrop);
  }, []);

  useEffect(() => {
    if (showDiffCard) setReviewCardOpen(true);
  }, [showDiffCard]);

  useEffect(() => {
    if (chatScrollContainerRef.current) {
      chatScrollContainerRef.current.scrollTop = chatScrollContainerRef.current.scrollHeight;
      chatScrollContainerRef.current.scrollLeft = 0;
    }
  }, [conversationMessages, loading]);

  const handleImageSelect = (e: React.ChangeEvent<HTMLInputElement>) => {
    const files = e.target.files;
    if (!files || files.length === 0) return;
    for (let i = 0; i < files.length; i++) {
      const file = files[i];
      const reader = new FileReader();
      reader.onload = () => {
        if (typeof reader.result === 'string') {
          setAttachedImages((prev) => [...prev, reader.result as string]);
        }
      };
      reader.readAsDataURL(file);
    }
    e.target.value = '';
  };

  const handleFileSelect = (e: React.ChangeEvent<HTMLInputElement>) => {
    const selected = e.target.files;
    if (!selected || selected.length === 0) return;
    for (let i = 0; i < selected.length; i++) {
      const file = selected[i];
      if (file.name) {
        setPrompt((prev) => (prev ? `${prev} @${file.name} ` : `@${file.name} `));
      }
    }
    e.target.value = '';
  };

  const handlePaste = (e: React.ClipboardEvent) => {
    const items = e.clipboardData.items;
    for (let i = 0; i < items.length; i++) {
      if (items[i].type.indexOf('image') !== -1) {
        const file = items[i].getAsFile();
        if (file) {
          const reader = new FileReader();
          reader.onload = () => {
            if (typeof reader.result === 'string') {
              setAttachedImages((prev) => [...prev, reader.result as string]);
            }
          };
          reader.readAsDataURL(file);
        }
      }
    }
  };

  // Mouse drag handler cho thanh kéo thả sidebar
  useEffect(() => {
    const handleMouseMove = (e: MouseEvent) => {
      if (isDragging) {
        const newW = Math.max(180, Math.min(500, e.clientX));
        setSidebarWidth(newW);
      }
    };

    const handleMouseUp = () => {
      setIsDragging(false);
    };

    if (isDragging) {
      document.addEventListener('mousemove', handleMouseMove);
      document.addEventListener('mouseup', handleMouseUp);
      document.body.style.cursor = 'col-resize';
      document.body.style.userSelect = 'none';
    } else {
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
    }

    return () => {
      document.removeEventListener('mousemove', handleMouseMove);
      document.removeEventListener('mouseup', handleMouseUp);
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
    };
  }, [isDragging]);

  const handleSelectSession = (sess: { id: string; title: string }) => {
    setShowHistoryModal(false);
    onSelectSession?.(sess);
  };

  const handleNewConversation = () => {
    setShowHistoryModal(false);
    setPrompt('');
    onNewConversation?.();
  };

  const handleDeleteSession = (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    onDeleteSession?.(e, id);
  };

  const handleCancel = () => {
    onCancelChat?.();
  };

  const handleStart = (p?: string) => {
    if (!prompt.trim() && attachedImages.length === 0 && attachedFiles.length === 0 && !p) return;

    let text = (p || prompt).trim();
    if (!text && attachedImages.length > 0) {
      text = 'Phân tích và xử lý hình ảnh đính kèm';
    } else if (!text && attachedFiles.length > 0) {
      text = 'Phân tích tệp tin đính kèm';
    }

    const currentImages = [...attachedImages];
    const currentFiles = [...attachedFiles];

    // Trích xuất các tệp @filename được gõ hoặc gắn trong câu prompt
    const fileMentions = extractFileMentions(text);
    if (fileMentions) {
      for (const m of fileMentions) {
        const cleanName = m;
        if (!currentFiles.includes(cleanName)) {
          currentFiles.push(cleanName);
        }
      }
    }

    setAttachedImages([]);
    setAttachedFiles([]);
    setPrompt('');

    if (focusedArenaCols && focusedArenaCols.cols.length > 0 && onSendArenaFollowUp) {
      const targetColIds = focusedArenaCols.cols.map((c) => c.colId);
      setDismissedQuestionMsg(focusedArenaCols.msgId);
      onSendArenaFollowUp(focusedArenaCols.msgId, text, targetColIds);
      setTimeout(() => {
        if (chatScrollContainerRef.current) {
          chatScrollContainerRef.current.scrollTo({
            top: chatScrollContainerRef.current.scrollHeight,
            behavior: 'smooth',
          });
        }
      }, 50);
      return;
    }

    onSendMessage?.(
      text,
      currentImages,
      currentFiles,
      isQuantumActive ? 'quantum_lab' : undefined,
      !isQuantumActive && isArenaActive ? arenaModelList : undefined
    );
  };

  const handlePromptChange = (e: React.ChangeEvent<HTMLTextAreaElement>) => {
    const val = e.target.value;
    setPrompt(val);

    const cursorPos = e.target.selectionStart || val.length;
    const textBefore = val.slice(0, cursorPos);
    const match = textBefore.match(/@([a-zA-Z0-9_\-\.\/\\]*)$/);
    if (match) {
      setMentionFilter(match[1]);
      setShowMentionMenu(true);
      setShowSlashMenu(false);
    } else {
      setShowMentionMenu(false);
      const slashMatch = textBefore.match(/\/([a-zA-Z0-9_\-]*)$/);
      if (slashMatch) {
        setSlashFilter(slashMatch[1]);
        setShowSlashMenu(true);
      } else {
        setShowSlashMenu(false);
      }
    }
  };

  const handleSelectSlashCommand = (cmd: SlashCommandItem) => {
    const cursorPos = textareaRef.current?.selectionStart || prompt.length;
    const textBefore = prompt.slice(0, cursorPos);
    const textAfter = prompt.slice(cursorPos);
    const replaced = textBefore.replace(/\/([a-zA-Z0-9_\-]*)$/, `${cmd.command} `);
    setPrompt(replaced + textAfter);
    setShowSlashMenu(false);
    setTimeout(() => textareaRef.current?.focus(), 10);
  };

  const handleSelectMention = (filePath: string) => {
    const fName = filePath.split(/[/\\]/).pop() || filePath;
    const cursorPos = textareaRef.current?.selectionStart || prompt.length;
    const textBefore = prompt.slice(0, cursorPos);
    const textAfter = prompt.slice(cursorPos);
    const replaced = textBefore.replace(/@([a-zA-Z0-9_\-\.\/\\]*)$/, `@${fName} `);
    setPrompt(replaced + textAfter);
    if (!attachedFiles.includes(fName)) {
      setAttachedFiles((prev) => [...prev, fName]);
    }
    setShowMentionMenu(false);
    setTimeout(() => textareaRef.current?.focus(), 10);
  };

  const promptMentions = extractFileMentions(prompt);
  const activeFilePills = Array.from(new Set([...attachedFiles, ...promptMentions]));
  const filteredMentionFiles = localFileList
    .filter((f) => !mentionFilter || f.toLowerCase().includes(mentionFilter.toLowerCase()))
    .slice(0, 10);

  const handlePromptKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (showMentionMenu) {
      if (e.key === 'Escape') {
        setShowMentionMenu(false);
        return;
      }
      if ((e.key === 'Tab' || e.key === 'Enter') && filteredMentionFiles.length > 0) {
        e.preventDefault();
        handleSelectMention(filteredMentionFiles[0]);
        return;
      }
    }
    if (vibeConfig.sendKeyBinding === 'ctrl-enter') {
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
        e.preventDefault();
        handleStart();
      }
    } else {
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        handleStart();
      }
    }
  };

  return (
    <div
      className={`vibe-workspace ttg-conv-root ${isArenaActive ? 'has-arena' : ''}`}
      data-testid="vibe-conversation-surface"
      data-chat-panel="true"
    >
      {/* Single Halyard Session Header (Zero Duplicate Sidebar, Zero Double Top Chrome) */}
      <div
        style={{
          flex: 1,
          height: '100%',
          display: 'flex',
          flexDirection: 'column',
          overflow: 'hidden',
          position: 'relative',
        }}
      >
        <ConversationHeader
          title={activeConversationTitle || 'Cuộc hội thoại mới'}
          actions={
            <>
              {activeFile && (
                <button
                  type="button"
                  className="vibe-file-context"
                  title={activeFile}
                  onClick={() =>
                    onInspectDetails?.({
                      kind: 'file',
                      title: activeFile.replace(/\\/g, '/').split('/').pop() || activeFile,
                      subtitle: activeFile,
                      content: `Tệp đang hoạt động: ${activeFile}`,
                    })
                  }
                >
                  <FileCode size={12} />
                  {activeFile.replace(/\\/g, '/').split('/').pop()}
                </button>
              )}
              <button
                type="button"
                className="ttg-sidebar-icon-btn"
                aria-label="Cuộc hội thoại mới"
                title="Cuộc hội thoại mới"
                onClick={handleNewConversation}
              >
                <Plus size={15} />
              </button>
            </>
          }
          detailsOpen={detailsOpen}
          isRunning={loading}
          onToggleTimeline={onToggleTimeline}
        />

        {(loading || pendingApproval) && <div className="vibe-operation-bar" role="status" aria-live="polite">
          <span className={`vibe-state-dot ${loading ? 'is-running' : ''}`} />
          <span className="vibe-operation-phase" title={liveStatus || undefined}>{pendingApproval ? 'Đang chờ phê duyệt' : loading ? liveStatus || 'Đang xử lý yêu cầu' : 'Sẵn sàng'}</span>
          {loading && <span className="vibe-operation-time">{liveSeconds}s</span>}
          {loading && <button type="button" onClick={onCancelChat} className="vibe-operation-stop"><Square size={10} />Dừng</button>}
        </div>}

        {/* Real Backend-Driven Research Lab Sync Bar (Only appears when Agent triggers Research Lab) */}
        {activeResearchSession && (
          <div
            data-testid="vibe-research-sync-bar"
            role="status"
            style={{
              margin: '0 auto 6px',
              width: 'min(748px, calc(100% - 32px))',
              padding: '8px 12px',
              borderRadius: '10px',
              border: '1px solid var(--ttg-border-default)',
              background: 'var(--ttg-bg-sidebar)',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: '10px',
              fontSize: '12px',
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
              <span className="ttg-badge ttg-badge-accent">{activeResearchSession.status}</span>
              <span style={{ color: 'var(--ttg-text-primary)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                {activeResearchSession.summary || activeResearchSession.toolName}
              </span>
              {activeResearchSession.oracleDigest && (
                <code style={{ fontSize: 10.5, color: 'var(--ttg-text-muted)' }}>
                  oracle:{activeResearchSession.oracleDigest.slice(0, 8)}
                </code>
              )}
            </div>
            {onOpenResearchSession && (
              <button
                type="button"
                className="ttg-btn"
                style={{ height: 26, padding: '0 9px', fontSize: 11.5 }}
                onClick={() => onOpenResearchSession(activeResearchSession)}
              >
                Xem Phòng nghiên cứu
              </button>
            )}
          </div>
        )}

        {/* Middle Scrollable Conversation Stream (Halyard 748px content width) */}
        <div style={{ flex: 1, width: '100%', display: 'flex', position: 'relative', overflow: 'hidden', minHeight: 0 }}>
          <div
            ref={chatScrollContainerRef}
            className="chat-drop-zone vibe-transcript"
            onScroll={() => {
              const el = chatScrollContainerRef.current;
              if (!el) return;
              const dist = el.scrollHeight - el.scrollTop - el.clientHeight;
              setShowJumpLatest(dist > 120 && conversationMessages.length > 0);
            }}
            onDragOver={handleChatDragOver}
            onDragLeave={handleChatDragLeave}
            onDrop={handleChatDrop}
            style={{
              flex: 1,
              width: '100%',
              maxWidth: isArenaActive || conversationMessages.some((m) => Boolean(m.multiArena)) ? '1280px' : '748px',
              margin: '0 auto',
              overflowY: 'auto',
              overflowX: 'hidden',
              padding: '12px 16px 20px',
              display: 'flex',
              flexDirection: 'column',
              gap: '16px',
              position: 'relative',
            }}
          >
            {conversationMessages.length === 0 && !loading ? (
              <ConversationEmptyState
                headline="TTG IDE"
                subtitle="Mô tả điều bạn muốn xây dựng, phân tích hoặc sửa lỗi trong workspace. Dùng @ để đính kèm tệp hoặc / để mở lệnh."
                workspaceName={currentProjectName}
                onOpenFolder={onOpenFolder}
              />
            ) : (
              conversationMessages.map((msg, idx) => {
                const arena = msg.multiArena;
                const hasInlineTextInTrajectory = Boolean(msg.trajectory && msg.trajectory.some((t) => t.type === 'text'));
                return (
                  <div
                    key={msg.id}
                    id={`vibe-msg-${msg.id}`}
                    style={{
                      display: 'flex',
                      flexDirection: 'column',
                      flexShrink: 0,
                      gap: vibeConfig.chatDensity === 'compact' ? '3px' : vibeConfig.chatDensity === 'spacious' ? '12px' : '6px',
                      fontSize: `${vibeConfig.chatFontSize || 14}px`,
                      lineHeight: vibeConfig.chatLineHeight === 'tight' ? '1.4' : vibeConfig.chatLineHeight === 'relaxed' ? '1.8' : '1.6',
                    }}
                  >
                    {/* 1. Multi-Model Arena Comparison if this message is a Multi-AI turn */}
                    {msg.sender === 'agent' && Boolean(arena && arena.models && arena.models.length > 0) && arena && (
                      <>
                        {arena.selectedModelId ? (
                          <div style={{ marginBottom: '8px' }}>
                            <div style={{ display: 'flex', alignItems: 'center', gap: '8px', marginBottom: showArenaDetails[msg.id] ? '8px' : '0' }}>
                              <button
                                type="button"
                                onClick={() =>
                                  setShowArenaDetails((prev) => ({ ...prev, [msg.id]: !prev[msg.id] }))
                                }
                                style={{
                                  display: 'inline-flex',
                                  alignItems: 'center',
                                  gap: '5px',
                                  background: showArenaDetails[msg.id]
                                    ? 'rgba(56, 189, 248, 0.12)'
                                    : 'rgba(255, 255, 255, 0.05)',
                                  border: showArenaDetails[msg.id]
                                    ? '1px solid #38bdf8'
                                    : '1px solid #3f3f46',
                                  borderRadius: '9999px',
                                  padding: '4px 12px',
                                  color: showArenaDetails[msg.id] ? '#38bdf8' : '#a1a1aa',
                                  fontSize: '11px',
                                  cursor: 'pointer',
                                  transition: 'all 0.15s ease',
                                }}
                                className="hover:text-white hover:border-zinc-400"
                                title={
                                  showArenaDetails[msg.id]
                                    ? 'Ẩn các model đối chiếu khác'
                                    : 'Hiện lại các câu trả lời đối chiếu khác'
                                }
                              >
                                {showArenaDetails[msg.id] ? <EyeOff size={13} /> : <Eye size={13} />}
                                <span>
                                  {showArenaDetails[msg.id]
                                    ? 'Ẩn đối chiếu'
                                    : `Xem lại đối chiếu (${arena.models.length} model)`}
                                </span>
                              </button>
                            </div>

                            {showArenaDetails[msg.id] && (
                              <MultiModelArenaCard
                                arenaMessageId={msg.id}
                                models={arena.models}
                                selectedModelId={arena.selectedModelId}
                                focusedColIds={focusedArenaCols?.msgId === msg.id ? focusedArenaCols.cols.map((c) => c.colId) : []}
                                onToggleCol={(colId, modelName) => handleToggleArenaCol(msg.id, colId, modelName)}
                                onToggleAll={() => handleToggleAllArenaCols(msg.id, arena.models || [])}
                                onRemoveCol={(colId) => handleRemoveArenaCol(msg.id, colId)}
                                onSelectResponse={(modelId, output, thinking) => handleApplyArenaResponse(msg, modelId, output, thinking)}
                                onModelChange={(modelIdx, newModelId) => {
                                  onArenaModelChange?.(msg.id, modelIdx, newModelId);
                                }}
                                onOpenFile={onOpenFile || onSelectFile}
                                onOpenSettings={onOpenSettings}
                                onAnswerQuestion={onAnswerArenaQuestion}
                              />
                            )}
                          </div>
                        ) : (
                          <MultiModelArenaCard
                            arenaMessageId={msg.id}
                            models={arena.models}
                            selectedModelId={arena.selectedModelId}
                            focusedColIds={focusedArenaCols?.msgId === msg.id ? focusedArenaCols.cols.map((c) => c.colId) : []}
                            onToggleCol={(colId, modelName) => handleToggleArenaCol(msg.id, colId, modelName)}
                            onToggleAll={() => handleToggleAllArenaCols(msg.id, arena.models || [])}
                            onRemoveCol={(colId) => handleRemoveArenaCol(msg.id, colId)}
                            onSelectResponse={(modelId, output, thinking) => handleApplyArenaResponse(msg, modelId, output, thinking)}
                            onModelChange={(modelIdx, newModelId) => {
                              onArenaModelChange?.(msg.id, modelIdx, newModelId);
                            }}
                            onOpenFile={onOpenFile || onSelectFile}
                            onOpenSettings={onOpenSettings}
                            onAnswerQuestion={onAnswerArenaQuestion}
                          />
                        )}
                      </>
                    )}

                    {/* 2. Solo AI Agent Turn / Applied Arena Turn (Khung AI Solo) */}
                    {msg.sender === 'agent' && (!msg.multiArena || !msg.multiArena.models || msg.multiArena.models.length === 0 || Boolean(msg.multiArena.selectedModelId)) && (
                      <SoloAgentCard
                        message={msg}
                        selectedModel={msg.multiArena?.selectedModelId || selectedModel}
                        onOpenFile={onOpenFile || onSelectFile}
                        onSelectFile={onSelectFile}
                        onAcceptAll={() => {
                          onAcceptChange?.();
                          onCloseDiffCard?.();
                        }}
                        onRejectAll={onRollback}
                        onCloseDiffCard={onCloseDiffCard}
                        onUndo={handleUndo}
                        copiedId={copiedId}
                        onCopyText={handleCopyText}
                      />
                    )}

                    {/* 3. User Message Bubble */}
                    {msg.sender === 'user' && Boolean((msg.text && msg.text.trim()) || (msg.images && msg.images.length > 0) || (msg.files && msg.files.length > 0)) && (
                      <div
                        style={{
                          position: 'relative',
                          background: 'var(--ttg-user-bubble-bg)',
                          borderRadius: '14px',
                          padding: '10px 14px',
                          color: 'var(--ttg-text-primary)',
                          border: '1px solid var(--ttg-user-bubble-border)',
                          alignSelf: 'flex-end',
                          maxWidth: '88%',
                          width: 'auto',
                        }}
                        className="user-msg-bubble"
                      >
                        {/* Thumbnail ảnh đính kèm nếu có */}
                        {msg.images && msg.images.length > 0 && (
                          <div style={{ display: 'flex', flexWrap: 'wrap', gap: '6px', marginBottom: msg.text ? '8px' : '0' }}>
                            {msg.images.map((imgSrc, i) => (
                              <img
                                key={i}
                                src={imgSrc}
                                alt="attached"
                                onClick={() => setPreviewImage(imgSrc)}
                                style={{
                                  maxWidth: '180px',
                                  maxHeight: '140px',
                                  borderRadius: '6px',
                                  objectFit: 'cover',
                                  border: '1px solid #3f3f46',
                                  cursor: 'pointer',
                                  transition: 'transform 0.15s ease, border-color 0.15s ease',
                                }}
                                className="hover:scale-[1.02] hover:border-zinc-500"
                                title="Nhấn để xem ảnh phóng to"
                              />
                            ))}
                          </div>
                        )}

                        {/* Badge các tệp đính kèm nếu có và chưa xuất hiện trong text */}
                        <ReferencedImages files={msg.files || []} />
                        {(() => {
                          const unmentioned = (msg.files || []).filter((f) => {
                            const name = f.split(/[/\\]/).pop() || f;
                            return !msg.text?.includes(name);
                          });
                          if (unmentioned.length === 0) return null;
                          return (
                            <div style={{ display: 'flex', flexWrap: 'wrap', gap: '6px', marginBottom: msg.text ? '8px' : '0' }}>
                              {unmentioned.map((filePath, i) => {
                                const fName = filePath.split(/[/\\]/).pop() || filePath;
                                return (
                                  <div
                                    key={i}
                                    onClick={() => onSelectFile?.(filePath)}
                                    style={{
                                      display: 'inline-flex',
                                      alignItems: 'center',
                                      gap: '6px',
                                      background: '#27272a',
                                      border: '1px solid #3f3f46',
                                      borderRadius: '6px',
                                      padding: '3px 8px',
                                      fontSize: '12px',
                                      color: '#f4f4f5',
                                      cursor: 'pointer',
                                    }}
                                    title={`Mở tệp: ${filePath}`}
                                  >
                                    <StandardFileIcon filename={fName} size={14} />
                                    <span style={{ fontWeight: 600, fontFamily: 'monospace' }}>{fName}</span>
                                  </div>
                                );
                              })}
                            </div>
                          );
                        })()}

                        <div
                          style={{
                            display: 'flex',
                            alignItems: 'flex-end',
                            justifyContent: 'space-between',
                            flexWrap: 'wrap',
                            gap: '6px 10px',
                          }}
                        >
                          {msg.text && (
                            <div style={{ flex: '1 1 auto', minWidth: 'fit-content' }}>
                              <MarkdownMessage
                                content={msg.text}
                                sender={msg.sender}
                                onOpenFile={onOpenFile || onSelectFile}
                              />
                            </div>
                          )}

                          {/* Metadata & Actions: Trên cùng 1 hàng thẳng, nút ẩn đi di chuột vào mới hiện */}
                          <div
                            style={{
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: '6px',
                              flexShrink: 0,
                              userSelect: 'none',
                              marginBottom: '2px',
                              marginLeft: 'auto',
                            }}
                          >
                            <span style={{ fontSize: '10.5px', color: '#71717a', letterSpacing: '0.02em', whiteSpace: 'nowrap' }}>
                              {formatMessageTime(msg.id, msg.timestamp)}
                            </span>

                            <div className="msg-action-btns">
                              <button
                                onClick={(e) => {
                                  e.stopPropagation();
                                  handleCopyText(msg.text, msg.id);
                                }}
                                className={`msg-action-btn ${copiedId === msg.id ? 'copied' : ''}`}
                                title={copiedId === msg.id ? 'Đã sao chép' : 'Sao chép nội dung'}
                              >
                                {copiedId === msg.id ? <Check size={12} /> : <Copy size={12} />}
                              </button>

                              <button
                                onClick={(e) => {
                                  e.stopPropagation();
                                  handleUndo(msg);
                                }}
                                className="msg-action-btn"
                                title="Thu hồi và chỉnh sửa lại tin nhắn này (Undo)"
                              >
                                <Undo2 size={12} />
                              </button>
                            </div>
                          </div>
                        </div>
                      </div>
                    )}
                  </div>
                );
              })
            )}

            {/* Antigravity Live Trajectory Stream (Khung AI Solo Live) */}
            {loading && !isArenaActive && !conversationMessages[conversationMessages.length - 1]?.multiArena && (
              <div data-live-turn="true" style={{ maxWidth: '100%', width: '100%', alignSelf: 'flex-start' }}>
                <SoloAgentCard
                  isLive={true}
                  selectedModel={selectedModel}
                  liveStatus={liveStatus}
                  liveSeconds={liveSeconds}
                  liveAnswer={liveAnswer}
                  liveTrajectory={liveTrajectory}
                  liveToolCalls={liveToolCalls}
                  liveThinking={liveThinking}
                  onOpenFile={onOpenFile || onSelectFile}
                  onSelectFile={onSelectFile}
                  onAcceptAll={() => {
                    onAcceptChange?.();
                    onCloseDiffCard?.();
                  }}
                  onRejectAll={onRollback}
                  onCloseDiffCard={onCloseDiffCard}
                />
              </div>
            )}

            <div ref={messagesEndRef} />
          </div>

          {showJumpLatest && (
            <button
              type="button"
              className="ttg-scroll-latest-btn"
              onClick={() => {
                messagesEndRef.current?.scrollIntoView({ behavior: 'smooth' });
                setShowJumpLatest(false);
              }}
            >
              <ChevronDown size={14} />
              <span>Về tin nhắn mới nhất</span>
            </button>
          )}

          {/* Vertical Session Question Timeline Rail (Sát bên lề trái, căn giữa chiều dọc) */}
          <div style={{ position: 'absolute', left: '10px', top: '50%', transform: 'translateY(-50%)', zIndex: 35 }}>
            <QuestionTimelineRail
              messages={conversationMessages}
              scrollContainerRef={chatScrollContainerRef}
            />
          </div>
        </div>

        {/* Composer and task controls (V3: no floating Hoạt động / Auto-Approve bar above composer) */}
        <div className="vibe-composer-area"
          style={{
            width: '100%',
            maxWidth: isArenaActive || conversationMessages.some((m) => Boolean(m.multiArena)) ? '1080px' : '780px',
            margin: '0 auto',
            padding: '2px 16px 16px 16px',
            display: 'flex',
            flexDirection: 'column',
          }}
        >

          {/* XÁC NHẬN CHẠY LỆNH DƯỚI THANH ACTION BAR (GỌN GÀNG, KHÔNG CHE GIAO DIỆN) */}
          {pendingApproval && (
            <SafetyGateModal
              inline={true}
              command={`${pendingApproval.toolName} ${JSON.stringify(pendingApproval.args, null, 2)}`}
              reason={pendingApproval.reason}
              onApprove={onApproveTool || (() => { })}
              onDeny={onDenyTool || (() => { })}
              onApproveAlways={() => {
                onSelectPermissionMode?.('full');
                onApproveTool?.();
              }}
            />
          )}

          {/* Hộp thoại câu hỏi từ AI (ask_question hoặc trích xuất từ tin nhắn cuối) */}
          {(() => {
            const lastAgentMsg = conversationMessages.length > 0 && conversationMessages[conversationMessages.length - 1].sender === 'agent'
              ? conversationMessages[conversationMessages.length - 1]
              : null;
            if (lastAgentMsg && dismissedQuestionMsg === lastAgentMsg.id && !pendingQuestion) {
              return null;
            }
            const extractedOpts = lastAgentMsg && !pendingQuestion ? extractOptionsFromText(lastAgentMsg.text) : [];
            const selectedArenaModel = lastAgentMsg?.multiArena?.models.find(
              (model) => model.id === lastAgentMsg?.multiArena?.selectedModelId
            );
            const effectiveQuestion: PendingQuestionData | null = pendingQuestion || (
              extractedOpts.length >= 2 ? {
                question: extractQuestionPrompt(lastAgentMsg!.text),
                options: extractedOpts,
                allowCustom: true,
                isMultiSelect: true,
                modelName: selectedArenaModel?.model || selectedArenaModel?.name,
              } : null
            );
            if (!effectiveQuestion) return null;
            return (
              <QuestionCard
                questionData={effectiveQuestion}
                onSelectOption={(opt) => {
                  if (!pendingQuestion && lastAgentMsg?.multiArena && selectedArenaModel && onSendArenaFollowUp) {
                    setDismissedQuestionMsg(lastAgentMsg.id);
                    onSendArenaFollowUp(lastAgentMsg.id, opt, selectedArenaModel.id);
                    setFocusedArenaCols(null);
                    return;
                  }
                  onAnswerQuestion?.(opt);
                }}
                onFillInput={(text) => {
                  setPrompt(text);
                  textareaRef.current?.focus();
                }}
                onDismiss={() => {
                  if (lastAgentMsg) {
                    setDismissedQuestionMsg(lastAgentMsg.id);
                  }
                  if (!pendingQuestion && selectedArenaModel) {
                    setFocusedArenaCols(null);
                    return;
                  }
                  onAnswerQuestion?.('');
                }}
              />
            );
          })()}

          {/* Floating Prompt Box with drop zone */}
          <div
            className="chat-drop-zone vibe-composer"
            onDragOver={handleChatDragOver}
            onDragLeave={handleChatDragLeave}
            onDrop={handleChatDrop}
            style={{
              width: '100%',
              background: 'var(--ag-bg-surface, #1c1c1f)',
              border: isDraggingOverChat ? '1px solid var(--ag-blue, #52525b)' : '1px solid var(--ag-border, #27272a)',
              borderRadius: '12px',
              padding: '12px 14px',
              boxShadow: isDraggingOverChat ? '0 4px 20px rgba(0, 0, 0, 0.5)' : '0 4px 16px rgba(0, 0, 0, 0.3)',
              display: 'flex',
              flexDirection: 'column',
              gap: '8px',
              position: 'relative',
              transition: 'border 0.15s ease, box-shadow 0.15s ease',
            }}
          >
            {/* Menu gợi ý lệnh tắt Slash Commands & Plugins khi gõ / */}
            {showSlashMenu && (
              <SlashCommandsMenu
                query={slashFilter}
                onSelect={handleSelectSlashCommand}
                onClose={() => setShowSlashMenu(false)}
              />
            )}

            {/* Popover danh sách gợi ý tìm file khi gõ @ */}
            {showMentionMenu && filteredMentionFiles.length > 0 && (
              <div
                style={{
                  position: 'absolute',
                  bottom: 'calc(100% + 6px)',
                  left: '0',
                  right: '0',
                  background: 'var(--ttg-bg-elevated)',
                  border: '1px solid var(--ttg-border-default)',
                  borderRadius: '10px',
                  boxShadow: 'var(--ttg-shadow-lg)',
                  zIndex: 100,
                  maxHeight: '230px',
                  overflowY: 'auto',
                  padding: '6px',
                }}
              >
                <div
                  style={{
                    padding: '4px 8px',
                    fontSize: '11px',
                    color: 'var(--ttg-text-secondary)',
                    fontWeight: 600,
                    borderBottom: '1px solid var(--ttg-border-subtle)',
                    marginBottom: '4px',
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                  }}
                >
                  <span style={{ color: 'var(--ttg-text-primary)' }}>Đính kèm tệp vào hội thoại (@)</span>
                  <span style={{ fontSize: '10px', color: 'var(--ttg-text-muted)' }}>Nhấn Tab/Enter để chọn</span>
                </div>
                {filteredMentionFiles.map((f) => {
                  const fName = f.split(/[/\\]/).pop() || f;
                  return (
                    <div
                      key={f}
                      onClick={() => handleSelectMention(f)}
                      style={{
                        display: 'flex',
                        alignItems: 'center',
                        gap: '8px',
                        padding: '6px 8px',
                        borderRadius: '6px',
                        cursor: 'pointer',
                        fontSize: '13px',
                        color: 'var(--ttg-text-primary)',
                      }}
                    >
                      <StandardFileIcon filename={fName} size={15} />
                      <span style={{ fontWeight: 600 }}>{fName}</span>
                      <span
                        style={{
                          fontSize: '11px',
                          color: 'var(--ttg-text-muted)',
                          marginLeft: 'auto',
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                          maxWidth: '50%',
                        }}
                      >
                        {f}
                      </span>
                    </div>
                  );
                })}
              </div>
            )}

            {/* Dải thumbnail ảnh đính kèm trước khi gửi */}
            <ReferencedImages files={attachedFiles} />
            {attachedImages.length > 0 && (
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: '8px', paddingBottom: '8px', borderBottom: '1px solid #27272a' }}>
                {attachedImages.map((b64, idx) => (
                  <div
                    key={idx}
                    className="thumb-card"
                    style={{ width: '56px', height: '56px' }}
                    onClick={() => setPreviewImage(b64)}
                    title="Nhấn để xem ảnh phóng to"
                  >
                    <img
                      src={b64}
                      alt="attachment-preview"
                      className="thumb-img"
                    />

                    {/* Subtle hover overlay with eye preview cue */}
                    <div className="thumb-overlay">
                      <Eye size={16} color="#ffffff" style={{ filter: 'drop-shadow(0 1px 2px rgba(0,0,0,0.8))' }} />
                    </div>

                    {/* Modern prominent remove button */}
                    <button
                      type="button"
                      onClick={(e) => {
                        e.preventDefault();
                        e.stopPropagation();
                        setAttachedImages((prev) => prev.filter((_, i) => i !== idx));
                      }}
                      style={{
                        position: 'absolute',
                        top: '2px',
                        right: '2px',
                        width: '20px',
                        height: '20px',
                        borderRadius: '50%',
                        background: '#ef4444',
                        color: '#ffffff',
                        border: '1.5px solid #ffffff',
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        cursor: 'pointer',
                        zIndex: 20,
                        boxShadow: '0 2px 6px rgba(0,0,0,0.8)',
                        padding: 0,
                      }}
                      className="hover:scale-110 hover:bg-red-600"
                      title="Xóa ảnh này"
                    >
                      <X size={12} strokeWidth={3} />
                    </button>
                  </div>
                ))}
              </div>
            )}

            {/* Dải pill tệp đính kèm / @mention với icon chuẩn */}
            {activeFilePills.length > 0 && (
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: '6px', paddingBottom: '6px', borderBottom: '1px solid #27272a' }}>
                {activeFilePills.map((filePath) => {
                  const fName = filePath.split(/[/\\]/).pop() || filePath;
                  return (
                    <div
                      key={filePath}
                      style={{
                        display: 'inline-flex',
                        alignItems: 'center',
                        gap: '6px',
                        background: '#27272a',
                        border: '1px solid #3f3f46',
                        borderRadius: '6px',
                        padding: '3px 8px',
                        fontSize: '12px',
                        color: '#f4f4f5',
                        fontFamily: "'Cascadia Code', monospace",
                      }}
                    >
                      <StandardFileIcon filename={fName} size={14} />
                      <span style={{ fontWeight: 600 }}>@{fName}</span>
                      <button
                        type="button"
                        onClick={() => {
                          setAttachedFiles((prev) => prev.filter((f) => f !== filePath && f !== fName));
                          setPrompt((prev) => {
                            const escaped = fName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
                            return prev.replace(new RegExp(`@${escaped}\\s*`, 'g'), '');
                          });
                        }}
                        style={{
                          background: 'none',
                          border: 'none',
                          color: '#71717a',
                          cursor: 'pointer',
                          padding: '0 2px',
                          fontSize: '13px',
                          lineHeight: 1,
                        }}
                        className="hover:text-red-400"
                        title={`Gỡ @${fName} khỏi chat`}
                      >
                        ×
                      </button>
                    </div>
                  );
                })}
              </div>
            )}

            {/* Banner khi người dùng chọn một hoặc nhiều cột để chat tiếp trong khung */}
            {focusedArenaCols && focusedArenaCols.cols.length > 0 && (
              <div
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  flexWrap: 'wrap',
                  gap: '6px',
                  background: 'rgba(56, 189, 248, 0.08)',
                  border: '1px solid rgba(56, 189, 248, 0.35)',
                  borderRadius: '9999px',
                  padding: '4px 12px',
                  fontSize: '12px',
                  color: '#38bdf8',
                  marginBottom: '8px',
                }}
              >
                <Bot size={13} style={{ flexShrink: 0 }} />
                <span style={{ fontSize: '11.5px', color: '#93c5fd' }}>
                  Đang chọn chat trong khung ({focusedArenaCols.cols.length}):
                </span>

                {focusedArenaCols.cols.map((c) => (
                  <span
                    key={c.colId}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '4px',
                      background: 'rgba(56, 189, 248, 0.2)',
                      border: '1px solid rgba(56, 189, 248, 0.5)',
                      borderRadius: '9999px',
                      padding: '1px 8px',
                      fontSize: '11px',
                      fontWeight: 600,
                      color: '#ffffff',
                    }}
                  >
                    <span style={{ maxWidth: '140px', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {c.modelName}
                    </span>
                    <button
                      type="button"
                      onClick={() => handleToggleArenaCol(focusedArenaCols.msgId, c.colId, c.modelName)}
                      style={{
                        background: 'transparent',
                        border: 'none',
                        color: '#bae6fd',
                        cursor: 'pointer',
                        padding: '0 2px',
                        fontSize: '13px',
                        lineHeight: 1,
                      }}
                      className="hover:text-white"
                      title="Bỏ chọn model này"
                    >
                      ×
                    </button>
                  </span>
                ))}

                {/* Nút Chọn cả / Bỏ chọn cả */}
                {(() => {
                  const currentMsg = conversationMessages.find((m) => m.id === focusedArenaCols.msgId);
                  const totalModels = currentMsg?.multiArena?.models?.length || 0;
                  const isAll = totalModels > 0 && focusedArenaCols.cols.length === totalModels;

                  return (
                    <button
                      type="button"
                      onClick={() => {
                        if (currentMsg?.multiArena?.models) {
                          handleToggleAllArenaCols(focusedArenaCols.msgId, currentMsg.multiArena.models);
                        }
                      }}
                      style={{
                        background: isAll ? 'rgba(56, 189, 248, 0.25)' : 'rgba(255, 255, 255, 0.08)',
                        border: isAll ? '1px solid #38bdf8' : '1px solid #3f3f46',
                        borderRadius: '9999px',
                        color: isAll ? '#38bdf8' : '#e4e4e7',
                        fontSize: '11px',
                        padding: '2px 8px',
                        cursor: 'pointer',
                        fontWeight: 500,
                      }}
                      className="hover:bg-sky-500 hover:text-white"
                      title={isAll ? 'Bấm lần 2 để bỏ chọn tất cả' : 'Bấm để chọn tất cả model'}
                    >
                      {isAll ? '✓ Bỏ chọn cả' : `Chọn cả (${totalModels})`}
                    </button>
                  );
                })()}

                {/* Nút X hủy chọn hoàn toàn */}
                <button
                  type="button"
                  onClick={() => setFocusedArenaCols(null)}
                  style={{
                    background: 'none',
                    border: 'none',
                    color: '#94a3b8',
                    cursor: 'pointer',
                    fontSize: '14px',
                    lineHeight: 1,
                    padding: '0 4px',
                    marginLeft: 'auto',
                  }}
                  className="hover:text-white"
                  title="Hủy chọn để chat ngoài session"
                >
                  ×
                </button>
              </div>
            )}

            <textarea
              ref={textareaRef}
              value={prompt}
              onChange={handlePromptChange}
              onPaste={handlePaste}
              onDragOver={handleChatDragOver}
              onDrop={handleChatDrop}
              onKeyDown={handlePromptKeyDown}
              placeholder={
                loading
                  ? 'Bổ sung hoặc đổi hướng công việc…'
                  : 'Anh muốn xây dựng điều gì?  @ tệp · / lệnh'
              }
              style={{
                width: '100%',
                minHeight: '52px',
                maxHeight: '160px',
                overflowY: (textareaRef.current?.scrollHeight || 0) > 160 ? 'auto' : 'hidden',
                background: 'transparent',
                border: 'none',
                outline: 'none',
                color: 'var(--ttg-text-primary)',
                fontSize: '14px',
                fontFamily: 'inherit',
                resize: 'none',
                lineHeight: '1.5',
              }}
            />

            {/* Bottom action row inside the card */}
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                paddingTop: '6px',
              }}
            >
              {/* Left selector: Attachment & Action (+) menu, Model picker(s), Reasoning Effort */}
              <div style={{ display: 'flex', alignItems: 'center', gap: '6px', flexWrap: 'wrap' }}>
                {/* Nút dấu + mở menu tùy chọn (Tệp, Ảnh, Multi-AI Arena) */}
                <div style={{ position: 'relative' }} ref={plusMenuRef}>
                  <button
                    type="button"
                    onClick={() => setIsPlusMenuOpen((prev) => !prev)}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      justifyContent: 'center',
                      width: '26px',
                      height: '26px',
                      borderRadius: '50%',
                      background: isPlusMenuOpen ? 'rgba(56, 189, 248, 0.2)' : 'rgba(255, 255, 255, 0.05)',
                      border: isPlusMenuOpen ? '1px solid var(--ag-blue, #38bdf8)' : '1px solid var(--ag-border, #2e2e34)',
                      color: isPlusMenuOpen ? '#38bdf8' : '#a1a1aa',
                      cursor: 'pointer',
                      transition: 'all 0.15s ease',
                      transform: isPlusMenuOpen ? 'rotate(45deg)' : 'none',
                    }}
                    className="hover:bg-zinc-800 hover:text-white"
                    title="Tùy chọn: Thêm tệp tin, ảnh hoặc chế độ Multi-AI Arena"
                  >
                    <Plus size={14} />
                  </button>

                  {/* Menu tùy chọn bật lên ngay khi bấm dấu + */}
                  {isPlusMenuOpen && (
                    <AnchoredPopover anchorRef={plusMenuRef} width={230} onClose={() => setIsPlusMenuOpen(false)}
                      style={{
                        background: 'var(--ag-bg-surface, #18181b)',
                        border: '1px solid var(--ag-border, #27272a)',
                        borderRadius: '10px',
                        boxShadow: '0 12px 30px -4px rgba(0, 0, 0, 0.7)',
                        padding: '6px',
                        zIndex: 60,
                        display: 'flex',
                        flexDirection: 'column',
                        gap: '2px',
                      }}
                    >
                      {/* 1. Đính kèm tệp tin */}
                      <button
                        type="button"
                        onClick={() => {
                          setIsPlusMenuOpen(false);
                          fileInputRef.current?.click();
                        }}
                        style={{
                          display: 'flex',
                          alignItems: 'center',
                          gap: '8px',
                          padding: '7px 10px',
                          borderRadius: '6px',
                          background: 'transparent',
                          border: 'none',
                          color: '#e4e4e7',
                          fontSize: '12px',
                          cursor: 'pointer',
                          textAlign: 'left',
                          transition: 'all 0.12s ease',
                        }}
                        className="hover:bg-zinc-800 hover:text-white"
                      >
                        <Paperclip size={14} color="#a1a1aa" />
                        <span>Đính kèm tệp tin</span>
                      </button>

                      {/* 2. Tải lên hình ảnh */}
                      <button
                        type="button"
                        onClick={() => {
                          setIsPlusMenuOpen(false);
                          imageInputRef.current?.click();
                        }}
                        style={{
                          display: 'flex',
                          alignItems: 'center',
                          gap: '8px',
                          padding: '7px 10px',
                          borderRadius: '6px',
                          background: 'transparent',
                          border: 'none',
                          color: '#e4e4e7',
                          fontSize: '12px',
                          cursor: 'pointer',
                          textAlign: 'left',
                          transition: 'all 0.12s ease',
                        }}
                        className="hover:bg-zinc-800 hover:text-white"
                      >
                        <ImageIcon size={14} color="#a1a1aa" />
                        <span>Tải lên hình ảnh</span>
                      </button>

                      {/* 3. Bật / Tắt Multi-AI Arena */}
                      <div style={{ height: '1px', background: 'var(--ag-border, #27272a)', margin: '2px 0' }} />
                      <button
                        type="button"
                        onClick={() => {
                          setIsPlusMenuOpen(false);
                          toggleArena();
                        }}
                        style={{
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'space-between',
                          gap: '8px',
                          padding: '7px 10px',
                          borderRadius: '6px',
                          background: isArenaActive ? 'rgba(56, 189, 248, 0.12)' : 'transparent',
                          border: 'none',
                          color: isArenaActive ? 'var(--ag-blue, #38bdf8)' : '#e4e4e7',
                          fontSize: '12px',
                          fontWeight: isArenaActive ? 600 : 400,
                          cursor: 'pointer',
                          textAlign: 'left',
                          transition: 'all 0.12s ease',
                        }}
                        className="hover:bg-zinc-800 hover:text-white"
                      >
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: '8px' }}>
                          <Split size={14} color={isArenaActive ? 'var(--ag-blue, #38bdf8)' : '#a1a1aa'} />
                          <span>Chế độ Multi-AI Arena</span>
                        </span>
                        {isArenaActive && <Check size={13} />}
                      </button>

                      {/* 4. Bật / Tắt Chế độ Vanguard Team (Lập kế hoạch & Phản biện) */}
                      <button
                        type="button"
                        onClick={() => {
                          setIsPlusMenuOpen(false);
                          toggleQuantum();
                        }}
                        style={{
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'space-between',
                          gap: '8px',
                          padding: '7px 10px',
                          borderRadius: '6px',
                          background: isQuantumActive ? 'rgba(255, 255, 255, 0.08)' : 'transparent',
                          border: isQuantumActive ? '1px solid #3f3f46' : 'none',
                          color: isQuantumActive ? '#f4f4f5' : '#e4e4e7',
                          fontSize: '12px',
                          fontWeight: isQuantumActive ? 600 : 400,
                          cursor: 'pointer',
                          textAlign: 'left',
                          transition: 'all 0.12s ease',
                        }}
                        className="hover:bg-zinc-800 hover:text-white"
                      >
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: '8px' }}>
                          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke={isQuantumActive ? '#f4f4f5' : '#a1a1aa'} strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                            <path d="M17 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2" />
                            <circle cx="9" cy="7" r="4" />
                            <path d="M23 21v-2a4 4 0 0 0-3-3.87" />
                            <path d="M16 3.13a4 4 0 0 1 0 7.75" />
                          </svg>
                          <span>Chế độ Vanguard Team (Lập kế hoạch & Đối chọi)</span>
                        </span>
                        {isQuantumActive && <Check size={13} color="#e4e4e7" />}
                      </button>
                    </AnchoredPopover>
                  )}
                </div>

                {isQuantumActive && (
                  <div
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      gap: '5px',
                      padding: '3px 9px',
                      borderRadius: '9999px',
                      background: 'rgba(255, 255, 255, 0.06)',
                      border: '1px solid #3f3f46',
                      color: '#e4e4e7',
                      fontSize: '11px',
                      fontWeight: 500,
                    }}
                    title="Đang bật Vanguard Team: Chạy tuần tự/từ từ ngay trên phiên chat (Lập kế hoạch · Đối chọi phản biện · Hợp nhất)"
                  >
                    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="#a1a1aa" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
                      <path d="M17 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2" />
                      <circle cx="9" cy="7" r="4" />
                      <path d="M23 21v-2a4 4 0 0 0-3-3.87" />
                      <path d="M16 3.13a4 4 0 0 1 0 7.75" />
                    </svg>
                    <span>Vanguard Team</span>
                    <button
                      type="button"
                      onClick={() => setIsQuantumActive(false)}
                      style={{
                        background: 'none',
                        border: 'none',
                        color: '#a1a1aa',
                        cursor: 'pointer',
                        padding: '0 2px',
                        fontSize: '13px',
                        lineHeight: 1,
                      }}
                      title="Tắt Vanguard Team"
                    >
                      ×
                    </button>
                  </div>
                )}


                {!isArenaActive ? (
                  <ModelSelector
                    selectedModelId={selectedModel}
                    onSelectModel={(id) => onSelectModel?.(id)}
                    direction="up"
                    onOpenSettings={onOpenSettings}
                  />
                ) : (
                  arenaModelList.map((mId, idx) => (
                    <div key={idx} style={{ display: 'inline-flex', alignItems: 'center', gap: '3px' }}>
                      <ModelSelector
                        selectedModelId={mId}
                        onSelectModel={(newId) => {
                          setArenaModelList((prev) => {
                            const next = [...prev];
                            next[idx] = newId;
                            return next;
                          });
                        }}
                        direction="up"
                        onOpenSettings={onOpenSettings}
                      />
                      {arenaModelList.length > 2 && (
                        <button
                          type="button"
                          onClick={() => setArenaModelList((prev) => prev.filter((_, i) => i !== idx))}
                          style={{
                            display: 'inline-flex',
                            alignItems: 'center',
                            justifyContent: 'center',
                            width: '16px',
                            height: '16px',
                            borderRadius: '9999px',
                            background: 'rgba(255, 255, 255, 0.08)',
                            border: 'none',
                            color: '#a1a1aa',
                            cursor: 'pointer',
                            fontSize: '11px',
                            padding: 0,
                            lineHeight: 1,
                          }}
                          className="hover:text-red-400"
                          title="Xóa model này"
                        >
                          ×
                        </button>
                      )}
                    </div>
                  ))
                )}

                {/* Nút thêm model vào đối chiếu nếu < 4 */}
                {isArenaActive && arenaModelList.length < 4 && (
                  <button
                    type="button"
                    onClick={() => {
                      const fallbackList = ['models/gemini-3.5-flash-lite', 'deepseek-v4.1-flash-free', 'glm-5.3-flash-free', 'claude-3-7-sonnet'];
                      const candidate = fallbackList.find((f) => !arenaModelList.includes(f)) || 'deepseek-v4.1-flash-free';
                      setArenaModelList((prev) => [...prev, candidate]);
                    }}
                    style={{
                      display: 'inline-flex',
                      alignItems: 'center',
                      justifyContent: 'center',
                      padding: '5px 8px',
                      borderRadius: '9999px',
                      background: 'rgba(255, 255, 255, 0.05)',
                      border: '1px dashed #3f3f46',
                      color: '#a1a1aa',
                      fontSize: '11px',
                      cursor: 'pointer',
                    }}
                    className="hover:text-white hover:border-zinc-400"
                    title="Thêm model vào đối chiếu"
                  >
                    +
                  </button>
                )}

                {/* Reasoning Effort & Permission Mode inside Composer (V3 Section 6) */}
                <ReasoningEffortSelector direction="up" />
                {onSelectPermissionMode && (
                  <PermissionSelector
                    mode={permissionMode}
                    onChangeMode={(m) => { void onSelectPermissionMode(m); }}
                    direction="up"
                    compact
                  />
                )}
              </div>

              {/* Right tools: Image upload, Voice mic, Send arrow / RED STOP BUTTON */}
              <div style={{ display: 'flex', alignItems: 'center', gap: '8px' }}>
                {/* File input ngầm để kéo thả hoặc Ctrl+V vẫn hoạt động */}
                <input
                  type="file"
                  ref={imageInputRef}
                  style={{ display: 'none' }}
                  accept="image/*"
                  multiple
                  onChange={handleImageSelect}
                />
                <input
                  type="file"
                  ref={fileInputRef}
                  style={{ display: 'none' }}
                  multiple
                  onChange={handleFileSelect}
                />

                <button
                  type="button"
                  style={{
                    background: 'none',
                    border: 'none',
                    color: '#71717a',
                    cursor: 'pointer',
                    display: 'flex',
                  }}
                >
                  <Mic size={15} />
                </button>

                {/* NÚT HÀNH ĐỘNG DUY NHẤT (UNIFIED ACTION BUTTON: SEND / STOP) */}
                {(() => {
                  const hasContent = Boolean(prompt.trim() || attachedImages.length > 0);

                  // Khi AI đang chạy và chưa nhập nội dung mới: Hiển thị nút DỪNG (STOP) hiện đại, cao cấp
                  if (loading && !hasContent) {
                    return (
                      <button
                        type="button"
                        onClick={handleCancel}
                        title="Dừng tạo phản hồi (Stop)"
                        style={{
                          width: '28px',
                          height: '28px',
                          borderRadius: '50%',
                          background: '#ffffff',
                          color: '#09090b',
                          border: 'none',
                          display: 'flex',
                          alignItems: 'center',
                          justifyContent: 'center',
                          cursor: 'pointer',
                          transition: 'all 0.18s cubic-bezier(0.16, 1, 0.3, 1)',
                          boxShadow: '0 1px 4px rgba(0, 0, 0, 0.25)',
                        }}
                        onMouseEnter={(e) => {
                          e.currentTarget.style.background = '#ef4444';
                          e.currentTarget.style.color = '#ffffff';
                          e.currentTarget.style.boxShadow = '0 0 12px rgba(239, 68, 68, 0.5)';
                          e.currentTarget.style.transform = 'scale(1.06)';
                        }}
                        onMouseLeave={(e) => {
                          e.currentTarget.style.background = '#ffffff';
                          e.currentTarget.style.color = '#09090b';
                          e.currentTarget.style.boxShadow = '0 1px 4px rgba(0, 0, 0, 0.25)';
                          e.currentTarget.style.transform = 'scale(1)';
                        }}
                      >
                        <svg width="10" height="10" viewBox="0 0 10 10" fill="currentColor">
                          <rect width="10" height="10" rx="2" />
                        </svg>
                      </button>
                    );
                  }

                  // Bình thường hoặc khi đang chạy mà có gõ nội dung chỉ dẫn: Hiển thị nút GỬI (SEND)
                  return (
                    <button
                      type="button"
                      onClick={() => handleStart()}
                      disabled={!hasContent}
                      title={loading ? 'Gửi chỉ dẫn bổ sung vào phiên đang chạy (Enter)' : (hasContent ? 'Gửi yêu cầu (Enter)' : 'Nhập yêu cầu để gửi')}
                      style={{
                        width: '30px',
                        height: '30px',
                        borderRadius: '9999px',
                        background: hasContent ? 'var(--ttg-btn-primary-bg)' : 'var(--ttg-bg-hover)',
                        color: hasContent ? 'var(--ttg-btn-primary-fg)' : 'var(--ttg-text-muted)',
                        border: '1px solid transparent',
                        display: 'flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        cursor: hasContent ? 'pointer' : 'default',
                        transition: 'opacity 0.14s ease',
                      }}
                      onMouseEnter={(e) => {
                        if (hasContent) {
                          e.currentTarget.style.transform = 'scale(1.06)';
                          e.currentTarget.style.opacity = '0.92';
                        }
                      }}
                      onMouseLeave={(e) => {
                        if (hasContent) {
                          e.currentTarget.style.transform = 'scale(1)';
                          e.currentTarget.style.opacity = '1';
                        }
                      }}
                    >
                      <ArrowRight size={14} strokeWidth={2.4} />
                    </button>
                  );
                })()}
              </div>
            </div>
          </div>
        </div>
      </div>

      {/* Lightbox Modal xem ảnh toàn màn hình */}
      <ImageViewerModal
        src={previewImage}
        onClose={() => setPreviewImage(null)}
      />
    </div>
  );
};
