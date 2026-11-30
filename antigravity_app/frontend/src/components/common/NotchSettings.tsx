// ============================================================================
// TỆP: frontend/src/components/common/NotchSettings.tsx
// MỤC ĐÍCH: Bảng cài đặt kích thước, độ mờ và vị trí hiển thị thanh Notch nổi trên màn hình.
// LIÊN KẾT: Lưu cấu hình notch vào SQLite thông qua WailsService.
// ============================================================================

import React, { useEffect, useState, useRef } from 'react';
import './NotchSettings.css';

type Settings = { enabled: boolean; style: 'pill'|'island'; width: number; scale: number; popups: boolean; motion: boolean; completionPopups: boolean };
const defaults: Settings = { enabled:true,style:'island',width:640,scale:100,popups:true,motion:true,completionPopups:true };
// [call] Tác dụng: Component/Hàm giao diện xử lý call | Liên kết: frontend/src/components/common/NotchSettings.tsx.
async function call(method:string,data:unknown={}) { const raw=await (window as any).go.main.App.AssistantCall(method,JSON.stringify(data));return raw?JSON.parse(raw):null; }
// [NotchSettings] Tác dụng: Component/Hàm giao diện xử lý thanh trợ lý nổi (Notch) bộ cài đặt | Liên kết: frontend/src/components/common/NotchSettings.tsx.
export default function NotchSettings() {
 const [value,setValue]=useState<Settings>(defaults),[saved,setSaved]=useState<Settings>(defaults),[error,setError]=useState(''),[busy,setBusy]=useState(false);
 const serial=useRef<Promise<unknown>>(Promise.resolve()),timer=useRef<ReturnType<typeof setTimeout>|null>(null);
 function enqueue(method:string,data:unknown={}){const next=serial.current.catch(()=>{}).then(()=>call(method,data));serial.current=next;return next}
 useEffect(()=>{let alive=true;call('notch').then(s=>{if(alive){setValue(s);setSaved(s)}}).catch(e=>setError(String(e)));return()=>{alive=false}},[]);
 const update=(part:Partial<Settings>)=>{setValue(v=>({...v,...part}));setError('')};
 useEffect(()=>{if(JSON.stringify(value)===JSON.stringify(saved))return;timer.current=setTimeout(()=>{void enqueue('notch_preview',value).catch(e=>setError(String(e)))},150);return()=>{if(timer.current)clearTimeout(timer.current)}},[value,saved]);
 useEffect(()=>()=>{if(timer.current)clearTimeout(timer.current);void enqueue('notch_preview_end').catch(()=>{})},[]);
 async function save(next=value){if(timer.current)clearTimeout(timer.current);setBusy(true);setError('');try{await enqueue('notch_save',next);setSaved(next);setValue(next);await enqueue('notch_preview_end')}catch(e){setError(String(e))}finally{setBusy(false)}}
 return <section className="notch-settings" aria-label="Thanh nổi Dynamic"><header><div><h3>Thanh nổi</h3><p>Thay đổi để xem trực tiếp trên màn hình, sau đó lưu. Nhấp đúp Trợ lý / Chat IDE để mở phiên trong IDE.</p></div><kbd>Ctrl + Space</kbd></header>
  <div className="notch-preview"><div className={`notch-preview-shape ${value.style}`} style={{width:value.style==='pill'?200:252,transform:`scale(${value.scale/100})`}}><i/><span>Đang thực hiện công việc</span></div></div>
  <div className="notch-style-options"><button aria-pressed={value.style==='pill'} onClick={()=>update({style:'pill'})}><span className="notch-mini pill"/>Viên thuốc<small>Cố định, gọn và kín đáo</small></button><button aria-pressed={value.style==='island'} onClick={()=>update({style:'island'})}><span className="notch-mini island"/>Dynamic<small>Dính mép trên, mở rộng theo tác vụ</small></button></div>
  <label className="notch-setting-row"><span>Hiện thường trực<small>Ẩn viên thuốc vẫn dùng được Ctrl + Space.</small></span><input type="checkbox" checked={value.enabled} onChange={e=>update({enabled:e.target.checked})}/></label>
  <label className="notch-setting-row"><span>Popup câu hỏi & cấp quyền<small>Tắt popup vẫn thấy trạng thái chờ trên viên thuốc. Không tự cấp quyền.</small></span><input type="checkbox" checked={value.popups} onChange={e=>update({popups:e.target.checked})}/></label>
  <label className="notch-setting-row"><span>Tự mở khi hoàn tất<small>Tắt để chỉ báo dấu xanh và Đã hoàn tất. Rê chuột vào thanh nổi để xem kết quả.</small></span><input type="checkbox" checked={value.completionPopups} onChange={e=>update({completionPopups:e.target.checked})}/></label>
  <label className="notch-setting-row"><span>Chuyển động nhẹ<small>Chỉ chạy hiệu ứng khi thay đổi kích thước.</small></span><input type="checkbox" checked={value.motion} onChange={e=>update({motion:e.target.checked})}/></label>
  <label className="notch-setting-range"><span>Chiều rộng khi mở <strong>{value.width} px</strong></span><input type="range" min="460" max="880" step="20" value={value.width} onChange={e=>update({width:Number(e.target.value)})}/></label>
  <label className="notch-setting-range"><span>Tỉ lệ <strong>{value.scale}%</strong></span><input type="range" min="80" max="130" step="5" value={value.scale} onChange={e=>update({scale:Number(e.target.value)})}/></label>
  <footer><button disabled={busy} onClick={()=>update(defaults)}>Mặc định</button><button disabled={busy} onClick={()=>{if(timer.current)clearTimeout(timer.current);setValue(saved);void enqueue('notch_preview_end').catch(e=>setError(String(e)))}}>Hủy thay đổi</button><button className="notch-save" disabled={busy||JSON.stringify(value)===JSON.stringify(saved)} onClick={()=>void save()}>{busy?'Đang lưu…':'Lưu thay đổi'}</button></footer>{error&&<p role="alert">{error}</p>}
 </section>
}
