import assert from 'node:assert/strict';
import fs from 'node:fs';
import ts from 'typescript';
import React from 'react';
import {renderToStaticMarkup} from 'react-dom/server';
const source=fs.readFileSync(new URL('../src/components/agent/MarkdownMessage.tsx',import.meta.url),'utf8');
const compiled=ts.transpileModule(source,{compilerOptions:{module:ts.ModuleKind.CommonJS,jsx:ts.JsxEmit.React}}).outputText;
const exports={};
new Function('exports','require',compiled)(exports,name=>name==='react'?{...React,default:React}:name==='lucide-react'?{Copy:()=>null,Check:()=>null,ExternalLink:()=>null}:{StandardFileIcon:()=>null});
const url='https://www.google.com/maps/search/'+ 'thu%20duc'.repeat(60);
const markup=renderToStaticMarkup(React.createElement(exports.MarkdownMessage,{content:`[Quán ăn](${url})\n\n${url}`,preserveContent:true}));
assert.match(markup,/overflow-wrap:anywhere/);
assert.match(markup,/min-width:0/);
assert.match(markup,/max-width:100%/);
assert.ok(markup.includes(`href="${url}"`));
const image=renderToStaticMarkup(React.createElement(exports.MarkdownMessage,{content:'![Món ăn](https://example.com/dish.jpg)',preserveContent:true,allowRemoteImages:true}));
assert.match(image,/<img /);
assert.match(image,/referrerPolicy="no-referrer"/i);
const unsafe=renderToStaticMarkup(React.createElement(exports.MarkdownMessage,{content:'![x](javascript:alert)',preserveContent:true,allowRemoteImages:true}));
assert.doesNotMatch(unsafe,/<img /);
assert.doesNotMatch(unsafe,/href="javascript:/);
if(process.env.TTG_MARKDOWN_RENDER_OUTPUT) fs.writeFileSync(process.env.TTG_MARKDOWN_RENDER_OUTPUT,markup);
console.log('Long links wrap without changing href; opt-in HTTPS images render without referrer');
const repoSource = 'https://api.example.com/search/repositories';
const repoLink = 'https://example.com/team/demo.go';
const repoMarkup = renderToStaticMarkup(React.createElement(exports.MarkdownMessage, {
  content: '1. [team/demo.go](<' + repoLink + '>) · 2026-12-06T00:00:00+07:00 · [Nguồn](<' + repoSource + '>)',
  preserveContent: true,
}));
assert.ok(repoMarkup.includes('href="' + repoLink + '"'));
assert.ok(repoMarkup.includes('href="' + repoSource + '"'));

const format = content => renderToStaticMarkup(React.createElement(exports.MarkdownMessage, {
  content, preserveContent: true, allowRemoteImages: true, linkBareFiles: false,
}));
const photo = 'https://cdn.example.com/news(2026).jpg?width=600';
assert.ok(format('![Ảnh minh họa](' + photo + ')').includes('src="' + photo + '"'));
assert.ok(format('[Bài gốc](<' + photo + '>)').includes('href="' + photo + '"'));
const literal = format('Tiếng Việt\r\n\r\n```xml\r\n<tool_call>Dữ liệu mẫu</tool_call>\r\n```\r\n\r\n<tool_call>JSON nội bộ</tool_call>');
assert.match(literal, /Tiếng Việt/);
assert.match(literal, /<code>&lt;tool_call&gt;Dữ liệu mẫu&lt;\/tool_call&gt;/);
assert.doesNotMatch(literal, /JSON nội bộ/);
assert.match(format('```json\n{"đã nhận": 1}'), /<pre.*<code>.*đã nhận/);
const table = format('| A | B |\n| --- | --- |\n| a\\|b | c |');
assert.match(table, /<table/);
assert.match(table, />a\|b<\/td>/);
assert.match(table, />c<\/td>/);
