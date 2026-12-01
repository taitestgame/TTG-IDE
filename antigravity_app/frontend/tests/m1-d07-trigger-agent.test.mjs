import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test('D07: TriggerAgent decouples UI file attachments and @mentions from mutation grants on the Go host', () => {
  const appGoPath = path.resolve(__dirname, '../../app.go');
  const appGo = fs.readFileSync(appGoPath, 'utf8');
  const start = appGo.indexOf('func (a *App) TriggerAgent(');
  assert.ok(start >= 0, 'TriggerAgent must exist in app.go');
  const snippet = appGo.slice(start, start + 650);
  assert.ok(
    snippet.includes('agent.WithReadOnlyContextFiles('),
    'TriggerAgent must pass UI-attached files strictly via agent.WithReadOnlyContextFiles',
  );
  assert.ok(
    snippet.includes('Execute(execCtx, sessionID, prompt, verifyCmd, nil)'),
    'TriggerAgent must pass nil targetFiles to Execute so read-context attachments never grant write permissions',
  );
});
