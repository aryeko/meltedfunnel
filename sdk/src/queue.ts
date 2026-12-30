import { describePage } from './page';
import type { Properties } from './index';
import { madeAt, newId } from './uuid';

// Every event waits here until the server has answered for it. Sending one twice is harmless,
// because the server stores each uuid and timestamp once. So in doubt, it is sent again.

interface Waiting { uuid: string; json: string; bytes: number; saved: boolean }

const PREFIX = 'mf_event_';
const MOST_EVENTS = 1000;
const WEEK = 7 * 24 * 60 * 60 * 1000;
const BATCH_EVENTS = 100;
const BATCH_BYTES = 60_000; // browsers allow 64 KB, headers included, for requests that outlive their page
const SEND_AFTER = 3000;
const SEND_AT = 20;
const TIMEOUT = 30_000;

/** The events of this tab, and those that earlier pages left behind. */
const waiting = new Map<string, Waiting>();
const onTheWay = new Set<string>(); // in requests that outlive the page
let bytesOnTheWay = 0;
let url = '';
let key = '';
let allowed = () => true;
let warn: (...message: unknown[]) => void = () => {};
let timer = 0;
let failures = 0;
let sending = false;
let refused = false; // the write key is wrong
let oneByOne = false; // the server can't read one of the events

export function startQueue(options: { url: string; key: string; allowed: () => boolean; warn: typeof warn }) {
  ({ url, key, allowed, warn } = options);
  try {
    for (const name of stored().sort()) {
      const uuid = name.slice(-36);
      if (name === entry(uuid)) hold(uuid, localStorage.getItem(name)!, true);
      // Another project's, whose page may never come back to send them.
      else if (madeAt(uuid) < Date.now() - WEEK) localStorage.removeItem(name);
    }
  } catch { /* no localStorage */ }
  if (waiting.size) sendIn(0);
  addEventListener('online', () => { failures = 0; sendIn(0); });
  addEventListener('pagehide', leave);
  // On phones, this is often the last thing a page hears.
  document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'hidden') leave(); });
}

export function add(event: string, distinctId: string, properties: Properties) {
  const uuid = newId();
  const json = clean(JSON.stringify({
    event, uuid, distinct_id: distinctId, timestamp: new Date().toISOString(), properties: { ...describePage(), ...properties },
  }));
  let saved = false;
  // One entry for each event: tabs that share one would overwrite each other's.
  try { localStorage.setItem(entry(uuid), json); saved = true; } catch { /* full or turned off: it is still in memory */ }
  hold(uuid, json, saved);
  sendIn(waiting.size >= SEND_AT ? 0 : SEND_AFTER);
}

/** Also the events of other tabs, which notice it before they send. */
export function forgetAll() {
  waiting.clear();
  try { stored().forEach((name) => localStorage.removeItem(name)); } catch { /* no localStorage */ }
}

const stored = () => Object.keys(localStorage).filter((name) => name.startsWith(PREFIX));

/** With the write key, because two projects can share a site. */
const entry = (uuid: string) => `${PREFIX}${key}_${uuid}`;

function deleted(uuid: string): boolean {
  try { return localStorage.getItem(entry(uuid)) === null; } catch { return false; }
}

function hold(uuid: string, json: string, saved: boolean) {
  waiting.set(uuid, { uuid, json, saved, bytes: new Blob([json]).size + 1 });
  for (const oldest of waiting.keys()) {
    if (waiting.size <= MOST_EVENTS) break;
    remove(oldest);
  }
}

function remove(uuid: string) {
  waiting.delete(uuid);
  try { localStorage.removeItem(entry(uuid)); } catch { /* no localStorage */ }
}

/**
 * Replaces NUL, which the server can't store, and halves of characters, such as an emoji that was
 * cut in two. One half would make the server refuse the whole request.
 */
function clean(json: string): string {
  return json.replace(/\\(?:u(?:0000|d[89a-f][0-9a-f]{2})|.)/g, (found) => (found.length > 2 ? '\ufffd' : found));
}

/** Sends after this many ms, or sooner if that was planned. After a failure it takes longer. */
function sendIn(ms: number) {
  if (refused) return;
  if (failures) ms = Math.min(60_000, 500 * 2 ** failures) * (0.75 + Math.random() / 2);
  else if (ms === 0) stopTimer();
  timer ||= window.setTimeout(() => { timer = 0; void send(); }, ms);
}

function stopTimer() {
  clearTimeout(timer);
  timer = 0;
}

async function send() {
  if (sending) return;
  const batch = nextBatch(oneByOne ? 1 : BATCH_EVENTS);
  if (!batch.length) return;
  sending = true;
  // After a failure without it, in case other requests of the page use up what the browser allows.
  const answered = await post(batch, !failures);
  sending = false;
  failures = answered ? 0 : failures + 1;
  if (waiting.size) sendIn(waiting.size >= SEND_AT || oneByOne ? 0 : SEND_AFTER);
  else oneByOne = false;
}

function leave() {
  if (refused) return;
  const batch = nextBatch(BATCH_EVENTS);
  // What doesn't fit stays in localStorage for the next page.
  // A page that was only hidden goes on afterwards.
  if (batch.length) void post(batch, true).then(() => { if (waiting.size) sendIn(SEND_AFTER); });
}

/** The oldest events that aren't on the way yet, as many as may outlive the page. A larger one goes alone. */
function nextBatch(most: number): Waiting[] {
  if (!allowed()) forgetAll(); // the visitor opted out in another tab, maybe on another subdomain
  const batch: Waiting[] = [];
  let bytes = bytesOnTheWay;
  for (const event of waiting.values()) {
    if (onTheWay.has(event.uuid)) continue;
    // Another tab has sent it, or the visitor opted out there.
    if (event.saved && deleted(event.uuid)) {
      waiting.delete(event.uuid);
      continue;
    }
    if (batch.length === most || (bytes + event.bytes > BATCH_BYTES && (batch.length || bytes))) break;
    batch.push(event);
    bytes += event.bytes;
  }
  return batch;
}

/** Sends a batch and removes the events that the server is done with. False means to try again later. */
async function post(batch: Waiting[], outlivePage: boolean): Promise<boolean> {
  const bytes = batch.reduce((sum, e) => sum + e.bytes, 0);
  const keepalive = outlivePage && bytes <= BATCH_BYTES;
  if (keepalive) {
    batch.forEach((e) => onTheWay.add(e.uuid));
    bytesOnTheWay += bytes;
  }
  try {
    const response = await fetch(url, {
      method: 'POST',
      keepalive,
      credentials: 'omit',
      headers: { Authorization: `Bearer ${key}`, 'Content-Type': 'application/json' },
      body: `{"created_at":"${new Date().toISOString()}","batch":[${batch.map((e) => e.json).join()}]}`,
      signal: AbortSignal.timeout?.(TIMEOUT),
    });
    return await settle(batch, response);
  } catch {
    return false; // no connection, or an answer that isn't the server's
  } finally {
    if (keepalive) {
      batch.forEach((e) => onTheWay.delete(e.uuid));
      bytesOnTheWay -= bytes;
    }
  }
}

async function settle(batch: Waiting[], response: Response): Promise<boolean> {
  const { status } = response;
  if (status === 401) {
    refused = true;
    console.error('meltedfunnel: the write key is not valid, so nothing is sent.');
    return false;
  }
  if (status === 404 || status === 408 || status === 429 || status >= 500) return false;
  if (!response.ok) {
    if (batch.length > 1) {
      oneByOne = true;
      return true;
    }
    warn('the server refused an event', batch[0].json, await response.text());
    remove(batch[0].uuid);
    return true;
  }
  const { results } = await response.json() as { results: Record<string, { result: string; details?: string }> };
  let done = true;
  for (const { uuid, json } of batch) {
    const answer = results[uuid];
    if (!answer || answer.result === 'retry') {
      done = false;
      continue;
    }
    if (answer.result === 'drop') warn(`the server dropped an event: ${answer.details}`, json);
    remove(uuid);
  }
  return done;
}
