// ============================================================================
// TỆP: frontend/src/components/agent/ReferencedImages.tsx
// MỤC ĐÍCH: Thanh xem trước danh sách hình ảnh đính kèm theo lượt yêu cầu của người dùng trước khi gửi cho model Vision.
// LIÊN KẾT: Nằm trong ô soạn thảo tin nhắn của AgentChatPanel và VibeMode.
// ============================================================================

import React, { useEffect, useRef, useState } from 'react';
import { useModalFocus } from '../common/useModalFocus';
import { WailsService } from '../../services/wailsBridge';

// Referenced workspace images use the same validated native reader as dropped images.
// [ReferencedImages] Tác dụng: Component/Hàm giao diện xử lý referenced danh sách hình ảnh | Liên kết: frontend/src/components/agent/ReferencedImages.tsx.
export function ReferencedImages({files}: {files:string[]}) {
  const key = JSON.stringify(files.filter(file=>/\.(png|jpe?g|gif|webp|bmp)$/i.test(file)));
  const [images,setImages] = useState<{path:string;url:string;error:string}[]>([]);
  const container=useRef<HTMLDivElement>(null);
  const [preview,setPreview] = useState('');
  const previewRef=useModalFocus(Boolean(preview),()=>setPreview(''));
  useEffect(()=>{
    let active=true;
    setImages([]);
    const load=()=>void Promise.all((JSON.parse(key) as string[]).map(async path=>{
      try { const url=await WailsService.readImageDataURL(path); return {path,url,error:url?'':'Không đọc được ảnh tham chiếu'}; }
      catch { return {path,url:'',error:'Không đọc được ảnh tham chiếu'}; }
    })).then(result=>{if(active)setImages(result);});
    let observer:IntersectionObserver|undefined;
    if (container.current && typeof IntersectionObserver !== 'undefined') { observer=new IntersectionObserver(entries=>{if(entries.some(entry=>entry.isIntersecting)){observer?.disconnect();load();}},{rootMargin:'200px'});observer.observe(container.current); } else {load();}
    return ()=>{active=false;observer?.disconnect();};
  },[key]);
  if (key==='[]') return null;
  return <><div ref={container} style={{display:'flex',flexWrap:'wrap',gap:8,margin:'6px 0'}}>{!images.length && <small>Ảnh tham chiếu · đang tải xem trước…</small>}{images.map(image=><figure key={image.path} style={{margin:0,maxWidth:220}}>{image.url ? <button type="button" onClick={()=>setPreview(image.url)} title="Xem ảnh" style={{padding:0,background:'transparent',border:'1px solid var(--ag-border)',borderRadius:7,overflow:'hidden',cursor:'zoom-in'}}><img src={image.url} alt={image.path.split(/[/\\]/).pop()} style={{display:'block',maxHeight:150,maxWidth:'100%',objectFit:'contain'}}/></button>:<small>{image.error}</small>}<figcaption style={{fontSize:11,opacity:.7,overflowWrap:'anywhere'}}>{image.path.split(/[/\\]/).pop()}</figcaption></figure>)}</div>{preview && <div ref={previewRef} role="dialog" aria-label="Xem ảnh tham chiếu" aria-modal="true" onClick={()=>setPreview('')} style={{position:'fixed',inset:0,zIndex:10000,background:'rgba(0,0,0,.85)',display:'flex',alignItems:'center',justifyContent:'center'}}><button type="button" autoFocus onClick={()=>setPreview('')} onKeyDown={event=>{if(event.key==='Escape')setPreview('');}} style={{position:'absolute',right:24,top:20,padding:10}}>Đóng ảnh</button><img src={preview} alt="Ảnh tham chiếu phóng to" style={{maxWidth:'90vw',maxHeight:'85vh',objectFit:'contain'}}/></div>}</>;
}
