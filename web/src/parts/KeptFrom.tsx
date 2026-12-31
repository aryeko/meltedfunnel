import type { Chart } from '../lib/chart';
import { missing } from '../lib/chart';
import { showDay } from '../lib/dates';
import type { Range } from '../lib/dates';

/** Says so if charts, or the time before that they are compared with, reach back to deleted events. */
export function KeptFrom({ first, charts, range }: { first?: string; charts: Chart[]; range: Range }) {
  const what = first && missing(first, charts, range);
  if (!what) return null;
  return (
    <p className="mf-label">
      Events before {showDay(first)} are deleted{what === 'dates' ? ', so charts have nothing from before then.' : ', so comparisons with the time before miss some.'}
    </p>
  );
}
