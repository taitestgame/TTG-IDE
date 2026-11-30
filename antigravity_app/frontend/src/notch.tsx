// ============================================================================
// TỆP: frontend/src/notch.tsx
// MỤC ĐÍCH: Điểm vào của cửa sổ notch: gắn NotchChat vào #root.
// LIÊN KẾT: Được notch.html nạp (khai báo trong vite.config.ts); render NotchChat.
// ============================================================================

import React from 'react';
import ReactDOM from 'react-dom/client';
import NotchChat from './components/assistant/NotchChat';
ReactDOM.createRoot(document.getElementById('root')!).render(<NotchChat/>);
