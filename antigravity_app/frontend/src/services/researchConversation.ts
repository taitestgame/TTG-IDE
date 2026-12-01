import { useEffect, useState } from 'react';
import { ListResearchSessions } from '../../wailsjs/go/main/App';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import type { main } from '../../wailsjs/go/models';

export type ResearchLink = main.ResearchSessionLink;

export const researchToolLabels: Readonly<Record<string, string>> = {
  research_manage_hypotheses: 'Giả thuyết',
  living_codebase_analyze: 'Phân tích mã nguồn',
  causal_analyze_failure: 'Điều tra nguyên nhân',
  causal_verify_experiment: 'Kiểm chứng nguyên nhân',
  experiment_run_workspace: 'Thử nghiệm trên dự án',
  experiment_run_controlled: 'Thử nghiệm đối chứng',
  learning_record_verified: 'Ghi nhận kết quả kiểm chứng',
  learning_query_verified: 'Tra cứu kết quả kiểm chứng',
};

function sameWorkspace(left: string, right: string) {
  const normalize = (path: string) => {
    const normalized = path.replace(/\\/g, '/').replace(/\/+$/, '');
    return /^[a-z]:/i.test(normalized) ? normalized.toLowerCase() : normalized;
  };
  return normalize(left) === normalize(right);
}

export function belongsToResearchConversation(link: ResearchLink, workspace: string, session: string) {
  return Boolean(link?.researchId && session && link.chatSessionId === session &&
    workspace && link.workspaceRoot && sameWorkspace(link.workspaceRoot, workspace));
}

export function mergeResearchLinks(previous: ResearchLink[], incoming: ResearchLink[], live = false) {
  const byId = new Map(previous.map(link => [link.researchId, link]));
  for (const link of incoming) {
    const current = byId.get(link.researchId);
    const timestamp = Date.parse(link.updatedAt);
    const existingTimestamp = current ? Date.parse(current.updatedAt) : 0;
    if (!current || timestamp > existingTimestamp || (live && timestamp === existingTimestamp)) {
      byId.set(link.researchId, link);
    }
  }
  return [...byId.values()].sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt));
}

export function useResearchConversation(workspace: string, generation: number, session: string) {
  const scope = JSON.stringify([workspace, generation, session]);
  const [snapshot, setSnapshot] = useState<{ scope: string; links: ResearchLink[] }>();
  useEffect(() => {
    const desktop = window as Window & { go?: { main?: { App?: unknown } }; runtime?: unknown };
    if (!workspace || !session || !desktop.go?.main?.App || !desktop.runtime) return;
    let active = true;
    const ingest = (rows: ResearchLink[], live: boolean) => {
      if (!active) return;
      const linked = rows.filter(row => belongsToResearchConversation(row, workspace, session));
      if (linked.length === 0) return;
      setSnapshot(previous => ({ scope, links: mergeResearchLinks(previous?.scope === scope ? previous.links : [], linked, live) }));
    };
    const off = EventsOn('research:session_event', (link: ResearchLink) => ingest([link], true));
    // Subscribe before readback so a slow SQLite response cannot replace a newer live state.
    void ListResearchSessions(session).then(rows => ingest(rows ?? [], false)).catch(console.error);
    return () => { active = false; off(); };
  }, [workspace, session, scope]);
  return snapshot?.scope === scope ? snapshot.links : [];
}
