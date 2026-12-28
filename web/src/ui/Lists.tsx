import { useEffect, useRef, useState } from 'react';
import type { HTMLAttributes, ReactNode } from 'react';

/** Scrolls sideways when it must, and can then be reached and scrolled with the keyboard. */
export function Scroll({ label, className = '', ...rest }: HTMLAttributes<HTMLDivElement> & { label: string }) {
  const ref = useRef<HTMLDivElement>(null);
  const [over, setOver] = useState(false);
  useEffect(() => {
    const el = ref.current!;
    const watch = new ResizeObserver(() => setOver(el.scrollWidth > el.clientWidth + 1));
    watch.observe(el);
    if (el.firstElementChild) watch.observe(el.firstElementChild);
    return () => watch.disconnect();
  }, []);
  return <div ref={ref} className={`mf-scroll ${className}`} {...(over ? { tabIndex: 0, role: 'region', 'aria-label': label } : {})} {...rest} />;
}

export interface DataTableProps {
  /** Says what the table holds. Read out, not shown. */
  caption: string;
  head: string[];
  /** The first cell names the row. The others are numbers, set to the right. */
  rows: ReactNode[][];
  /** Columns that hold words or buttons instead of numbers, set to the left. */
  words?: number[];
}

export function DataTable({ caption, head, rows, words = [] }: DataTableProps) {
  const side = (i: number) => (i === 0 || words.includes(i) ? undefined : 'mf-number');
  return (
    <Scroll label={caption}>
      <table className="mf-table">
        <caption className="mf-unseen">{caption}</caption>
        <thead><tr>{head.map((h, i) => <th key={i} scope="col" className={`text-small ${side(i) ?? ''}`}>{h}</th>)}</tr></thead>
        <tbody>
          {rows.map((r, y) => (
            <tr key={y}>{r.map((c, i) => (i === 0 ? <th key={i} scope="row">{c}</th> : <td key={i} className={side(i)}>{c}</td>))}</tr>
          ))}
        </tbody>
      </table>
    </Scroll>
  );
}

export interface FactListProps { items: { label: string; value: ReactNode }[] }

export function FactList({ items }: FactListProps) {
  return <dl className="mf-facts">{items.map((i) => <div key={i.label}><dt>{i.label}</dt><dd>{i.value}</dd></div>)}</dl>;
}

export interface EventItem {
  key: string;
  time: string;
  name: string;
  /** Properties in words: "plan: team, amount: 48". */
  detail?: string;
  /** The ID the event arrived with, or a link to its person. */
  id: ReactNode;
  /** signup: yellow dot. anonymous: a hollow dot, for events from before the person was known. */
  kind?: 'signup' | 'anonymous';
}
export interface EventListProps { days: { label: string; events: EventItem[] }[] }

export function EventList({ days }: EventListProps) {
  return (
    <div className="mf-events">
      {days.map((d) => (
        <section key={d.label}>
          <h3 className="text-small">{d.label}</h3>
          <ul>
            {d.events.map((e) => (
              <li key={e.key}>
                <span className="text-time">{e.time}</span>
                <i className={e.kind ? `is-${e.kind}` : ''} aria-hidden="true" />
                <span className="mf-event-name text-strong">{e.name}</span>
                <span className="mf-event-detail">{e.detail}</span>
                <span className="mf-event-id text-small">{e.id}</span>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </div>
  );
}

export function CodeBlock({ children, label }: { children: string; label: string }) {
  return <Scroll label={label} className="mf-code"><pre className="text-code">{children}</pre></Scroll>;
}
