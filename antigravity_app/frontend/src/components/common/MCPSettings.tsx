// ============================================================================
// TỆP: frontend/src/components/common/MCPSettings.tsx
// MỤC ĐÍCH: Bảng cấu hình máy chủ MCP (Model Context Protocol): thêm kết nối stdio/http-sse, kiểm tra và quản lý công cụ.
// LIÊN KẾT: Kết nối trực tiếp với capabilities/tools/mcp để lưu và đọc từ mcp_servers.json.
// ============================================================================

import { BrandLogo } from './BrandLogo';
import React, { useEffect, useState } from 'react';
import { Plug, Plus, RefreshCw, Trash2, Server } from 'lucide-react';
import { WailsService } from '../../services/wailsBridge';
import { ConnectorCatalog } from './ConnectorCatalog';
import './HarnessMonitor.css';

// [MCPSettings] Tác dụng: Component/Hàm giao diện xử lý máy chủ giao thức MCP bộ cài đặt | Liên kết: frontend/src/components/common/MCPSettings.tsx.
export function MCPSettings() {
  const [servers,setServers]=useState<Awaited<ReturnType<typeof WailsService.getMCPServers>>>([]);
  const [adding,setAdding]=useState(false);
  const [busy,setBusy]=useState('');
  const [notice,setNotice]=useState('');
  const [revision,setRevision]=useState(0);
  const [name,setName]=useState('');
  const [transport,setTransport]=useState<'streamable-http'|'sse'|'stdio'>('streamable-http');
  const [endpoint,setEndpoint]=useState('');
  const [args,setArgs]=useState('[]');
  const [variables,setVariables]=useState('');
  const [oauth,setOAuth]=useState(false);
  const [clientId,setClientId]=useState('');
  const [clientSecret,setClientSecret]=useState('');
  const [scopes,setScopes]=useState('');
  const [redirect,setRedirect]=useState('');
  const refresh=async()=>{setServers(await WailsService.getMCPServers());setRevision(value=>value+1);};
  useEffect(()=>{let active=true;WailsService.getMCPServers().then(result=>{if(active)setServers(result);}).catch(error=>{if(active)setNotice(String(error));});return()=>{active=false;};},[]);
  const run=async(key:string,operation:()=>Promise<void>)=>{setBusy(key);setNotice('');try{await operation();}catch(error){setNotice(String(error));}finally{await refresh().catch(error=>setNotice(String(error)));setBusy('');}};
  const connect=(server:string)=>run(server,async()=>{setNotice('Đang kết nối. Hoàn tất đăng nhập trong trình duyệt nếu dịch vụ yêu cầu.');const count=await WailsService.checkIDEConnector(await WailsService.getWorkspace(),server);setNotice(`${server}: đã kết nối, ${count} công cụ được đăng ký.`);});
  const save=()=>run('save',async()=>{
    if(servers.some(server=>server.name.toLowerCase()===name.trim().toLowerCase()))throw new Error('Tên kết nối đã tồn tại. Chọn tên khác để tránh ghi đè.');
    const pairs:Record<string,string>={};
    for(const line of variables.split('\n').filter(line=>line.trim())){const index=line.indexOf('=');if(index<=0)throw new Error('Mỗi dòng cần có dạng KEY=VALUE.');pairs[line.slice(0,index).trim()]=line.slice(index+1);}
    if(transport==='stdio'){const parsed=JSON.parse(args);if(!Array.isArray(parsed)||!parsed.every(value=>typeof value==='string'))throw new Error('Arguments phải là mảng JSON các chuỗi.');await WailsService.saveMCPServer(name.trim(),endpoint.trim(),parsed,pairs);}
    else if(oauth)await WailsService.saveMCPRemoteServer(name.trim(),transport,endpoint.trim(),pairs,{clientId,clientSecret,scopes:scopes.split(/\s+/).filter(Boolean),redirectUri:redirect});
    else if(transport==='sse')await WailsService.saveMCPSSEServer(name.trim(),endpoint.trim(),pairs);
    else await WailsService.saveMCPHTTPServer(name.trim(),endpoint.trim(),pairs);
    setAdding(false);setVariables('');setClientSecret('');setNotice('Đã lưu cấu hình. Bấm Kết nối để xác thực và nạp công cụ.');
  });
  return <div className="harness-monitor settings-page"><header className="harness-heading"><div><span className="dialog-eyebrow">KẾT NỐI / MCP</span><h3>Ứng dụng & máy chủ</h3><p>Kết nối dịch vụ bên ngoài hoặc công cụ chạy trên máy. Lưu cấu hình chưa đồng nghĩa tài khoản đã đăng nhập.</p></div><button type="button" disabled={!!busy} onClick={()=>setAdding(!adding)}><Plus size={15}/> Thêm máy chủ</button></header>
    {notice&&<p className="connector-status" role="status">{notice}</p>}
    <section className="harness-section"><div className="harness-section-title"><h4><Plug size={16}/> Kết nối của workspace · {servers.length}</h4><button type="button" disabled={!!busy} onClick={()=>void run('refresh',async()=>{})}><RefreshCw size={14}/> Làm mới</button></div>
      {!servers.length&&<p>Chưa có kết nối. Chọn ứng dụng trong danh mục bên dưới hoặc thêm URL/lệnh MCP của riêng anh.</p>}
      {servers.map(server=><div className="tool-setting-row" key={server.name}><div style={{display:'flex',alignItems:'center',gap:12,flex:1,minWidth:0}}><BrandLogo name={server.name} size={34}/><div style={{flex:1,minWidth:0}}><h4>{server.name}</h4><p style={{overflowWrap:'anywhere'}}>{server.url||server.command} · {server.transport||'stdio'}</p><small>{({configured:'Đã cấu hình · chưa kết nối',connecting:'Đang kết nối',connected:'Đã kết nối',disconnected:'Đã mất kết nối',error:'Kết nối lỗi'} as Record<string,string>)[server.status] || 'Chưa kiểm tra'}</small></div></div><div className="harness-row-actions"><button type="button" disabled={!!busy} onClick={()=>void connect(server.name)}><Plug size={14}/>{busy===server.name?'Đang kết nối…':'Kết nối / kiểm tra'}</button><button type="button" disabled={!!busy} title="Gỡ kết nối và công cụ của máy chủ" onClick={()=>void run(server.name,async()=>{await WailsService.deleteMCPServer(server.name);setNotice(`Đã gỡ ${server.name} và các công cụ liên quan.`);})}><Trash2 size={14}/>Gỡ</button></div></div>)}
    </section>
    {adding&&<form className="harness-memory-editor" onSubmit={event=>{event.preventDefault();void save();}}><h4>Máy chủ MCP tùy chỉnh</h4><label>Tên kết nối<input required value={name} onChange={event=>setName(event.target.value)} placeholder="my-tools"/></label><label>Kiểu kết nối<select value={transport} onChange={event=>setTransport(event.target.value as typeof transport)}><option value="streamable-http">URL · Streamable HTTP</option><option value="sse">URL · SSE</option><option value="stdio">Lệnh trên máy · stdio</option></select></label><label>{transport==='stdio'?'Lệnh thực thi':'Địa chỉ MCP'}<input required value={endpoint} onChange={event=>setEndpoint(event.target.value)} placeholder={transport==='stdio'?'npx, uvx, python hoặc đường dẫn executable':'https://server.example/mcp'}/></label>
      {transport==='stdio'?<label>Arguments · mảng JSON<input value={args} onChange={event=>setArgs(event.target.value)} placeholder={'["-y", "ten-mcp-server"]'}/></label>:<label><input type="checkbox" checked={oauth} onChange={event=>setOAuth(event.target.checked)}/> Đăng nhập OAuth qua trình duyệt</label>}
      {transport!=='stdio'&&oauth&&<><p>Để trống Client ID nếu dịch vụ hỗ trợ đăng ký tự động. Nếu nhà cung cấp yêu cầu ứng dụng riêng, nhập cấu hình họ cấp.</p><label>Client ID<input value={clientId} onChange={event=>setClientId(event.target.value)}/></label><label>Client secret<input type="password" autoComplete="off" value={clientSecret} onChange={event=>setClientSecret(event.target.value)}/></label><label>Scopes · cách nhau bằng dấu cách<input value={scopes} onChange={event=>setScopes(event.target.value)}/></label><label>Redirect URI<input value={redirect} onChange={event=>setRedirect(event.target.value)} placeholder="http://localhost:27890/callback"/></label></>}
      <label>{transport==='stdio'?'Biến môi trường':'Headers xác thực tùy chọn'} · KEY=VALUE<textarea rows={3} value={variables} onChange={event=>setVariables(event.target.value)} placeholder={transport==='stdio'?'API_KEY=…':'Authorization=Bearer …'}/></label><div><button disabled={!!busy} type="submit">Lưu cấu hình</button><button type="button" onClick={()=>setAdding(false)}>Hủy</button></div><small>Lệnh stdio chỉ được khởi chạy khi kết nối hoặc sử dụng công cụ. Gỡ kết nối loại công cụ của máy chủ khỏi runtime.</small>
    </form>}
    <details open className="harness-section"><summary style={{cursor:'pointer',fontWeight:600,fontSize:14,marginBottom:12}}>Danh mục ứng dụng có sẵn</summary><ConnectorCatalog key={revision} onAdded={()=>void refresh()}/></details>
  </div>;
}
