// ============================================================================
// TỆP: frontend/src/services/turnState.ts
// MỤC ĐÍCH: Hàm thuần xử lý quỹ đạo (trajectory) của một lượt chat: gỡ văn bản tạm và chốt câu trả lời cuối.
// LIÊN KẾT: Được App.tsx gọi (retractTurnText, finalizeTurnTrajectory); dùng kiểu TrajectoryItem.
// ============================================================================

import type { Plan, TrajectoryItem } from '../types';

export function isIncompleteTurn(plan: Pick<Plan, 'taskCompleted' | 'taskStatus'>): boolean {
  if (plan.taskStatus === 'ANSWERED' || plan.taskStatus === 'COMPLETED') return false;
  if (plan.taskStatus === 'PARTIAL') return true;
  return plan.taskCompleted === false;
}

const LEGACY_DIRECTIVE_LINE_RE = /^\s*(?:\*\*|__|~~|`+|[-*+]\s+|>\s+)*[A-Za-z0-9_]*!(?:call|patch|delta|graph)(?:\b|\s|$)/i;
const HAS_ALPHANUM_RE = /[\p{L}\p{N}]/u;

export function isTransientOrDirectiveText(text: string): boolean {
  const trimmed = (text || '').trim();
  if (!trimmed || !HAS_ALPHANUM_RE.test(trimmed)) return true;
  return LEGACY_DIRECTIVE_LINE_RE.test(trimmed);
}

// [retractTurnText] Tác dụng: Component/Hàm giao diện xử lý retract turn text | Liên kết: frontend/src/services/turnState.ts.
export function retractTurnText(
  items: TrajectoryItem[],
  textId: string,
  options?: { attemptId?: string; thoughtId?: string; retractThought?: boolean }
): TrajectoryItem[] {
  const attemptId = options?.attemptId;
  if (attemptId) {
    return items.filter(item => {
      if (item.type !== 'text' && item.type !== 'thought') {
        return true;
      }
      return item.attemptId !== attemptId;
    });
  }
  return items.filter(item => {
    if (item.type === 'thought') {
      return !(options?.retractThought && options?.thoughtId && item.id === options.thoughtId);
    }
    if (item.type === 'text') {
      return !(textId && item.id === textId);
    }
    return true;
  });
}

// [finalizeTurnTrajectory] Tác dụng: Component/Hàm giao diện xử lý finalize turn trajectory | Liên kết: frontend/src/services/turnState.ts.
export function finalizeTurnTrajectory(items: TrajectoryItem[], textId: string, answer: string): TrajectoryItem[] {
  const result = retractTurnText(items, textId).filter(
    item => item.type !== 'text' || !isTransientOrDirectiveText(item.text)
  );
  if (answer.trim() && !isTransientOrDirectiveText(answer)) {
    result.push({type:'text',id:`final_${textId || 'response'}`,text:answer});
  }
  return result;
}
