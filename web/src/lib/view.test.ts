import { expect, test } from 'vitest';
import type { Property } from './api';
import { charts } from './chart.test';
import { readExploration, readView, sameView, writeExploration, writeView } from './view';

const filters: Property[] = [
  { key: 'a:b%', type: 'event', operator: 'exact', value: 'x:y&z=1' },
  { key: 'plan', type: 'event', operator: 'is_not', value: 'free tier' },
];
const saved = { dates: { from: '-12w' }, filters };

test('a view survives the address', () => {
  for (const view of [saved, { dates: { from: '2026-10-01', to: '2026-10-31' }, filters: [] }]) {
    expect(readView(new URLSearchParams(writeView(view).toString()), { dates: { from: '-28d' }, filters })).toEqual(view);
  }
});

test('without anything in the address, the board decides', () => {
  expect(readView(new URLSearchParams(), saved)).toEqual(saved);
  expect(readView(new URLSearchParams('dates=-7d'), saved)).toEqual({ dates: { from: '-7d' }, filters });
  expect(sameView(saved, { ...saved, filters: [] })).toBe(false);
});

test.each(charts)('a question about $type survives the address', (chart) => {
  const e = { chart, dates: { from: '-90d' }, insight: 7 };
  expect(readExploration(new URLSearchParams(writeExploration(e)))).toEqual(e);
});

test('an address made by hand cannot break a page', () => {
  for (const bad of ['chart=funnel&event=a', 'chart=breakdown&event=a', 'chart=trend', 'chart=pie&event=a', '']) expect(readExploration(new URLSearchParams(bad))).toBeUndefined();
  for (const dates of ['-0d', '2026-13-01..2026-13-02', '2026-02-02..2026-02-01', 'x', '-9999w']) {
    expect(readExploration(new URLSearchParams({ chart: 'trend', event: 'a', dates }))?.dates).toEqual({ from: '-28d' });
  }
});
