import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';
import type { IncomingMessage, ServerResponse } from 'node:http';
import type { AddressInfo } from 'node:net';
import { test as base } from '@playwright/test';
import type { BrowserContext, Page } from '@playwright/test';

export interface Event { event: string; uuid: string; distinct_id: string; timestamp: string; properties: Record<string, any> }
type Answer = 'ok' | 'down' | 'unauthorized' | 'silent';

export const KEY = 'mf_test';
const file = (name: string) => readFileSync(new URL(`../dist/${name}`, import.meta.url));

/** The tag that the dashboard shows. */
export const tag = (attributes = '') => `<script>
  window.meltedfunnel = { q: [] };
  for (const m of ['capture', 'identify', 'reset', 'register', 'opt_in_capturing', 'opt_out_capturing'])
    meltedfunnel[m] = (...a) => meltedfunnel.q.push([m, ...a]);
</script>
<script async src="http://stats.shop.test/mf.js" data-key="${KEY}" ${attributes}></script>`;

/**
 * A small internet: the browser uses it as its proxy, so every address leads here. stats.shop.test is a
 * stand-in for the meltedfunnel server, with the same answers, that can also fail on demand. All
 * other hosts are pages of a website.
 */
export class Internet {
  /** What the server has stored, once for each uuid and timestamp. */
  stored: Event[] = [];
  /** The events of every request that got an answer or not. */
  requests: Event[][] = [];
  preflights = 0;
  answer: Answer = 'ok';
  /** How long the server takes to answer, in ms. */
  delay = 0;
  /** The HTML of every page. */
  html = tag();

  server = createServer((q, s) => void this.serve(q, s));

  names = () => this.stored.map((e) => e.event);
  find = (name: string) => this.stored.filter((e) => e.event === name);

  private async serve(q: IncomingMessage, s: ServerResponse) {
    const url = new URL(q.url!, `http://${q.headers.host}`);
    if (url.hostname !== 'stats.shop.test') return s.setHeader('Content-Type', 'text/html').end(`<!doctype html><title>Shop</title>${this.html}`);
    if (url.pathname.endsWith('.js')) return s.setHeader('Content-Type', 'text/javascript').setHeader('Access-Control-Allow-Origin', '*').end(file(url.pathname.slice(1)));
    if (url.pathname !== '/i/v1/e') return s.writeHead(404).end();
    let body = '';
    for await (const chunk of q.setEncoding('utf8')) body += chunk;
    await new Promise((r) => setTimeout(r, this.delay));
    s.setHeader('Access-Control-Allow-Origin', '*');
    if (q.method === 'OPTIONS') {
      this.preflights++;
      return s.writeHead(204, { 'Access-Control-Allow-Methods': 'POST', 'Access-Control-Allow-Headers': 'Authorization, Content-Type', 'Access-Control-Max-Age': '86400' }).end();
    }
    if (/(?<!\\)(\\\\)*\\ud[89a-f]/.test(body)) return s.writeHead(400).end('{}'); // half a character
    const { batch } = JSON.parse(body) as { batch: Event[] };
    this.requests.push(batch);
    if (this.answer === 'silent') return q.socket.destroy();
    if (this.answer === 'down') return s.writeHead(503).end();
    if (this.answer === 'unauthorized' || q.headers.authorization !== `Bearer ${KEY}`) return s.writeHead(401).end('{}');
    if (batch.some((e) => e.event === 'unreadable')) return s.writeHead(400).end('{}');
    const results: Record<string, { result: string; details?: string }> = {};
    for (const e of batch) {
      const dropped = e.event.length > 200;
      results[e.uuid] = dropped ? { result: 'drop', details: 'event_name_too_long' } : { result: 'ok' };
      if (!dropped && !this.stored.some((o) => o.uuid === e.uuid && o.timestamp === e.timestamp)) this.stored.push(e);
    }
    s.setHeader('Content-Type', 'application/json').end(JSON.stringify({ results }));
  }
}

/** Each test has its own internet, and a browser that doesn't look like a robot. */
export const test = base.extend<{ net: Internet; context: BrowserContext }>({
  // oxlint-disable-next-line no-empty-pattern -- Playwright asks for one
  net: async ({}, use) => {
    const net = new Internet();
    await new Promise<void>((r) => net.server.listen(0, '127.0.0.1', r));
    await use(net);
    net.server.closeAllConnections();
    net.server.close();
  },
  context: async ({ browser, net, contextOptions }, use) => {
    const { port } = net.server.address() as AddressInfo;
    const context = await browser.newContext({ ...contextOptions, proxy: { server: `http://127.0.0.1:${port}` } });
    await context.addInitScript(() => Object.defineProperty(Navigator.prototype, 'webdriver', { get: () => false }));
    await use(context);
    await context.close();
  },
});

type Sdk = typeof import('../src/index');
/** Calls the SDK as the page would. */
export const call = <K extends keyof Sdk>(page: Page, name: K, ...args: Parameters<Sdk[K]>) =>
  page.evaluate(([n, a]) => (window as any).meltedfunnel[n](...a), [name, args] as const);

export const loaded = (page: Page) => page.waitForFunction(() => (window as any).meltedfunnel?.init);

/** How many events wait in the browser. */
export const left = (page: Page) => page.evaluate(() => Object.keys(localStorage).filter((k) => k.startsWith('mf_event_')).length);
