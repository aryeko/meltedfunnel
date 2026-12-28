import { count, percent } from '../format';
import { Scroll } from '../ui/Lists';
import { SIGNED_UP } from './BlockCity';
import type { Cohort, CohortWords } from './BlockCity';

/** The same numbers as BlockCity, for exact reading and for screen readers. Sits on a stage. */
export function RetentionTable({ weeks, words = SIGNED_UP }: { weeks: Cohort[]; words?: CohortWords }) {
  const n = weeks.length;
  const caption = `Share still active, by weeks since ${words.doing}. Last week is darker.`;
  return (
    <Scroll label={caption}>
      <table className="mf-retention text-small">
        <caption>{caption}</caption>
        <thead><tr><th scope="col">{words.did}</th><th scope="col">New</th>{weeks.slice(1).map((_, i) => <th key={i} scope="col">{i + 1}</th>)}</tr></thead>
        <tbody>
          {weeks.map(({ label, counts }, y) => (
            <tr key={label}>
              <th scope="row">{label}</th>
              <td>{count(counts[0])}</td>
              {weeks.slice(1).map((_, i) => (counts[i + 1] === undefined ? <td key={i} /> : <td key={i} className={y + i + 1 === n - 1 ? 'is-now' : ''}>{percent(counts[i + 1], counts[0])}</td>))}
            </tr>
          ))}
        </tbody>
      </table>
    </Scroll>
  );
}
