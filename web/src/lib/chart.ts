import type { Property } from './api';
import { addDays, lengthOf, wholeWeeks } from './dates';
import type { Range } from './dates';

/** What a chart asks. On a board it is stored as the API's query without dates. */
export type Chart = { filters: Property[] } & (
  | { type: 'trend'; event: string }
  | { type: 'users' }
  | { type: 'breakdown'; event: string; by: string; limit: number }
  | { type: 'funnel'; steps: string[]; window: { size: number; unit: string } }
  | { type: 'retention'; event: string }
);
export type ChartType = Chart['type'];
export type ChartOf<T extends ChartType> = Extract<Chart, { type: T }>;

export const MAX_WEEKS = 53; // of retention, as the server allows
const node = (event: string | null, math?: string) => ({ kind: 'EventsNode', event, ...(math && { math }) });

/** The query as it is saved. */
export function toQuery(c: Chart): Record<string, unknown> {
  const properties = c.filters.length ? { properties: c.filters } : {};
  switch (c.type) {
    case 'trend': return { kind: 'TrendsQuery', interval: 'day', series: [node(c.event, 'total')], ...properties };
    case 'users': return { kind: 'TrendsQuery', interval: 'week', series: [node(null, 'dau')], ...properties };
    case 'breakdown': return {
      kind: 'TrendsQuery', series: [node(c.event, 'total')], trendsFilter: { display: 'ActionsBarValue' },
      breakdownFilter: { breakdown: c.by, breakdown_type: 'event', breakdown_limit: c.limit, breakdown_hide_other_aggregation: true }, ...properties,
    };
    case 'funnel': return {
      kind: 'FunnelsQuery', series: c.steps.map((s) => node(s)),
      funnelsFilter: { funnelWindowInterval: c.window.size, funnelWindowIntervalUnit: c.window.unit }, ...properties,
    };
    case 'retention': return {
      kind: 'RetentionQuery', retentionFilter: {
        period: 'Week', totalIntervals: MAX_WEEKS, retentionType: 'retention_first_ever_occurrence',
        targetEntity: { id: c.event, type: 'events' }, returningEntity: { id: null, type: 'events' },
      }, ...properties,
    };
  }
}

interface Saved {
  kind: string;
  series?: { event: string | null; math?: string }[];
  properties?: Property[];
  breakdownFilter?: { breakdown: string; breakdown_limit: number };
  funnelsFilter?: { funnelWindowInterval?: number; funnelWindowIntervalUnit?: string };
  retentionFilter?: { targetEntity: { id: string } };
}

/** Reads a saved query, which the server has checked. */
export function fromQuery(query: unknown): Chart {
  const q = query as Saved;
  const filters = q.properties ?? [];
  const event = q.series?.[0].event ?? '';
  if (q.kind === 'RetentionQuery') return { type: 'retention', event: q.retentionFilter!.targetEntity.id, filters };
  if (q.kind === 'FunnelsQuery') {
    const f = q.funnelsFilter;
    return { type: 'funnel', steps: q.series!.map((s) => s.event!), window: { size: f?.funnelWindowInterval ?? 14, unit: f?.funnelWindowIntervalUnit ?? 'day' }, filters };
  }
  if (q.breakdownFilter) return { type: 'breakdown', event, by: q.breakdownFilter.breakdown, limit: q.breakdownFilter.breakdown_limit, filters };
  if (q.series![0].math === 'dau') return { type: 'users', filters };
  return { type: 'trend', event, filters };
}

/** The dates that a chart counts, which for some are whole weeks. Retention looks at the last year of a longer range. */
export function datesOf(c: Chart, r: Range): Range {
  if (c.type !== 'users' && c.type !== 'retention') return r;
  const weeks = wholeWeeks(r);
  const first = addDays(weeks.to, 1 - 7 * MAX_WEEKS);
  return c.type === 'retention' && weeks.from < first ? { ...weeks, from: first } : weeks;
}

/** The query with dates, ready to run. A chart over time also asks for the same time before. */
export function toRun(c: Chart, range: Range): Record<string, unknown> {
  const r = datesOf(c, range);
  return { ...toQuery(c), dateRange: { date_from: comparedFrom(c, r), date_to: r.to } };
}

const comparedFrom = (c: Chart, r: Range) => (c.type === 'trend' || c.type === 'users' ? addDays(r.from, -lengthOf(r)) : r.from);

/** Whether charts miss events from before the first day that is kept: in their own dates, or only in the time before. */
export function missing(first: string, charts: Chart[], range: Range): 'dates' | 'before' | undefined {
  const asked = charts.map((c) => ({ c, r: datesOf(c, range) }));
  if (asked.some(({ r }) => r.from < first)) return 'dates';
  return asked.some(({ c, r }) => comparedFrom(c, r) < first) ? 'before' : undefined;
}

export interface Point { day: string; value: number; before: number }
export type Answer =
  | { type: 'series'; points: Point[]; total: number; before: number }
  | { type: 'breakdown'; items: { value: string; count: number }[]; more: boolean }
  | { type: 'funnel'; counts: number[] }
  | { type: 'retention'; weeks: { day: string; counts: number[] }[] };

const sum = (v: number[]) => v.reduce((a, b) => a + b, 0);

/** Turns the server's answer into what the chart draws. */
export function read(c: Chart, range: Range, body: { results: unknown[]; hasMore?: boolean }): Answer {
  switch (c.type) {
    case 'trend':
    case 'users': {
      const r = datesOf(c, range);
      const [row] = body.results as { data: number[] }[];
      // each number stands for a week already, or for a day
      const size = c.type === 'trend' && r.weekly ? 7 : 1;
      const step = r.weekly ? 7 : 1;
      const n = lengthOf(r) / step;
      const bucket = (i: number) => sum(row.data.slice(i * size, (i + 1) * size));
      const points = Array.from({ length: n }, (_, i) => ({ day: addDays(r.from, i * step), value: bucket(n + i), before: bucket(i) }));
      return { type: 'series', points, total: sum(points.map((p) => p.value)), before: sum(points.map((p) => p.before)) };
    }
    case 'breakdown':
      return { type: 'breakdown', more: !!body.hasMore, items: (body.results as { breakdown_value: string; aggregated_value: number }[]).map((r) => ({ value: r.breakdown_value, count: r.aggregated_value })) };
    case 'funnel':
      return { type: 'funnel', counts: (body.results as { count: number }[]).map((r) => r.count) };
    case 'retention':
      return { type: 'retention', weeks: (body.results as { date: string; values: { count: number }[] }[]).map((r) => ({ day: r.date.slice(0, 10), counts: r.values.map((v) => v.count) })) };
  }
}

/** Of everyone who could have come back k weeks later, how many did. */
export function comeBack(weeks: { counts: number[] }[], k: number) {
  const old = weeks.filter((w) => w.counts.length > k);
  return { back: sum(old.map((w) => w.counts[k])), of: sum(old.map((w) => w.counts[0])) };
}

/** Commands for people who would rather ask with curl. */
export function asCurl(origin: string, project: number, query: unknown): string {
  const body = JSON.stringify({ query }, null, 2).replaceAll("'", `'\\''`);
  return `curl '${origin}/api/projects/${project}/query/' \\\n  -H "Authorization: Bearer $READ_KEY" \\\n  -H 'Content-Type: application/json' \\\n  -d '${body}'`;
}
