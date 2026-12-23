import {useEffect, useMemo, useRef, useState} from 'react';
import {createPortal} from 'react-dom';
import {Boxes, BrainCircuit, Cable, CircleDot, Command, Cpu, Layers, Network, Plug, RefreshCw, Search, X, ArrowUpRight} from 'lucide-react';
import type {ActivityPanelProps} from './ActivityPanel';
import {extractTimelineEntries, type TimelineActivityEntry} from './ConversationTimeline';
import {advanceWires, travelMs, toolLane, type WireSignal, type Pulse} from './harnessFlow';
import './HarnessMap.css';

const lanes = [
 ['models','Mô hình',BrainCircuit,'#b4a1ff'],
 ['plugins','Plugin',Layers,'#7ea9ff'],
 ['tools','Công cụ',Command,'#57dcd6'],
 ['skills','Kỹ năng',Boxes,'#ffbd7e'],
 ['mcp','Máy chủ MCP',Cable,'#57dcd6'],
 ['extensions','Tiện ích',Plug,'#e9a2d1'],
 ['catalog','Kho kết nối',Network,'#a3b5cc'],
 ['calls','Lượt gọi',CircleDot,'#93dfae'],
] as const;
type Key = typeof lanes[number][0];
type Row = {kind:Key; name:string; group:string; state:string; detail:string; entry?:TimelineActivityEntry};
type Props = Pick<ActivityPanelProps,'flow'|'sessionId'|'messages'|'liveToolCalls'|'loading'|'liveStatus'|'onInspectEntry'>;
const status = {done:'Đã trả về',error:'Lỗi',reconciliation:'Cần đối soát',running:'Đang gọi'};

export function HarnessMap(props:Props) {
 const [open,setOpen]=useState(false);
 return <>
   <button type="button" className="hm-launch" onClick={()=>setOpen(true)}>
     <Network size={17}/> Sơ đồ Harness <ArrowUpRight size={16}/>
   </button>
   {open && createPortal(<MapDialog {...props} close={()=>setOpen(false)}/>,document.body)}
 </>;
}

function MapDialog({flow,sessionId,messages,liveToolCalls,loading,liveStatus,onInspectEntry,close}:Props & {close:()=>void}){
 const dialog=useRef<HTMLDialogElement>(null);
 const [rows,setRows]=useState<Row[]>([]);
 const [selected,select]=useState<Key>('calls');
 const [query,search]=useState('');
 const [revision,refresh]=useState(0);
 const [notice,setNotice]=useState('');
 const entries=useMemo(()=>extractTimelineEntries(sessionId,messages,liveToolCalls),[sessionId,messages,liveToolCalls]);
 useEffect(()=>{
   const el=dialog.current!;
   el.showModal();
   return ()=>el.close();
 },[]);
 const lastChange=[...entries].reverse().find(e=>e.status!=='running' && /forge|mcp_server|extension/.test(e.toolCall?.name||''))?.id;
 useEffect(()=>{
   let active=true;
   setNotice('Đang cập nhật…');
   (async()=>{
     try {
       const data=await (window as any).go.main.App.GetHarnessInventory();
       if(active){setRows(data);setNotice('')}
     } catch {if(active)setNotice('Không tải được danh mục. Thử làm mới.')}
   })();
   return ()=>{active=false};
 },[revision,lastChange]);
 const groups=useMemo(()=>new Map(rows.filter(r=>r.kind==='tools').map(r=>[r.name,r.group])),[rows]);
 const calls:Row[]=entries.map((entry):Row=>({
   kind:'calls',name:entry.toolCall?.name||entry.title, group:'Lượt '+entry.turnIndex,
   state:status[entry.status],detail:[entry.title,entry.durationMs!=null?entry.durationMs+' ms':'',entry.toolCall?.receipt?.outcome].filter(Boolean).join(' · '),entry
 })).reverse();
 const plugins=useMemo(()=>{
   const members=new Map<string,Set<string>>();
   for(const row of rows) if(row.kind==='tools'){
     if(!members.has(row.group))members.set(row.group,new Set());
     members.get(row.group)!.add(row.name);
   }
   for(const name of flow?.plugins||[])if(!members.has(name))members.set(name,new Set());
   return Array.from(members,([name,tools]):Row=>({name,kind:'plugins',group:tools.size+' công cụ',
     state:loading && flow?.plugins.includes(name)?'Đã kích hoạt':'Trong danh mục',detail:[...tools].sort().join(' · ')}));
 },[rows,flow?.plugins,loading]);
 const all=[...rows,...plugins,...calls];
 const running=new Map<Key,string>();
 const signals=new Map<string,WireSignal<Key>>();
 const seen=useRef<Map<string,number>>();
 const serial=useRef(0);
 const [pulses,setPulses]=useState<(Pulse<Key>&{serial:number})[]>([]);
 const add=(id:string,lane:Key,label:string,active:boolean,failed:boolean,live=false)=>{
   if(active && loading) running.set(lane,label);
   signals.set(lane+':'+id,{lane,failed,active,live});
 };
 for(const entry of entries){
   const live=entry.messageId==='live';
   if(!live && !seen.current?.has('calls:'+entry.id))continue;
   const tc=entry.toolCall;
   if(!tc)continue;
   const group=groups.get(tc.name)||'';
   const lane=toolLane(tc.name,group,tc.arguments?.server_name);
   const active=entry.status==='running';
   const failed=entry.status==='error'||entry.status==='reconciliation';
   add(entry.id,lane,tc.name,active,failed,live);
   if(group)add(entry.id,'plugins',group,active,failed,live);
   add(entry.id,'calls',tc.name,active,failed,live);
 }
 if(flow?.model)add('model','models',flow.model,!!flow.waiting,!!flow.failure);
 useEffect(()=>{
   const {next,pulses:batch}=advanceWires(seen.current,signals,performance.now());
   seen.current=next;
   if(!batch.length)return;
   const items=batch.map(item=>({...item,serial:++serial.current}));
   setPulses(prev=>[...prev,...items].slice(-48));
 });
 useEffect(()=>{
   if(!pulses.length)return;
   const timer=setTimeout(()=>setPulses([]),2*travelMs+180);
   return ()=>clearTimeout(timer);
 },[pulses]);
 const meter=useRef<HTMLSpanElement>(null);
 const motion=useRef({out:0,back:0,frames:[] as number[]});
 const sampling=pulses.some(p=>p.lane==='tools'||p.lane==='mcp'||p.lane==='skills');
 useEffect(()=>{
   if(!sampling)return;
   let frame=0,last=0;
   const sample=(now:number)=>{
     if(last && !document.hidden){
       const times=motion.current.frames;
       times.push(now-last);
       if(times.length>600)times.shift();
     }
     last=now;
     frame=requestAnimationFrame(sample);
   };
   frame=requestAnimationFrame(sample);
   return ()=>cancelAnimationFrame(frame);
 },[sampling]);
 function completed(p:Pulse<Key>){
   if(!meter.current || !['tools','skills','mcp'].includes(p.lane))return;
   const stats=motion.current;
   if(p.back)stats.back++;else stats.out++;
   const frames=stats.frames.slice().sort((a,b)=>a-b);
   const p95=frames[Math.floor(frames.length*.95)];
   meter.current.textContent='Hiệu ứng ↑ '+stats.out+' ↓ '+stats.back+(p95?' · p95 '+p95.toFixed(1)+' ms':'');
 }
 const needle=query.trim().toLowerCase();
 const list=all.filter(r=>(needle?[r.name,r.group,r.detail,r.state].join(' ').toLowerCase().includes(needle):r.kind===selected));
 const title=lanes.find(l=>l[0]===selected)![1];
 return <dialog ref={dialog} className="hm-dialog" aria-label="Sơ đồ Harness" onCancel={close} onClick={e=>{if(e.target===dialog.current)close()}}>
  <div className="hm-shell">
   <header><Network/><strong>Sơ đồ Harness</strong><span className={loading?'hm-on':''}>{loading?'Đang hoạt động':'Đang nghỉ'}</span>
    <button type="button" aria-label="Làm mới danh mục" onClick={()=>refresh(v=>v+1)}><RefreshCw size={16}/></button>
    <button type="button" aria-label="Đóng sơ đồ" onClick={close}><X size={19}/></button>
   </header>
   <div className="hm-body">
    <div className="hm-stage">
     <div className="hm-meta"><b>{flow?.model || 'Phiên hiện tại'}</b>{flow?.attempt && <span> · Lần gọi {flow.attempt}</span>}
      <div>{flow?.route}</div><div>{notice || (loading? liveStatus : 'Chọn một nhánh để xem chi tiết')}</div>
     </div>
     <div className="hm-canvas">
      <svg viewBox="0 0 700 420" preserveAspectRatio="none" aria-hidden="true">
       {lanes.map(([key,,,color],i)=>{
         const y=54+i%4*104;
         const d=i<4?'M350 210 C253 210 298 '+y+' 196 '+y:'M350 210 C447 210 402 '+y+' 504 '+y;
         return <g key={key} fill="none" stroke={color} strokeWidth="1.6">
          <path d={d} opacity={selected===key ? .76 : .26}/>
         </g>
       })}
      </svg>
      {lanes.map(([key],i)=>{
        const style={'--sx':i<4?-1:1,'--sy':(i%4-1.5)*104/4.2} as React.CSSProperties;
        return <span aria-hidden="true" key={key} style={style}>
          {running.has(key) && <i className="hm-dot" style={{animationDelay:travelMs+'ms',animationDuration:'1.25s',animationIterationCount:'infinite'}}/>}
          {pulses.filter(p=>p.lane===key).map(p=><i key={p.serial} className="hm-dot" onAnimationEnd={()=>completed(p)}
            style={{color:p.back?(p.failed?'#ff837f':'#70ffba'):'#83baff',animationDirection:p.back?'reverse':'normal',
               animationDelay:p.delay+'ms',animationDuration:travelMs+'ms'}}/>)}
        </span>
      })}
      <button className={'hm-core'+(loading?' busy':'')} onClick={()=>{select('calls');search('')}}><Cpu/><b>Harness</b><small>Native</small></button>
      {lanes.map(([key,label,Icon,color],i)=><button type="button" key={key} aria-pressed={!query&&selected===key}
       className={'hm-node'+(running.has(key)?' active':'')}
       style={{left:i<4?'1%':'71%',top:(54+i%4*104)/4.2+'%','--tone':color} as React.CSSProperties}
       onClick={()=>{select(key);search('')}}>
       <Icon size={19}/><span><b>{label}</b><small>{running.get(key)||all.filter(r=>r.kind===key).length+' mục'}</small></span>
      </button>)}
     </div>
     <span ref={meter} className="hm-meter" title="Số hiệu ứng công cụ đã chạy xong và thời gian khung hình p95 trong khi chạy" /><div className="hm-legend"><span>Gọi đi</span><span>Trả về</span><span>Lỗi / đối soát</span></div>
    </div>
    <aside>
     <label><Search size={16}/><input value={query} onChange={e=>search(e.target.value)} placeholder="Tìm trên mọi nhánh…" aria-label="Tìm trên mọi nhánh"/></label>
     <h3>{needle?'Kết quả':title} · {list.length}</h3>
     <div className="hm-list" key={selected}>
      {!list.length && <p>{selected==='calls'&&!needle?'Chưa có lượt gọi trong phiên này.':'Không có mục phù hợp.'}</p>}
      {list.map((r,i)=><details key={r.entry?.id||r.kind+r.name+i}>
        <summary><b>{r.name}</b><small>{needle?lanes.find(l=>l[0]===r.kind)?.[1]+' · ':''}{r.group} · {r.state}</small></summary>
        <p>{r.detail}</p>
        {r.entry && onInspectEntry && <button onClick={()=>{close();onInspectEntry(r.entry!)}}>Xem lượt gọi ↗</button>}
      </details>)}
     </div>
    </aside>
   </div>
  </div>
 </dialog>
}
