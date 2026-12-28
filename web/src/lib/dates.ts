/** Days are "2026-12-28" and always UTC, like the days and weeks that the server counts in. */
export type Day = string;

const DAY = 86_400_000;
const LONG = 92; // days that still fit as one bar each

export const today = (): Day => new Date().toISOString().slice(0, 10);
export const addDays = (day: Day, n: number): Day => new Date(Date.parse(day) + n * DAY).toISOString().slice(0, 10);
export const daysBetween = (from: Day, to: Day) => Math.round((Date.parse(to) - Date.parse(from)) / DAY);
export const monday = (day: Day): Day => addDays(day, -((new Date(day).getUTCDay() + 6) % 7));
const sunday = (day: Day): Day => addDays(monday(day), 6);
export const isDay = (s: string) => /^\d{4}-\d\d-\d\d$/.test(s) && !Number.isNaN(Date.parse(s)) && new Date(s).toISOString().startsWith(s);

export interface Range {
  from: Day;
  /** Included. */
  to: Day;
  /** One bar stands for 7 days, Monday to Sunday, instead of for one. */
  weekly: boolean;
}

/** Dates as a board stores them: "-12w", "-28d", or "2026-10-01" with an end. */
export interface Dates { from: string; to?: string }

/** "-12w" is 12 finished weeks. "-28d" includes today. Of a long range of dates, only its finished weeks count. */
export function resolve({ from, to }: Dates, now = today()): Range {
  const last = /^-(\d+)([dw])$/.exec(from);
  if (last?.[2] === 'w') return { from: addDays(monday(now), -7 * Number(last[1])), to: addDays(monday(now), -1), weekly: true };
  if (last) return byWeek({ from: addDays(now, 1 - Number(last[1])), to: now, weekly: false }, now);
  return byWeek({ from, to: to ?? now, weekly: false }, now);
}

function byWeek(r: Range, now: Day): Range {
  const whole = r.from === monday(r.from) && r.to === sunday(r.to) && r.to < now && daysBetween(r.from, r.to) >= 27;
  if (!whole && daysBetween(r.from, r.to) < LONG) return r;
  const end = r.to === sunday(r.to) && r.to < now ? r.to : addDays(monday(r.to < now ? r.to : now), -1);
  return { from: monday(r.from), to: end, weekly: true };
}

/** Every week that the range touches, for charts that only know whole weeks. */
export const wholeWeeks = (r: Range): Range => ({ from: monday(r.from), to: sunday(r.to), weekly: true });

/** The same number of days right before the range. */
export const lengthOf = (r: Range) => daysBetween(r.from, r.to) + 1;

const format = (options: Intl.DateTimeFormatOptions) => {
  const f = new Intl.DateTimeFormat('en-US', { timeZone: 'UTC', ...options });
  return (at: string) => f.format(new Date(at));
};
const short = format({ month: 'short', day: 'numeric' });
const long = format({ month: 'short', day: 'numeric', year: 'numeric' });
const withWeekday = format({ weekday: 'long', month: 'long', day: 'numeric' });
const withWeekdayAndYear = format({ weekday: 'long', month: 'long', day: 'numeric', year: 'numeric' });
export const clock = format({ hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });

const thisYear = (at: string) => at.slice(0, 4) === today().slice(0, 4);
export const showDay = (at: string) => (thisYear(at) ? short : long)(at);
export const showLongDay = (at: string) => (thisYear(at) ? withWeekday : withWeekdayAndYear)(at);
export const showMoment = (at: string) => `${showDay(at)}, ${clock(at)}`;
export const showRange = ({ from, to }: Range) => (from === to ? showDay(from) : `${showDay(from)} to ${showDay(to)}`);

export const presets = [
  { value: '-6w', label: 'Last 6 weeks' },
  { value: '-12w', label: 'Last 12 weeks' },
  { value: '-26w', label: 'Last 26 weeks' },
  { value: '-7d', label: 'Last 7 days' },
  { value: '-28d', label: 'Last 28 days' },
  { value: '-90d', label: 'Last 90 days' },
];

export function describeDates(d: Dates): string {
  const last = /^-(\d+)([dw])$/.exec(d.from);
  if (!last) return showRange({ from: d.from, to: d.to ?? today(), weekly: false });
  const n = Number(last[1]);
  return `Last ${n} ${last[2] === 'w' ? 'week' : 'day'}${n === 1 ? '' : 's'}`;
}
