import { afterEach, expect, test, vi } from 'vitest';
import { axisTop, biggestDrop, percent } from '../format';
import { change, finished, nameWeek, newestFullWeek, periodBefore } from './headline';
import { guessSignup, humanize, showValue } from './words';

afterEach(() => { vi.useRealTimers(); });

test('weeks by name', () => {
  vi.useFakeTimers({ now: Date.parse('2026-12-30') });
  expect(nameWeek('2026-12-28', '2026-12-30')).toBe('this week so far');
  expect(nameWeek('2026-12-21', '2026-12-30')).toBe('last week');
  expect(nameWeek('2026-12-14', '2026-12-30')).toBe('in the week of Dec 14');
  vi.setSystemTime(Date.parse('2027-01-02'));
  expect(nameWeek('2026-12-14', '2027-01-02')).toBe('in the week of Dec 14, 2026');
});

test('a week in progress is not the newest full one', () => {
  expect(newestFullWeek(['2026-12-14', '2026-12-21', '2026-12-28'], '2026-12-30')).toBe(1);
  expect(newestFullWeek(['2026-12-28'], '2026-12-30')).toBe(0);
  expect(finished([{ day: '2026-12-21', counts: [9, 1] }, { day: '2026-12-28', counts: [4] }], '2026-12-30')).toEqual([{ day: '2026-12-21', counts: [9] }]);
});

test('changes', () => {
  expect(change(227, 100)).toBe('+127%');
  expect(change(50, 100)).toBe('−50%');
  expect(change(5, 0)).toBeUndefined();
  expect(periodBefore({ from: '2026-10-05', to: '2026-12-27', weekly: true })).toBe('the 12 weeks before');
});

test('words', () => {
  expect(humanize('project_created')).toBe('Project created');
  expect(humanize('orderPlaced')).toBe('Order placed');
  expect(humanize('___')).toBe('___');
  expect(guessSignup(['page_viewed', 'user signed up'])).toBe('user signed up');
  expect(showValue('country', 'DE')).toBe('Germany');
  expect(showValue('plan', 'DE')).toBe('DE');
});

test('numbers', () => {
  expect(percent(1, 1000)).toBe('<1%');
  expect(percent(999, 1000)).toBe('>99%');
  expect(biggestDrop([100, 50, 10])).toBe(2);
  for (const n of [0, 1, 11, 99, 250, 1001, 7e6]) { expect(axisTop(n)).toBeGreaterThanOrEqual(n); expect(Number.isInteger(axisTop(n) / 2)).toBe(true); }
});
