export type TaskObservation = {
  canonical_task_id: string; task_id: string; origin: string; status: string;
  verification: string; provenance?: string; attempt_id?: string;
  event?: { id: string; task_id: string; attempt_id?: string; producer: string; fingerprint: string; kind: string; status: string; revision?: number; epoch?: string };
};

// Subscriber-local observation guard; never authorizes execution or retries.
export class TaskObservationCache {
  private latest = new Map<string, NonNullable<TaskObservation['event']>>();
  accept(value: TaskObservation): boolean {
    const next = value?.event;
    if (!next || !next.id || !next.fingerprint || !next.epoch || next.task_id !== value.canonical_task_id || next.attempt_id !== value.attempt_id || value.provenance === 'legacy_partial') return false;
    const key = `${next.task_id}\0${next.producer}`, old = this.latest.get(key);
    if (old) {
      if (old.epoch !== next.epoch) return false;
      if (old.attempt_id !== next.attempt_id) {
        if (!((next.revision || 0) > (old.revision || 0) && next.kind === 'progress' && next.status === 'RUNNING')) return false;
      } else {
        if (old.id === next.id || ['SUCCEEDED', 'FAILED', 'CANCELED'].includes(old.status)) return false;
        if (old.kind === 'cancellation_requested' && !['CANCELED', 'FAILED', 'RECONCILING'].includes(next.status)) return false;
        if (old.status === 'VERIFYING' && next.status === 'RUNNING') return false;
      }
    }
    if (!old && this.latest.size >= 4096) this.latest.delete(this.latest.keys().next().value!);
    this.latest.set(key, { ...next }); return true;
  }
}
