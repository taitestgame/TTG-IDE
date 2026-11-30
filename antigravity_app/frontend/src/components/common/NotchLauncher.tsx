// ============================================================================
// TỆP: frontend/src/components/common/NotchLauncher.tsx
// MỤC ĐÍCH: Nút bấm và hiệu ứng kích hoạt thanh điều khiển nổi (Notch Bar) từ giao diện IDE.
// LIÊN KẾT: Gửi sự kiện notch_open tới Go backend để hiện thanh Notch trên desktop.
// ============================================================================

import React, { useEffect, useState } from 'react';
import { PanelTop, LoaderCircle } from 'lucide-react';
import './NotchLauncher.css';
// [NotchLauncher] Tác dụng: Component/Hàm giao diện xử lý thanh trợ lý nổi (Notch) launcher | Liên kết: frontend/src/components/common/NotchLauncher.tsx.
export default function NotchLauncher({target='code',sessionId=''}:{target?:string;sessionId?:string}){
 const [running,setRunning]=useState(false),[error,setError]=useState('');
 useEffect(()=>{let active=true;const ids=new Set<string>(),touched=new Set<string>();const app=(window as any).go?.main?.App;app?.AssistantCall('notch_activity','{}').then((raw:string)=>{const state=JSON.parse(raw);for(const id of state.sessions||[]){if(!touched.has(id))ids.add(id)};if(active)setRunning(ids.size>0)}).catch(()=>{});const off=(window as any).runtime?.EventsOn?.('agent:event',(e:any)=>{if(e.type==='run_started'){touched.add(e.sessionId);ids.add(e.sessionId)}if(e.type==='run_finished'){touched.add(e.sessionId);ids.delete(e.sessionId)}if(active)setRunning(ids.size>0)});return()=>{active=false;off?.()}},[]);
 async function open(){setError('');try{await (window as any).go.main.App.AssistantCall('notch_open',JSON.stringify({id:sessionId,action:target}))}catch(e){setError(String(e))}}
 return <button type="button" className={`notch-launcher ${running?'is-running':''}`} aria-label={running?'Đang chạy · mở Dynamic':'Mở Dynamic'} title={error||'Dynamic · Ctrl+Space'} onClick={()=>void open()}>{running?<LoaderCircle size={17}/>:<PanelTop size={17}/>}</button>
}
