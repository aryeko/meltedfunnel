import { expect, test } from 'vitest';
import type { Property } from './api';
import { asCurl, comeBack, fromQuery, missing, read, toQuery, toRun } from './chart';
import type { Chart } from './chart';
import type { Range } from './dates';

const de: Property = { key: 'country', type: 'event', operator: 'exact', value: 'DE' };
export const charts: Chart[] = [
  { type: 'trend', event: 'signed_up', filters: [] },
  { type: 'users', filters: [de] },
  { type: 'breakdown', event: 'signed_up', by: 'country', limit: 6, filters: [] },
  { type: 'funnel', steps: ['a', 'b'], window: { size: 2, unit: 'hour' }, filters: [de, { ...de, operator: 'is_not', value: 'a:b' }] },
  { type: 'retention', event: 'signed_up', filters: [] },
];

test.each(charts)('a saved $type chart reads back the same', (c) => {
  expect(fromQuery(JSON.parse(JSON.stringify(toQuery(c))))).toEqual(c);
});

const weeks: Range = { from: '2026-12-14', to: '2026-12-27', weekly: true };

test('a trend asks for the time before too, and adds days up to weeks', () => {
  const c = charts[0];
  expect(toRun(c, weeks).dateRange).toEqual({ date_from: '2026-11-30', date_to: '2026-12-27' });
  const data = Array.from({ length: 28 }, (_, i) => (i < 14 ? 1 : 10));
  expect(read(c, weeks, { results: [{ data }] })).toEqual({
    type: 'series', total: 140, before: 14,
    points: [{ day: '2026-12-14', value: 70, before: 7 }, { day: '2026-12-21', value: 70, before: 7 }],
  });
});

test('a trend by day', () => {
  const r: Range = { from: '2026-12-26', to: '2026-12-27', weekly: false };
  expect(read(charts[0], r, { results: [{ data: [1, 2, 3, 4] }] })).toMatchObject({ total: 7, before: 3, points: [{ day: '2026-12-26', value: 3, before: 1 }, { day: '2026-12-27', value: 4, before: 2 }] });
});

test('weekly people cover every week that the dates touch', () => {
  const r: Range = { from: '2026-12-20', to: '2026-12-22', weekly: false };
  expect(toRun(charts[1], r).dateRange).toEqual({ date_from: '2026-11-30', date_to: '2026-12-27' });
  expect(read(charts[1], r, { results: [{ data: [1, 2, 3, 4] }] })).toMatchObject({ points: [{ day: '2026-12-14', value: 3, before: 1 }, { day: '2026-12-21', value: 4, before: 2 }] });
});

test('retention stops at the most weeks that the server returns', () => {
  const years: Range = { from: '2024-01-01', to: '2026-12-27', weekly: true };
  expect(toRun(charts[4], years).dateRange).toEqual({ date_from: '2025-12-22', date_to: '2026-12-27' });
  expect(toRun(charts[4], weeks).dateRange).toEqual({ date_from: '2026-12-14', date_to: '2026-12-27' });
});

test('only people who had the time count as not coming back', () => {
  expect(comeBack([{ counts: [10, 5, 2] }, { counts: [20, 4] }, { counts: [30] }], 1)).toEqual({ back: 9, of: 30 });
});

test('a quote in a filter does not end the command', () => {
  const query = toQuery({ type: 'trend', event: "it's", filters: [] });
  const command = asCurl('http://localhost:8000', 1, query);
  expect(command).toContain(`it'\\''s`);
  expect(command).toContain('"Authorization: Bearer $READ_KEY"');
});

test('charts know which of their dates are deleted', () => {
  const week = { from: '2026-12-08', to: '2026-12-14', weekly: false };
  const users: Chart = { type: 'users', filters: [] };
  const trend: Chart = { type: 'trend', event: 'a', filters: [] };
  const funnel: Chart = { type: 'funnel', steps: ['a', 'b'], window: { size: 7, unit: 'day' }, filters: [] };
  expect(missing('2026-12-01', [trend, funnel], week)).toBeUndefined();
  expect(missing('2026-12-01', [trend, users], week)).toBe('before'); // whole weeks from December 7, and two before
  expect(missing('2026-12-08', [funnel], week)).toBeUndefined();
  expect(missing('2026-12-08', [funnel, users], week)).toBe('dates');
});
