import type { BoardFilters, Property } from './api';
import type { Chart, ChartType } from './chart';
import { isDay } from './dates';
import type { Dates } from './dates';

/** The part of an address that says what a page shows. Reading and writing give the same text back. */

const readDates = (text: string | null): Dates | undefined => {
  if (text && /^-[1-9]\d{0,2}[dw]$/.test(text)) return { from: text };
  const [from, to, ...rest] = text?.split('..') ?? [];
  return !rest.length && from && to && isDay(from) && isDay(to) && from <= to ? { from, to } : undefined;
};
export const writeDates = (d: Dates) => (d.to ? `${d.from}..${d.to}` : d.from);

function readFilters(search: URLSearchParams): Property[] | undefined {
  const filters: Property[] = [];
  for (const [name, text] of search) {
    if (name !== 'is' && name !== 'not') continue;
    const at = text.indexOf(':');
    const key = decode(text.slice(0, at));
    const value = text.slice(at + 1);
    if (at > 0 && key && value) filters.push({ key, type: 'event', operator: name === 'is' ? 'exact' : 'is_not', value });
  }
  return filters.length || search.has('all') ? filters : undefined;
}
// a colon in a property's name would end the name too early
const decode = (s: string) => s.replaceAll('%3A', ':').replaceAll('%25', '%');
const encode = (s: string) => s.replaceAll('%', '%25').replaceAll(':', '%3A');

const writeFilters = (into: URLSearchParams, filters: Property[]) => {
  for (const f of filters) into.append(f.operator === 'exact' ? 'is' : 'not', `${encode(f.key)}:${f.value}`);
};

export interface View { dates: Dates; filters: Property[] }

/** What the address asks for, else what the board has. */
export function readView(search: URLSearchParams, saved: View): View {
  return { dates: readDates(search.get('dates')) ?? saved.dates, filters: readFilters(search) ?? saved.filters };
}

export function writeView(v: View): URLSearchParams {
  const search = new URLSearchParams({ dates: writeDates(v.dates) });
  if (!v.filters.length) search.set('all', ''); // "no filters" is not the same as "the board's filters"
  writeFilters(search, v.filters);
  return search;
}

export const viewOf = (f: BoardFilters): View => ({ dates: { from: f.date_from, ...(f.date_to && { to: f.date_to }) }, filters: f.properties });
export const toBoardFilters = (v: View): BoardFilters => ({ date_from: v.dates.from, ...(v.dates.to && { date_to: v.dates.to }), properties: v.filters });
export const sameView = (a: View, b: View) => writeView(a).toString() === writeView(b).toString();

const types: ChartType[] = ['trend', 'users', 'breakdown', 'funnel', 'retention'];
const units = ['second', 'minute', 'hour', 'day', 'week'];

export interface Exploration { chart: Chart; dates: Dates; /** The saved chart that is being changed. */ insight?: number }

/** Undefined when the address does not name a complete chart. */
export function readExploration(search: URLSearchParams): Exploration | undefined {
  const type = types.find((t) => t === search.get('chart'));
  const events = search.getAll('event').filter(Boolean);
  const by = search.get('by');
  const base = { filters: readFilters(search) ?? [] };
  const dates = readDates(search.get('dates')) ?? { from: '-28d' };
  const insight = Number(search.get('insight')) || undefined;
  const found = (chart: Chart) => ({ chart, dates, insight });
  if (type === 'users') return found({ type, ...base });
  if (!type || !events.length) return undefined;
  if (type === 'funnel') {
    const [size, unit] = (search.get('within') ?? '').split(' ');
    const window = Number(size) > 0 && units.includes(unit) ? { size: Number(size), unit } : { size: 7, unit: 'day' };
    return events.length > 1 ? found({ type, steps: events, window, ...base }) : undefined;
  }
  if (type === 'breakdown') return by ? found({ type, event: events[0], by, limit: Number(search.get('top')) || 10, ...base }) : undefined;
  return found({ type, event: events[0], ...base });
}

export function writeExploration({ chart, dates, insight }: Exploration): string {
  const search = new URLSearchParams({ chart: chart.type });
  if (chart.type === 'funnel') {
    chart.steps.forEach((s) => search.append('event', s));
    search.set('within', `${chart.window.size} ${chart.window.unit}`);
  } else if (chart.type !== 'users') search.set('event', chart.event);
  if (chart.type === 'breakdown') {
    search.set('by', chart.by);
    if (chart.limit !== 10) search.set('top', String(chart.limit));
  }
  search.set('dates', writeDates(dates));
  writeFilters(search, chart.filters);
  if (insight) search.set('insight', String(insight));
  return search.toString();
}
