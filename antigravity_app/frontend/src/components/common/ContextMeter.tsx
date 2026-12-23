import React, { useEffect, useState } from 'react';
import './ContextMeter.css';

type Meter = {limit:number; used:number; before:number; reserved:number; threshold:number; total:number; phase:string; at:number; exact?:boolean; request?:string};
const key = (id:string) => 'ttg.context.1.'+id;
function read(id:string):Meter | null {
  try {const m=JSON.parse(sessionStorage.getItem(key(id)) || 'null'); return m?.limit>0?m:null;} catch {return null}
}
export function recordContextEvent(event:{sessionId?:string;type:string;payload?:any}) {
  const id=event.sessionId;
  if(!id || !['context_usage','model_usage'].includes(event.type))return;
  const p=event.payload, prior=read(id);
  let next:Meter;
  if(event.type==='context_usage' && p?.limit>0) {
    if(prior && p.at<prior.at)return;
    next={...p,total:Math.max(prior?.total||0,p.total||0)};
  } else if(event.type==='model_usage' && prior && p?.usageProvided && p.promptTokens>0){
    if(p.correlationId && prior.request===p.correlationId)return;
    next={...prior,used:p.promptTokens,exact:true,total:prior.total+(p.totalTokens||0),request:p.correlationId};
  }else return;
  try{sessionStorage.setItem(key(id),JSON.stringify(next))}catch{}
  window.dispatchEvent(new CustomEvent('ttg-context',{detail:{id,next}}));
}
export function ContextMeter({id}:{id:string}) {
  const [state,set]=useState<{id:string;m:Meter|null}>({id,m:read(id)});
  const [until,animate]=useState(0);
  const [expanded,expand]=useState(false);
  useEffect(()=>{
    set({id,m:read(id)});animate(0);expand(false);
    function update(e:Event){
      const {id:owner,next}=(e as CustomEvent).detail;
      if(id!==owner)return;
      if(next.phase==='compacting')animate(Date.now()+950);
      set({id,m:next});
    }
    window.addEventListener('ttg-context',update);
    return ()=>window.removeEventListener('ttg-context',update);
  },[id]);
  useEffect(()=>{if(until){const t=setTimeout(()=>animate(0),Math.max(0,until-Date.now()));return ()=>clearTimeout(t)}},[until]);
  const m=state.id===id?state.m:null;
  if(!m || !id)return null;
  const pct=Math.round(100*m.used/m.limit);
  const high=pct>=90||m.phase==='blocked';
  const fmt=(v:number)=>v.toLocaleString('vi-VN');
  const detail=(m.exact?'Đầu vào API':'Đầu vào ước tính')+' '+fmt(m.used)+' / '+fmt(m.limit)+' token · Dự phòng trả lời '+fmt(m.reserved)+' · Ngưỡng nén '+Math.round(m.threshold*100)+'%'+(m.before>m.used?' · Trước nén ≈'+Math.round(m.before*100/m.limit)+'%':'')+' · Tổng đã ghi nhận '+fmt(m.total);
  const status=until?'Compacting…':m.phase==='blocked'?'Hết chỗ · Cần rút ngắn yêu cầu':high?'Sắp đầy':m.phase==='handoff'?'Đã chuyển ngữ cảnh':m.phase==='compacted'?'Đã thu gọn':'Ngữ cảnh';
  return <div className={'ttg-ctx'+(high?' warn':'')+(until?' busy':'')}>
    <button type="button" onClick={()=>expand(v=>!v)} title={detail} aria-expanded={expanded}>
      <span role="status">{status}</span><span className="ttg-ctx-track"><i style={{width:Math.min(100,pct)+'%'}} /></span>
      <strong>{m.exact?'':'≈'}{pct}%</strong>
    </button>
    {expanded && <div>{detail}</div>}
  </div>
}
