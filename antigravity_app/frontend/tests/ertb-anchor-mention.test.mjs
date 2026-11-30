import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';
// Run the exact mention extraction currently wired into App.tsx.
const source = fs.readFileSync(new URL('../src/App.tsx', import.meta.url), 'utf8');
const handler = source.slice(source.indexOf('const handleTriggerAgent ='), source.indexOf('const plan = await WailsService.triggerAgent('));
const pattern = handler.match(/const reMention = (\/.*\/g);/);
const re = pattern ? new RegExp(pattern[1].slice(1,-2),'g') : null;
let extract;
if (re) extract = text => [...text.matchAll(new RegExp(re))].map(x=>x[1]);
else {
 const service=fs.readFileSync(new URL('../src/services/fileMentions.ts',import.meta.url),'utf8');
 const compiled=ts.transpileModule(service,{compilerOptions:{module:ts.ModuleKind.CommonJS,target:ts.ScriptTarget.ES2020}}).outputText;
 const exports={};new Function('exports',compiled)(exports);extract=exports.extractFileMentions;
 assert.ok(source.includes('extractFileMentions(prompt)'));
}
assert.deepEqual(extract('!patch fixture.txt @L1..L2#abcdef encoding=json\n<<<END\n"after\\n"\n>>>END'),[]);
assert.deepEqual(extract('Sửa @src/main.go và @notes.md'),['src/main.go','notes.md']);
assert.deepEqual(extract('Xem @L12..L30#abcdef và @src/a.ts'),['src/a.ts']);
for (const [relative,variable] of [['../src/components/modes/VibeMode.tsx','text'],['../src/components/agent/AgentChatPanel.tsx','userText']]) {
 const component=fs.readFileSync(new URL(relative,import.meta.url),'utf8');
 assert.ok(component.includes(`extractFileMentions(${variable})`),`${relative} must use validated mention extraction before attaching files`);
}
