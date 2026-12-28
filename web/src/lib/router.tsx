import { useSyncExternalStore } from 'react';
import type { AnchorHTMLAttributes, MouseEvent } from 'react';

const listeners = new Set<() => void>();
const tell = () => listeners.forEach((f) => f());
addEventListener('popstate', tell);

/** Opens an address of this app. Changing what a page shows replaces the entry in the history, going to another page adds one. */
export function go(to: string, { replace = false } = {}) {
  if (to === location.pathname + location.search) return;
  history[replace ? 'replaceState' : 'pushState'](null, '', to);
  tell();
  if (!replace) scrollTo(0, 0);
}

function subscribe(f: () => void) {
  listeners.add(f);
  return () => { listeners.delete(f); };
}

export function useAddress() {
  const address = useSyncExternalStore(subscribe, () => location.pathname + location.search);
  const [path, search = ''] = address.split(/\?(.*)/s);
  return { path, search: new URLSearchParams(search) };
}

/** True for a click that should stay in this tab. */
export const plain = (e: MouseEvent) => !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && e.button === 0;

export function Link({ href, onClick, ...rest }: AnchorHTMLAttributes<HTMLAnchorElement> & { href: string }) {
  return <a href={href} {...rest} onClick={(e) => { onClick?.(e); if (plain(e)) { e.preventDefault(); go(href); } }} />;
}
