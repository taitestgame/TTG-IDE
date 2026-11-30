// ============================================================================
// TỆP: frontend/src/components/agent/ActivityTimeline.tsx
// MỤC ĐÍCH: Thanh tiến trình thời gian hiển thị trạng thái từng bước làm việc của agent (kế hoạch, công cụ, kiểm chứng).
// LIÊN KẾT: Được nhúng trong AgentChatPanel.tsx và VibeMode.tsx để người dùng theo dõi tiến độ thời gian thực.
// ============================================================================

import React, { useState } from 'react';
import { Activity, ListChecks, Terminal, Wrench, Plug, BookOpen, Network, FileCode, Globe, ChevronDown, ChevronRight } from 'lucide-react';
import { Plan, ToolCall } from '../../types';
import { ToolCallCard } from './ToolCallCard';
import type { MessageViewMode } from './MessageActionBar';
import './ActivityTimeline.css';

type Group = 'all' | 'skill' | 'agent' | 'terminal' | 'mcp' | 'tool';
// [groupOf] Tác dụng: Component/Hàm giao diện xử lý group of | Liên kết: frontend/src/components/agent/ActivityTimeline.tsx.
function groupOf(call: ToolCall): Group {
  if (/skill/.test(call.name)) return 'skill';
  if (/subagent/.test(call.name)) return 'agent';
  if (/mcp/.test(call.name) || call.arguments?.server_name) return 'mcp';
  if (/command|terminal|manage_task/.test(call.name)) return 'terminal';
  return 'tool';
}
const groups = [{id:'all',name:'Tất cả',icon:Activity},{id:'skill',name:'Skill',icon:BookOpen},{id:'agent',name:'Subagent',icon:Network},{id:'terminal',name:'Terminal',icon:Terminal},{id:'mcp',name:'MCP',icon:Plug},{id:'tool',name:'Công cụ',icon:Wrench}] as const;

// [ActivityTimeline] Tác dụng: Component/Hàm giao diện xử lý activity timeline | Liên kết: frontend/src/components/agent/ActivityTimeline.tsx.
export function ActivityTimeline({toolCalls,plan,isExecuting,liveStatus,onView}: {toolCalls:ToolCall[];plan:Plan|null;isExecuting:boolean;liveStatus:string|null;onView:(view:MessageViewMode)=>void}) {
  const [filter,setFilter] = useState<Group>('all');
  const [expanded,setExpanded] = useState<string|null>(null);
  const calls = toolCalls.filter((call,index) => !call.id || toolCalls.findIndex((other) => other.id === call.id) === index);
  const filtered = calls.filter(call => filter === 'all' || groupOf(call) === filter);
  return <section className="activity-timeline" aria-label="Hoạt động của phiên">
    <header><strong>Nhật ký thực thi</strong><span>{isExecuting ? 'Đang thực hiện' : 'Đã ghi nhận'} · {calls.length} lần gọi</span></header>
    {liveStatus && <p role="status">{liveStatus}</p>}
    <div className="activity-shortcuts">{([{view:'plan',label:plan ? `Kế hoạch · ${plan.steps.length} bước` : 'Chưa có kế hoạch',icon:ListChecks},{view:'cmd',label:'Tiến trình',icon:Terminal},{view:'code',label:'Tệp thay đổi',icon:FileCode},{view:'web',label:'Trình duyệt',icon:Globe}] as const).map(item=><button key={item.view} type="button" onClick={()=>onView(item.view)}><item.icon size={14}/>{item.label}</button>)}</div>
    {plan && <div className="activity-plan-progress"><span><ListChecks size={14}/> Kế hoạch · {plan.steps.filter(step=>step.status==='success').length}/{plan.steps.length} bước hoàn thành</span><progress max={plan.steps.length} value={plan.steps.filter(step=>step.status==='success').length}/>{plan.steps.filter(step=>step.status==='executing'||step.status==='failed').map(step=><small key={step.id}>{step.status==='failed'?'Lỗi':'Đang làm'} · {step.title||step.description}</small>)}</div>}
    <div className="activity-filters">{groups.map(group=><button key={group.id} type="button" aria-pressed={filter===group.id} onClick={()=>setFilter(group.id)}><group.icon size={13}/>{group.name}<small>{group.id==='all'?calls.length:calls.filter(call=>groupOf(call)===group.id).length}</small></button>)}</div>
    <div className="activity-entries">{filtered.length === 0 && <p>Chưa ghi nhận hoạt động trong nhóm này.</p>}{filtered.map((call,index)=>{
      const key=call.id || `${call.name}_${index}`;
      const group=groups.find(group=>group.id===groupOf(call))!;
      const state=call.isError?'Lỗi':call.result !== undefined?'Đã trả kết quả':isExecuting?'Chưa có kết quả':'Không ghi nhận kết quả';
      return <article key={key}><button type="button" className="activity-entry" aria-expanded={expanded===key} onClick={()=>setExpanded(expanded===key?null:key)}><group.icon size={15}/><span><strong>{call.toolSummary || call.name}</strong><small>{call.name}{call.arguments?.skill_name ? ` · ${call.arguments.skill_name}` : ''}{call.arguments?.server_name ? ` · ${call.arguments.server_name}` : ''}</small></span><small className={call.isError?'is-error':''}>{state}{call.durationMs ? ` · ${Math.round(call.durationMs)} ms` : ''}</small>{expanded===key?<ChevronDown size={13}/>:<ChevronRight size={13}/>}</button>{expanded===key && <ToolCallCard toolCall={call}/>}</article>;
    })}</div>
    <footer>Chỉ hiển thị hoạt động được runtime ghi nhận trong phiên này.</footer>
  </section>;
}
