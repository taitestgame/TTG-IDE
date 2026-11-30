// Token-level reasoning is not a separate user-visible job/activity.
export function assistantActivityEvents<T extends {type:string}>(events:T[]):T[] {
  return events.filter(event=>!['thought','thinking','thought_stream','thinking_stream'].includes(event.type));
}
