import { isBot } from './page';
import { add, forgetAll, startQueue } from './queue';
import { newId } from './uuid';
import { consent, forgetVisitor, setConsent, setVisitor, visitor } from './visitor';

export type Properties = Record<string, unknown>;

export interface Options {
  /** The address of your meltedfunnel server, such as https://stats.example.com */
  api_host: string;
  /** Records page views by itself, also in single-page apps. On unless you set it to false. */
  capture_pageview?: boolean;
  /** Records nothing and sets no cookie for the visitor until you call opt_in_capturing(). */
  opt_out_capturing_by_default?: boolean;
  /** Says in the console why an event was not recorded or not stored. */
  debug?: boolean;
}

let options: Options | undefined;
let key = '';
let started = false;
let always: Properties = {};
let views = false; // page views are being recorded
let path: string | undefined; // of the last page view
let user: string | undefined; // who identify() named while nothing was recorded

/** Starts recording. Call it once, before the other functions. */
export function init(write_key: string, settings: Options) {
  if (typeof window === 'undefined' || options) return; // on a server, or called twice
  if (!write_key || !/^https?:\/\//.test(settings?.api_host)) {
    console.error('meltedfunnel: init needs a write key and an api_host that starts with https://');
    return;
  }
  options = settings;
  if (isBot()) {
    warn('nothing is recorded, because this browser is a bot or controlled by a program');
    return;
  }
  key = write_key;
  if (consent() === false) forgetAll(); // they may have opted out on another subdomain
  begin();
}

/** Records an event. Properties can hold anything that JSON can. */
export function capture(event: string, properties?: Properties) {
  if (!ready('capture')) return;
  if (typeof event !== 'string' || !event) return warn('capture needs the name of an event');
  try {
    add(event, currentVisitor().id, { ...always, ...properties });
  } catch (error) {
    warn(`${event} was not recorded`, error); // such as properties that contain themselves
  }
}

/** Says who the visitor is, after they sign up or log in. Their earlier events join the same person. */
export function identify(distinct_id: string | number) {
  const id = String(distinct_id ?? '').trim();
  if (!id || /^(undefined|null|nan|true|false|0|\[object object\])$/i.test(id) || id.length > 200) {
    console.warn(`meltedfunnel: identify needs the ID of a user, got "${id}"`);
    return;
  }
  user = id;
  if (!options || !ready('identify')) return; // init does it then
  const before = currentVisitor();
  if (before.known && before.id === id) return;
  setVisitor({ id, known: true });
  // Someone else who logs in here is not the same person.
  if (!before.known) capture('$identify', { $anon_distinct_id: before.id });
}

/** Starts a new visitor. Call it after a logout, so that the next user of this computer is someone else. */
export function reset() {
  user = undefined;
  always = {};
  if (ready('reset')) setVisitor({ id: newId(), known: false });
}

/** Adds these properties to every later event, until the page is loaded again. */
export function register(properties: Properties) {
  always = { ...always, ...properties };
}

/** Records nothing from now on, and forgets the visitor. The choice is kept for a year. */
export function opt_out_capturing() {
  if (typeof window === 'undefined') return;
  setConsent(false);
  forgetVisitor();
  forgetAll();
}

/** Starts recording again, or for the first time with opt_out_capturing_by_default. */
export function opt_in_capturing() {
  if (typeof window === 'undefined') return;
  const was = allowed();
  setConsent(true);
  if (was) return;
  forgetVisitor(); // this tab may remember the one from before they opted out in another
  path = undefined;
  begin();
}

/** The ID on the visitor's events. */
export function get_distinct_id(): string | undefined {
  return ready('get_distinct_id') ? currentVisitor().id : undefined;
}

const allowed = () => consent() ?? !options?.opt_out_capturing_by_default;

function ready(name: string): boolean {
  if (typeof window === 'undefined') return false;
  if (!options) console.warn(`meltedfunnel: call init before ${name}`);
  if (!options || !allowed() || isBot()) return false;
  start(); // the visitor may have agreed in another tab
  return true;
}

function warn(...message: unknown[]) {
  if (options?.debug) console.warn('meltedfunnel:', ...message);
}

function currentVisitor() {
  const now = visitor();
  if (now) return now;
  const first = { id: newId(), known: false };
  setVisitor(first);
  return first;
}

function start() {
  if (started || !options) return;
  started = true;
  startQueue({ url: `${options.api_host.replace(/\/$/, '')}/i/v1/e`, key, allowed, warn });
}

/** Everything that waits for consent. */
function begin() {
  if (!options || !allowed() || isBot()) return;
  start();
  setVisitor(currentVisitor()); // Safari keeps a cookie for 7 days after it was written
  if (options.capture_pageview !== false) recordViews();
  if (user) identify(user);
}

function recordViews() {
  view();
  if (views) return;
  views = true;
  for (const method of ['pushState', 'replaceState'] as const) {
    const original = history[method];
    history[method] = function (...args) {
      original.apply(this, args);
      view();
    };
  }
  addEventListener('popstate', view);
  // The browser kept the whole page and shows it again.
  addEventListener('pageshow', (e) => {
    if (e.persisted) {
      path = undefined;
      view();
    }
  });
}

function view() {
  // Chrome can load a page before anyone asks for it.
  if ((document as { prerendering?: boolean }).prerendering) {
    document.addEventListener('prerenderingchange', view, { once: true });
    return;
  }
  if (location.pathname === path || !allowed()) return;
  path = location.pathname;
  capture('$pageview');
}
