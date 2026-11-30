// ============================================================================
// TỆP: frontend/src/components/conversation/ReasoningRow.tsx
// MỤC ĐÍCH: Collapsible Halyard ReasoningRow for model thinking traces.
// ============================================================================

import React, { useState } from 'react';
import { ChevronDown, ChevronRight } from 'lucide-react';

interface ReasoningRowProps {
  text: string;
  label?: string;
  defaultOpen?: boolean;
}

export const ReasoningRow: React.FC<ReasoningRowProps> = ({
  text,
  label = 'Quá trình suy luận',
  defaultOpen = false,
}) => {
  const [open, setOpen] = useState(defaultOpen);
  if (!text?.trim()) return null;

  return (
    <div className="ttg-reasoning-row" data-testid="reasoning-row">
      <button
        type="button"
        className="ttg-reasoning-toggle"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        {open ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
        <span>{label}</span>
      </button>
      {open && <div className="ttg-reasoning-body">{text}</div>}
    </div>
  );
};
