// Local controls must remain usable while a submit acknowledgement is pending.
export function isNotchControl(text:string, files:number):boolean {
  return files === 0 && ['/stop','/new','/chat','/sessions','/session'].includes(text.trim().toLowerCase());
}
export function canSubmitNotch(busy:boolean, text:string, files:number):boolean {
  return (!!text.trim() || files > 0) && (!busy || isNotchControl(text,files));
}

// Clear only an obsolete history timeout after history has actually recovered.
export function clearRecoveredHistoryError(error:string):string {
  return error==='Thanh nổi chưa phản hồi lệnh history. Mở IDE để kiểm tra.'?'':error;
}

export function createNotchRpc(
  post:(message:string)=>void,
  timeoutMs=10000,
  schedule:(fn:()=>void,ms:number)=>any=(fn,ms)=>setTimeout(fn,ms),
  clear:(timer:any)=>void=timer=>clearTimeout(timer),
) {
  let nextID=0;
  const pending=new Map<number,{resolve:(value:any)=>void;reject:(error:Error)=>void;timer:any}>();
  return {
    call(method:string,data:unknown={}):Promise<any> {
      if (['resize','engaged','collapse','restore'].includes(method)) {
        try { post(JSON.stringify({id:0,method,data})); return Promise.resolve(null); }
        catch (e) { return Promise.reject(e); }
      }
      const id=++nextID;
      return new Promise((resolve,reject)=>{
        const timer=schedule(()=>{
          pending.delete(id);
          reject(new Error(method==='submit'
            ? 'Thanh nổi chưa xác nhận đã gửi. Tác vụ có thể vẫn chạy; kiểm tra trong IDE trước khi gửi lại.'
            : `Thanh nổi chưa phản hồi lệnh ${method}. Mở IDE để kiểm tra.`));
        },timeoutMs);
        pending.set(id,{resolve,reject,timer});
        try { post(JSON.stringify({id,method,data})); }
        catch (e) { clear(timer);pending.delete(id);reject(e); }
      });
    },
    receive(event:any):void {
      if (event.type!=='rpc') return;
      const call=pending.get(event.id);
      if (!call) return;
      clear(call.timer);pending.delete(event.id);
      event.error ? call.reject(new Error(event.error)) : call.resolve(event.result);
    },
  };
}
