import { useState } from 'react';
import { RESEARCH_SUB_LABS, type ResearchSubLabId } from '../../services/navigation';
import { ExperimentLab } from './ExperimentLab';

export default function DeveloperResearchTools() {
  const [activeLab, setActiveLab] = useState<ResearchSubLabId>('experiments');
  return (
    <section aria-label="Công cụ kiểm thử nghiên cứu">
      <label>
        Công cụ kiểm thử{' '}
        <select className="ttg-select" value={activeLab} onChange={event => setActiveLab(event.target.value as ResearchSubLabId)}>
          {RESEARCH_SUB_LABS.map(lab => <option key={lab.id} value={lab.id}>{lab.label}</option>)}
        </select>
      </label>
      <div style={{ marginTop: 12, minHeight: 450, height: 'min(72vh, 740px)' }}>
        <ExperimentLab activeLab={activeLab} onActiveLabChange={setActiveLab} />
      </div>
    </section>
  );
}
