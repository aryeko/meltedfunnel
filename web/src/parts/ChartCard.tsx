import type { ReactNode } from 'react';
import { Bars, RankedList } from '../charts/Bars';
import { FunnelColumns } from '../charts/Funnel';
import { count, percent } from '../format';
import type { Chart } from '../lib/chart';
import type { Loaded } from '../lib/data';
import { clock, showDay } from '../lib/dates';
import { showWindow } from '../lib/headline';
import { humanize, showFilter, showValue } from '../lib/words';
import { Button } from '../ui/Button';
import { Card, Figure, Notice } from '../ui/Card';
import { DataTable } from '../ui/Lists';
import { bars, joinWords, summary } from './Stages';
import type { Drawn } from './useChart';

const widths = { funnel: [1.9, 440], retention: [1.9, 440], trend: [1.4, 340], users: [1.4, 340], breakdown: [1, 280] };

export interface ChartCardProps extends Loaded<Drawn> { title: string; chart: Chart; menu: ReactNode }

/** A chart of a board, flat. */
export function ChartCard({ title, chart, menu, data, error, loading, reload }: ChartCardProps) {
  const [grow, basis] = widths[chart.type];
  const note = [data && !error ? noteOf(data) : '', data?.asOf && !error ? `at ${clock(data.asOf)} UTC` : '', ...chart.filters.map(showFilter)].filter(Boolean).join(', ');
  return (
    <Card title={title} note={note} menu={menu} grow={grow} basis={basis}>
      {error ? <Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{error}</Notice>
        : !data ? <Notice kind="loading">Loading</Notice>
          : <div className={`app-fill${loading ? ' is-stale' : ''}`} aria-busy={loading}><Content {...data} /></div>}
    </Card>
  );
}

function noteOf({ chart, range }: Drawn): string {
  switch (chart.type) {
    case 'trend': return range.weekly ? 'Per week' : 'Per day';
    case 'users': return 'Per week';
    case 'breakdown': return humanize(chart.event);
    case 'funnel': return `Within ${showWindow(chart.window)}`;
    case 'retention': return 'Weeks since';
  }
}

function Content({ chart, range, answer }: Drawn) {
  const none = <Notice kind="empty">Nothing in these dates.</Notice>;
  if (chart.type === 'funnel' && answer.type === 'funnel') {
    return answer.counts[0] ? <FunnelColumns steps={chart.steps.map((s, i) => ({ label: humanize(s), count: answer.counts[i] }))} /> : none;
  }
  if (chart.type === 'breakdown' && answer.type === 'breakdown') {
    return answer.items.length ? <RankedList items={answer.items.map((i) => ({ label: showValue(chart.by, i.value), value: i.count }))} /> : none;
  }
  if ((chart.type === 'trend' || chart.type === 'users') && answer.type === 'series') {
    if (!answer.total && !answer.before) return none;
    const { value, versus } = summary(chart, range, answer);
    return (
      <>
        <Figure value={count(value)} change={versus?.change} up={versus?.up} against={versus && `vs ${versus.against}`} />
        <Bars {...bars(chart, answer, range)} />
      </>
    );
  }
  if (chart.type === 'retention' && answer.type === 'retention') {
    if (!answer.weeks.some((w) => w.counts[0])) return none;
    const head = [joinWords(chart.event).did, 'New', ...answer.weeks.slice(1).map((_, i) => String(i + 1))];
    return <DataTable caption="Share still active, by weeks since" head={head}
      rows={answer.weeks.map((w) => [showDay(w.day), count(w.counts[0]), ...head.slice(2).map((_, i) => (w.counts[i + 1] === undefined ? '' : percent(w.counts[i + 1], w.counts[0])))])} />;
  }
  return null;
}
