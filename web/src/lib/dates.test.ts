import { expect, test } from 'vitest';
import { addDays, isDay, lengthOf, monday, resolve, wholeWeeks } from './dates';

const wednesday = '2026-12-30';

test('last weeks are finished, Monday to Sunday', () => {
  expect(resolve({ from: '-12w' }, wednesday)).toEqual({ from: '2026-10-05', to: '2026-12-27', weekly: true });
  expect(resolve({ from: '-1w' }, '2026-12-28')).toEqual({ from: '2026-12-21', to: '2026-12-27', weekly: true });
  expect(resolve({ from: '-1w' }, '2026-12-27').to).toBe('2026-12-20'); // this Sunday is not over
});

test('last days include today', () => {
  const r = resolve({ from: '-28d' }, wednesday);
  expect(r).toEqual({ from: '2026-12-03', to: wednesday, weekly: false });
  expect(lengthOf(r)).toBe(28);
  expect(resolve({ from: '-90d' }, wednesday).weekly).toBe(false);
});

test('a long range counts whole, finished weeks', () => {
  expect(resolve({ from: '2026-06-03', to: '2026-12-30' }, wednesday)).toEqual({ from: '2026-06-01', to: '2026-12-27', weekly: true });
  expect(resolve({ from: '-365d' }, wednesday).to).toBe('2026-12-27');
  // whole weeks get one bar each even in a short range, but not two weeks alone
  expect(resolve({ from: '2026-11-02', to: '2026-11-29' }, wednesday).weekly).toBe(true);
  expect(resolve({ from: '2026-11-16', to: '2026-11-29' }, wednesday).weekly).toBe(false);
});

test('a range is never backwards', () => {
  for (let n = 0; n < 400; n++) {
    const r = resolve({ from: addDays(wednesday, -n), to: wednesday }, wednesday);
    expect(r.from <= r.to).toBe(true);
    expect(r.to <= wednesday).toBe(true);
    if (r.weekly) expect(lengthOf(r) % 7).toBe(0);
  }
});

test('weeks across the end of a year', () => {
  expect(monday('2027-01-01')).toBe('2026-12-28');
  expect(monday('2026-12-27')).toBe('2026-12-21');
  expect(wholeWeeks({ from: '2026-12-31', to: '2027-01-01', weekly: false })).toEqual({ from: '2026-12-28', to: '2027-01-03', weekly: true });
});

test('isDay refuses days that do not exist', () => {
  expect(isDay('2026-02-28')).toBe(true);
  expect(isDay('2026-02-30')).toBe(false);
  expect(isDay('yesterday')).toBe(false);
});
