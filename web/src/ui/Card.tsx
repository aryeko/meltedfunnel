import type { ReactNode } from 'react';

export interface CardProps {
  title?: string;
  /** Unit or window of the numbers: "Per week", "Within 7 days". */
  note?: string;
  /** Top right corner: a Menu with more. */
  menu?: ReactNode;
  /** Share of the free width in a row of cards. */
  grow?: number;
  /** Width in px below which the card takes a row of its own. */
  basis?: number;
  /** As tall as its content instead of as tall as its neighbors. */
  fit?: boolean;
  children: ReactNode;
}

export function Card({ title, note, menu, grow = 1, basis = 300, fit, children }: CardProps) {
  return (
    <section className={`mf-card text-body${fit ? ' mf-card--fit' : ''}`} style={{ flex: `${grow} 1 ${basis}px` }}>
      {title && <div className="mf-card-head"><h2 className="text-title">{title}</h2><div>{note && <span className="text-small">{note}</span>}{menu}</div></div>}
      {children}
    </section>
  );
}

export interface FigureProps {
  value: string;
  /** The same number for the period before. Leave out when there is nothing to compare with. */
  change?: string;
  up?: boolean;
  /** "vs the 12 weeks before". A sample of the comparison line follows it. */
  against?: string;
}

/** The main number of a card. */
export function Figure({ value, change, up, against }: FigureProps) {
  return (
    <div className="mf-figure">
      <span className="text-figure">{value}</span>
      {against && <span className="text-small mf-label">{change && <span className={up ? 'mf-up' : 'mf-down'}>{change}</span>} {against} <i className="mf-line-key" aria-hidden="true" /></span>}
    </div>
  );
}

export interface NoticeProps {
  /** loading: still asking. empty: nothing to show yet. error: it failed. */
  kind: 'loading' | 'empty' | 'error';
  children: ReactNode;
  /** The way out: "Try again", "Change the dates". */
  action?: ReactNode;
}

/** Takes the place of a chart that has nothing to draw. */
export function Notice({ kind, children, action }: NoticeProps) {
  return (
    <div className={`mf-notice mf-notice--${kind}`} role={kind === 'error' ? 'alert' : 'status'}>
      <p>{children}</p>
      {action}
    </div>
  );
}

export interface StatusProps { waiting?: boolean; children: ReactNode }

/** One line about something that changes by itself. The dot pulses while it waits. */
export function Status({ waiting, children }: StatusProps) {
  return <span className="mf-status" role="status"><i className={waiting ? 'mf-pulse' : ''} aria-hidden="true" />{children}</span>;
}
