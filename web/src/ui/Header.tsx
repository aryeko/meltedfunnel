import type { MouseEvent, ReactNode } from 'react';

/** The mark: one yellow block. */
export function Logo({ size = 24 }: { size?: number }) {
  return (
    <svg width={size} height={(size * 26) / 24} viewBox="0 0 24 26" aria-hidden="true">
      <path d="M12.0 4.0 L20.6 9.0 L12.0 13.9 L3.4 9.0Z" fill="var(--block-new-top)" />
      <path d="M3.4 9.0 L12.0 13.9 L12.0 24.9 L3.4 20.0Z" fill="var(--block-new-left)" />
      <path d="M20.6 9.0 L12.0 13.9 L12.0 24.9 L20.6 20.0Z" fill="var(--block-new-right)" />
    </svg>
  );
}

export interface HeaderProps {
  items: { label: string; href: string; current?: boolean }[];
  home?: string;
  /** For a router: called for plain clicks on the name and the items. Call event.preventDefault() to stay on the page. */
  onNavigate?: (href: string, event: MouseEvent<HTMLAnchorElement>) => void;
  /** Right side: the project menu. */
  children?: ReactNode;
}

export function Header({ items, home = '/', onNavigate, children }: HeaderProps) {
  const go = (href: string) => (e: MouseEvent<HTMLAnchorElement>) => {
    if (!e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0) onNavigate?.(href, e);
  };
  return (
    <header className="mf-header">
      <a href={home} onClick={go(home)} className="mf-wordmark text-wordmark"><Logo />meltedfunnel</a>
      <nav aria-label="Main">
        {items.map((i) => (
          <a key={i.href} href={i.href} onClick={go(i.href)} className="mf-nav text-strong" aria-current={i.current ? 'page' : undefined}>{i.label}</a>
        ))}
      </nav>
      <div className="mf-header-end">{children}</div>
    </header>
  );
}

export interface PageTitleProps {
  /** The subject, or the finding: "Weekly review", "5% of German visitors". */
  title: string;
  /** What completes it: "Sep 28 to Dec 20", "order within a week". */
  detail?: string;
  children?: ReactNode;
}

export function PageTitle({ title, detail, children }: PageTitleProps) {
  return (
    <div className="mf-page-title">
      <h1 className="text-page-title">{title}{detail && <> <span>{detail}</span></>}</h1>
      {children && <div className="mf-row">{children}</div>}
    </div>
  );
}
