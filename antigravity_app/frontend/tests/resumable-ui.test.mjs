import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

const panelPath = path.resolve(import.meta.dirname, '../src/components/experiments/ResumableLearningPanel.tsx');
const src = fs.readFileSync(panelPath, 'utf8');

test('ResumableLearningPanel wires ResumeTaskSafe without frontend boolean approval and preserves safety guards', () => {
  // 1. Binding signature uses taskID, expectedSourceFingerprint, expectedFencingToken (NO humanApproved boolean!)
  assert.match(src, /ResumeTaskSafe\s*\(\s*taskID:\s*string,\s*expectedSourceFingerprint:\s*string,\s*expectedFencingToken:\s*number\s*\)/);
  assert.doesNotMatch(src, /humanApproved/i, 'Frontend must NEVER pass a humanApproved boolean');

  // 2. Resume button has an explicit onClick calling resumeSafe(plan) -> getHost().ResumeTaskSafe(...)
  assert.match(src, /onClick=\{\(\)\s*=>\s*void\s+resumeSafe\(plan\)\}/);
  assert.match(src, /getHost\(\)\.ResumeTaskSafe\(activePlan\.taskId,\s*planSourceFp,\s*activePlan\.fencingToken\)/);

  // 3. Resume button stays disabled on UNKNOWN_OUTCOME, requiresReconciliation, requiresHumanApproval, or busy
  assert.match(src, /disabled=\{resuming\s*\|\|\s*!plan\.canResumeAutomatically\s*\|\|\s*plan\.requiresReconciliation\s*\|\|\s*plan\.requiresHumanApproval\s*\|\|\s*plan\.unknownEffectSteps\.length\s*>\s*0\}/);

  // 4. Honest cancellation disclaimer is present
  assert.match(src, /Cancel blocks future dispatches and resume, but does not guarantee an already-dispatched un-fenced external side effect did not occur/);

  // 5. Loading and outcome feedback states are rendered
  assert.match(src, /Resuming Safe Steps\.\.\./);
  assert.match(src, /role="status"/);
});
