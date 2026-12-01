// ============================================================================
// TỆP: frontend/src/main.tsx
// MỤC ĐÍCH: Điểm vào của frontend: gắn App vào #root bên trong ErrorBoundary.
// LIÊN KẾT: Được index.html nạp; render App và ErrorBoundary.
// ============================================================================

import React from 'react';
import ReactDOM from 'react-dom/client';
import App from './App';
import { ErrorBoundary } from './components/common/ErrorBoundary';
import './index.css';
import './styles/glass-workbench.css';

ReactDOM.createRoot(document.getElementById('root') as HTMLElement).render(
  <React.StrictMode>
    <ErrorBoundary>
      <App />
    </ErrorBoundary>
  </React.StrictMode>
);
