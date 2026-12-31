// Who the visitor is, and whether they may be recorded. Both are cookies for the whole domain, so
// that www.example.com and app.example.com see the same person and the same choice.

export interface Visitor {
  id: string;
  /** The site named this ID with identify(). Otherwise it is a random one. */
  known: boolean;
}

const ID = 'mf_id';
const CONSENT = 'mf_consent';
const YEAR = 365 * 24 * 60 * 60;

let domain: string | undefined;
let current: Visitor | undefined; // for browsers without cookies

/** The visitor, or undefined before the first one starts. Another tab may have changed it. */
export function visitor(): Visitor | undefined {
  const value = read(ID);
  if (!value) return current;
  return (current = { id: value.slice(1), known: value[0] === '+' });
}

export function setVisitor(v: Visitor) {
  current = v;
  write(ID, (v.known ? '+' : '-') + v.id, YEAR);
}

export function forgetVisitor() {
  current = undefined;
  write(ID, '', 0);
}

/** What the visitor chose, or undefined if nobody asked them. */
export function consent(): boolean | undefined {
  const value = read(CONSENT);
  return value ? value === '1' : choice;
}

let choice: boolean | undefined;

export function setConsent(yes: boolean) {
  choice = yes;
  write(CONSENT, yes ? '1' : '0', YEAR);
}

function read(name: string): string | undefined {
  try {
    const found = document.cookie.split('; ').find((c) => c.startsWith(`${name}=`));
    return found && decodeURIComponent(found.slice(name.length + 1));
  } catch {
    return undefined; // a sandboxed frame, or a value that someone else wrote
  }
}

function write(name: string, value: string, seconds: number) {
  domain ??= widestDomain();
  put(name, value, seconds, domain);
}

function put(name: string, value: string, seconds: number, on: string) {
  try {
    document.cookie = `${name}=${encodeURIComponent(value)}; path=/; max-age=${seconds}; samesite=lax`
      + (on && `; domain=${on}`) + (location.protocol === 'https:' ? '; secure' : '');
  } catch { /* a sandboxed frame */ }
}

/** The shortest parent domain that takes a cookie. Browsers refuse public ones, such as co.uk. */
function widestDomain(): string {
  // A name of its own, because a tab that does the same right now would delete this one's cookie.
  const test = `mf_test_${Math.random().toString(36).slice(2)}`;
  const parts = location.hostname.split('.');
  for (let i = parts.length - 2; i >= 0; i--) {
    const parent = parts.slice(i).join('.');
    put(test, '1', 10, parent);
    if (read(test)) {
      put(test, '', 0, parent);
      return parent;
    }
  }
  return ''; // only this host, such as localhost
}
