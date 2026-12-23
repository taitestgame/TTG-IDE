export interface Flow {
  plugins: string[];
  model?: string;
  waiting?: boolean;
  attempt?: number;
  route?: string;
  failure?: boolean;
}
export function trackFlow(previous: Flow | undefined, type: string, data: any): Flow | undefined {
  const flow = previous ?? { plugins: [] };
  switch (type) {
    case 'plugin_started':
      if (typeof data === 'string' && !flow.plugins.includes(data))
        return {...flow, plugins:[...flow.plugins, data]};
      break;
    case 'plugin_stopped':
      return {...flow, plugins:flow.plugins.filter(x=>x!==data)};
    case 'model_rotated':
      return {...flow, route:[data?.fromModel, data?.toModel].join(' → ')};
    case 'model_started':
      return {...flow, model:data?.model, waiting:true, failure:false, attempt:undefined};
    case 'provider_attempt':
      return {...flow, model:data?.model, waiting:true, attempt:data?.attempt};
    case 'provider_finished':
      return {...flow, waiting:false, failure:!!data?.failed};
  }
  return previous;
}

export function toolLane(name: string, group: string, server?: string){
  if(server || name.startsWith('mcp__') || group==='mcp') return 'mcp';
  if(group==='skill'||group==='skills'||name==='load_skill') return 'skills';
  return 'tools';
}

export type WireSignal<K extends string> = {lane: K; failed: boolean; active: boolean; live: boolean};
export type Pulse<K extends string> = {id:string; lane:K; back:boolean; failed:boolean; delay:number};
export const travelMs = 850;

// Snapshot updates may coalesce start and finish. Animate both edges in order,
// using monotonic UI time only. Never replay finished calls from history.
export function advanceWires<K extends string>(
  previous: Map<string,number> | undefined, signals: Map<string,WireSignal<K>>, now:number
) {
  const next=new Map<string,number>();
  const pulses:Pulse<K>[]=[];
  for(const [id,signal] of signals){
    const before=previous?.get(id);
    const {lane,active,failed,live}=signal;
    const begin=active ? (before===undefined || before<0) : (before===undefined && live && !!previous);
    if(begin)pulses.push({id,lane,back:false,failed:false,delay:0});
    const started=begin ? now : before;
    if(!active && started!==undefined && started>=0){
      pulses.push({id,lane,back:true,failed,delay:Math.max(0,travelMs-(now-started))});
    }
    next.set(id,active ? started??now : -1);
  }
  return {next,pulses};
}
