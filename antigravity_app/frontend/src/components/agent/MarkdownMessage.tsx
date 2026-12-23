// ============================================================================
// TỆP: frontend/src/components/agent/MarkdownMessage.tsx
// MỤC ĐÍCH: Trình render nội dung văn bản Markdown hỗ trợ highlight cú pháp code, khối KaTeX math, bảng và trích dẫn tệp.
// LIÊN KẾT: Được sử dụng ở toàn bộ các khung hiển thị tin nhắn (AgentChatPanel, VibeMode, AssistantWindow).
// ============================================================================

import React, { useState } from 'react';
import { Copy, Check, ExternalLink } from 'lucide-react';
import { StandardFileIcon } from '../common/StandardFileIcon';

function stripAgentProtocol(text: string): string {
  return text
    .replace(/<tool_call>[\s\S]*?(?:<\/tool_call>|$)/gi, '')
    .replace(/<[｜|]DSML[｜|][\s\S]*?(?:<\/[｜|]DSML[｜|][^>]*>|$)/gi, '')
    .replace(/<function=[\s\S]*?(?:<\/function>|$)/gi, '')
    .replace(/<\/?(?:[｜|]DSML[｜|]|tool_call\b|tool\b|function\b|invoke\b)[^>]*>/gi, '');
}

// [MarkdownMessageProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho markdown tin nhắn hội thoại props | Liên kết: frontend/src/components/agent/MarkdownMessage.tsx.
interface MarkdownMessageProps {
  content: string;
  onOpenFile?: (path: string, line?: number) => void;
  onOpenUrl?: (url: string) => void;
  sender?: 'user' | 'agent';
  preserveContent?: boolean;
  plain?: boolean;
  emphasizeLead?: boolean;
  allowRemoteImages?: boolean;
  linkBareFiles?: boolean;
}

function MarkdownPhoto({src,alt,onOpen}:{src:string;alt:string;onOpen?: (url:string)=>void}) {
  const [failed,setFailed]=useState(false);
  return <span style={{display:'inline-block',maxWidth:'100%',minWidth:0}}>
    {!failed&&<img src={src} alt={alt} loading="lazy" referrerPolicy="no-referrer" onError={()=>setFailed(true)} style={{display:'block',maxWidth:'100%',maxHeight:320,objectFit:'contain',borderRadius:8}}/>}
    <a href={src} style={{overflowWrap:'anywhere'}} onClick={e=>{if(onOpen){e.preventDefault();onOpen(src)}}}>{failed?'Không tải được ảnh — ':''}{alt||'Mở nguồn ảnh'}</a>
  </span>;
}

// [CodeBlock] Tác dụng: Component/Hàm giao diện xử lý code block | Liên kết: frontend/src/components/agent/MarkdownMessage.tsx.
const CodeBlock: React.FC<{ code: string; language: string }> = ({ code, language }) => {
  const [copied, setCopied] = useState(false);

  const handleCopy = (e: React.MouseEvent) => {
    e.stopPropagation();
    navigator.clipboard.writeText(code);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  };

  const displayLang = (language || 'code').trim().toUpperCase();

  return (
    <div
      style={{
        margin: '10px 0',
        borderRadius: '6px',
        border: '1px solid #27272a',
        background: '#121215',
        overflow: 'hidden',
        boxShadow: '0 2px 8px rgba(0, 0, 0, 0.25)',
      }}
    >
      {/* Code Header Bar */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          padding: '6px 12px',
          background: '#18181b',
          borderBottom: '1px solid #27272a',
          fontSize: '11px',
          fontWeight: 600,
          color: '#a1a1aa',
          userSelect: 'none',
        }}
      >
        <span>{displayLang}</span>
        <button
          onClick={handleCopy}
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: '4px',
            background: 'transparent',
            border: 'none',
            color: copied ? '#22c55e' : '#a1a1aa',
            fontSize: '11px',
            fontWeight: 500,
            cursor: 'pointer',
            padding: '2px 6px',
            borderRadius: '4px',
            transition: 'all 0.15s ease',
          }}
          className="hover:bg-zinc-800 hover:text-white"
          title="Sao chép đoạn mã"
        >
          {copied ? <Check size={12} /> : <Copy size={12} />}
          <span>{copied ? 'Đã sao chép' : 'Sao chép'}</span>
        </button>
      </div>

      {/* Code Content */}
      <pre
        className="selectable-text"
        style={{
          margin: 0,
          padding: '12px 14px',
          overflowX: 'auto',
          fontFamily: "'Cascadia Code', 'Fira Code', Consolas, monospace",
          fontSize: '12.5px',
          lineHeight: '1.55',
          color: '#e4e4e7',
          background: '#121215',
          userSelect: 'text',
        }}
      >
        <code>{code}</code>
      </pre>
    </div>
  );
};

// [MarkdownMessage] Tác dụng: Component/Hàm giao diện xử lý markdown tin nhắn hội thoại | Liên kết: frontend/src/components/agent/MarkdownMessage.tsx.
export const MarkdownMessage: React.FC<MarkdownMessageProps> = ({ content, onOpenFile, onOpenUrl, sender = 'agent', preserveContent = false, plain = false, emphasizeLead = false, allowRemoteImages = false, linkBareFiles = true }) => {
  if (!content) return null;

  let raw = content;

  // Clean scratchpad headers if any, without replacing with hardcoded text
  if (!preserveContent && sender === 'agent' && (raw.includes('Objective') || raw.includes('Work State') || raw.includes('Important Details') || raw.includes('Relevant Files'))) {
    const useful: string[] = [];
    let skip = false;
    for (const l of raw.split('\n')) {
      const t = l.trim();
      const cleanHead = t.replace(/^#+\s*|\*+\s*|-\s*|•\s*/g, '').toLowerCase();
      if (
        cleanHead.startsWith('objective') || cleanHead.startsWith('work state') || cleanHead.startsWith('next move') ||
        cleanHead.startsWith('important details') || cleanHead.startsWith('relevant files') ||
        cleanHead.startsWith('completed') || cleanHead.startsWith('active') || cleanHead.startsWith('blocked')
      ) {
        skip = true;
        continue;
      }
      if (t.startsWith('## ') && !t.includes('Objective') && !t.includes('Work State') && !t.includes('Details') && !t.includes('Files')) {
        skip = false;
      }
      if (!skip) useful.push(l);
    }
    const filtered = useful.join('\n').trim();
    if (filtered.length > 0) {
      raw = filtered;
    }
  }

  // Helper to check if string looks like a source / project / document file
  const isFilePath = (str: string): boolean => {
    const s = str.trim();
    if (!s || s.includes(' ') || s.length < 3) return false;
    return /\.(?:py|go|ts|tsx|js|jsx|html|css|json|md|txt|sql|yaml|yml|toml|sh|bat|rs|c|cpp|h|png|jpg|jpeg|svg|webp|gif|lua|proto|docx|doc|pdf|xlsx|xls|pptx|ppt|csv|zip|rar|7z|mp3|mp4|wav)$/i.test(s);
  };

  // Parse inline elements (bold, inline code, @filename, URLs, file badges)
  const renderInline = (text: string): React.ReactNode => {
    // Regex matches: @file.ext, `code`, **bold**, [text](url), raw URLs, standalone file.ext
    const tokenRegex = /(!?\[[^\]\r\n]*\]\((?:<[^<>\r\n]+>|(?:[^()\r\n]|\([^()\r\n]*\))+)\)|@[a-zA-Z0-9_\-\.\/\\]+\.[a-zA-Z0-9]+|`[^`]+`|\*\*[^*]+\*\*|https?:\/\/[^\s<>"]+|\b[a-zA-Z0-9_\-/\\]+\.(?:py|go|ts|tsx|js|jsx|html|css|json|md|txt|sql|yaml|yml|toml|sh|bat|rs|c|cpp|h|docx|doc|pdf|xlsx|xls|pptx|ppt|csv|zip|rar|7z|png|jpg|jpeg|svg|webp|gif|mp3|mp4|wav)\b)/g;
    const parts = text.split(tokenRegex);

    return parts.map((part, idx) => {
      if (!part) return null;

      const image = part.match(/^!\[([^\]]*)\]\((.*)\)$/);
      if (image) {
        const url = image[2].trim().replace(/^<([^<>]+)>$/, '$1');
        if (!/^https?:\/\/[^\s]+$/i.test(url)) return <React.Fragment key={idx}>{image[1]}</React.Fragment>;
        if (allowRemoteImages && /^https:\/\//i.test(url)) return <MarkdownPhoto key={idx} src={url} alt={image[1]} onOpen={onOpenUrl}/>;
        return <a key={idx} href={url} style={{overflowWrap:'anywhere'}} onClick={e=>{if(onOpenUrl){e.preventDefault();onOpenUrl(url)}}}>{image[1]||'Mở nguồn ảnh'}</a>;
      }

      // Clickable raw HTTP / HTTPS URLs (e.g. http://localhost:5173/ or https://...)
      if (/^https?:\/\//i.test(part)) {
        return (
          <a
            key={idx}
            href={part}
            onClick={(e) => {
              e.preventDefault();
              e.stopPropagation();
              if (onOpenUrl) {
                onOpenUrl(part);
              } else {
              const w = window as any;
              if (w.runtime && w.runtime.BrowserOpenURL) {
                w.runtime.BrowserOpenURL(part);
              } else {
                window.open(part, '_blank');
              }
              }
            }}
            style={{
              color: '#38bdf8',
              textDecoration: 'underline',
              cursor: 'pointer',
              display: 'inline-flex',
              maxWidth: '100%',
              minWidth: 0,
              overflowWrap: 'anywhere',
              alignItems: 'center',
              gap: '3px',
              verticalAlign: 'middle',
              fontWeight: 500,
            }}
            className="hover:text-sky-300"
            title={`Mở liên kết trong trình duyệt: ${part}`}
          >
            <span style={{minWidth:0,overflowWrap:'anywhere'}}>{part}</span>
            <ExternalLink aria-hidden="true" size={12} style={{ verticalAlign: 'middle', flexShrink: 0 }} />
          </a>
        );
      }

      // Clickable @filename link (clean, no box border)
      if (part.startsWith('@') && part.includes('.')) {
        const cleanName = part.slice(1);
        return (
          <span
            key={idx}
            onClick={(e) => {
              e.stopPropagation();
              onOpenFile?.(cleanName);
            }}
            style={{
              color: '#38bdf8',
              fontWeight: 500,
              fontSize: '12.5px',
              cursor: onOpenFile ? 'pointer' : 'default',
              margin: '0 2px',
              fontFamily: "'Cascadia Code', monospace",
            }}
            className="hover:underline"
            title={`Nhấn để mở ${cleanName} trong editor`}
          >
            @{cleanName}
          </span>
        );
      }

      // Inline code `code` (clean and subtle, clickable when referencing a file)
      if (part.startsWith('`') && part.endsWith('`') && part.length >= 2) {
        const rawCode = part.slice(1, -1).trim();
        const clickableFile = Boolean(onOpenFile && linkBareFiles && isFilePath(rawCode));
        return (
          <code
            key={idx}
            onClick={clickableFile ? (e) => {
              e.stopPropagation();
              onOpenFile?.(rawCode);
            } : undefined}
            title={clickableFile ? `Nhấn để mở tệp ${rawCode}` : undefined}
            style={{
              background: 'rgba(255, 255, 255, 0.06)',
              borderRadius: '3px',
              padding: '1px 5px',
              fontFamily: "'Cascadia Code', monospace",
              fontSize: '12px',
              color: plain ? '#d1d5db' : '#38bdf8',
              margin: '0 2px',
              wordBreak: 'break-all',
              overflowWrap: 'break-word',
              cursor: clickableFile ? 'pointer' : 'default',
              textDecoration: clickableFile ? 'underline' : 'none',
              textUnderlineOffset: '2px',
            }}
          >
            {rawCode}
          </code>
        );
      }

      // Standalone filename match without backticks (only in agent responses, clean plain link with no pill border)
      if (sender === 'agent' && !plain && linkBareFiles && isFilePath(part.trim())) {
        const cleanFile = part.trim();
        return (
          <span
            key={idx}
            onClick={(e) => {
              e.stopPropagation();
              onOpenFile?.(cleanFile);
            }}
            style={{
              color: '#38bdf8',
              fontWeight: 500,
              fontSize: '12.5px',
              cursor: onOpenFile ? 'pointer' : 'default',
              margin: '0 2px',
              fontFamily: "'Cascadia Code', monospace",
            }}
            className="hover:underline"
            title={`Nhấn để mở tệp ${cleanFile} trong editor`}
          >
            {cleanFile}
          </span>
        );
      }

      // Bold **bold text**
      if (part.startsWith('**') && part.endsWith('**') && part.length >= 4) {
        return (
          <strong key={idx} style={{ fontWeight: 600, color: '#ffffff' }}>
            {renderInline(part.slice(2, -2))}
          </strong>
        );
      }

      // Markdown links [label](url) (clean, no box border)
      const linkMatch = part.match(/^\[(.*?)\]\((.*?)\)$/);
      if (linkMatch) {
        const label = linkMatch[1];
        const target = linkMatch[2].trim().replace(/^<([^<>]+)>$/, '$1');
        const isWeb = /^https?:\/\//i.test(target);
        const isFile = !isWeb && (
          target.startsWith('file://') ||
          isFilePath(target.replace(/^file:\/\/\/?/, '').split('#')[0]) ||
          (linkBareFiles && !target && isFilePath(label))
        );

        if (isFile) {
          const cleanPath = target.replace(/^file:\/\/\/?/, '').split('#')[0] || label;
          const lineMatch = target.match(/#L(\d+)/);
          const lineNum = lineMatch ? parseInt(lineMatch[1], 10) : undefined;
          return (
            <span
              key={idx}
              onClick={(e) => {
                e.stopPropagation();
                onOpenFile?.(cleanPath, lineNum);
              }}
              style={{
                color: '#38bdf8',
                fontWeight: 500,
                fontSize: '12.5px',
                cursor: onOpenFile ? 'pointer' : 'default',
                margin: '0 2px',
                fontFamily: "'Cascadia Code', monospace",
              }}
              className="hover:underline"
              title={`Nhấn để mở tệp ${cleanPath} trong editor`}
            >
              {label}
            </span>
          );
        }

        if (!isWeb) return <React.Fragment key={idx}>{label}</React.Fragment>;

        return (
          <a
            key={idx}
            href={target}
            onClick={(e) => {
              e.preventDefault();
              e.stopPropagation();
              if (onOpenUrl) {
                onOpenUrl(target);
              } else {
              const w = window as any;
              if (w.runtime && w.runtime.BrowserOpenURL) {
                w.runtime.BrowserOpenURL(target);
              } else {
                window.open(target, '_blank');
              }
              }
            }}
            style={{
              color: '#38bdf8',
              textDecoration: 'underline',
              cursor: 'pointer',
              display: 'inline-flex',
              maxWidth: '100%',
              minWidth: 0,
              overflowWrap: 'anywhere',
              alignItems: 'center',
              gap: '3px',
              verticalAlign: 'middle',
              fontWeight: 500,
            }}
            className="hover:text-sky-300"
            title={`Mở liên kết trong trình duyệt: ${target}`}
          >
            <span style={{minWidth:0,overflowWrap:'anywhere'}}>{label}</span>
            <ExternalLink aria-hidden="true" size={12} style={{ verticalAlign: 'middle', flexShrink: 0 }} />
          </a>
        );
      }

      return <React.Fragment key={idx}>{part}</React.Fragment>;
    });
  };

  // Split content by code blocks ```lang ... ```
  const codeBlockRegex = /^```([a-zA-Z0-9_+-]*)[ \t]*\r?\n([\s\S]*?)(?:^```[ \t]*(?=\r?$)|(?![\s\S]))/gm;
  const elements: React.ReactNode[] = [];
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let leadEmphasized = false;

  const processTextBlocks = (text: string, keyPrefix: string) => {
    const prose = sender === 'agent' ? stripAgentProtocol(text) : text;
    const lines = prose.split(/\r?\n/);
    const nodes: React.ReactNode[] = [];
    let currentParagraph: string[] = [];

    const flushParagraph = () => {
      if (currentParagraph.length > 0) {
        const pText = currentParagraph.join('\n');
        nodes.push(
          <div
            key={`${keyPrefix}_p_${nodes.length}`}
            style={{
              margin: sender === 'user' ? '0' : '4px 0',
              lineHeight: emphasizeLead ? '1.7' : '1.65',
              ...(emphasizeLead && !leadEmphasized ? { fontSize: '15.5px', fontWeight: 600, color: '#f4f4f5' } : {}),
              whiteSpace: 'pre-wrap',
            }}
          >
            {renderInline(pText)}
          </div>
        );
        if (emphasizeLead) leadEmphasized = true;
        currentParagraph = [];
      }
    };

    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      const trimmed = line.trim();

      // Highlighted Status Line (e.g. ✅, ⚡, ❌, 🎉)
      if (trimmed.startsWith('✅') || trimmed.startsWith('⚡') || trimmed.startsWith('❌') || trimmed.startsWith('🎉')) {
        flushParagraph();
        nodes.push(
          <div
            key={`${keyPrefix}_status_${i}`}
            style={{
              fontSize: '13.5px',
              fontWeight: 700,
              color: '#ffffff',
              margin: '8px 0 4px 0',
              lineHeight: '1.6',
            }}
          >
            {renderInline(trimmed)}
          </div>
        );
        continue;
      }

      // Heading 1 (# ...)
      if (trimmed.startsWith('# ')) {
        flushParagraph();
        nodes.push(
          <h1
            key={`${keyPrefix}_h1_${i}`}
            style={{
              fontSize: '16px',
              fontWeight: 700,
              color: '#ffffff',
              margin: '12px 0 6px 0',
              paddingBottom: '4px',
              borderBottom: '1px solid #27272a',
            }}
          >
            {renderInline(trimmed.slice(2))}
          </h1>
        );
        continue;
      }

      // Heading 2 (## ...)
      if (trimmed.startsWith('## ')) {
        flushParagraph();
        nodes.push(
          <h2
            key={`${keyPrefix}_h2_${i}`}
            style={{
              fontSize: '14.5px',
              fontWeight: 600,
              color: '#ffffff',
              margin: '10px 0 4px 0',
            }}
          >
            {renderInline(trimmed.slice(3))}
          </h2>
        );
        continue;
      }

      // Heading 3 (### ...)
      if (trimmed.startsWith('### ')) {
        flushParagraph();
        nodes.push(
          <h3
            key={`${keyPrefix}_h3_${i}`}
            style={{
              fontSize: '13.5px',
              fontWeight: 600,
              color: '#f4f4f5',
              margin: '8px 0 3px 0',
            }}
          >
            {renderInline(trimmed.slice(4))}
          </h3>
        );
        continue;
      }

      // Markdown Table: detects | Header 1 | Header 2 | followed by |---|---|
      const isTableRow = (str: string) => {
        const s = str.trim();
        return s.startsWith('|') || (s.includes('|') && s.endsWith('|')) || (s.split('|').length >= 3);
      };
      const isTableSeparator = (str: string) => {
        const s = str.trim();
        return /^[\|\s:\-]+$/.test(s) && s.includes('-') && s.includes('|');
      };

      if (isTableRow(trimmed) && i + 1 < lines.length && isTableSeparator(lines[i + 1])) {
        flushParagraph();
        const headerRow = trimmed;
        const alignRow = lines[i + 1].trim();
        const dataRows: string[] = [];
        let j = i + 2;
        while (j < lines.length && lines[j].trim() && isTableRow(lines[j])) {
          dataRows.push(lines[j].trim());
          j++;
        }

        const parseCells = (rowStr: string) => {
          let s = rowStr.trim();
          if (s.startsWith('|')) s = s.slice(1);
          if (s.endsWith('|')) s = s.slice(0, -1);
          return s.split(/(?<!\\)\|/).map(c => c.replace(/\\\|/g, '|').trim());
        };

        const headers = parseCells(headerRow);
        const alignments = parseCells(alignRow).map((cell) => {
          const left = cell.startsWith(':');
          const right = cell.endsWith(':');
          if (left && right) return 'center';
          if (right) return 'right';
          return 'left';
        });

        nodes.push(
          <div
            key={`${keyPrefix}_tbl_${i}`}
            style={{
              margin: '12px 0',
              overflowX: 'auto',
              borderRadius: '8px',
              border: '1px solid #27272a',
              background: '#121215',
              boxShadow: '0 2px 8px rgba(0,0,0,0.3)',
            }}
          >
            <table style={{ width: '100%', borderCollapse: 'collapse', textAlign: 'left', fontSize: '12.5px' }}>
              <thead>
                <tr style={{ background: '#18181b', borderBottom: '1px solid #3f3f46' }}>
                  {headers.map((h, hIdx) => (
                    <th
                      key={hIdx}
                      style={{
                        padding: '9px 14px',
                        fontWeight: 600,
                        color: '#f4f4f5',
                        textAlign: (alignments[hIdx] as any) || 'left',
                        borderRight: hIdx < headers.length - 1 ? '1px solid #27272a' : 'none',
                      }}
                    >
                      {renderInline(h)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {dataRows.map((dRow, rIdx) => {
                  const cells = parseCells(dRow);
                  const isEven = rIdx % 2 === 0;
                  return (
                    <tr
                      key={rIdx}
                      style={{
                        background: isEven ? '#121215' : '#16161a',
                        borderBottom: rIdx < dataRows.length - 1 ? '1px solid #27272a' : 'none',
                      }}
                      className="hover:bg-white/[0.04]"
                    >
                      {headers.map((_, cIdx) => (
                        <td
                          key={cIdx}
                          style={{
                            padding: '8px 14px',
                            color: '#e4e4e7',
                            textAlign: (alignments[cIdx] as any) || 'left',
                            borderRight: cIdx < headers.length - 1 ? '1px solid #27272a' : 'none',
                            lineHeight: '1.5',
                          }}
                        >
                          {renderInline(cells[cIdx] || '')}
                        </td>
                      ))}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        );

        i = j - 1;
        continue;
      }

      // List item (- or * or numbered 1.)
      const listMatch = trimmed.match(/^([-*]|\d+\.)\s+(.*)$/);
      if (listMatch) {
        flushParagraph();
        nodes.push(
          <div
            key={`${keyPrefix}_li_${i}`}
            style={{
              display: 'flex',
              alignItems: 'flex-start',
              gap: '8px',
              margin: '3px 0',
              paddingLeft: '6px',
              lineHeight: '1.6',
            }}
          >
            <span style={{ color: '#71717a', flexShrink: 0, userSelect: 'none' }}>
              {listMatch[1].endsWith('.') ? listMatch[1] : '•'}
            </span>
            <div style={{ flex: 1, minWidth: 0 }}>{renderInline(listMatch[2])}</div>
          </div>
        );
        continue;
      }

      // Empty line -> paragraph separator
      if (!trimmed) {
        flushParagraph();
        continue;
      }

      currentParagraph.push(line);
    }

    flushParagraph();
    return nodes;
  };

  while ((match = codeBlockRegex.exec(raw)) !== null) {
    if (match.index > lastIndex) {
      const textChunk = raw.slice(lastIndex, match.index);
      elements.push(...processTextBlocks(textChunk, `text_${lastIndex}`));
    }
    const lang = match[1] || '';
    const code = match[2];
    elements.push(<CodeBlock key={`code_${match.index}`} language={lang} code={code} />);
    lastIndex = codeBlockRegex.lastIndex;
  }

  if (lastIndex < raw.length) {
    const textChunk = raw.slice(lastIndex);
    elements.push(...processTextBlocks(textChunk, `text_${lastIndex}`));
  }

  return (
    <div
      className="markdown-content selectable-text"
      style={{
        width: '100%',
        maxWidth: '100%',
        minWidth: 0,
        overflowWrap: 'anywhere',
        color: plain ? '#9ca3af' : (sender === 'agent' ? '#e4e4e7' : '#f4f4f5'),
        fontSize: plain ? '12px' : emphasizeLead ? '14.5px' : '13px',
        lineHeight: plain ? '1.5' : emphasizeLead ? '1.7' : '1.6',
        userSelect: 'text',
      }}
    >
      {elements}
    </div>
  );
};
