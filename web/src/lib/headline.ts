import { count, percent } from '../format';
import type { Answer, Chart } from './chart';
import { comeBack, datesOf } from './chart';
import { addDays, lengthOf, monday, showDay, showRange, today } from './dates';
import type { Range } from './dates';
import { humanize, plural, showValue } from './words';

export const showWindow = ({ size, unit }: { size: number; unit: string }) => `${size} ${plural(size, unit)}`;

/** "last week" where it is, else its date. */
export function nameWeek(day: string, now = today()): string {
  if (day === monday(now)) return 'this week so far';
  if (day === addDays(monday(now), -7)) return 'last week';
  return `in the week of ${showDay(day)}`;
}

/** The newest week that is over, for charts of whole weeks. The first one if none is. */
export function newestFullWeek(days: string[], now = today()): number {
  return Math.max(0, days.findLastIndex((d) => addDays(d, 7) <= now));
}

/** "the 12 weeks before" */
export function periodBefore(r: Range): string {
  const n = r.weekly ? lengthOf(r) / 7 : lengthOf(r);
  const unit = r.weekly ? 'week' : 'day';
  return n === 1 ? `the ${unit} before` : `the ${n} ${unit}s before`;
}

/** "+127%". Nothing when there is nothing to compare with. */
export function change(now: number, before: number): string | undefined {
  if (!before) return undefined;
  const p = Math.round((now / before - 1) * 100);
  return p < 0 ? `−${count(-p)}%` : `+${count(p)}%`;
}

/** The finding of a chart as a title. */
export function headline(c: Chart, range: Range, a: Answer): { title: string; detail: string } {
  const dates = showRange(datesOf(c, range));
  if (c.type === 'trend' && a.type === 'series') return { title: `${count(a.total)} ${c.event}`, detail: dates };
  if (c.type === 'users' && a.type === 'series') {
    const p = a.points[newestFullWeek(a.points.map((x) => x.day))];
    return { title: `${count(p.value)} ${p.value === 1 ? 'person' : 'people'}`, detail: `active ${nameWeek(p.day)}` };
  }
  if (c.type === 'breakdown' && a.type === 'breakdown') {
    const [first] = a.items;
    return first ? { title: `${showValue(c.by, first.value)} leads`, detail: `${c.event} by ${c.by}, ${dates}` } : { title: `No ${c.event} with ${c.by}`, detail: dates };
  }
  if (c.type === 'funnel' && a.type === 'funnel') {
    if (!a.counts[0]) return { title: `Nobody did ${c.steps[0]}`, detail: dates };
    return { title: `${percent(a.counts.at(-1)!, a.counts[0])} finish`, detail: `${c.steps[0]} to ${c.steps.at(-1)} within ${showWindow(c.window)}` };
  }
  if (a.type === 'retention') {
    const { back, of } = comeBack(finished(a.weeks), 1);
    return of ? { title: `${percent(back, of)} come back`, detail: 'the week after they start' } : { title: 'Who comes back', detail: dates };
  }
  return { title: 'Explore', detail: dates };
}

/** Leaves out what is counted for a week that is not over yet, so shares are not too low. */
export function finished(weeks: { day: string; counts: number[] }[], now = today()) {
  return weeks.map((w) => ({ ...w, counts: w.counts.filter((_, k) => addDays(w.day, 7 * (k + 1)) <= now) })).filter((w) => w.counts.length);
}

/** A name to start from when a chart is saved. */
export function suggestName(c: Chart): string {
  switch (c.type) {
    case 'trend': return humanize(c.event);
    case 'users': return 'Weekly active people';
    case 'breakdown': return `${humanize(c.event)} by ${c.by}`;
    case 'funnel': return `${humanize(c.steps[0])} to ${humanize(c.steps.at(-1)!).toLowerCase()}`;
    case 'retention': return 'Who stays';
  }
}
