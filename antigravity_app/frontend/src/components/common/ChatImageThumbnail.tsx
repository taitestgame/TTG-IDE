import { Eye, X } from 'lucide-react';

export function ChatImageThumbnail({ src, name, onPreview, onRemove }: {
  src: string;
  name: string;
  onPreview: () => void;
  onRemove: () => void;
}) {
  return (
    <div className="thumb-card chat-image-thumbnail">
      <button type="button" className="chat-image-preview" aria-label={`Xem ảnh ${name}`} onClick={onPreview}>
        <img src={src} alt={name} className="thumb-img" />
        <span className="thumb-overlay"><Eye size={15} /></span>
      </button>
      <button type="button" className="chat-image-remove" aria-label={`Xóa ảnh ${name}`} onClick={onRemove}>
        <X size={12} strokeWidth={3} />
      </button>
    </div>
  );
}
