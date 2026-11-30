import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';
const source=fs.readFileSync(new URL('../src/services/editorBuffers.ts',import.meta.url),'utf8');
const exports={};new Function('exports',ts.transpileModule(source,{compilerOptions:{module:ts.ModuleKind.CommonJS,target:ts.ScriptTarget.ES2020}}).outputText)(exports);
let current={token:'host-only',path:'file.txt',namespace:'project-a',version:'v1',content:'disk',dirty:false};
let writes=0,closes=0;
const host={
 OpenEditorBuffer:async()=>({buffer:{...current}}),
 UpdateEditorBuffer:async(token,content)=>{assert.equal(token,current.token);current={...current,content,dirty:true};writes++;return {buffer:{...current}};},
 CloseEditorBuffer:async token=>{assert.equal(token,current.token);assert.equal(current.dirty,false);closes++;return {buffer:{...current}};},
 SaveEditorBuffer:async(token,version,content)=>version===current.version?{buffer:(current={...current,content,dirty:false,version:'v2'})}:{buffer:current,conflict:{code:'FILE_VERSION_CONFLICT'}}
};
const client=new exports.EditorBufferClient(()=>host);
assert.throws(()=>client.update('missing.txt','unowned'),/BUFFER_NOT_RESERVED/);
await client.open('file.txt');client.update('file.txt','one');client.update('file.txt','unsaved');
assert.equal(client.draft('FILE.TXT'),'unsaved');assert.equal(client.anyDirty(),true);
await client.releaseClean();assert.equal(closes,0);
await client.flush('file.txt');assert.equal(writes,1);assert.equal(current.content,'unsaved');
current.version='external';await assert.rejects(client.save('file.txt','unsaved'),/FILE_VERSION_CONFLICT/);
assert.equal(client.draft('file.txt'),'unsaved');assert.equal(closes,0);
current.version='v1';await client.save('file.txt','unsaved');assert.equal(client.anyDirty(),false);
await client.releaseClean();assert.equal(closes,1);
// A save response must not clear newer keystrokes entered while it was pending.
current={...current,version:'v3'};await client.open('file.txt');client.update('file.txt','old-save');await client.flush('file.txt');
let complete;host.SaveEditorBuffer=()=>new Promise(resolve=>{complete=resolve;});
const saving=client.save('file.txt','old-save');await new Promise(resolve=>setTimeout(resolve,0));
client.update('file.txt','newer-draft');complete({buffer:{...current,content:'old-save',dirty:false,version:'v4'}});await saving;
assert.equal(client.draft('file.txt'),'newer-draft');await client.flush('file.txt');
console.log('Editor protocol: no unreserved edits, coalesced durable drafts, dirty release refusal, stale Save retained, late Save does not clear new edits');
