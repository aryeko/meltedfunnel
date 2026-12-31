import { expect } from '@playwright/test';
import { call, KEY, left, loaded, tag, test } from './internet';

const WWW = 'http://www.shop.test';
const APP = 'http://app.shop.test';

test('a page view says where it was, without secrets in the address', async ({ page, net }) => {
  await page.goto(`${WWW}/pricing?utm_source=news&token=secret#also-secret`);
  await expect.poll(net.names).toEqual(['$pageview']);
  const [{ properties, distinct_id }] = net.stored;
  expect(properties).toMatchObject({ $current_url: `${WWW}/pricing`, $host: 'www.shop.test', $pathname: '/pricing', $referrer: '$direct', utm_source: 'news', $device_type: 'Desktop', $lib: 'web' });
  expect(JSON.stringify(net.stored)).not.toContain('secret');
  expect(distinct_id).toMatch(/^[0-9a-f-]{36}$/);
  await expect.poll(() => left(page)).toBe(0);
});

test('names the browser', async ({ page, net, browserName }) => {
  await page.goto(WWW);
  await expect.poll(() => net.stored[0]?.properties.$browser).toBe({ chromium: 'Chrome', firefox: 'Firefox', webkit: 'Safari' }[browserName]);
});

test('counts the pages of a single-page app, and going back', async ({ page, net }) => {
  await page.goto(`${WWW}/a`);
  await loaded(page);
  await page.evaluate(() => { history.pushState({}, '', '/b'); history.replaceState({}, '', '/b?tab=2'); });
  await page.goBack();
  await expect.poll(() => net.stored.map((e) => e.properties.$pathname)).toEqual(['/a', '/b', '/a']);
});

test('calls made before the script has loaded count too', async ({ page, net }) => {
  net.html = `${tag()}<script>meltedfunnel.register({ plan: 'pro' }); meltedfunnel.capture('early', { n: 1 })</script>`;
  await page.goto(WWW);
  await expect.poll(net.names).toEqual(['$pageview', 'early']);
  expect(net.stored.map((e) => e.properties.plan)).toEqual(['pro', 'pro']);
});

test('page views can be turned off', async ({ page, net }) => {
  net.html = tag('data-capture-pageview="false"');
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'capture', 'only_this');
  await expect.poll(net.names).toEqual(['only_this']);
});

test('one visitor stays one person across subdomains and a login', async ({ page, net }) => {
  await page.goto(`${WWW}/pricing`);
  await loaded(page);
  await page.goto(`${APP}/signup`);
  await loaded(page);
  await call(page, 'identify', 'user_1');
  await call(page, 'identify', 'user_1'); // apps call it on every page
  await call(page, 'capture', 'signed_up');
  await expect.poll(() => net.stored.length).toBe(4);
  const anonymous = net.stored.find((e) => e.properties.$pathname === '/pricing')!.distinct_id;
  expect(net.stored.find((e) => e.properties.$pathname === '/signup')!.distinct_id).toBe(anonymous);
  expect(net.find('$identify')).toMatchObject([{ distinct_id: 'user_1', properties: { $anon_distinct_id: anonymous } }]);
  expect(net.find('signed_up')[0].distinct_id).toBe('user_1');

  // Someone else on the same computer, with and without a logout.
  await call(page, 'identify', 'user_2');
  await call(page, 'capture', 'second');
  await call(page, 'reset');
  await call(page, 'capture', 'third');
  await expect.poll(() => net.find('third').length).toBe(1);
  expect(net.find('$identify')).toHaveLength(1);
  expect(net.find('second')[0].distinct_id).toBe('user_2');
  expect([anonymous, 'user_1', 'user_2']).not.toContain(net.find('third')[0].distinct_id);
});

test('refuses IDs that a bug makes', async ({ page, net }) => {
  await page.goto(WWW);
  await loaded(page);
  for (const id of [undefined, null, '', 'null', NaN, {}]) await page.evaluate((v) => (window as any).meltedfunnel.identify(v), id);
  await call(page, 'capture', 'after');
  await expect.poll(net.names).toEqual(['$pageview', 'after']);
  expect(net.stored[1].distinct_id).toBe(net.stored[0].distinct_id);
});

test('events survive leaving the page at once', async ({ page, net }) => {
  net.delay = 300; // the page is gone before the browser may even send them
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'capture', 'clicked_a_link');
  await page.goto('http://other.test/');
  await expect.poll(net.names, { timeout: 4000 }).toEqual(['$pageview', 'clicked_a_link']);
});

for (const answer of ['down', 'silent'] as const) {
  test(`nothing is lost or stored twice when the server is ${answer}`, async ({ page, net }) => {
    net.answer = answer;
    await page.goto(WWW);
    await loaded(page);
    await page.evaluate(() => { for (let i = 0; i < 30; i++) (window as any).meltedfunnel.capture('during', { i }); });
    await expect.poll(() => net.requests.length).toBeGreaterThan(1);
    await page.reload();
    await loaded(page);
    net.answer = 'ok';
    await expect.poll(() => left(page), { timeout: 20_000 }).toBe(0);
    expect(net.find('during').map((e) => e.properties.i)).toEqual(Array.from({ length: 30 }, (_, i) => i));
    expect(net.find('$pageview')).toHaveLength(2);
  });
}

test('tabs do not lose each other\'s events', async ({ context, net }) => {
  const tabs = await Promise.all([1, 2, 3].map(() => context.newPage()));
  await Promise.all(tabs.map(async (p) => { await p.goto(WWW); await loaded(p); }));
  await Promise.all(tabs.map((p, tab) => p.evaluate(async (t) => {
    for (let i = 0; i < 50; i++) {
      (window as any).meltedfunnel.capture('from_tab', { t, i });
      await new Promise((r) => setTimeout(r, Math.random() * 10));
    }
  }, tab)));
  await expect.poll(() => net.find('from_tab').length, { timeout: 15_000 }).toBe(150);
  await expect.poll(() => left(tabs[0])).toBe(0);
});

test('strange text does not stop the others', async ({ page, net }) => {
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'capture', 'cut', { text: 'half \ud83d', nul: 'a\0b', path: 'C:\\ud83d', whole: '😀' });
  await page.evaluate(() => { const loop: any = {}; loop.self = loop; (window as any).meltedfunnel.capture('loop', loop); });
  await call(page, 'capture', 'unreadable');
  await call(page, 'capture', 'x'.repeat(201));
  await call(page, 'capture', 'last');
  await expect.poll(net.names).toEqual(['$pageview', 'cut', 'last']);
  expect(net.find('cut')[0].properties).toMatchObject({ text: 'half \ufffd', nul: 'a\ufffdb', path: 'C:\\ud83d', whole: '😀' });
  await expect.poll(() => left(page)).toBe(0);
});

test('events too large for one request are sent in several', async ({ page, net }) => {
  await page.goto(WWW);
  await loaded(page);
  await page.evaluate(() => { for (const size of [40_000, 40_000, 90_000, 10]) (window as any).meltedfunnel.capture('large', { text: 'é'.repeat(size / 2) }); });
  await expect.poll(() => net.find('large').length, { timeout: 15_000 }).toBe(4);
  await expect.poll(() => left(page)).toBe(0);
});

test('waits for consent, and forgets the visitor who takes it back', async ({ page, context, net }) => {
  net.html = tag('data-opt-out-capturing-by-default');
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'identify', 'user_1');
  await call(page, 'capture', 'too_early');
  expect(await context.cookies()).toEqual([]);
  expect(await left(page)).toBe(0);
  await call(page, 'opt_in_capturing');
  await expect.poll(net.names).toEqual(['$pageview', '$identify']);
  await page.goto(APP); // the choice holds on every subdomain
  await expect.poll(() => net.stored.length).toBe(3);
  await call(page, 'opt_out_capturing');
  await call(page, 'capture', 'too_late');
  await page.reload();
  await loaded(page);
  await page.waitForTimeout(3500);
  expect(net.names()).toEqual(['$pageview', '$identify', '$pageview']);
  expect((await context.cookies()).map((c) => c.name)).toEqual(['mf_consent']);
});

test('opting out in one tab also stops the others', async ({ context, net }) => {
  net.answer = 'down';
  const [here, there, app] = await Promise.all([WWW, WWW, APP].map(async (address) => {
    const p = await context.newPage();
    await p.goto(address);
    await loaded(p);
    await call(p, 'capture', 'before');
    return p;
  }));
  const id = await there.evaluate(() => (window as any).meltedfunnel.get_distinct_id());
  await call(here, 'opt_out_capturing');
  await expect.poll(() => left(there)).toBe(0);
  await app.waitForTimeout(500); // a request that was already on its way can't be taken back
  net.answer = 'ok';
  await app.waitForTimeout(6000); // longer than the wait after a failure
  await app.goto('about:blank'); // leaving sends what is left
  expect(net.stored).toEqual([]);

  await call(there, 'opt_in_capturing');
  await expect.poll(net.names).toEqual(['$pageview']);
  expect(net.stored[0].distinct_id).not.toBe(id);
  await app.goto(APP);
  await expect.poll(net.names).toEqual(['$pageview', '$pageview']);
});

test('the choice holds on every subdomain, also when tabs start at the same moment', async ({ page, context }) => {
  // Another tab that looks for the widest domain deletes its test cookie just before this one reads its own.
  await context.addInitScript(() => {
    const { get, set } = Object.getOwnPropertyDescriptor(Document.prototype, 'cookie')!;
    Object.defineProperty(document, 'cookie', {
      get: () => {
        set!.call(document, 'mf_test=; path=/; max-age=0; domain=shop.test');
        return get!.call(document);
      },
      set: (value) => { set!.call(document, value); },
    });
  });
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'opt_out_capturing');
  expect((await context.cookies()).map((c) => [c.name, c.domain])).toEqual([['mf_consent', '.shop.test']]);
});

test('opting out and in again does not bring back the events of other tabs', async ({ context, net }) => {
  net.answer = 'down';
  const [here, there] = await Promise.all([1, 2].map(async () => {
    const p = await context.newPage();
    await p.goto(WWW);
    await loaded(p);
    return p;
  }));
  await call(there, 'capture', 'before');
  await call(here, 'opt_out_capturing');
  await call(here, 'opt_in_capturing');
  net.answer = 'ok';
  await call(there, 'capture', 'after');
  await expect.poll(net.names, { timeout: 15_000 }).toContain('after');
  expect(net.names()).not.toContain('before');
});

test('waiting events are not sent to another project', async ({ page, net }) => {
  net.answer = 'down';
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'capture', 'for_the_first');
  const old = 'mf_event_mf_gone_01900000-0000-7000-8000-000000000000';
  await page.evaluate((name) => localStorage.setItem(name, '{}'), old);
  const html = net.html;
  net.html = html.replace(KEY, 'mf_other');
  await page.reload();
  await loaded(page);
  net.answer = 'ok';
  net.requests = [];
  await expect.poll(() => net.requests.length).toBeGreaterThan(0);
  expect(net.requests.flat().map((e) => e.event)).toEqual(['$pageview']);
  expect(await page.evaluate((name) => localStorage.getItem(name), old)).toBeNull();
  net.html = html;
  await page.reload();
  await expect.poll(net.names).toContain('for_the_first');
});

test('a wrong key stops and says so', async ({ page, net }) => {
  net.answer = 'unauthorized';
  const says = page.waitForEvent('console', (m) => m.text().includes('write key is not valid'));
  await page.goto(WWW);
  await says;
  const before = net.requests.length;
  await call(page, 'capture', 'more');
  await page.waitForTimeout(3500);
  expect(net.requests).toHaveLength(before);
});

test('robots are not recorded', async ({ page, context, net }) => {
  await context.addInitScript(() => Object.defineProperty(Navigator.prototype, 'webdriver', { get: () => true }));
  await page.goto(WWW);
  await loaded(page);
  await call(page, 'capture', 'automated');
  await page.waitForTimeout(3500);
  expect(net.requests).toEqual([]);
});

test('a page works when the script is blocked', async ({ page, net }) => {
  await page.route('**/mf.js', (route) => route.abort());
  await page.goto(WWW);
  await call(page, 'capture', 'nobody_hears');
  await call(page, 'identify', 'user_1');
  expect(net.requests).toEqual([]);
});

test('the npm package does the same', async ({ page, net }) => {
  net.html = `<script type="module">
    import * as mf from 'http://stats.shop.test/index.js';
    mf.register({ plan: 'pro' });
    mf.init('${KEY}', { api_host: 'http://stats.shop.test/' });
    mf.init('${KEY}', { api_host: 'http://stats.shop.test/' });
    mf.capture('from_npm');
    window.id = mf.get_distinct_id();
  </script>`;
  await page.goto(WWW);
  await expect.poll(net.names).toEqual(['$pageview', 'from_npm']);
  expect(net.stored[0].distinct_id).toBe(await page.evaluate(() => (window as any).id));
  expect(net.stored[0].properties.plan).toBe('pro');
});

test('the npm package can be loaded on a server', async () => {
  const mf = await import(new URL('../dist/index.js', import.meta.url).href);
  mf.init(KEY, { api_host: 'http://stats.shop.test' });
  mf.capture('on_the_server');
  mf.identify('user_1');
  mf.reset();
  mf.opt_out_capturing();
  expect(mf.get_distinct_id()).toBeUndefined();
});
