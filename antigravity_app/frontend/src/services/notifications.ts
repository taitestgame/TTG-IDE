export interface NotificationEntry {
  id: number;
  title: string;
  message: string;
  time: Date;
  unread: boolean;
  rotation?: {
    session: string;
    from: string;
    to: string;
    count: number;
  };
}

export function addNotification(entries: NotificationEntry[], entry: NotificationEntry) {
  const rotation = entry.rotation;
  if (rotation?.session) {
    const previous = entries.find(item => item.rotation?.session === rotation.session);
    const earlier = previous?.rotation;
    const elapsed = previous ? entry.time.getTime() - previous.time.getTime() : Infinity;
    if (previous && earlier && elapsed >= 0 && elapsed < 120_000 && earlier.to === rotation.from) {
      return [{
        ...entry,
        id: previous.id,
        rotation: { ...rotation, from: earlier.from, count: earlier.count + 1 },
      }, ...entries.filter(item => item.id !== previous.id)];
    }
  }
  return [entry, ...entries].slice(0, 100);
}
