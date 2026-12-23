// ============================================================================
// TỆP: frontend/src/components/assistant/NotchChat.tsx
// MỤC ĐÍCH: Khung chat nổi siêu nhỏ (Dynamic Island / Notch bar) ghim trên đỉnh màn hình để gọi trợ lý bằng phím tắt toàn cục.
// LIÊN KẾT: Liên kết với internal/assistant/notch và internal/assistant/quickbar trong Go runtime.
// ============================================================================

import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { ArrowUp, LoaderCircle } from 'lucide-react';
import { MarkdownMessage } from '../agent/MarkdownMessage';
import './NotchChat.css';
import { latestNotchTurn, sameAssistantResult } from './notchConversation';
import { createNotchRpc, canSubmitNotch, isNotchControl, clearRecoveredHistoryError } from './notchRpc';

type Pending={id:string;session:string;kind:string;text:string;options:string[];tool:string;args:string};
type State={target:string;session:string;running:boolean;count:number;text:string;title:string;revision:number;pending?:Pending;completion?:{session:string;success:boolean;text:string}};
type Message={id:string;sender:string;content:string;toolCallsJson?:string;toolCallsJSON?:string};
type SessionRow={id:string;title:string};
const commands=[{name:'/new',description:'Cuộc trò chuyện mới'},{name:'/sessions',description:'Chọn cuộc trò chuyện gần đây'},{name:'/stop',description:'Dừng tác vụ đang chạy'}];
const initial:State={target:'assistant',session:'',running:false,count:0,text:'',title:'TTG IDE',revision:0};
const bridge=createNotchRpc(message=>(window as any).chrome.webview.postMessage(message));
const rpc=bridge.call;
// [imagePaths] Tác dụng: Component/Hàm giao diện xử lý hình ảnh paths | Liên kết: frontend/src/components/assistant/NotchChat.tsx.
function imagePaths(m:Message):string[]{try{const meta=JSON.parse(m.toolCallsJson||m.toolCallsJSON||'{}');return (meta.files||meta.Artifacts||[]).filter((p:unknown)=>typeof p==='string'&&/\.(png|jpe?g|webp|gif)$/i.test(p))}catch{return []}}
// [docPaths] Tác dụng: Component/Hàm giao diện xử lý doc paths | Liên kết: frontend/src/components/assistant/NotchChat.tsx.
function docPaths(m:Message):string[]{try{const meta=JSON.parse(m.toolCallsJson||m.toolCallsJSON||'{}');return (meta.files||meta.Artifacts||[]).filter((p:unknown)=>typeof p==='string'&&!/\.(png|jpe?g|webp|gif)$/i.test(p))}catch{return []}}
// [basename] Tác dụng: Component/Hàm giao diện xử lý basename | Liên kết: frontend/src/components/assistant/NotchChat.tsx.
const basename=(p:string)=>p.split(/[\\/]/).pop()||p;
// [Thumbnail] Tác dụng: Component/Hàm giao diện xử lý thumbnail | Liên kết: frontend/src/components/assistant/NotchChat.tsx.
function Thumbnail({path,remove}:{path:string;remove?:()=>void}){const [src,setSrc]=useState('');useEffect(()=>{let active=true;rpc('image',{id:path}).then(v=>{if(active)setSrc(v)}).catch(()=>{});return()=>{active=false}},[path]);return <span className="notch-image">{src?<a href={src} onClick={e=>{e.preventDefault();void rpc('open_file',{id:path}).catch(()=>{})}} title={basename(path)}><img src={src} alt="Ảnh trong hội thoại"/></a>:<span>Ảnh</span>} {remove&&<button onClick={remove} aria-label="Bỏ ảnh">Bỏ</button>}</span>}

// [NotchChat] Tác dụng: Component/Hàm giao diện xử lý thanh trợ lý nổi (Notch) chat | Liên kết: frontend/src/components/assistant/NotchChat.tsx.
export default function NotchChat(){
 const [state,setState]=useState<State>(initial),[expanded,setExpanded]=useState(true),[revealing,setRevealing]=useState(true),[preview,setPreview]=useState(false),[history,setHistory]=useState<{session:string;revision:number;rows:Message[]}>({session:'',revision:0,rows:[]}),[error,setError]=useState(''),[busy,setBusy]=useState(false),[initialized,setInitialized]=useState(false),[layout,setLayout]=useState(0);
 const [drafts,setDrafts]=useState<Record<string,string>>({}),[images,setImages]=useState<Record<string,string[]>>({}),[sessions,setSessions]=useState<SessionRow[]>([]),[sessionsOpen,setSessionsOpen]=useState(false),[menuIndex,setMenuIndex]=useState(0);
 const input=useRef<HTMLTextAreaElement>(null),conversation=useRef<HTMLDivElement>(null),root=useRef<HTMLDivElement>(null),current=useRef(state),selection=useRef(0),lastLayout=useRef(''),sessionByTarget=useRef<Record<string,string>>({}),userScrolledUp=useRef(false);
 current.current=state;
 sessionByTarget.current[state.target]=state.session;
 useEffect(()=>{const lockScroll=()=>{if(document.documentElement.scrollTop)document.documentElement.scrollTop=0;if(document.body.scrollTop)document.body.scrollTop=0;if(root.current?.scrollTop)root.current.scrollTop=0};window.addEventListener('scroll',lockScroll,true);return()=>window.removeEventListener('scroll',lockScroll,true)},[]);
 useEffect(()=>{(window as any).__ttgReceive=(event:any)=>{if(event.type==='rpc'){bridge.receive(event)}else if(event.type==='state'){lastLayout.current='';setState(event.state);setExpanded(event.expanded);setRevealing(!event.expanded||!!event.revealing);setPreview(event.preview);setLayout(event.layout||0)}};rpc('ready').then((next:State)=>{sessionByTarget.current[next.target]=next.session;setState(s=>s.session===next.session&&s.revision>next.revision?s:next);setInitialized(true)}).catch(e=>{setError(String(e));setInitialized(true)});return()=>{delete (window as any).__ttgReceive}},[]);
 const historyRevision = state.running ? 0 : state.revision;
 useEffect(() => {
  const id = state.session;
  const revision = historyRevision;
  let active = true;
  let retry: ReturnType<typeof setTimeout> | undefined;
  if (!id) {
   setHistory({session:'',revision,rows:[]});
   return;
  }
  const load = async (attempt: number) => {
   try {
    const rows = await rpc('history', {id});
    if (active && current.current.session === id) {
     setHistory({session:id,revision,rows:rows || []});
     setError(clearRecoveredHistoryError);
    }
   } catch {
    if (!active) return;
    if (attempt === 0) {
     retry = setTimeout(() => void load(1), 400);
    }
   }
  };
  // Streaming progress already arrives in state events.
  if (!state.running || history.session !== id) void load(0);
  return () => {
   active = false;
   clearTimeout(retry);
  };
 },[state.session,historyRevision]);
 useLayoutEffect(()=>{const el=conversation.current;if(!el)return;const bottom=()=>{if(!userScrolledUp.current)el.scrollTop=el.scrollHeight};const observer=new ResizeObserver(bottom);observer.observe(el);bottom();return()=>observer.disconnect()},[history,state.text,state.pending]);
 const messages=history.session===state.session?latestNotchTurn(history.rows):[];
 const key=state.target,text=drafts[key]||'',files=images[key]||[];
 const slashOpen=!sessionsOpen&&text.startsWith('/')&&!text.includes(' '),visibleCommands=slashOpen?commands.filter(c=>c.name.startsWith(text.toLowerCase())):[];
 const last=messages[messages.length-1];const showResult=!state.running&&state.text&&!(last&&last.sender!=='user'&&(state.text.startsWith(last.content)||sameAssistantResult(state.text,last.content)))&&state.session;
 useLayoutEffect(()=>{
  const el=root.current;if(!el)return;
  const measure=()=>{
   if(!initialized)return;
   const field=input.current;if(field){field.style.height='auto';field.style.height=`${Math.min(96,field.scrollHeight)}px`}
   const blocks=el.querySelectorAll<HTMLElement>(':scope > header, .notch-messages, :scope > .notch-preview-note, :scope > .notch-inline-error, :scope > .notch-command-menu, :scope > .notch-composer');
   let height=23+(conversation.current?4:0);blocks.forEach(block=>{const style=getComputedStyle(block);height+=Math.min(block.classList.contains('notch-messages')?390:Infinity,block.getBoundingClientRect().height)+parseFloat(style.marginTop)+parseFloat(style.marginBottom)});
   height=Math.min(570,Math.max(170,Math.ceil(height)));const stamp=`${layout}:${state.session}:${state.revision}:${height}`;if(stamp!==lastLayout.current){lastLayout.current=stamp;void rpc('resize',{height,layout,session:state.session,revision:state.revision}).catch(()=>{})}
  };
  const observer=new ResizeObserver(measure);observer.observe(el);el.querySelectorAll('.notch-messages,.notch-composer').forEach(block=>observer.observe(block));measure();return()=>observer.disconnect();
 },[text,key,expanded,history,state.text,state.pending,state.session,state.revision,error,slashOpen,sessionsOpen,files.length,sessions.length,preview,layout,initialized]);
 async function select(target:string){if(target===current.current.target)return;const request=++selection.current;setSessionsOpen(false);setError('');setState(s=>({...s,target,session:sessionByTarget.current[target]||'',text:'',pending:undefined,completion:undefined}));try{const next:State=await rpc('target',{target});sessionByTarget.current[next.target]=next.session;if(request===selection.current)setState(s=>s.session===next.session&&s.revision>next.revision?s:next)}catch(e:any){if(request===selection.current)setError(e.message)}}
 async function showSessions(){try{setSessions(await rpc('sessions',{target:key})||[]);setSessionsOpen(true);setMenuIndex(0)}catch(e:any){setError(e.message)}}
 async function newSession(){const next:State=await rpc('new_session',{target:key});sessionByTarget.current[key]='';setState(s=>s.session===next.session&&s.revision>next.revision?s:next);setHistory({session:'',revision:next.revision,rows:[]});setSessionsOpen(false);setDrafts(d=>({...d,[key]:''}))}
 async function selectSession(id:string){const next:State=await rpc('select_session',{id});sessionByTarget.current[next.target]=next.session;setState(s=>s.session===next.session&&s.revision>next.revision?s:next);setSessionsOpen(false)}
 async function send(commandText=text){if(!canSubmitNotch(busy,commandText,files.length))return;const control=isNotchControl(commandText,files.length);if(!control)setBusy(true);setError('');userScrolledUp.current=false;try{const command=commandText.trim().toLowerCase();if(!files.length&&['/sessions','/session'].includes(command))await showSessions();else if(!files.length&&['/new','/chat'].includes(command))await newSession();else if(!files.length&&command==='/stop')await rpc('stop');else await rpc('submit',{prompt:commandText,files});setDrafts(d=>({...d,[key]:''}));setImages(i=>({...i,[key]:[]}));await rpc('engaged')}catch(e:any){setError(e.message)}finally{if(!control)setBusy(false);input.current?.focus()}}
 function openURL(url:string){void rpc('open_url',{url}).catch((e:any)=>setError(e.message||String(e)))}
 function openFile(path:string){void rpc('open_file',{id:path}).catch((e:any)=>setError(e.message||String(e)))}
 async function paste(e:React.ClipboardEvent){const file=Array.from(e.clipboardData.files).find(f=>f.type.startsWith('image/'));if(!file)return;e.preventDefault();if(file.size>4*1024*1024){setError('Ảnh tối đa 4 MiB.');return}try{const data=await new Promise<string>((resolve,reject)=>{const reader=new FileReader();reader.onload=()=>resolve(String(reader.result));reader.onerror=reject;reader.readAsDataURL(file)});const path=await rpc('paste_image',{image:data});setImages(old=>({...old,[key]:[...(old[key]||[]),path].slice(0,4)}))}catch(err:any){setError(err.message||String(err))}}
 async function answer(option:string,allow?:boolean){try{await rpc('respond',{id:state.pending?.session,request:state.pending?.id,prompt:option,allow})}catch(e:any){setError(e.message)}}
 return <div className="notch-chat" data-revealing={revealing} ref={root} onPointerDown={()=>{if(state.completion?.session===state.session)void rpc('acknowledge').catch(()=>{})}}>
  <header><nav aria-label="Nơi trò chuyện"><button aria-pressed={key==='assistant'} onClick={()=>void select('assistant')}>Trợ lý</button><button aria-pressed={key==='code'} onClick={()=>void select('code')}>Chat IDE</button></nav></header>
  {preview?<div className="notch-preview-note">Xem trước kích thước thật. Điều chỉnh trong cài đặt rồi lưu.</div>:<section ref={conversation} className="notch-conversation" role="log" aria-label="Lịch sử hội thoại gần đây" onScroll={e=>{const el=e.currentTarget;userScrolledUp.current=el.scrollHeight-el.scrollTop-el.clientHeight>28}}>
   <div className="notch-messages">{messages.map(m=><article key={m.id} className={`notch-message ${m.sender==='user'?'is-user':''}`}><MarkdownMessage content={m.content} onOpenUrl={openURL} onOpenFile={openFile} preserveContent sender={m.sender==='user'?'user':'agent'}/>{imagePaths(m).map(p=><Thumbnail key={p} path={p}/>)}{docPaths(m).length>0&&<div className="notch-files">{docPaths(m).map(p=><button key={p} className="notch-file" onClick={()=>openFile(p)} title={`Mở tệp ${basename(p)}`}>{basename(p)}</button>)}</div>}</article>)}
   {showResult&&<article className="notch-message"><MarkdownMessage content={state.text} onOpenUrl={openURL} onOpenFile={openFile} preserveContent/></article>}
   {state.pending&&<div className="notch-request"><strong>{state.pending.kind==='approval'?'Cần bạn cấp quyền':'Cần bạn trả lời'}</strong><p>{state.pending.text}</p>{state.pending.args&&<details><summary>Xem thao tác</summary><pre>{state.pending.args}</pre></details>}<div className="notch-choices">{state.pending.kind==='approval'?<><button onClick={()=>void answer('',true)}>Cho phép</button><button onClick={()=>void answer('',false)}>Từ chối</button></>:(state.pending.options||[]).map(o=><button key={o} onClick={()=>void answer(o)}>{o}</button>)}</div></div>}</div>
  </section>}
  {error&&<div className="notch-inline-error" role="alert">{error}</div>}
  {(slashOpen&&visibleCommands.length>0||sessionsOpen)&&<div className="notch-command-menu" role="listbox" aria-label={sessionsOpen?'Cuộc trò chuyện gần đây':'Lệnh nhanh'}>{sessionsOpen?<><button role="option" aria-selected={menuIndex===0} onClick={()=>void newSession().catch((e:Error)=>setError(e.message))}><b>/new</b><span>Cuộc trò chuyện mới</span></button>{sessions.map((row,i)=><button key={row.id} role="option" aria-selected={menuIndex===i+1} onClick={()=>void selectSession(row.id).catch((e:Error)=>setError(e.message))}><span>{row.title||'Cuộc trò chuyện'}</span></button>)}{!sessions.length&&<span className="notch-command-empty">Chưa có cuộc trò chuyện đã lưu</span>}</>:visibleCommands.map((c,i)=><button key={c.name} role="option" aria-selected={menuIndex===i} onClick={()=>void send(c.name)}><b>{c.name}</b><span>{c.description}</span></button>)}</div>}
  <div className="notch-composer">{files.length>0&&<div className="notch-attachments">{files.map(p=><Thumbnail key={p} path={p} remove={()=>setImages(old=>({...old,[key]:(old[key]||[]).filter(v=>v!==p)}))}/>)}</div>}<textarea ref={input} rows={1} aria-label="Nhắn trên thanh nổi" placeholder="Nhập tin nhắn hoặc giao việc… (gõ / để chọn lệnh)" value={text} onChange={e=>{setDrafts(d=>({...d,[key]:e.target.value}));setSessionsOpen(false);setMenuIndex(0);void rpc('engaged').catch(()=>{})}} onPaste={e=>void paste(e)} onKeyDown={e=>{if(e.key==='ArrowDown'&&(sessionsOpen||visibleCommands.length)){e.preventDefault();setMenuIndex(i=>Math.min(i+1,sessionsOpen?sessions.length:visibleCommands.length-1));return}if(e.key==='ArrowUp'&&(sessionsOpen||visibleCommands.length)){e.preventDefault();setMenuIndex(i=>Math.max(0,i-1));return}if(e.key==='Enter'&&!e.shiftKey&&!e.nativeEvent.isComposing){e.preventDefault();if(sessionsOpen){if(menuIndex===0)void newSession().catch((err:Error)=>setError(err.message));else void selectSession(sessions[menuIndex-1].id).catch((err:Error)=>setError(err.message))}else void send(visibleCommands.length?visibleCommands[menuIndex]?.name||text:text);return}if(e.key==='Escape'){if(sessionsOpen){setSessionsOpen(false);return}if(slashOpen){setDrafts(d=>({...d,[key]:''}));return}void rpc('collapse')}}}/>
   {(state.running||text.trim()||files.length>0||busy)&&<footer>{(state.running||busy)&&<button className="notch-stop" onClick={()=>void rpc('stop').catch(e=>setError(e.message))}>Dừng</button>}<span/>{(text.trim()||files.length>0||busy)&&<button className="notch-send" aria-label="Gửi" disabled={!canSubmitNotch(busy,visibleCommands[menuIndex]?.name||text,files.length)} onClick={()=>void send(visibleCommands[menuIndex]?.name||text)}>{busy&&!isNotchControl(visibleCommands[menuIndex]?.name||text,files.length)?<LoaderCircle size={14} className="notch-spin"/>:<ArrowUp size={15}/>}</button>}</footer>}
  </div>
 </div>
}
