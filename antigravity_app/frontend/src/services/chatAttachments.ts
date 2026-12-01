import { useRef, useState } from 'react';
import { WailsService } from './wailsBridge';

const maxAttachmentBytes = 20 * 1024 * 1024;
const inlineImageTypes = new Set(['image/png', 'image/jpeg', 'image/webp', 'image/gif', 'image/bmp']);

export function useChatAttachments(session: string, addPaths: (paths: string[]) => void, addImages: (images: string[]) => void) {
  const active = useRef(false);
  const currentSession = useRef(session);
  currentSession.current = session;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const attach = async (files: File[]) => {
    if (!files.length || active.current) return;
    active.current = true;
    setBusy(true);
    setError('');
    const failures: string[] = [];
    try {
      const workspace = await WailsService.getWorkspace();
      const paths: string[] = [];
      const images: string[] = [];
      for (const file of files) {
        try {
          if (file.size > maxAttachmentBytes) throw new Error('vượt giới hạn 20 MiB');
          const data = await new Promise<string>((resolve, reject) => {
            const reader = new FileReader();
            reader.onload = () => resolve(String(reader.result));
            reader.onerror = () => reject(new Error('không đọc được tệp'));
            reader.onabort = () => reject(new Error('đã hủy đọc tệp'));
            reader.readAsDataURL(file);
          });
          if (inlineImageTypes.has(file.type)) images.push(data);
          else paths.push(await WailsService.importChatAttachment(workspace, file.name, data.slice(data.indexOf(',') + 1)));
        } catch (cause) {
          failures.push(`${file.name}: ${cause instanceof Error ? cause.message : String(cause)}`);
        }
      }
      if (workspace !== await WailsService.getWorkspace()) {
        throw new Error('Dự án đã thay đổi. Vui lòng thả lại tệp.');
      }
      if (currentSession.current !== session) return;
      if (paths.length) addPaths(paths);
      if (images.length) addImages(images);
      if (failures.length) setError(failures.join(' · '));
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      active.current = false;
      setBusy(false);
    }
  };
  return { attach, busy, error };
}
