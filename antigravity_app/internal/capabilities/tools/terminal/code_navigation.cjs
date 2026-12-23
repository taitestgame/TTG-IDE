'use strict';

const fs = require('node:fs');
const path = require('node:path');
const { spawn } = require('node:child_process');
const { pathToFileURL, fileURLToPath } = require('node:url');

const request = JSON.parse(process.argv[1]);
const maxDocumentBytes = 2 * 1024 * 1024;
const maxItems = 60;
const operations = {
  definition: ['textDocument/definition', 'definitionProvider'],
  references: ['textDocument/references', 'referencesProvider'],
  implementation: ['textDocument/implementation', 'implementationProvider'],
  hover: ['textDocument/hover', 'hoverProvider'],
  document_symbols: ['textDocument/documentSymbol', 'documentSymbolProvider'],
};

function workspacePath(root, absolute) {
  const relative = path.relative(root, absolute);
  if (!relative || path.isAbsolute(relative) || relative.split(path.sep).some(part =>
    part === '..' || ['.git', '.ttgide'].includes(part.toLowerCase()))) return null;
  return relative.split(path.sep).join('/');
}

function location(root, uri, range) {
  if (typeof uri !== 'string' || !uri.startsWith('file:') || !range?.start) return null;
  const relative = workspacePath(root, fs.realpathSync.native(fileURLToPath(uri)));
  if (!relative) return null;
  const { line, character } = range.start;
  if (!Number.isSafeInteger(line) || !Number.isSafeInteger(character) || line < 0 || character < 0) return null;
  return { path: relative, line: line + 1, column: character + 1 };
}

function formatSymbols(root, uri, symbols) {
  const items = [];
  function add(entries, depth) {
    if (!Array.isArray(entries) || depth > 20) return;
    for (const item of entries) {
      if (items.length >= maxItems) return;
      const point = safeLocation(root, item.location?.uri || uri, item.selectionRange || item.location?.range);
      if (point && typeof item.name === 'string') items.push({ name: item.name.slice(0, 200), kind: item.kind, ...point });
      add(item.children, depth + 1);
    }
  }
  add(symbols, 0);
  return { items, limit: maxItems };
}

function safeLocation(root, uri, range) {
  try { return location(root, uri, range); } catch { return null; }
}

function formatResult(action, root, uri, result) {
  if (action === 'document_symbols') return formatSymbols(root, uri, result);
  if (action === 'hover') {
    const values = Array.isArray(result?.contents) ? result.contents : [result?.contents];
    return { text: values.map(value => typeof value === 'string' ? value : value?.value || '').join('\n').slice(0, 4000) };
  }
  const seen = new Set();
  const items = [];
  for (const item of Array.isArray(result) ? result : result ? [result] : []) {
    const point = safeLocation(root, item.targetUri || item.uri, item.targetSelectionRange || item.range);
    if (!point) continue;
    const key = JSON.stringify(point);
    if (!seen.has(key)) items.push(point);
    seen.add(key);
    if (items.length >= maxItems) break;
  }
  return { items, limit: maxItems };
}

async function syntaxOutline(file, source, reason) {
  const moduleDir = path.join(request.packages, '@vscode', 'tree-sitter-wasm');
  const { Parser, Language } = require(moduleDir);
  const grammars = { javascriptreact: 'javascript', typescriptreact: 'tsx' };
  const grammar = grammars[request.language] || request.language;
  const wasm = path.join(moduleDir, 'wasm');
  await Parser.init({ locateFile: name => path.join(wasm, name) });
  const parser = new Parser();
  parser.setLanguage(await Language.load(path.join(wasm, 'tree-sitter-' + grammar + '.wasm')));
  const tree = parser.parse(source);
  const declarations = new Set([
    'class_declaration', 'class_definition', 'function_declaration', 'function_definition',
    'method_declaration', 'method_definition', 'interface_declaration', 'type_alias_declaration',
    'type_spec', 'enum_declaration', 'variable_declarator',
  ]);
  const items = [];
  function visit(node, depth) {
    if (items.length >= maxItems || depth > 100) return;
    const name = declarations.has(node.type) && node.childForFieldName('name');
    if (name) items.push({
      name: name.text.slice(0, 200), kind: node.type, path: file,
      line: name.startPosition.row + 1,
      column: name.startPosition.column + 1,
    });
    for (const child of node.namedChildren) visit(child, depth + 1);
  }
  visit(tree.rootNode, 0);
  tree.delete();
  parser.delete();
  return { accuracy: 'syntax_only', reason, outline: { items, limit: maxItems } };
}

async function queryServer(root, file, source) {
  const { createMessageConnection, StreamMessageReader, StreamMessageWriter } =
    require(path.join(request.packages, 'vscode-jsonrpc', 'node'));
  const rootUri = pathToFileURL(root).href;
  const uri = pathToFileURL(file).href;
  const child = spawn(request.server[0], request.server.slice(1), {
    cwd: root, shell: false, windowsHide: true, stdio: ['pipe', 'pipe', 'pipe'],
  });
  child.stderr.resume();
  const connection = createMessageConnection(new StreamMessageReader(child.stdout), new StreamMessageWriter(child.stdin));
  connection.onRequest('workspace/configuration', params => (params.items || []).map(() => null));
  connection.onRequest('workspace/workspaceFolders', () => [{ uri: rootUri, name: path.basename(root) }]);
  connection.onRequest('workspace/applyEdit', () => ({ applied: false, failureReason: 'Navigation only' }));
  connection.onRequest('window/workDoneProgress/create', () => null);
  connection.listen();
  let timer;
  const stopped = new Promise((_, reject) => {
    child.once('error', error => reject(new Error('Language server launch failed: ' + error.code)));
    child.once('exit', code => reject(new Error('Language server exited: ' + code)));
    timer = setTimeout(() => reject(new Error('Language server query timed out')), 45000);
  });
  const document = { uri };
  let opened = false;
  let initialized = false;
  try {
    const run = async () => {
      const initializationOptions = request.language.includes('script') ? {
        disableAutomaticTypingAcquisition: true,
        // A syntax-only tsserver can answer before the project graph is loaded.
        tsserver: { path: path.join(request.packages, 'typescript', 'lib', 'tsserver.js'), useSyntaxServer: 'never' },
      } : {};
      const init = await connection.sendRequest('initialize', {
        processId: process.pid, rootUri, workspaceFolders: [{ uri: rootUri, name: path.basename(root) }],
        capabilities: { general: { positionEncodings: ['utf-16'] }, workspace: { configuration: true },
          textDocument: { documentSymbol: { hierarchicalDocumentSymbolSupport: true } } },
        initializationOptions,
      });
      if (init.capabilities?.positionEncoding && init.capabilities.positionEncoding !== 'utf-16')
        throw new Error('Language server did not negotiate UTF-16 positions');
      await connection.sendNotification('initialized', {});
      initialized = true;
      await connection.sendNotification('textDocument/didOpen', {
        textDocument: { uri, languageId: request.language, version: 1, text: source },
      });
      opened = true;
      const actions = request.action === 'inspect' ? ['definition', 'references', 'hover'] : [request.action];
      const results = {};
      for (const action of actions) {
        const [method, capability] = operations[action];
        if (!init.capabilities?.[capability]) continue;
        const params = { textDocument: document };
        if (action !== 'document_symbols') params.position = { line: request.line - 1, character: request.column - 1 };
        if (action === 'references') params.context = { includeDeclaration: false };
        results[action] = formatResult(action, root, uri, await connection.sendRequest(method, params));
      }
      return Object.keys(results).length ? { accuracy: 'semantic', results } : null;
    };
    return await Promise.race([run(), stopped]);
  } finally {
    clearTimeout(timer);
    try {
      if (opened) await connection.sendNotification('textDocument/didClose', { textDocument: document });
      if (initialized) {
        let shutdownTimer;
        try {
          await Promise.race([
            connection.sendRequest('shutdown'),
            new Promise(resolve => { shutdownTimer = setTimeout(resolve, 600); }),
          ]);
        } finally {
          clearTimeout(shutdownTimer);
        }
        await connection.sendNotification('exit');
      }
    } catch {
      // The managed job also owns the subprocess tree.
    } finally {
      connection.dispose();
      if (child.exitCode === null && child.signalCode === null) child.kill();
    }
  }
}

async function main() {
  const root = fs.realpathSync.native(request.root);
  const file = fs.realpathSync.native(request.path);
  const relative = workspacePath(root, file);
  if (!relative) throw new Error('Source file is outside the workspace or in an IDE data directory');
  const fd = fs.openSync(file, 'r');
  let source;
  try {
    const stat = fs.fstatSync(fd);
    if (!stat.isFile() || stat.size > maxDocumentBytes) throw new Error('Source file exceeds the 2 MiB navigation limit');
    const bytes = Buffer.alloc(stat.size + 1);
    const count = fs.readSync(fd, bytes);
    if (count > stat.size) throw new Error('Source changed while being read');
    source = new TextDecoder('utf-8', { fatal: true }).decode(bytes.subarray(0, count));
  } finally {
    fs.closeSync(fd);
  }
  if (request.action !== 'document_symbols') {
    const line = source.split(/\r?\n/)[request.line - 1];
    if (line === undefined || request.column > line.length + 1) throw new Error('Navigation position is outside the source');
  }
  const result = request.server && await queryServer(root, file, source);
  const output = result || await syntaxOutline(relative, source,
    request.server ? 'Language server does not support this operation' : 'Language server is unavailable');
  console.log(JSON.stringify({ language: request.language, ...output }));
}

main().catch(error => {
  console.error('Code navigation: ' + error.message);
  process.exitCode = 1;
});
