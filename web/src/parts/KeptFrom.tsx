import { addDays, lengthOf, showDay } from '../lib/dates';
import type { Range } from '../lib/dates';

/** Says so if the dates, or the time before that they are compared with, reach back to deleted events. */
export function KeptFrom({ first, range }: { first?: string; range: Range }) {
  if (!first || addDays(range.from, -lengthOf(range)) >= first) return null;
  return (
    <p className="mf-label">
      Events before {showDay(first)} are deleted{range.from < first ? ', so charts have nothing from before then.' : ', so comparisons with the time before miss some.'}
    </p>
  );
}
