// ============================================================================
// TỆP: frontend/src/components/agent/TelegramLiveChatModal.tsx
// MỤC ĐÍCH: Cửa sổ live-chat đồng bộ hai chiều trực tiếp với bot Telegram: gửi nhận tin nhắn và xem trước tài liệu PDF/DOCX.
// LIÊN KẾT: Liên kết với gateway Telegram trong app.go và hiển thị trạng thái kết nối bot.
// ============================================================================

import React, { useState, useEffect, useRef } from 'react';
import { X, Send, ExternalLink } from 'lucide-react';
import '../common/WorkspaceDialogs.css';
import { useModalFocus } from '../common/useModalFocus';
import { MarkdownMessage } from './MarkdownMessage';
import { StandardFileIcon } from '../common/StandardFileIcon';
import ToggleSwitch from '../common/ToggleSwitch';

// [TelegramLiveChatModalProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho cổng kết nối Telegram Bot live chat hộp thoại (Modal) props | Liên kết: frontend/src/components/agent/TelegramLiveChatModal.tsx.
interface TelegramLiveChatModalProps {
  isOpen: boolean;
  onClose: () => void;
  onOpenFile?: (path: string) => void;
}

// [ChatMessage] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho chat tin nhắn hội thoại | Liên kết: frontend/src/components/agent/TelegramLiveChatModal.tsx.
interface ChatMessage {
  id: string;
  sender: 'user' | 'assistant' | 'system';
  content: string;
  timestamp?: string;
  toolCalls?: any[];
  images?: string[];
  files?: string[];
}

// [TelegramSession] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho cổng kết nối Telegram Bot phiên hội thoại (Session) | Liên kết: frontend/src/components/agent/TelegramLiveChatModal.tsx.
interface TelegramSession {
  id: string;
  title: string;
  chatID: number;
  userName: string;
  updatedAt?: string;
}

// [formatChatTime] Tác dụng: Component/Hàm giao diện xử lý format chat time | Liên kết: frontend/src/components/agent/TelegramLiveChatModal.tsx.
const formatChatTime = (value?: string) => {
  if (!value) return '';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString([], { year: '2-digit', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
};

export const TelegramLiveChatModal: React.FC<TelegramLiveChatModalProps> = ({
  isOpen,
  onClose,
  onOpenFile,
}) => {
  const dialogRef = useModalFocus(isOpen, onClose);
  const [sessions, setSessions] = useState<TelegramSession[]>([]);
  const [activeSessionId, setActiveSessionId] = useState<string>('');
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [inputText, setInputText] = useState('');
  const [isSending, setIsSending] = useState(false);
  const [isToggling, setIsToggling] = useState(false);
  const [botUsername, setBotUsername] = useState('');
  const [botRunning, setBotRunning] = useState(false);
  const [botLastError, setBotLastError] = useState('');
  const [isBotThinking, setIsBotThinking] = useState(false);
  const [feedback, setFeedback] = useState<{ text: string; type: 'success' | 'error' } | null>(null);

  const messagesEndRef = useRef<HTMLDivElement>(null);

  // Parse chat ID from session ID (e.g. tg_chat_1465019588 -> 1465019588)
  const getChatID = (sessionId: string): number => {
    const match = sessionId.match(/tg_chat_(-?\d+)/);
    return match ? parseInt(match[1], 10) : 0;
  };

  const showFeedback = (text: string, type: 'success' | 'error') => {
    setFeedback({ text, type });
    setTimeout(() => setFeedback(null), 3500);
  };

  // 1. Fetch Telegram Sessions & Status
  const loadTelegramSessions = async () => {
    try {
      const app = (window as any).go?.main?.App;
      if (!app) return;

      // Status
      if (app.GetTelegramGatewayStatus) {
        const st = await app.GetTelegramGatewayStatus();
        if (st) {
          setBotRunning(Boolean(st.running));
          setBotUsername(st.bot_username || '');
          setBotLastError(st.last_error || '');
        }
      }

      // Sessions: ưu tiên GetTelegramSessions, rồi đến ListSessions, GetSessions
      let allSessions: any[] = [];
      if (app.GetTelegramSessions) {
        allSessions = await app.GetTelegramSessions();
      } else if (app.ListSessions) {
        allSessions = await app.ListSessions();
      } else if (app.GetSessions) {
        allSessions = await app.GetSessions();
      }

      if (Array.isArray(allSessions)) {
        const tgSessions: TelegramSession[] = allSessions
          .filter((s: any) => s && typeof s.id === 'string' && s.id.startsWith('tg_chat_'))
          .map((s: any) => {
            const chatID = getChatID(s.id);
            let userName = `User ${chatID}`;
            const titleMatch = (s.title || '').match(/Telegram\s*[:·]\s*([^·(]+)/i);
            if (titleMatch) {
              userName = titleMatch[1].trim();
            }
            return {
              id: s.id,
              title: s.title || `Telegram Chat (${chatID})`,
              chatID,
              userName,
              updatedAt: s.updatedAt || s.updated_at || s.createdAt || s.created_at,
            };
          });

        setSessions(tgSessions);
        if (tgSessions.length > 0) {
          const nextSession = (!activeSessionId || !tgSessions.some((s) => s.id === activeSessionId)) ? tgSessions[0].id : activeSessionId;
          setActiveSessionId(nextSession);
          loadMessages(nextSession);
        }
      }
    } catch (err) {
      console.error('Failed to load telegram sessions:', err);
    }
  };

  // 2. Fetch Messages for active Telegram session
  const loadMessages = async (sessionId?: string) => {
    const targetSession = sessionId || activeSessionId;
    if (!targetSession) return;

    try {
      const app = (window as any).go?.main?.App;
      if (!app) return;

      const chatID = getChatID(targetSession);
      let records: any[] = [];
      if (app.GetTelegramMessages && chatID) {
        records = await app.GetTelegramMessages(chatID);
      } else if (app.GetMessages) {
        records = await app.GetMessages(targetSession);
      }

      if (Array.isArray(records)) {
        const mapped: ChatMessage[] = records.map((r: any, idx: number) => {
          const rawTime = r.timestamp || r.Timestamp || r.created_at || r.createdAt;
          let timeStr = '';
          if (rawTime) {
            const d = new Date(rawTime);
            if (!isNaN(d.getTime())) {
              timeStr = formatChatTime(d.toISOString());
            }
          }
          let extraData: any = {};
          try { extraData = JSON.parse(r.toolCallsJson || r.tool_calls_json || '{}'); } catch {}
          return {
            id: r.id || `${targetSession}_${idx}`,
            sender: r.sender === 'user' ? 'user' : r.sender === 'system' ? 'system' : 'assistant',
            content: r.content || '',
            timestamp: timeStr,
            images: Array.isArray(extraData.images) ? extraData.images : undefined,
            files: Array.isArray(extraData.files) ? extraData.files : undefined,
            toolCalls: Array.isArray(extraData.toolCalls) ? extraData.toolCalls : undefined,
          };
        });
        setMessages(mapped);
      }
    } catch (err) {
      console.error('Failed to load telegram messages:', err);
    }
  };

  useEffect(() => {
    if (isOpen) {
      loadTelegramSessions();
    }
  }, [isOpen]);

  useEffect(() => {
    if (isOpen && activeSessionId) {
      loadMessages(activeSessionId);
    }
  }, [isOpen, activeSessionId]);

  // Real-time events only. The previous 2.5s poll raced the event handler:
  // the poll could reload history before an activity append landed, which
  // duplicated or dropped messages. One source of truth: Wails events, keyed
  // by the stable messageID the Go side sends with every activity.
  useEffect(() => {
    if (!isOpen) return;

    const wails = (window as any).runtime;
    let unsubSession: any;
    let unsubActivity: any;

    const upsert = (incoming: ChatMessage) => {
      setMessages((prev) => {
        const idx = prev.findIndex((m) => m.id === incoming.id);
        if (idx === -1) return [...prev, incoming];
        const next = [...prev];
        next[idx] = incoming;
        return next;
      });
    };

    if (wails?.EventsOn) {
      // session:updated arrives after the activity event for the same turn.
      // Reloading history here would append a second copy of the reply, so
      // only the session list is refreshed.
      unsubSession = wails.EventsOn('session:updated', (sId: string) => {
        if (sId.startsWith('tg_chat_')) {
          loadTelegramSessions();
        }
      });

      unsubActivity = wails.EventsOn('telegram:activity', (data: any) => {
        if (activeSessionId && data?.chatID && Number(data.chatID) !== getChatID(activeSessionId)) return;
        if (data?.sessionID && !activeSessionId) {
          setActiveSessionId(data.sessionID);
        }

        const stableID = data?.messageID || `${data?.type}_${data?.chatID}_${data?.time}`;
        const timestamp = formatChatTime(data?.time) || formatChatTime(new Date().toISOString());

        if (data?.type === 'message_received') {
          setIsBotThinking(true);
          if (data?.text) {
            upsert({ id: stableID, sender: 'user', content: data.text, timestamp, images: data.images || undefined });
          }
        } else if (data?.type === 'message_completed') {
          setIsBotThinking(false);
          if (data?.text) {
            upsert({ id: stableID, sender: 'assistant', content: data.text, timestamp, images: data.images || undefined, files: data.files || undefined, toolCalls: data.toolCalls || undefined });
          }
        } else if (data?.type === 'message_failed') {
          setIsBotThinking(false);
          showFeedback(`Bot không xử lý được tin nhắn: ${data.text || 'Lỗi không rõ'}`, 'error');
        }
        loadTelegramSessions();
      });
    }

    return () => {
      if (unsubSession) unsubSession();
      if (unsubActivity) unsubActivity();
    };
  }, [isOpen, activeSessionId]);

  // Scroll to bottom on new messages
  useEffect(() => {
    if (isOpen) {
      messagesEndRef.current?.scrollIntoView({ behavior: 'smooth' });
    }
  }, [messages, isBotThinking]);

  // 3. Action: Send Direct Telegram Message from IDE
  const handleSendMessage = async (e?: React.FormEvent) => {
    if (e) e.preventDefault();
    const trimmed = inputText.trim();
    if (!trimmed || isSending) return;

    const chatID = getChatID(activeSessionId);
    if (!chatID) {
      showFeedback('Chưa chọn phiên hội thoại Telegram hợp lệ.', 'error');
      return;
    }

    setIsSending(true);
    setIsBotThinking(true);

    try {
      const app = (window as any).go?.main?.App;
      if (app?.SendTelegramPrompt) {
        await app.SendTelegramPrompt(chatID, trimmed);
        setInputText('');
      } else {
        throw new Error('Hàm SendTelegramPrompt chưa sẵn sàng.');
      }
    } catch (err: any) {
      setIsBotThinking(false);
      showFeedback(`Lỗi gửi: ${err?.message || err}`, 'error');
    } finally {
      setIsSending(false);
    }
  };

  const handleToggleBot = async (enable: boolean) => {
    if (isToggling) return;
    const app = (window as any).go?.main?.App;
    if (!app) return;
    setIsToggling(true);
    try {
      if (!enable) {
        if (app.StopTelegramGateway) {
          await app.StopTelegramGateway();
        }
        setBotRunning(false);
        showFeedback('Đã dừng Telegram Gateway.', 'success');
      } else {
        const token = app.GetSetting ? await app.GetSetting('telegram_bot_token') : '';
        if (!token) {
          showFeedback('Chưa cấu hình Bot Token. Vui lòng vào Cài đặt để nhập Bot Token.', 'error');
          return;
        }
        const usersStr = app.GetSetting ? await app.GetSetting('telegram_allowed_users') : '';
        const allowed = usersStr ? usersStr.split(',').map((u: string) => u.trim()).filter(Boolean) : [];
        if (app.StartTelegramGateway) {
          await app.StartTelegramGateway(token, allowed);
        }
        setBotRunning(true);
        showFeedback('Đã kích hoạt Telegram Gateway!', 'success');
        setTimeout(() => loadTelegramSessions(), 500);
      }
    } catch (err: any) {
      showFeedback(`Lỗi: ${err?.message || err}`, 'error');
    } finally {
      setIsToggling(false);
    }
  };

  if (!isOpen) return null;

  const activeSession = sessions.find((s) => s.id === activeSessionId);

  return (
    <div className="workspace-dialog-backdrop" onClick={(e) => { if (e.target === e.currentTarget) onClose(); }}>
      <div ref={dialogRef} className="telegram-workspace" role="dialog" aria-modal="true" aria-labelledby="telegram-dialog-title">
        <header className="workspace-dialog-header">
          <div>
            <span className="dialog-eyebrow">KÊNH LÀM VIỆC</span>
            <h2 id="telegram-dialog-title">Telegram</h2>
          </div>
          <div className="telegram-header-actions">
            <span className={`connection-status ${botRunning ? 'is-connected' : ''}`}><i />{botRunning ? 'Đã kết nối' : 'Ngoại tuyến'}</span>
            <ToggleSwitch size="sm" disabled={isToggling} checked={botRunning} onChange={handleToggleBot} label="Kết nối bot" />
            <button type="button" className="dialog-icon-button" onClick={onClose} aria-label="Đóng Telegram"><X size={16} /></button>
          </div>
        </header>
        <div className="telegram-workspace-body">
          <aside className="telegram-conversations">
            <div className="dialog-eyebrow">CUỘC TRÒ CHUYỆN <span>{sessions.length}</span></div>
            {sessions.map((session) => (
              <button
                type="button" key={session.id}
                className={`telegram-session ${session.id === activeSessionId ? 'is-selected' : ''}`}
                onClick={() => setActiveSessionId(session.id)}
                aria-current={session.id === activeSessionId ? 'true' : undefined}
              >
                <span className="telegram-initial">{session.userName.charAt(0).toUpperCase()}</span>
                <span><strong>{session.userName}</strong><small>{formatChatTime(session.updatedAt) || session.chatID}</small></span>
              </button>
            ))}
            {!sessions.length && <p className="dialog-muted">Hội thoại sẽ xuất hiện khi bot nhận tin nhắn.</p>}
            <div className="telegram-connection-details"><span className="dialog-eyebrow">TÀI KHOẢN BOT</span><span>{botUsername ? `@${botUsername}` : 'Chưa kết nối'}</span><small>Lịch sử được lưu trong workspace.</small></div>
          </aside>
          <div className="telegram-conversation">
            <div className="telegram-conversation-heading"><div><strong>{activeSession?.userName || 'Hội thoại Telegram'}</strong><span>{activeSession ? `Chat ID ${activeSession.chatID}` : 'Chọn một cuộc trò chuyện để bắt đầu'}</span></div><span className="dialog-muted">{messages.length} tin nhắn</span></div>
            {botLastError && <div className="dialog-notice is-error" role="alert">{botLastError}</div>}
            {feedback && <div className={`dialog-notice ${feedback.type === 'error' ? 'is-error' : ''}`} role="status">{feedback.text}</div>}
            <div className="telegram-transcript">
              {!messages.length && <div className="dialog-empty-state"><span className="dialog-eyebrow">TELEGRAM / WORKSPACE</span><h3>Mọi công việc, cùng một nơi.</h3><p>Nhắn cho {botUsername ? `@${botUsername}` : 'bot trên Telegram'} để bắt đầu. Theo dõi và tiếp tục công việc tại đây.</p></div>}
              {messages.map((msg) => <article className={`telegram-message ${msg.sender === 'user' ? 'from-user' : ''}`} key={msg.id}>
                <div className="telegram-message-meta"><strong>{msg.sender === 'user' ? activeSession?.userName || 'Người dùng' : msg.sender === 'system' ? 'Hệ thống' : 'Trợ lý'}</strong><time>{msg.timestamp}</time></div>
                <div className="telegram-message-content">{msg.sender === 'user' ? <span style={{ whiteSpace: 'pre-wrap' }}>{msg.content}</span> : <MarkdownMessage content={msg.content} sender="agent" onOpenFile={onOpenFile} />}
                  {msg.images?.map((src, index) => <img src={src} key={`${msg.id}-${index}`} alt="Tệp ảnh đính kèm" />)}
                  {!!msg.files?.length && (
                    <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8, marginTop: 8 }}>
                      {msg.files.map((filePath) => {
                        const base = filePath.split(/[\\/]/).pop() || filePath;
                        const ext = (base.split('.').pop() || 'FILE').toUpperCase();
                        return (
                          <button
                            type="button"
                            key={filePath}
                            onClick={() => {
                              if (onOpenFile) onOpenFile(filePath);
                              else void (window as any).go?.main?.App?.AssistantOpenArtifact?.(filePath);
                            }}
                            style={{
                              display: 'inline-flex',
                              alignItems: 'center',
                              gap: 8,
                              padding: '7px 11px',
                              borderRadius: 8,
                              background: 'rgba(255, 255, 255, 0.05)',
                              border: '1px solid rgba(255, 255, 255, 0.14)',
                              color: '#f4f4f5',
                              fontSize: 12,
                              fontWeight: 500,
                              cursor: 'pointer',
                            }}
                          >
                            <StandardFileIcon filename={base} size={16} />
                            <span>{base}</span>
                            <span style={{ fontSize: 10, padding: '1px 5px', borderRadius: 4, background: 'rgba(56, 189, 248, 0.14)', color: '#38bdf8', fontWeight: 600 }}>{ext}</span>
                            <ExternalLink size={12} style={{ opacity: 0.7 }} />
                          </button>
                        );
                      })}
                    </div>
                  )}
                  {!!msg.toolCalls?.length && (
                    <details className="telegram-tool-results">
                      <summary>{msg.toolCalls.length} thao tác đã thực hiện</summary>
                      {msg.toolCalls.map((call, index) => (
                        <div key={call.id || index}>
                          <div>
                            <code>{call.name}</code>
                            <span>{call.isError ? 'Thất bại' : 'Đã chạy'}{call.durationMs ? ` · ${call.durationMs} ms` : ''}</span>
                          </div>
                          <pre>{String(call.result || 'Không có nội dung trả về.').slice(0, 1200)}</pre>
                        </div>
                      ))}
                    </details>
                  )}
                </div>
              </article>)}
              {isBotThinking && <div className="telegram-working" role="status"><span className="connection-status is-connected"><i /></span>Đang xử lý yêu cầu…</div>}
              <div ref={messagesEndRef} />
            </div>
            <form className="telegram-composer" onSubmit={handleSendMessage}>
              <div className="telegram-composer-field">
                <input
                  aria-label="Yêu cầu cho Telegram" value={inputText}
                  onChange={(e) => setInputText(e.target.value)}
                  placeholder={activeSession ? `Tiếp tục công việc với ${activeSession.userName}…` : 'Chọn cuộc trò chuyện để gửi yêu cầu'}
                  disabled={isSending || !botRunning || !activeSession}
                />
                <button type="submit" disabled={!inputText.trim() || isSending || !botRunning || !activeSession}>
                  <Send size={14} /><span>{isSending ? 'Đang gửi' : 'Gửi'}</span>
                </button>
              </div>
              <div className="telegram-composer-hint"><span>Yêu cầu sẽ được thực thi qua bot trong cuộc trò chuyện đã chọn.</span><span>Enter để gửi</span></div>
            </form>
          </div>
        </div>
      </div>
    </div>
  );
};
