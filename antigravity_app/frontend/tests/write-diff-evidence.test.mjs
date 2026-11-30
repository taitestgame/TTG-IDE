import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';
const source=fs.readFileSync(new URL('../src/components/agent/TrajectoryStream.tsx',import.meta.url),'utf8');
const begin=source.indexOf('const getToolCallDiffStats =');
const end=source.indexOf('// 2. Build chronological raw items list',begin);
assert.ok(begin>=0 && end>begin);
const js=ts.transpileModule(source.slice(begin,end),{compilerOptions:{module:ts.ModuleKind.CommonJS}}).outputText;
const stats=new Function(js+';return getToolCallDiffStats;')();
for(const name of ['write_file','create_file','write_to_file','FileWrite']) {
  for(const content of ['', 'new\ntext\n']) {
    // Arguments and post-write contents do not establish prior existence or diff.
    const actual=stats({name,arguments:{path:'existing.js',content,isNew:true,before:'invented'},result:'Successfully wrote file'});
    assert.deepEqual(actual,{additions:0,deletions:0,isNew:null});
  }
}
assert.ok(source.includes("seg.diff.isNew === null ? 'Updated'"));
assert.ok(source.includes('seg.diff.isNew !== null &&'));
console.log('Write without trusted before/after metadata renders neutral label and no invented line counts');
