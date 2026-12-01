import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const srcRoot = path.resolve(__dirname, '..', 'src');

const read = (rel) => fs.readFileSync(path.join(srcRoot, rel), 'utf8');

test('Phase 2 Structural Acceptance Gate: Halyard 3-column WorkbenchShell & layout contracts', () => {
  const app = read('App.tsx');
  const shell = read('components/shell/WorkbenchShell.tsx');
  const sidebar = read('components/shell/AppSidebar.tsx');
  const vibe = read('components/modes/VibeMode.tsx');
  const ide = read('components/modes/IDEMode.tsx');
  const assistant = read('components/assistant/AssistantWindow.tsx');
  const convCss = read('components/conversation/Conversation.css');
  const types = read('types/index.ts');

  // 1. App.tsx uses WorkbenchShell, AppSidebar, DetailsDrawer
  assert.match(app, /<WorkbenchShell\b/, 'App.tsx must use WorkbenchShell');
  assert.match(app, /<AppSidebar\b/, 'App.tsx must use AppSidebar');
  assert.match(app, /<DetailsDrawer\b/, 'App.tsx must use DetailsDrawer');

  // 2 & 4 & 5. No global TitleBar or global StatusBar in App.tsx
  assert.doesNotMatch(app, /<TitleBar\b/, 'Legacy global TitleBar must be removed from App.tsx');
  assert.doesNotMatch(app, /<StatusBar\b/, 'Legacy global StatusBar must be removed from App.tsx');

  // 3 & 14. Full-height sidebar + 1024px auto-collapse + 56px rail + 264px default
  assert.match(shell, /SIDEBAR_AUTO_COLLAPSE\s*=\s*1024/, 'Auto-collapse breakpoint must be 1024px');
  assert.match(shell, /SIDEBAR_RAIL_WIDTH\s*=\s*56/, 'Collapsed rail width must be 56px');
  assert.match(shell, /SIDEBAR_DEFAULT_WIDTH\s*=\s*264/, 'Default expanded sidebar width must be 264px');

  // 6. Workspace & nested session hierarchy + bottom-pinned Settings footer
  assert.match(sidebar, /data-testid="workspace-session-tree"/, 'Sidebar must render workspace-nested session tree');
  assert.match(sidebar, /data-testid="sidebar-footer"/, 'Sidebar must pin Settings in footer');

  // 7. Halyard conversation & composer dimensions
  assert.match(convCss, /--dsh-chat-content-width:\s*748px/, 'Chat content width must match Halyard 748px');
  assert.match(convCss, /--dsh-composer-card-max-width:\s*780px/, 'Composer max-width must match Halyard 780px');
  assert.match(convCss, /padding:\s*20px 28px 14px 20px/, 'Session header padding must match Halyard reference');

  // 8. DetailsDrawer closed by default (empty scoped map or null initial state)
  assert.match(
    app,
    /useState<Record<string,\s*DetailsDrawerPayload \| null>>\(\{\}\)|useState<DetailsDrawerPayload \| null>\(null\)/,
    'DetailsDrawer must be closed by default'
  );

  // 9 & 10. Research lives in chat; Multi-AI stays in primary navigation.
  assert.doesNotMatch(types, /^export type AppMode.*'research'/m);
  assert.doesNotMatch(sidebar, /id:\s*'research'|research-sidebar-nav/);
  assert.match(app, /useResearchConversation\(workspace, workspaceGen, currentSessionId\)/);
  assert.match(vibe, /\{researchActivity\}/);
  assert.match(ide, /researchActivity=\{researchActivity\}/);
  assert.match(sidebar, /id:\s*'multi-ai'/, 'Primary navigation must expose Multi-AI directly');

  // 11. Code Mode has local editor status (not global footer)
  assert.match(ide, /data-testid="code-local-status"/, 'Code Mode must own its local editor status bar');

  // 12 & 15. Vibe Mode removed duplicate internal sidebar & uses shared ConversationHeader/EmptyState
  assert.doesNotMatch(vibe, /className="vibe-sidebar workbench-sidebar"/, 'VibeMode must not render duplicate sidebar');
  assert.match(vibe, /<ConversationHeader\b/, 'VibeMode must reuse shared ConversationHeader');
  assert.match(vibe, /<ConversationEmptyState\b/, 'VibeMode must reuse shared ConversationEmptyState');
  assert.match(assistant, /embeddedInShell\s*=\s*false/, 'AssistantWindow must support embeddedInShell mode without duplicate sidebar');
});
