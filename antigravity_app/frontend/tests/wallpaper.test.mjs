import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import ts from 'typescript';

const read = path => readFileSync(new URL(`../src/${path}`, import.meta.url), 'utf8');
const moduleExports = {};
const { outputText } = ts.transpileModule(read('services/wallpaper.ts'), {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
});
new Function('exports', 'require', outputText)(moduleExports, createRequire(import.meta.url));

test('saved preferences always remain inside the control range', () => {
  assert.deepEqual(moduleExports.normalizeWallpaperPreferences(), { dim: 48, blur: 14 });
  assert.deepEqual(moduleExports.normalizeWallpaperPreferences({ dim: 100, blur: 0 }), { dim: 85, blur: 4 });
  assert.deepEqual(moduleExports.normalizeWallpaperPreferences({ dim: '40', blur: NaN }), { dim: 48, blur: 14 });
});

test('wallpaper resize preserves aspect ratio and never enlarges smaller images', () => {
  assert.deepEqual(moduleExports.wallpaperDimensions(3840, 2160), { width: 2560, height: 1440 });
  assert.deepEqual(moduleExports.wallpaperDimensions(2000, 4000), { width: 1280, height: 2560 });
  assert.deepEqual(moduleExports.wallpaperDimensions(800, 600), { width: 800, height: 600 });
});

test('the composer uses one glass surface across the four workspaces', () => {
  for (const path of [
    'components/modes/VibeMode.tsx', 'components/agent/AgentChatPanel.tsx',
    'components/assistant/AssistantWindow.tsx', 'components/modes/MultiAIMode.tsx',
  ]) assert.match(read(path), /ttg-liquid-glass/);
  const legacyVibe = read('components/modes/VibeMode.css');
  assert.doesNotMatch(legacyVibe, /\.vibe-composer\s*\{[^}]*background[^}]*!important/);
  assert.match(read('components/common/SettingsModal.tsx'), /<WallpaperSettings wallpaper=\{wallpaper\}/);
});
