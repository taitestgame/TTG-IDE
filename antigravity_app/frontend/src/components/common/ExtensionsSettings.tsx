// ============================================================================
// TỆP: frontend/src/components/common/ExtensionsSettings.tsx
// MỤC ĐÍCH: Bảng quản lý gói mở rộng (Extensions / Plugin) trong Cài đặt: cài đặt từ kho, bật/tắt và cấu hình.
// LIÊN KẾT: Giao tiếp với internal/extensions trong Go backend để quản lý các gói skill/mcp ngoài.
// ============================================================================

import { Package, Plus, Power, Download, Trash2 } from 'lucide-react';
import React, { useEffect, useState } from 'react';
import type { IDEExtensions } from '../../types';
import { WailsService } from '../../services/wailsBridge';
import './HarnessMonitor.css';

// [ExtensionsSettings] Tác dụng: Component/Hàm giao diện xử lý extensions bộ cài đặt | Liên kết: frontend/src/components/common/ExtensionsSettings.tsx.
export function ExtensionsSettings() {
  const [data, setData] = useState<IDEExtensions | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [query, setQuery] = useState('');
  const [packageName, setPackageName] = useState('');
  const [repo, setRepo] = useState('');
  const [sha, setSha] = useState('');
  const [adding, setAdding] = useState(false);
  const refresh = async () => { const result = await WailsService.getIDEExtensions(); setData(result); setError(''); };
  useEffect(() => { let active = true; WailsService.getIDEExtensions().then((result) => { if (active) setData(result); }).catch((reason) => { if (active) setError(String(reason)); }); return () => { active = false; }; }, []);
  const run = async (operation: () => Promise<void>) => {
    setBusy(true);
    try { await operation(); await refresh(); setAdding(false); setPackageName('');setRepo('');setSha(''); }
    catch (reason: any) { setError(String(reason?.message || reason)); }
    finally { setBusy(false); }
  };
  const names = new Set([...(data?.catalog || []).map((entry) => entry.name), ...(data?.installed || []).map((entry) => entry.manifest.name)]);
  return <div className="harness-monitor settings-page">
    <header className="harness-heading"><div><span className="dialog-eyebrow">WORKSPACE / MỞ RỘNG</span><h3><Package size={21}/> Gói mở rộng</h3><p>Cài và quản lý MCP, skill ngay trong IDE. Gói được khóa bằng commit cụ thể.</p></div><button type="button" disabled={busy} onClick={() => void run(async () => {})}>Làm mới</button></header>
    {error && <div className="dialog-notice is-error" role="alert">{error}</div>}
    {data && <>
      <div className="harness-extension-toolbar"><input aria-label="Tìm gói mở rộng" placeholder="Tìm theo tên hoặc mô tả…" value={query} onChange={(event) => setQuery(event.target.value)} /><button type="button" disabled={busy} onClick={() => setAdding(!adding)}><Plus size={14}/> Thêm nguồn gói</button></div>
      <section className="harness-section"><h4><Package size={17}/> Gói mở rộng dùng để làm gì?</h4><p>Một gói có thể bổ sung kỹ năng hướng dẫn agent và máy chủ MCP chứa công cụ mới. Thêm nguồn → Cài & bật → sử dụng trong chat. Tắt gói ngừng đăng ký năng lực của gói; gỡ sẽ xóa bản cài của gói.</p><p>Nếu chỉ muốn nối Notion, Figma hoặc một URL MCP, dùng mục Máy chủ MCP. Công cụ tích hợp có sẵn được quản lý trong mục Công cụ.</p></section>
      {adding && <form className="harness-memory-editor" onSubmit={(event) => { event.preventDefault(); void run(() => WailsService.addIDEExtensionManifest(data.workspace, JSON.stringify({name:packageName.trim(),repo:repo.trim(),sha:sha.trim()}))); }}><h4>Thêm nguồn gói</h4><label>Tên gói<input required value={packageName} onChange={event=>setPackageName(event.target.value)} placeholder="my-skills"/></label><label>Repository Git<input required value={repo} onChange={event=>setRepo(event.target.value)} placeholder="https://github.com/chu-so-huu/kho"/></label><label>Commit cố định<input required pattern="[a-fA-F0-9]{40}" value={sha} onChange={event=>setSha(event.target.value)} placeholder="40 ký tự SHA của phiên bản muốn cài"/></label><p>Repository cần chứa mcp.json hoặc skills/*/SKILL.md. Lưu nguồn chưa tải mã hoặc khởi chạy máy chủ.</p><div><button type="submit" disabled={busy}>Lưu nguồn gói</button><button type="button" disabled={busy} onClick={() => setAdding(false)}>Hủy</button></div></form>}

      {[...names].filter((name) => {
        const entry = data.catalog.find((item) => item.name === name) || data.installed.find((item) => item.manifest.name === name)?.manifest;
        return `${name} ${entry?.description || ''}`.toLowerCase().includes(query.toLowerCase());
      }).map((name) => {
        const installed = data.installed.find((item) => item.manifest.name === name);
        const entry = data.catalog.find((item) => item.name === name) || installed!.manifest;
        return <section className="harness-extension" key={name}><div className="harness-section-title"><div><h4>{entry.title || name}</h4><small>{name} · {installed ? installed.enabled ? 'Đang bật' : 'Đã tắt' : 'Chưa cài'}</small></div><div className="harness-row-actions">{installed ? <><button type="button" disabled={busy} onClick={() => void run(() => WailsService.manageIDEExtension(data.workspace, installed.enabled ? 'disable' : 'enable', name))}>{installed.enabled ? 'Tắt gói' : 'Bật gói'}</button><button type="button" disabled={busy} onClick={() => void run(() => WailsService.manageIDEExtension(data.workspace, 'uninstall', name))}>Gỡ gói</button></> : <button type="button" disabled={busy} onClick={() => void run(() => WailsService.manageIDEExtension(data.workspace, 'install', name))}>Cài & bật</button>}</div></div><p>{entry.description || 'Gói MCP / skill cho workspace.'}</p><code>{entry.repo}</code><small>Commit: {entry.sha}</small>{installed && <p>{installed.servers?.length || 0} MCP · {installed.skills?.length || 0} skill</p>}{installed?.warnings?.map((warning) => <p className="harness-error" key={warning}>{warning}</p>)}</section>;
      })}
      {!names.size && <section className="harness-section"><h4>Chưa có nguồn gói</h4><p>Thêm manifest của gói anh muốn dùng. IDE giữ catalog trong .ttgide/extensions/catalog.json của workspace; danh sách không phải chợ plugin trực tuyến.</p></section>}
      <section className="harness-section"><h4>Phạm vi hỗ trợ</h4><p>Bật gói đăng ký MCP và skill vào runtime hiện tại. MCP có thể chạy lệnh kết nối do gói khai báo; kiểm tra nguồn và commit trước khi cài. Các adapter Python nội bộ của Hermes không phải gói MCP và chưa chạy trực tiếp trong Go.</p></section>
      {busy && <p role="status">Đang áp dụng… Cài gói có thể cần tải repository.</p>}
      <footer className="harness-footer">{data.workspace}</footer>
    </>}
  </div>;
}
