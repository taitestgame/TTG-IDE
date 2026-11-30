// ============================================================================
// TỆP: frontend/src/components/common/ToolsSettings.tsx
// MỤC ĐÍCH: Bảng quản lý bật/tắt chi tiết từng công cụ hệ thống (fs, git, terminal, browser, search, evocore).
// LIÊN KẾT: Lưu danh sách công cụ bị vô hiệu hóa vào SQLite và cập nhật trực tiếp cho Capabilities Manager.
// ============================================================================

import { Wrench, Terminal, Plug, Globe, Folder, ListChecks, BookOpen } from 'lucide-react';
import React, { useEffect, useState } from 'react';
import { WailsService } from '../../services/wailsBridge';
import ToggleSwitch from './ToggleSwitch';
import './HarnessMonitor.css';

// [ToolsSettings] Tác dụng: Component/Hàm giao diện xử lý danh sách công cụ (Tools) bộ cài đặt | Liên kết: frontend/src/components/common/ToolsSettings.tsx.
export function ToolsSettings({onNavigate}: {onNavigate?:(tab:string)=>void}) {
  const [data, setData] = useState<Awaited<ReturnType<typeof WailsService.getIDETools>> | null>(null);
  const [error, setError] = useState('');
  const [query, setQuery] = useState('');
  const [category, setCategory] = useState('all');
  const [managePermissions,setManagePermissions] = useState(false);
  const [busy, setBusy] = useState('');
  const [transport, setTransport] = useState('text');
  const refresh = async () => { setData(await WailsService.getIDETools()); };
  useEffect(() => { let live = true; Promise.all([WailsService.getIDETools(), WailsService.getSetting('ertb_tool_transport')]).then(([result, mode]) => { if (live) { setData(result); setTransport(mode || 'text'); } }).catch((reason) => { if (live) setError(String(reason)); }); return () => { live = false; }; }, []);
  const toggle = async (name: string, enabled: boolean) => { if (!data) return; setBusy(name); try { await WailsService.setIDEToolEnabled(data.workspace, name, enabled); await refresh(); setError(''); } catch (reason) { setError(String(reason)); } finally { setBusy(''); } };
  const changeTransport = async (mode: string) => { setBusy('transport'); try { await WailsService.saveSetting('ertb_tool_transport', mode); setTransport(mode); setError(''); } catch (reason) { setError(String(reason)); } finally { setBusy(''); } };
  const tools = data?.tools || [];
  return <div className="harness-monitor settings-page"><header className="harness-heading"><div><span className="dialog-eyebrow">WORKSPACE / NĂNG LỰC</span><h3>Công cụ</h3><div className="harness-row-actions"><button type="button" onClick={()=>onNavigate?.("mcp")}>Thêm công cụ qua MCP</button><button type="button" onClick={()=>onNavigate?.("extensions")}>Cài gói kỹ năng / công cụ</button></div><p>{tools.filter((tool) => tool.enabled).length} đang bật trong {tools.length} công cụ đã đăng ký. Công cụ tích hợp được cài sẵn. Bổ sung công cụ mới qua máy chủ MCP hoặc gói mở rộng.</p></div></header><section className="tool-setting-row"><div><h4>Cách gửi lời gọi công cụ</h4><p>Native dành cho model hỗ trợ tool calling; ERTB vẫn kiểm tra quyền và thực thi. Áp dụng từ lượt mới.</p></div><select aria-label="Cách gửi lời gọi công cụ" value={transport} disabled={!!busy} onChange={event => void changeTransport(event.target.value)}><option value="text">ERTB văn bản</option><option value="native">Native → ERTB (thử nghiệm)</option></select></section>{error && <div className="dialog-notice is-error" role="alert">{error}</div>}<label style={{display:"flex",gap:8,alignItems:"center",fontSize:12}}><input type="checkbox" checked={managePermissions} onChange={event=>setManagePermissions(event.target.checked)}/>Chỉnh quyền công cụ nâng cao</label><div className="harness-extension-toolbar"><input aria-label="Tìm công cụ" placeholder="Tìm theo tên, chức năng…" value={query} onChange={(event) => setQuery(event.target.value)} /><select aria-label="Nhóm công cụ" value={category} onChange={(event) => setCategory(event.target.value)}><option value="all">Tất cả nhóm</option>{[...new Set(tools.map((tool) => tool.category))].sort().map((name) => <option key={name}>{name}</option>)}</select></div>{tools.filter((tool) => (category === 'all' || tool.category === category) && `${tool.name} ${tool.description}`.toLowerCase().includes(query.toLowerCase())).map((tool) => <section className="tool-setting-row" key={tool.name}><div><h4 style={{display:"flex",alignItems:"center",gap:9}}>{React.createElement(({mcp:Plug,terminal:Terminal,fs:Folder,web:Globe,browser:Globe,agent:ListChecks,skills:BookOpen} as Record<string, typeof Wrench>)[tool.category] || Wrench,{size:17})}{tool.name}<span>{tool.category}</span></h4><details><summary style={{cursor:"pointer",fontSize:12,opacity:.7}}>Mô tả và cách sử dụng</summary><p>{tool.description}</p></details></div><div>{!managePermissions && !tool.name.startsWith("mcp__") ? <small>{tool.enabled ? "Tích hợp sẵn" : "Đã tắt"}</small> : tool.required ? <small>Điều phối bắt buộc</small> : <ToggleSwitch checked={tool.enabled} onChange={() => void toggle(tool.name, !tool.enabled)} disabled={!!busy} label={tool.enabled ? "Đang bật" : "Đã tắt"} ariaLabel={`Bật ${tool.name}`} />}</div></section>)}<footer className="harness-footer">Thiết lập được lưu theo workspace. Tắt công cụ chặn cả lời gọi trực tiếp, alias và lời gọi lồng nhau.</footer></div>;
}
