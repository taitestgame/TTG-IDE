import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

const root = path.resolve(import.meta.dirname, '..');
const read = (rel) => fs.readFileSync(path.join(root, rel), 'utf8');

test('BUG-UI-01: AppSidebar & AssistantWindow support real Assistant new-conversation creation without switching to Vibe', () => {
  const sidebar = read('src/components/shell/AppSidebar.tsx');
  const assistant = read('src/components/assistant/AssistantWindow.tsx');
  assert.match(sidebar, /mode === 'assistant'/);
  assert.match(sidebar, /onNewAssistantConversation|ttg-assistant-new-chat/);
  assert.match(assistant, /ttg-assistant-new-chat/);
  assert.match(assistant, /draftsBySessionRef/);
  assert.match(assistant, /api\('new'\)/);
  assert.match(assistant, /selectedID\.current === id/);
});

test('BUG-UI-02: DetailsDrawer is scoped per mode/session, supports pin/unpin, and Multi-AI disables Vibe inspector', () => {
  const app = read('src/App.tsx');
  const drawer = read('src/components/shell/DetailsDrawer.tsx');
  const nav = read('src/services/navigation.ts');
  assert.match(app, /detailsByScope/);
  assert.match(app, /detailsPinned/);
  assert.match(app, /routeMeta\.supportsInspector/);
  assert.match(drawer, /onTogglePin/);
  assert.match(drawer, /data-pinned=/);
  assert.match(nav, /'multi-ai':[\s\S]*?supportsInspector:\s*false/);
});

test('BUG-UI-03: MultiAIMode and EnhancedTerminalDrawer use semantic tokens with zero hardcoded dark hex surfaces', () => {
  const multi = read('src/components/modes/MultiAIMode.tsx');
  const term = read('src/components/terminal/EnhancedTerminalDrawer.tsx');
  assert.doesNotMatch(multi, /#141416|#18181b|#1e1e24|#172554|#27272a/);
  assert.doesNotMatch(term, /#05070b|#334155|#cbd5e1/);
});

test('BUG-UI-04: MultiAIMode has zero stale Research Lab banner and uses unified navigation registry', () => {
  const multi = read('src/components/modes/MultiAIMode.tsx');
  const nav = read('src/services/navigation.ts');
  assert.doesNotMatch(multi, /Research Lab · Controlled Experiments/);
  assert.doesNotMatch(multi, /showExperiments/);
  assert.match(nav, /PRIMARY_NAV_ORDER/);
  assert.match(nav, /WORKSPACE_ROUTES/);
});

test('Research Lab & Vietnamese localization: human-readable labels, no raw enum display, safety contracts preserved', () => {
  const i18n = read('src/services/i18n.ts');
  const lab = read('src/components/experiments/ExperimentLab.tsx');
  assert.match(i18n, /DETERMINISTIC_FIXTURE:\s*'Bộ dữ liệu thử nghiệm cố định'/);
  assert.match(lab, /humanizeGenerationMode\('DETERMINISTIC_FIXTURE'\)/);
  assert.match(lab, /PrepareControlledLiveAdmission/);
  assert.match(lab, /ApproveControlledLiveAdmission/);
  assert.match(lab, /ReadControlledExperimentEvidence/);
});

test('ConversationTimeline & Motion System: activity timeline and reduced-motion tokens exist', () => {
  const timeline = read('src/components/conversation/ConversationTimeline.tsx');
  const ds = read('src/styles/design-system.css');
  assert.match(timeline, /extractTimelineEntries/);
  assert.match(timeline, /classifyToolActivity/);
  assert.match(ds, /@keyframes ttg-highlight-pulse/);
  assert.match(ds, /prefers-reduced-motion:\s*reduce/);
});


test('V3 Hard Acceptance Gate: Code Mode single sidebar, Vibe icon-only Activity, Assistant clean empty, research in chat, Settings workspace', () => {
  const ide = read('src/components/modes/IDEMode.tsx');
  const sidebar = read('src/components/shell/AppSidebar.tsx');
  const vibe = read('src/components/modes/VibeMode.tsx');
  const header = read('src/components/conversation/ConversationHeader.tsx');
  const asst = read('src/components/assistant/AssistantWindow.tsx');
  const lab = read('src/components/experiments/ExperimentLab.tsx');
  const multi = read('src/components/modes/MultiAIMode.tsx');
  const app = read('src/App.tsx');

  // 1. Code Mode has single left sidebar (no IDEEnhancedSidebar inside IDEMode) + Mode Switcher in AppSidebar
  assert.doesNotMatch(ide, /<IDEEnhancedSidebar\b/);
  assert.match(sidebar, /data-testid="code-mode-switcher"/);
  assert.match(sidebar, /<CodeSidebarContent\b/);

  // 2. Vibe has no floating MessageActionBar above composer & header has icon-only Activity button (no "Hoạt động" text)
  assert.doesNotMatch(vibe, /<MessageActionBar\b/);
  assert.match(header, /data-testid="header-activity-btn"/);
  assert.doesNotMatch(header, /<span>Hoạt động/);

  // 3. Auto-open ActivityPanel wired in App.tsx with manual dismissal guard
  assert.match(app, /<ActivityPanel\b/);
  assert.match(app, /autoOpenActivity/);
  assert.match(app, /dismissedActivityTurnRef/);

  // 4. Assistant removed marketing welcome dashboard
  assert.doesNotMatch(asst, /TRUNG TÂM ĐIỀU PHỐI TTG IDE · RAG TỰ ĐỘNG/);
  assert.doesNotMatch(asst, /className="asst-bridge-strip"/);

  // 5. Research lives in chat. Manual experiment creation remains in developer tools.
  assert.doesNotMatch(sidebar, /research-sidebar-nav/);
  assert.doesNotMatch(app, /research-workspace|setMode\('research'\)/);
  assert.match(read('src/components/common/SettingsModal.tsx'), /developerMode && <React.Suspense/);
  assert.doesNotMatch(lab, /className="ttg-research-tabs"/);
  assert.match(lab, /data-testid="research-create-btn"/);

  // 6. Multi-AI has unified empty state when idle
  assert.match(multi, /data-testid="multi-ai-unified-empty"/);

  // 7. Settings is a first-class workspace inside WorkbenchShell + build/bin workspace persistence fix
  assert.match(app, /mode === 'settings'/);
  assert.match(app, /asWorkspace/);
  assert.match(app, /ttgide_last_workspace/);
});
