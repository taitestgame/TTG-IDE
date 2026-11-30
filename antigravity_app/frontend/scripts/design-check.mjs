import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(__dirname, '..');

const errors = [];
const warnings = [];

// 1. Verify design-system.css tokens
const dsCss = fs.readFileSync(path.join(root, 'src', 'styles', 'design-system.css'), 'utf8');
for (const tok of [
  '--ttg-bg-base',
  '--ttg-bg-sidebar',
  '--ttg-bg-surface',
  '--ttg-bg-elevated',
  '--ttg-border-subtle',
  '--ttg-border-default',
  '--ttg-text-primary',
  '--ttg-text-secondary',
  '--ttg-accent',
  '--ttg-btn-primary-bg',
  '--ttg-btn-primary-fg',
  "html[data-theme='light']",
  'prefers-reduced-motion: reduce',
  ':focus-visible',
]) {
  if (!dsCss.includes(tok)) errors.push(`design-system.css missing required token/rule: ${tok}`);
}

// 2. Verify Structural AppShell & Halyard Layout Compliance (Phase 2)
const appTsx = fs.readFileSync(path.join(root, 'src', 'App.tsx'), 'utf8');
if (!appTsx.includes('<WorkbenchShell')) errors.push('[structural] App.tsx must mount <WorkbenchShell>');
if (!appTsx.includes('<AppSidebar')) errors.push('[structural] App.tsx must mount <AppSidebar>');
if (!appTsx.includes('<DetailsDrawer')) errors.push('[structural] App.tsx must mount <DetailsDrawer>');
if (/<TitleBar\b/.test(appTsx)) errors.push('[structural] App.tsx must NOT render legacy global <TitleBar>');
if (/<StatusBar\b/.test(appTsx)) errors.push('[structural] App.tsx must NOT render legacy global <StatusBar>');

const vibeTsx = fs.readFileSync(path.join(root, 'src', 'components', 'modes', 'VibeMode.tsx'), 'utf8');
if (vibeTsx.includes('className="vibe-sidebar workbench-sidebar"')) {
  errors.push('[structural] VibeMode.tsx must NOT render a duplicate internal sidebar');
}
if (!vibeTsx.includes('<ConversationHeader')) {
  errors.push('[structural] VibeMode.tsx must use shared <ConversationHeader>');
}

const convCss = fs.readFileSync(path.join(root, 'src', 'components', 'conversation', 'Conversation.css'), 'utf8');
if (!convCss.includes('--dsh-chat-content-width: 748px')) {
  errors.push('[structural] Conversation.css missing Halyard --dsh-chat-content-width: 748px');
}
if (!convCss.includes('--dsh-composer-card-max-width: 780px')) {
  errors.push('[structural] Conversation.css missing Halyard --dsh-composer-card-max-width: 780px');
}

// 2b. Phase 3 Product Quality Checks (BUG-UI-01..06, Vietnamese i18n, Motion)
const multiTsx = fs.readFileSync(path.join(root, 'src', 'components', 'modes', 'MultiAIMode.tsx'), 'utf8');
if (multiTsx.includes('Research Lab · Controlled Experiments')) {
  errors.push('[BUG-UI-04] MultiAIMode.tsx must NOT render stale Research Lab banner');
}
if (/#(?:141416|18181b|1e1e24|172554)/i.test(multiTsx)) {
  errors.push('[BUG-UI-03] MultiAIMode.tsx must NOT hardcode dark hex backgrounds');
}
const sidebarTsx = fs.readFileSync(path.join(root, 'src', 'components', 'shell', 'AppSidebar.tsx'), 'utf8');
if (!sidebarTsx.includes("mode === 'assistant'")) {
  errors.push('[BUG-UI-01] AppSidebar.tsx must handle new conversation for Assistant mode');
}
if (!fs.existsSync(path.join(root, 'src', 'services', 'i18n.ts'))) {
  errors.push('[i18n] Missing src/services/i18n.ts Vietnamese localization dictionary');
}
if (!fs.existsSync(path.join(root, 'src', 'services', 'navigation.ts'))) {
  errors.push('[BUG-UI-04] Missing src/services/navigation.ts single source of truth');
}

// 3. Check redesigned stylesheets & Research Lab components for prohibited anti-patterns
const checkedFiles = [
  'src/index.css',
  'src/styles/design-system.css',
  'src/components/shell/WorkbenchShell.css',
  'src/components/conversation/Conversation.css',
  'src/components/modes/MultiAIMode.css',
  'src/components/experiments/ResearchLab.css',
  'src/components/layout/Workbench.css',
  'src/components/modes/VibeMode.css',
  'src/components/common/WorkspaceDialogs.css',
  'src/components/common/HarnessMonitor.css',
  'src/components/editor/ImpactLab.css',
  'src/components/agent/ActivityTimeline.css',
  'src/components/experiments/ExperimentLab.tsx',
  'src/components/experiments/CausalDebuggerPanel.tsx',
  'src/components/experiments/LivingCodebasePanel.tsx',
  'src/components/experiments/ResumableLearningPanel.tsx',
  'src/components/experiments/GenerationPanel.tsx',
];

const forbiddenPatterns = [
  { name: 'purple-cyan-gradient', regex: /linear-gradient\([^)]*(?:#6366f1|#4f46e5)[^)]*#0ea5e9/i },
  { name: 'decorative-glass-blur', regex: /backdrop-filter:\s*blur\(/i },
  { name: 'hardcoded-research-dark-bg', regex: /background:\s*['"]#(?:0b1120|111827)['"]/i },
  { name: 'neon-glow-shadow', regex: /0\s+0\s+25px\s+rgba\(99,\s*102,\s*241/i },
];

for (const rel of checkedFiles) {
  const full = path.join(root, rel);
  if (!fs.existsSync(full)) {
    warnings.push(`Checked file not found: ${rel}`);
    continue;
  }
  const content = fs.readFileSync(full, 'utf8');
  for (const rule of forbiddenPatterns) {
    if (rule.regex.test(content)) {
      errors.push(`[${rule.name}] violation in ${rel}`);
    }
  }
}

console.log(JSON.stringify({
  status: errors.length === 0 ? 'PASS' : 'FAIL',
  checkedFiles: checkedFiles.length,
  structuralChecks: 13,
  errors,
  warnings,
}, null, 2));

if (errors.length > 0) process.exit(1);
