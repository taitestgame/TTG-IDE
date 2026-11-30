// ============================================================================
// TỆP: frontend/src/components/conversation/ComposerDock.tsx
// MỤC ĐÍCH: Unified dock stack directly above UnifiedComposer (only renders when non-empty).
// ============================================================================

import React from 'react';

interface ComposerDockProps {
  children?: React.ReactNode;
}

export const ComposerDock: React.FC<ComposerDockProps> = ({ children }) => {
  const items = React.Children.toArray(children).filter(Boolean);
  if (items.length === 0) return null;
  return (
    <div className="ttg-composer-dock" data-testid="composer-dock">
      {items}
    </div>
  );
};
