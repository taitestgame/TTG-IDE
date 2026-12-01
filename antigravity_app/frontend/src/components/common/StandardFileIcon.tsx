// ============================================================================
// TỆP: frontend/src/components/common/StandardFileIcon.tsx
// MỤC ĐÍCH: Hiển thị icon tệp tin tiêu chuẩn theo đuôi mở rộng (ts, py, go, md, pdf, docx, json, sql...).
// LIÊN KẾT: Dùng trong FileExplorer, danh sách tệp đính kèm và kết quả tìm kiếm tệp.
// ============================================================================

import React, { useState } from 'react';
import { Archive, File, FileCheck2, Folder, Monitor, ScrollText } from 'lucide-react';

const utilityIcons = {
  archive: { icon: Archive, color: 'var(--ttg-file-archive)' },
  checksum: { icon: FileCheck2, color: 'var(--ttg-file-checksum)' },
  log: { icon: ScrollText, color: 'var(--ttg-file-log)' },
  application: { icon: Monitor, color: 'var(--ttg-file-log)' },
};

const utilityExtensions = new Map<string, keyof typeof utilityIcons>([
  ...['zip', '7z', 'rar', 'tar', 'gz', 'tgz', 'bz2', 'xz'].map(ext => [ext, 'archive'] as const),
  ...['sha1', 'sha256', 'sha512', 'md5'].map(ext => [ext, 'checksum'] as const),
  ['log', 'log'],
  ['exe', 'application'],
  ['msi', 'application'],
]);

// [StandardFileIconProps] Tác dụng: Giao diện (interface) định nghĩa hợp đồng phương thức cho standard tệp tin biểu tượng (Icon) props | Liên kết: frontend/src/components/common/StandardFileIcon.tsx.
interface StandardFileIconProps {
  filename?: string;
  isFolder?: boolean;
  isOpen?: boolean;
  size?: number;
  className?: string;
  style?: React.CSSProperties;
}

const FOLDER_MAP: Record<string, string> = {
  layout: 'folder-layout.svg',
  layouts: 'folder-layout.svg',
  services: 'folder-services.svg',
  service: 'folder-services.svg',
  components: 'folder-src.svg',
  component: 'folder-src.svg',
  common: 'folder-green.svg',
  editor: 'folder-orange.svg',
  filetree: 'folder-green.svg',
  terminal: 'folder-green.svg',
  types: 'folder-sky.svg',
  type: 'folder-sky.svg',
  modes: 'folder.svg',
  mode: 'folder.svg',
  api: 'folder-services.svg',
  apis: 'folder-services.svg',
  deepapi: 'folder-purple.svg',
  app: 'folder-app.svg',
  src: 'folder-src.svg',
  routes: 'folder-router.svg',
  router: 'folder-router.svg',
  hooks: 'folder-hooks.svg',
  models: 'folder-models.svg',
  model: 'folder-models.svg',
  utils: 'folder-utils.svg',
  util: 'folder-utils.svg',
  helpers: 'folder-helpers.svg',
  helper: 'folder-helpers.svg',
  assets: 'folder-assets.svg',
  images: 'folder-images.svg',
  icons: 'folder-images.svg',
  config: 'folder-config.svg',
  configs: 'folder-config.svg',
  db: 'folder-database.svg',
  database: 'folder-database.svg',
  storage: 'folder-database.svg',
  sqlite: 'folder-database.svg',
  internal: 'folder-core.svg',
  core: 'folder-core.svg',
  tools: 'folder-orange-code.svg',
  wailsjs: 'folder-sky-code.svg',
};

const FILE_MAP: Record<string, string> = {
  'package.json': 'npm.svg',
  'package-lock.json': 'npm.svg',
  'tsconfig.json': 'tsconfig.svg',
  'tsconfig.node.json': 'tsconfig.svg',
  'vite.config.ts': 'vite.svg',
  'vite.config.js': 'vite.svg',
  'tailwind.config.js': 'tailwind.svg',
  'tailwind.config.ts': 'tailwind.svg',
  'postcss.config.js': 'postcss.svg',
  'index.html': 'code-orange.svg',
  'dockerfile': 'docker.svg',
  'docker-compose.yml': 'docker.svg',
  'makefile': 'code-gray.svg',
  '.gitignore': 'git.svg',
  '.gitattributes': 'git.svg',
  '.env': 'brackets-yellow.svg',
  '.env.local': 'brackets-yellow.svg',
  '.env.production': 'brackets-yellow.svg',
  'readme.md': 'markdown.svg',
  'go.mod': 'go-mod.svg',
  'go.sum': 'go-mod.svg',
  'license': 'license.svg',
};

const EXTENSION_MAP: Record<string, string> = {
  tsx: 'react-ts.svg',
  jsx: 'react.svg',
  ts: 'ts.svg',
  js: 'js.svg',
  mjs: 'js.svg',
  cjs: 'js.svg',
  css: 'brackets-sky.svg',
  scss: 'sass.svg',
  sass: 'sass.svg',
  less: 'brackets-sky.svg',
  json: 'brackets-yellow.svg',
  html: 'code-orange.svg',
  htm: 'code-orange.svg',
  py: 'python.svg',
  pyw: 'python.svg',
  ipynb: 'notebook.svg',
  go: 'go.svg',
  md: 'markdown.svg',
  markdown: 'markdown.svg',
  txt: 'text.svg',
  svg: 'svg.svg',
  png: 'image.svg',
  jpg: 'image.svg',
  jpeg: 'image.svg',
  webp: 'image.svg',
  gif: 'gif.svg',
  ico: 'image.svg',
  yml: 'yaml.svg',
  yaml: 'yaml.svg',
  toml: 'brackets-orange.svg',
  sh: 'shell.svg',
  bash: 'shell.svg',
  bat: 'shell.svg',
  ps1: 'code-blue.svg',
  sql: 'database.svg',
  db: 'database.svg',
  lock: 'lock.svg',
  rs: 'rust.svg',
  c: 'c.svg',
  cpp: 'cplus.svg',
  h: 'h.svg',
  hpp: 'cplus.svg',
  java: 'java.svg',
  pdf: 'pdf.svg',
  doc: 'text.svg',
  docx: 'text.svg',
  rtf: 'text.svg',
  csv: 'database.svg',
  xls: 'database.svg',
  xlsx: 'database.svg',
  ppt: 'notebook.svg',
  pptx: 'notebook.svg',
  mp3: 'audio.svg',
  wav: 'audio.svg',
  mp4: 'video.svg',
  webm: 'video.svg',
  vue: 'vue.svg',
  dart: 'dart.svg',
  swift: 'swift.svg',
};

export const StandardFileIcon: React.FC<StandardFileIconProps> = ({
  filename = '',
  isFolder = false,
  isOpen = false,
  size = 15,
  className = '',
  style = {},
}) => {
  const [failedPath, setFailedPath] = useState('');
  const trimmed = (filename || '').trim();
  const clean = trimmed.replace(/^[/\\]+|[/\\]+$/g, '');
  const isDir = isFolder || /[/\\]$/.test(trimmed) || clean === '.' || clean === '..';
  const baseName = clean.split(/[/\\]/).filter(Boolean).pop() || clean;
  const lowerBase = baseName.toLowerCase();
  const extension = lowerBase.includes('.') ? lowerBase.split('.').pop()! : '';
  const utility = isDir ? undefined : utilityExtensions.get(extension);
  const fixedSize = { flexShrink: 0, ...style };

  if (utility) {
    const { icon: Icon, color } = utilityIcons[utility];
    return <Icon aria-hidden="true" size={size} strokeWidth={1.7} className={className} style={{ color, ...fixedSize }} />;
  }

  let iconPath = '';
  if (isDir) {
    const matched = FOLDER_MAP[lowerBase];
    if (matched) {
      iconPath = `/icons/folders/${matched}`;
    } else {
      iconPath = isOpen ? '/icons/folders/folder-open.svg' : '/icons/folders/folder.svg';
    }
  } else {
    const exactMatch = FILE_MAP[lowerBase];
    if (exactMatch) {
      iconPath = `/icons/files/${exactMatch}`;
    } else {
      const extMatch = Object.prototype.hasOwnProperty.call(EXTENSION_MAP, extension) ? EXTENSION_MAP[extension] : undefined;
      if (extMatch) {
        iconPath = `/icons/files/${extMatch}`;
      } else {
        const Icon = ['cxx', 'cs', 'php', 'rb', 'kt', 'svelte'].includes(extension) ? null : File;
        if (Icon) return <Icon aria-hidden="true" size={size} strokeWidth={1.7} className={className} style={fixedSize} />;
        iconPath = '/icons/files/code-gray.svg';
      }
    }
  }

  if (failedPath === iconPath) {
    const Fallback = isDir ? Folder : File;
    return <Fallback aria-hidden="true" size={size} strokeWidth={1.7} className={className} style={fixedSize} />;
  }

  return (
    <img
      src={iconPath}
      width={size}
      height={size}
      alt=""
      draggable={false}
      onError={() => setFailedPath(iconPath)}
      className={className}
      style={{
        display: 'inline-block',
        verticalAlign: 'middle',
        flexShrink: 0,
        userSelect: 'none',
        objectFit: 'contain',
        ...style,
      }}
    />
  );
};
