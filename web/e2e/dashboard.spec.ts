import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { AxeBuilder } from '@axe-core/playwright';
import { devices, expect, test } from '@playwright/test';
import { choose, copyBoard, demo, removeBoard, watch } from './helpers';

const whole = (n: number) => n.toLocaleString('en-US');

test('the board shows the numbers of the API', async ({ page, request }) => {
  const errors = watch(page);
  const id = await demo(request);
  const asked: { query: { kind: string }; answer: any }[] = [];
  page.on('response', async (r) => { if (r.url().endsWith('/query/')) asked.push({ query: r.request().postDataJSON().query, answer: await r.json() }); });
  await page.goto(`/p/${id}`);
  await expect(page.getByRole('heading', { name: 'Who stays' })).toBeVisible();
  await expect.poll(() => asked.length).toBe(4);
  const answer = (kind: string) => asked.find((a) => a.query.kind === kind)!.answer.results;

  const cohorts: { values: { count: number }[] }[] = answer('RetentionQuery');
  expect(cohorts).toHaveLength(12);
  const active = cohorts.reduce((sum, c) => sum + c.values.at(-1)!.count, 0);
  await expect(page.locator('.mf-stage .text-stage-number')).toHaveText(whole(active));
  await expect(page.locator('.mf-block')).toHaveCount((12 * 13) / 2);

  const steps: { count: number }[] = answer('FunnelsQuery');
  for (const s of steps) await expect(page.locator('.mf-columns').getByText(whole(s.count), { exact: true })).toBeVisible();

  const trend = asked.find((a) => 'interval' in a.query)?.answer.results[0].data ?? answer('TrendsQuery')[0].data;
  await expect(page.locator('.mf-figure .text-figure')).toHaveText(whole(trend.slice(trend.length / 2).reduce((a: number, b: number) => a + b, 0)));
  expect(errors).toEqual([]);
});

test('blocks answer to the pointer, the keyboard and the table', async ({ page, request }) => {
  await page.goto(`/p/${await demo(request)}`);
  const city = page.getByRole('application', { name: /People active/ });
  const readout = page.locator('.mf-readout');
  await expect(readout).toContainText('active 11 weeks later');
  await city.focus();
  await page.keyboard.press('ArrowLeft');
  await expect(readout).toContainText('active 10 weeks later');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowDown'); // off the edge: stays
  await expect(readout).toContainText('active 10 weeks later');
  await page.locator('.mf-block[data-row="11"][data-col="0"]').hover();
  await expect(readout).toContainText('people joined');
  await page.getByRole('button', { name: 'Table' }).click();
  await expect(page.getByRole('table', { name: /Share still active/ })).toBeVisible();
  await expect(city).toBeHidden();
});

test('dates and filters live in the address until they are kept', async ({ page, request }) => {
  const project = await demo(request);
  const board = await copyBoard(request, project, `View ${Date.now()}`);
  const title = page.getByRole('heading', { level: 1 });
  await page.goto(`/p/${project}/boards/${board}`);
  const before = await title.textContent();
  await choose(page, 'Dates', 'Last 6 weeks');
  await expect(title).not.toHaveText(before!);
  await expect(page).toHaveURL(/dates=-6w/);
  await page.getByRole('button', { name: /^Add a filter/ }).click();
  await page.getByRole('option', { name: 'country', exact: true }).click();
  await choose(page, 'Value', 'DE');
  await page.getByRole('button', { name: 'Add filter' }).click();
  await expect(page.getByText('country is DE')).toBeVisible();
  await expect(page.locator('.mf-ranked li')).toHaveCount(1); // Countries has only Germany left
  await page.reload();
  await expect(page.getByText('country is DE')).toBeVisible();
  await page.getByRole('button', { name: 'Keep this view' }).click();
  await expect(page.getByRole('button', { name: 'Keep this view' })).toBeHidden();
  await page.goto(`/p/${project}/boards/${board}`);
  await expect(page.getByText('country is DE')).toBeVisible();
  // taking the filter away again is a view of its own
  await page.getByRole('button', { name: /Remove filter/ }).click();
  await expect(page.locator('.mf-ranked li')).toHaveCount(6);
  await removeBoard(request, project, board);
});

test('dates of one\'s own are checked and stay in the list', async ({ page, request }) => {
  await page.goto(`/p/${await demo(request)}`);
  await choose(page, 'Dates', 'Choose dates');
  const show = page.getByRole('button', { name: 'Show these dates' });
  await page.getByLabel('First day').fill('2026-11-20');
  await page.getByLabel('Last day').fill('2026-11-02');
  await expect(page.getByRole('alert')).toContainText('The first day must come before the last');
  await expect(show).toBeDisabled();
  await page.getByLabel('First day').fill('2016-01-01');
  await expect(page.getByRole('alert')).toContainText('at most ten years');
  await page.getByLabel('First day').fill('2026-11-02');
  await page.getByLabel('Last day').fill('2026-11-20');
  await show.click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText(/Nov 2(, 2026)? to Nov 20/);
  await page.reload();
  await expect(page.getByRole('button', { name: /^Dates/ })).toContainText(/Nov 2(, 2026)? to Nov 20/);
});

test('lists and menus work from the keyboard', async ({ page, request }) => {
  const project = await demo(request);
  const board = await copyBoard(request, project, `Keyboard ${Date.now()}`);
  await page.goto(`/p/${project}/boards/${board}`);
  const dates = page.getByRole('button', { name: /^Dates/ });
  await dates.focus();
  await page.keyboard.press('ArrowDown'); // opens the list
  await page.keyboard.type('last 28');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/dates=-28d/);
  await expect(dates).toBeFocused();
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Home');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press(' ');
  await expect(page).toHaveURL(/dates=-26w/);
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('End');
  await page.keyboard.press('Escape'); // changes nothing
  await expect(page.getByRole('listbox')).toBeHidden();
  await expect(page).toHaveURL(/dates=-26w/);

  const boards = page.getByRole('button', { name: 'Boards' });
  await boards.focus();
  await page.keyboard.press('ArrowDown');
  const items = page.getByRole('menu').locator('[role^=menuitem]');
  await page.keyboard.press('End');
  await expect(items.last()).toBeFocused();
  await page.keyboard.press('ArrowDown'); // from the last to the first
  await expect(items.first()).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('menu')).toBeHidden();
  await expect(boards).toBeFocused();
  await removeBoard(request, project, board);
});

test('a question goes from Explore to a board and back', async ({ page, request }) => {
  const errors = watch(page);
  const project = await demo(request);
  const name = `Explore ${Date.now()}`;
  const board = await copyBoard(request, project, name);
  await page.goto(`/p/${project}/explore`);
  await expect(page.getByRole('heading', { level: 1 })).toContainText('signed_up');
  await choose(page, 'Chart', 'Funnel');
  await expect(page).toHaveURL(/chart=funnel/);
  await choose(page, 'Step 2', 'project_created');
  await page.getByRole('button', { name: /^Add a step/ }).click();
  await page.getByRole('option', { name: 'order_completed' }).click();
  await expect(page.getByRole('table').getByRole('row')).toHaveCount(4);
  await page.getByRole('button', { name: 'Remove step 1, signed_up' }).click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText('project_created to order_completed within 7 days');
  await page.goBack(); // one step in the history for the whole exploration
  await page.goForward();
  await expect(page.getByRole('table').getByRole('row')).toHaveCount(3);

  await page.getByRole('button', { name: 'Save to board' }).click();
  await page.getByRole('textbox', { name: 'Name' }).fill('Ordering');
  await choose(page, 'Board', name);
  await page.getByRole('button', { name: 'Save chart' }).click();
  await expect(page).toHaveURL(new RegExp(`/boards/${board}$`));
  await expect(page.getByRole('heading', { name: 'Ordering' })).toBeVisible();

  const options = page.getByRole('button', { name: 'Options for Ordering' });
  await page.goto(`${page.url()}?is=country:DE`); // the board's filter must not be saved with the chart
  await options.click();
  await page.getByRole('menuitem', { name: 'Open in Explore' }).click();
  await choose(page, 'Finish within', '30 days');
  await page.getByRole('button', { name: 'Save changes' }).click();
  await expect(page.getByText(/^Within 30 days(, at \d\d:\d\d UTC)?$/)).toBeVisible(); // a filter would stand beside it
  await options.click();
  await page.getByRole('menuitem', { name: 'Rename' }).click();
  await page.getByRole('textbox', { name: 'Name' }).fill('Orders');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { name: 'Orders' })).toBeVisible();
  await page.getByRole('button', { name: 'Options for Orders' }).click();
  await page.getByRole('menuitem', { name: 'Delete' }).click();
  await page.getByRole('button', { name: 'Delete chart' }).click();
  await expect(page.getByRole('button', { name: 'Options for Orders' })).toBeHidden();

  await page.getByRole('button', { name: 'Boards' }).click();
  await page.getByRole('menuitem', { name: 'Delete this board' }).click();
  await page.getByRole('button', { name: 'Delete board' }).click();
  await expect(page.getByRole('heading', { name: /Weekly review/ })).toBeVisible();
  expect(errors).toEqual([]);
});

test('every kind of chart draws', async ({ page, request }) => {
  const errors = watch(page);
  await page.goto(`/p/${await demo(request)}/explore`);
  await expect(page.locator('.mf-bar').first()).toBeVisible();
  for (const [type, mark] of [['Breakdown', '.mf-ranked li'], ['Retention', '.mf-block'], ['Weekly people', '.mf-bar'], ['Funnel', '.mf-slabs'], ['Trend', '.mf-bar']]) {
    await choose(page, 'Chart', type);
    await expect(page.locator(mark).first()).toBeVisible();
  }
  for (const dates of ['Last 26 weeks', 'Last 7 days', 'Last 90 days']) {
    await choose(page, 'Dates', dates);
    await expect(page.locator('[aria-busy=true]')).toHaveCount(0);
    await expect(page.locator('.mf-bar').first()).toBeVisible();
  }
  expect(errors).toEqual([]);
});

test('the copied command answers the same question', async ({ page, request, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  const project = await demo(request);
  await page.goto(`/p/${project}/explore?chart=trend&event=signed_up&dates=-26w`);
  const title = await page.getByRole('heading', { level: 1 }).filter({ hasText: 'signed_up' }).textContent();
  await page.getByRole('button', { name: 'Copy as API call' }).click();
  await expect(page.getByRole('button', { name: 'Copied' })).toBeVisible();
  const command = await page.evaluate(() => navigator.clipboard.readText());
  const [, url] = /^curl '(.*?)'/.exec(command)!;
  const [, body] = /-d '(.*)'$/s.exec(command)!;
  const answer = await (await request.post(url, { headers: { Authorization: 'Bearer mf_demo_read_key' }, data: JSON.parse(body) })).json();
  expect(title).toContain(whole(answer.results[0].count));
});

test('a new project goes from nothing to a board', async ({ page, request }) => {
  const errors = watch(page);
  await page.goto('/');
  await page.getByRole('banner').getByRole('button').click();
  const name = `Test ${Date.now()}`;
  await page.getByRole('menuitem', { name: 'New project' }).click();
  await page.getByRole('textbox', { name: 'Name' }).fill(name);
  await page.getByRole('button', { name: 'Create project' }).click();
  await expect(page.getByRole('button', { name })).toBeVisible();
  await expect(page.getByText('Waiting for the first event')).toBeVisible();
  const command = await page.locator('.mf-code', { hasText: 'curl' }).textContent();
  const [, url] = /^curl (\S+)/.exec(command!)!;
  const [, key] = /Bearer (\S+)'/.exec(command!)!;
  const [, body] = /-d '(.*)'$/s.exec(command!)!;
  const sent = await request.post(url, { headers: { Authorization: `Bearer ${key}` }, data: JSON.parse(body) });
  expect(sent.ok()).toBe(true);
  await expect(page.getByRole('heading', { name: 'The first block is in place' })).toBeVisible();
  await page.getByRole('button', { name: 'Create the board' }).click();
  await expect(page.getByText('1 signed up this week so far')).toBeVisible();
  await expect(page.locator('.mf-readout')).toContainText('1 person joined');
  await page.getByRole('link', { name: 'People' }).click();
  await page.getByRole('link', { name: 'user_123' }).click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText('user_123 signed up');
  expect(errors).toEqual([]);
});

test('the script tag sends events from another site', async ({ page, browser }) => {
  const errors = watch(page);
  await page.goto('/');
  await page.getByRole('banner').getByRole('button').click();
  const name = `Site ${Date.now()}`;
  await page.getByRole('menuitem', { name: 'New project' }).click();
  await page.getByRole('textbox', { name: 'Name' }).fill(name);
  await page.getByRole('button', { name: 'Create project' }).click();
  await expect(page.getByRole('button', { name })).toBeVisible(); // the project before it may show a tag too
  const tag = await page.locator('.mf-code', { hasText: 'mf.js' }).textContent();

  const site = createServer((_, answer) => answer.setHeader('Content-Type', 'text/html').end(`<!doctype html><title>Shop</title>${tag}`));
  await new Promise<void>((ready) => site.listen(0, '127.0.0.1', ready));
  // The SDK skips browsers that say they are headless or controlled by a program.
  const visit = await browser.newContext({ userAgent: devices['Desktop Chrome'].userAgent });
  await visit.addInitScript(() => Object.defineProperty(Navigator.prototype, 'webdriver', { get: () => false }));
  const shop = await visit.newPage();
  await shop.goto(`http://127.0.0.1:${(site.address() as AddressInfo).port}/pricing`);
  await shop.evaluate(() => { const mf = (window as any).meltedfunnel; mf.identify('user_7'); mf.capture('signed_up'); });
  await shop.waitForFunction(() => (window as any).meltedfunnel.init);
  await shop.goto('about:blank'); // sends what is left
  site.close();

  await expect(page.getByRole('heading', { name: 'The first block is in place' })).toBeVisible();
  await visit.close();
  await page.getByRole('button', { name: 'Create the board' }).click();
  await expect(page.getByText('1 signed up this week so far')).toBeVisible();
  await page.getByRole('link', { name: 'People' }).click();
  await page.getByRole('link', { name: 'user_7' }).first().click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText('user_7 signed up');
  await expect(page.locator('.mf-facts > div', { hasText: 'Events' }).locator('dd')).toHaveText('3'); // with the page view before the login
  expect(errors).toEqual([]);
});

test('any ID finds the person', async ({ page, request }) => {
  const project = await demo(request);
  const now = Date.now();
  const list = await (await request.post(`/api/projects/${project}/query/`, { data: { query: {
    kind: 'EventsQuery', select: ['distinct_id', 'properties'], event: '$identify', limit: 1, after: new Date(now - 60 * 864e5).toISOString(), before: new Date(now).toISOString(),
  } } })).json();
  const [known, properties] = list.results[0];
  const anonymous = (typeof properties === 'string' ? JSON.parse(properties) : properties).$anon_distinct_id;
  await page.goto(`/p/${project}/people`);
  await page.getByLabel('Find a person by any ID').fill(anonymous);
  await page.getByRole('button', { name: 'Find' }).click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText(known);
  await expect(page.getByText(`${anonymous} is the same person`)).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Their signup week' })).toBeVisible();
  const events = Number(await page.locator('.mf-facts > div', { hasText: 'Events' }).locator('dd').textContent());
  const earlier = page.getByRole('button', { name: 'Show earlier events' });
  while (await earlier.isVisible()) { await earlier.click(); await expect(page.getByRole('button', { name: 'Loading' })).toBeHidden(); }
  await expect(page.locator('.mf-events li')).toHaveCount(events); // the first and the last one too
  await page.getByLabel('Find a person by any ID').fill('nobody/at all?');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Nobody has this ID nobody/at all?');
});

test('a deleted person is gone from the charts', async ({ page, request }) => {
  const project = await demo(request);
  const now = Date.now();
  // the oldest login, so that no other test looks at the same person
  const list = await (await request.post(`/api/projects/${project}/query/`, { data: { query: {
    kind: 'EventsQuery', select: ['distinct_id'], event: '$identify', orderBy: ['timestamp ASC'], limit: 1, after: new Date(now - 30 * 7 * 864e5).toISOString(), before: new Date(now).toISOString(),
  } } })).json();
  const id = list.results[0][0];
  await page.goto(`/p/${project}/people/${id}`);
  const events = await page.locator('.mf-facts > div', { hasText: 'Events' }).locator('dd').textContent();
  await page.getByRole('button', { name: 'Delete this person' }).click();
  await expect(page.getByRole('dialog')).toContainText(`All ${events} events go, from all 2 IDs`);
  await page.getByRole('button', { name: 'Delete person', exact: true }).click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText('This person is being deleted');
  await page.getByRole('button', { name: 'See all deletions' }).click();
  const latest = page.getByRole('table', { name: 'Requests to delete people' }).locator('tbody tr').first();
  await expect(latest).toContainText('Gone from charts');
  await expect(latest.locator('td').last()).toHaveText(events!);
  await page.goto(`/p/${project}/people/${id}`);
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Nobody has this ID');
});

test('charts say since when events are kept', async ({ page, request }) => {
  const project = await demo(request);
  const first = new Date(Date.now() - 50 * 864e5).toISOString().slice(0, 10);
  await page.route('**/api/projects/', async (route) => {
    const answer = await (await route.fetch()).json();
    for (const p of answer.results) p.events_from = first;
    await route.fulfill({ json: answer });
  });
  await page.goto(`/p/${project}/explore`);
  await expect(page.getByText(/^Events before .* are deleted, so comparisons/)).toBeVisible();
  await choose(page, 'Dates', 'Last 12 weeks');
  await expect(page.getByText(/^Events before .* are deleted, so charts/)).toBeVisible();
  await choose(page, 'Dates', 'Last 7 days');
  await expect(page.getByText(/^Events before/)).toBeHidden();
});

test('a key works until it is revoked', async ({ page, request }) => {
  const project = await demo(request);
  const name = `Key ${Date.now()}`;
  await page.goto(`/p/${project}/settings`);
  await page.getByRole('button', { name: 'Create a key' }).click();
  await page.getByRole('textbox', { name: 'Name' }).fill(name);
  await page.getByRole('button', { name: 'Create key' }).click();
  const key = await page.getByRole('dialog').locator('pre').textContent();
  await page.getByRole('button', { name: 'Done' }).click();
  const status = async () => (await fetch(new URL(`/api/projects/${project}/event_definitions/`, page.url()), { headers: { Authorization: `Bearer ${key}` } })).status;
  expect(await status()).toBe(200);
  await page.getByRole('button', { name: `Revoke ${name}` }).click();
  await page.getByRole('button', { name: 'Revoke key', exact: true }).click();
  await expect(page.getByRole('button', { name: `Revoke ${name}` })).toBeHidden();
  expect(await status()).toBe(401);
});

test('errors say what happened and can be tried again', async ({ page, request }) => {
  const project = await demo(request);
  let broken = true;
  await page.route('**/query/', (route) => (broken ? route.fulfill({ status: 503, json: { detail: 'too many queries, try again' } }) : route.continue()));
  await page.goto(`/p/${project}`);
  await expect(page.getByRole('alert')).toHaveCount(4);
  await expect(page.getByRole('alert').first()).toContainText('Too many queries, try again.');
  broken = false;
  await page.locator('.mf-stage').getByRole('button', { name: 'Try again' }).click();
  await expect(page.locator('.mf-block').first()).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(3);
});

for (const scheme of ['light', 'dark'] as const) {
  for (const width of [1440, 390]) {
    test(`every page is accessible and fits: ${scheme}, ${width} px`, async ({ page, request }) => {
      const project = await demo(request);
      await page.emulateMedia({ colorScheme: scheme });
      await page.setViewportSize({ width, height: 900 });
      const events = await (await request.post(`/api/projects/${project}/query/`, { data: { query: { kind: 'EventsQuery', select: ['distinct_id'], event: 'signed_up', limit: 1, after: '2020-01-01T00:00:00Z', before: '2100-01-01T00:00:00Z' } } })).json();
      for (const path of ['', '/explore', '/explore?chart=funnel&event=page_viewed&event=signed_up&event=order_completed', '/explore?chart=breakdown&event=signed_up&by=country', '/people', `/people/${events.results[0][0]}`, '/settings', '/nothing']) {
        await page.goto(`/p/${project}${path}`);
        await expect(page.locator('main .mf-page-title, main .mf-notice').first()).toBeVisible();
        await expect(page.locator('.mf-notice--loading, [aria-busy=true]')).toHaveCount(0);
        const { violations } = await new AxeBuilder({ page }).analyze();
        expect(violations.map((v) => `${path} ${v.id}: ${v.nodes[0].html}`)).toEqual([]);
        expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), `${path} scrolls sideways`).toBeLessThanOrEqual(0);
      }
    });
  }
}
