import type { ReactNode } from 'react';

export interface StageProps {
  /** The words and controls to the left of the blocks. Without it the content takes the whole stage. */
  aside?: ReactNode;
  /** First run: a wider text column for the headline. */
  wide?: boolean;
  children: ReactNode;
}

/** The one cobalt area of a screen. */
export function Stage({ aside, wide, children }: StageProps) {
  if (!aside) return <section className="mf-stage mf-stage--column text-body">{children}</section>;
  return (
    <section className={`mf-stage text-body${wide ? ' mf-stage--wide' : ''}`}>
      <div className="mf-stage-aside">{aside}</div>
      <div className="mf-stage-main">{children}</div>
    </section>
  );
}

export interface StageNumberProps {
  title: string;
  /** Across from the title: a Menu with more. */
  menu?: ReactNode;
  value: string;
  children: ReactNode;
}

export function StageHead({ title, menu }: { title: string; menu?: ReactNode }) {
  return <div className="mf-stage-head"><h2 className="text-title">{title}</h2>{menu}</div>;
}

/** Heading, the one big number, and the sentence that says what it counts. */
export function StageNumber({ title, menu, value, children }: StageNumberProps) {
  return (
    <>
      <StageHead title={title} menu={menu} />
      <div>
        <div className="text-stage-number">{value}</div>
        <p className="mf-stage-lead text-lead">{children}</p>
      </div>
    </>
  );
}

export type BlockTone = 'new' | 'now' | 'past' | 'dim';
export interface BlockKeyProps { items: { tone: BlockTone; label: string }[] }

/** The legend. Its lines carry numbers where there are any. */
export function BlockKey({ items }: BlockKeyProps) {
  return (
    <ul className="mf-key">
      {items.map(({ tone, label }) => (
        <li key={tone}>
          <svg width="16" height="18" viewBox="0 0 16 18" aria-hidden="true">
            <path d="M8 4.4L14.9 8.4L8 12.4L1.1 8.4Z" fill={`var(--block-${tone}-top)`} />
            <path d="M1.1 8.4L8 12.4L8 17.4L1.1 13.4Z" fill={`var(--block-${tone}-left)`} />
            <path d="M8 12.4L14.9 8.4L14.9 13.4L8 17.4Z" fill={`var(--block-${tone}-right)`} />
          </svg>
          {label}
        </li>
      ))}
    </ul>
  );
}

export interface ReadoutProps { value: string; title: string; detail: string }

/** The exact numbers of the block that is pointed at. Never empty: start with a block worth reading. */
export function Readout({ value, title, detail }: ReadoutProps) {
  return (
    <div className="mf-readout" aria-live="polite">
      <span className="text-readout">{value}</span>
      <span><span>{title}</span><span>{detail}</span></span>
    </div>
  );
}

/** Lays its views on one another and shows one, so the stage keeps its height when the view changes. */
export function Views({ show, children }: { show: number; children: ReactNode[] }) {
  return <div className="mf-views">{children.map((c, i) => <div key={i} className={i === show ? '' : 'is-hidden'}>{c}</div>)}</div>;
}
