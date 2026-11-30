// ============================================================================
// TỆP: frontend/vite.config.ts
// MỤC ĐÍCH: Cấu hình Vite: plugin React, cổng dev 5173 và hai đầu vào build (index.html, notch.html).
// LIÊN KẾT: Được Vite đọc khi chạy dev/build; dùng @vitejs/plugin-react.
// ============================================================================

import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';

// https://vitejs.dev/config/
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    strictPort: true,
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    rollupOptions: { input: { main: 'index.html', notch: 'notch.html' } },
  }
});
