import { useEffect, useState } from 'react';

const preferencesKey = 'ttgide.wallpaper.appearance';
const storeName = 'appearance';
export const wallpaperDefaults = { dim: 48, blur: 14 };
export type WallpaperPreferences = typeof wallpaperDefaults;
type WallpaperImage = { blob: Blob; name: string };

export function normalizeWallpaperPreferences(value: Partial<WallpaperPreferences> = {}): WallpaperPreferences {
  const bounded = (input: number | undefined, fallback: number, min: number, max: number) =>
    typeof input === 'number' && Number.isFinite(input) ? Math.min(max, Math.max(min, Math.round(input))) : fallback;
  return { dim: bounded(value.dim, wallpaperDefaults.dim, 15, 85), blur: bounded(value.blur, wallpaperDefaults.blur, 4, 30) };
}

export function wallpaperDimensions(width: number, height: number) {
  const scale = Math.min(1, 2560 / Math.max(width, height));
  return { width: Math.max(1, Math.round(width * scale)), height: Math.max(1, Math.round(height * scale)) };
}

async function imageStorage(mode: IDBTransactionMode, image?: WallpaperImage | null): Promise<WallpaperImage | null> {
  const database = await new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open('ttgide-appearance', 1);
    request.onupgradeneeded = () => request.result.createObjectStore(storeName);
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
  try {
    return await new Promise((resolve, reject) => {
      const transaction = database.transaction(storeName, mode);
      const store = transaction.objectStore(storeName);
      const request = mode === 'readonly' ? store.get('wallpaper')
        : image ? store.put(image, 'wallpaper') : store.delete('wallpaper');
      transaction.oncomplete = () => resolve(mode === 'readonly' ? request.result ?? null : image ?? null);
      transaction.onabort = () => reject(transaction.error);
    });
  } finally {
    database.close();
  }
}

async function prepareWallpaper(file: File): Promise<WallpaperImage> {
  if (!/^image\/(png|jpeg|webp)$/i.test(file.type)) throw new Error('Chọn ảnh PNG, JPEG hoặc WebP.');
  if (file.size > 20 * 1024 * 1024) throw new Error('Chọn ảnh nhỏ hơn 20 MB.');
  const bitmap = await createImageBitmap(file);
  try {
    const size = wallpaperDimensions(bitmap.width, bitmap.height);
    const canvas = document.createElement('canvas');
    canvas.width = size.width;
    canvas.height = size.height;
    const context = canvas.getContext('2d');
    if (!context) throw new Error('Không thể xử lý ảnh trên thiết bị này.');
    context.drawImage(bitmap, 0, 0, size.width, size.height);
    const blob = await new Promise<Blob>((resolve, reject) =>
      canvas.toBlob(result => result ? resolve(result) : reject(new Error('Không thể lưu ảnh đã chọn.')), 'image/webp', 0.88));
    return { blob, name: file.name };
  } finally {
    bitmap.close();
  }
}

function loadPreferences() {
  try {
    return normalizeWallpaperPreferences(JSON.parse(localStorage.getItem(preferencesKey) ?? '{}') ?? {});
  } catch {
    return wallpaperDefaults;
  }
}

export function useWallpaper() {
  const [preferences, setPreferences] = useState(loadPreferences);
  const [image, setImage] = useState<WallpaperImage | null>(null);
  const [imageUrl, setImageUrl] = useState('');
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    let active = true;
    void imageStorage('readonly').then(saved => {
      if (active) setImage(saved);
    }).catch(() => {
      if (active) setError('Không thể đọc hình nền đã lưu.');
    }).finally(() => {
      if (active) setBusy(false);
    });
    return () => { active = false; };
  }, []);

  useEffect(() => {
    if (!image) {
      setImageUrl('');
      return;
    }
    const url = URL.createObjectURL(image.blob);
    setImageUrl(url);
    return () => URL.revokeObjectURL(url);
  }, [image]);

  const updatePreferences = (patch: Partial<WallpaperPreferences>) => {
    const next = normalizeWallpaperPreferences({ ...preferences, ...patch });
    setPreferences(next);
    try {
      localStorage.setItem(preferencesKey, JSON.stringify(next));
    } catch {
      setError('Không thể lưu tuỳ chỉnh giao diện.');
    }
  };

  const changeImage = async (file?: File) => {
    setBusy(true);
    setError('');
    try {
      const next = file ? await prepareWallpaper(file) : null;
      await imageStorage('readwrite', next);
      setImage(next);
    } catch (cause) {
      setError(cause instanceof Error && cause.name === 'Error' ? cause.message : 'Không thể mở hoặc lưu ảnh này.');
    } finally {
      setBusy(false);
    }
  };

  return { preferences, imageUrl, imageName: image?.name, busy, error, updatePreferences, changeImage };
}

export type WallpaperControls = ReturnType<typeof useWallpaper>;
