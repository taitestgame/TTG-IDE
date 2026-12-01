import { ImagePlus, Trash2 } from 'lucide-react';
import type { CSSProperties } from 'react';
import { wallpaperDefaults, type WallpaperControls } from '../../services/wallpaper';

export function WallpaperSettings({ wallpaper }: { wallpaper: WallpaperControls }) {
  const { preferences, imageUrl, imageName, busy, error, updatePreferences, changeImage } = wallpaper;
  const previewStyle = {
    '--ttg-wallpaper': imageUrl ? `url("${imageUrl}")` : 'none',
    '--ttg-wallpaper-dim': `${preferences.dim}%`,
    '--ttg-glass-blur': `${preferences.blur}px`,
  } as CSSProperties;
  return (
    <section className="ttg-wallpaper-settings" aria-labelledby="wallpaper-settings-title">
      <div className="ttg-wallpaper-controls">
        <h3 id="wallpaper-settings-title">Hình nền & kính lỏng</h3>
        <div className="ttg-wallpaper-actions">
          <label className="ttg-btn ttg-wallpaper-pick" aria-disabled={busy}>
            <ImagePlus size={15} aria-hidden="true" /> Chọn hình nền
            <input type="file" accept="image/png,image/jpeg,image/webp" disabled={busy}
              aria-label="Chọn hình nền" onChange={event => {
                const file = event.currentTarget.files?.[0];
                event.currentTarget.value = '';
                if (file) void changeImage(file);
              }} />
          </label>
          {imageName && (
            <button type="button" className="ttg-btn" disabled={busy} onClick={() => void changeImage()}>
              <Trash2 size={14} aria-hidden="true" /> Bỏ hình nền
            </button>
          )}
        </div>
        {imageName && <p className="ttg-wallpaper-filename" title={imageName}>{imageName}</p>}
        <label className="ttg-wallpaper-range">
          <span>Độ tối hình nền</span><output>{preferences.dim}%</output>
          <input type="range" min="15" max="85" value={preferences.dim} disabled={!imageUrl}
            onChange={event => updatePreferences({ dim: event.currentTarget.valueAsNumber })} />
        </label>
        <label className="ttg-wallpaper-range">
          <span>Độ mờ của kính</span><output>{preferences.blur} px</output>
          <input type="range" min="4" max="30" value={preferences.blur}
            onChange={event => updatePreferences({ blur: event.currentTarget.valueAsNumber })} />
        </label>
        <button className="ttg-wallpaper-reset" type="button" onClick={() => updatePreferences(wallpaperDefaults)}>Đặt lại độ tối và độ mờ</button>
        {error && <p role="alert" className="ttg-wallpaper-error">{error}</p>}
      </div>
      <div className="ttg-wallpaper-preview" style={previewStyle} data-wallpaper={Boolean(imageUrl)} aria-label="Xem trước hình nền và thanh chat">
        <div className="ttg-liquid-glass"><span>Thanh chat</span></div>
      </div>
    </section>
  );
}
