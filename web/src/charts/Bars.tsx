import { useState } from 'react';
import type { KeyboardEvent } from 'react';
import { axisTop, count } from '../format';

export interface BarsProps {
  /** before is the same place in the period before; it is drawn as a line on the bar. */
  points: { label: string; value: number; before?: number }[];
  /** new: new people, and nothing else. accent: every other count. */
  tone?: 'new' | 'accent';
  /** What the bars count, for screen readers: "Signups per week". */
  label: string;
  /** One date under every so many bars. */
  every?: number;
  /** px. On a stage the bars are the main thing, so give them about 280. */
  height?: number;
}

/** Counts over time: flat bars in a card, blocks on a stage. */
export function Bars({ points, tone = 'accent', label, every = Math.max(1, Math.ceil(points.length / 3)), height = 164 }: BarsProps) {
  const [on, setOn] = useState(-1);
  const n = points.length;
  const top = axisTop(Math.max(0, ...points.map((p) => Math.max(p.value, p.before ?? 0))));
  const words = (p: BarsProps['points'][number]) => `${p.label}: ${count(p.value)}${p.before === undefined ? '' : `, before: ${count(p.before)}`}`;
  const key = (e: KeyboardEvent) => {
    const to = { ArrowRight: Math.min(n - 1, on + 1), ArrowLeft: Math.max(0, on - 1), Home: 0, End: n - 1, Escape: -1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    setOn(to);
  };
  return (
    <div className="mf-bars" style={{ paddingLeft: count(top).length * 7.3 + 10 }}>
      <div className={`mf-bars-plot${n > 30 ? ' is-dense' : ''}`} style={{ height }} role="application" aria-roledescription="chart" tabIndex={0} aria-label={`${label}. Arrow keys move between bars.`}
        onKeyDown={key} onFocus={(e) => { if (on < 0 && e.currentTarget.matches(':focus-visible')) setOn(n - 1); }} onBlur={() => setOn(-1)} onMouseLeave={() => setOn(-1)}>
        {[top, top / 2, 0].map((v) => <span key={v} className="mf-bars-line" style={{ top: `${100 - (v / top) * 100}%` }}><span className="text-axis">{count(v)}</span></span>)}
        {points.map((p, i) => (
          <div key={i} className={`mf-bar${i >= n / 2 ? ' is-right' : ''}${i === on ? ' is-on' : ''}`} onMouseEnter={() => setOn(i)} onClick={() => setOn(i)}>
            <div className={`mf-grow-up mf-bar--${tone}`} style={{ height: `${(p.value / top) * 100}%`, ['--i' as string]: (i * 12) / n }} />
            {p.before !== undefined && <span className="mf-bar-before" style={{ bottom: `${(p.before / top) * 100}%` }} />}
            {i === on && <span className="mf-tip text-small">{words(p)}</span>}
          </div>
        ))}
      </div>
      <div className="mf-bars-dates text-axis" aria-hidden="true">
        {points.map((p, i) => (i % every === 0 ? <span key={i} style={{ left: `${(i / n) * 100}%` }}>{p.label}</span> : null))}
      </div>
      <span className="mf-unseen" aria-live="polite">{on >= 0 ? words(points[on]) : ''}</span>
    </div>
  );
}

export interface RankedListProps { items: { label: string; value: number }[] }

/** A breakdown, largest first. Bars compare with the first row, not with the total. */
export function RankedList({ items }: RankedListProps) {
  const max = Math.max(1, ...items.map((i) => i.value));
  return (
    <ol className="mf-ranked">
      {items.map((it, i) => (
        <li key={it.label}>
          <span>{it.label}</span><span>{count(it.value)}</span>
          <span className="mf-track" aria-hidden="true"><i className="mf-grow-across" style={{ width: `${(it.value / max) * 100}%`, ['--i' as string]: i * 2 }} /></span>
        </li>
      ))}
    </ol>
  );
}
