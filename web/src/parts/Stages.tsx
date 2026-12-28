import { useState } from 'react';
import type { ReactNode } from 'react';
import { Bars, RankedList } from '../charts/Bars';
import { BlockCity, SIGNED_UP, STARTED, activeIn, describeBlock, usePlayWeeks } from '../charts/BlockCity';
import type { Block } from '../charts/BlockCity';
import { FunnelSlabs } from '../charts/Funnel';
import { RetentionTable } from '../charts/RetentionTable';
import { count } from '../format';
import type { Answer, ChartOf } from '../lib/chart';
import type { Loaded } from '../lib/data';
import { clock, showDay, today } from '../lib/dates';
import type { Range } from '../lib/dates';
import { change, nameWeek, newestFullWeek, periodBefore } from '../lib/headline';
import { guessSignup, showValue } from '../lib/words';
import { Button } from '../ui/Button';
import { Notice } from '../ui/Card';
import { BlockKey, Readout, Stage, StageHead, StageNumber, Views } from '../ui/Stage';
import { Switch } from '../ui/Switch';
import type { Drawn } from './useChart';

type Part<T extends Answer['type']> = Extract<Answer, { type: T }>;

export interface ChartStageProps extends Loaded<Drawn> {
  /** On a board, the chart's name. */
  title?: string;
  /** Options of the chart. */
  menu?: ReactNode;
  /** What stands above each step of a funnel. */
  step?: (index: number) => ReactNode;
  /** The words for a step or an event. */
  name?: (event: string) => string;
}

/** The one chart of a screen that stands on cobalt, in blocks. */
export function ChartStage({ data, error, loading, reload, title, menu, step, name = (e) => e }: ChartStageProps) {
  if (!data || error) {
    return (
      <Stage>
        {title && <StageHead title={title} menu={menu} />}
        {step && data?.chart.type === 'funnel' && <div className="mf-row">{data.chart.steps.map((_, i) => <div key={i}>{step(i)}</div>)}</div>}
        <div className="app-stage-wait">
          {error ? <Notice kind="error" action={<Button kind="stage" onClick={reload}>Try again</Button>}>{error}</Notice> : <Notice kind="loading">Loading</Notice>}
        </div>
      </Stage>
    );
  }
  const { chart, range, answer, asOf } = data;
  if (asOf) menu = <div className="mf-row"><span className="text-small">at {clock(asOf)} UTC</span>{menu}</div>;
  const shared = { title, menu, range };
  return (
    <div className={loading ? 'is-stale' : ''} aria-busy={loading}>
      {chart.type === 'retention' && answer.type === 'retention' && <RetentionStage {...shared} chart={chart} answer={answer} />}
      {chart.type === 'funnel' && answer.type === 'funnel' && (
        <Stage>
          {title && <StageHead title={title} menu={menu} />}
          <FunnelSlabs steps={chart.steps.map((s, i) => ({ label: name(s), count: answer.counts[i] }))} control={step} />
        </Stage>
      )}
      {(chart.type === 'trend' || chart.type === 'users') && answer.type === 'series' && <SeriesStage {...shared} chart={chart} answer={answer} name={name} />}
      {chart.type === 'breakdown' && answer.type === 'breakdown' && (
        <Stage aside={<StageNumber title={title ?? name(chart.event)} menu={menu} value={count(answer.items.length) + (answer.more ? '+' : '')}>values of {chart.by}, the most common first</StageNumber>}>
          {answer.items.length ? <RankedList items={answer.items.map((i) => ({ label: showValue(chart.by, i.value), value: i.count }))} />
            : <Notice kind="empty">No {chart.event} in these dates has {chart.by}.</Notice>}
        </Stage>
      )}
    </div>
  );
}

export const joinWords = (event: string) => (guessSignup([event]) ? SIGNED_UP : STARTED);

function RetentionStage({ title = 'Who stays', menu, chart, answer }: { title?: string; menu?: ReactNode; range: Range; chart: ChartOf<'retention'>; answer: Part<'retention'> }) {
  const words = joinWords(chart.event);
  const weeks = answer.weeks.map((w) => ({ label: showDay(w.day), counts: w.counts }));
  const n = weeks.length;
  const [view, setView] = useState<'blocks' | 'table'>('blocks');
  const [picked, setPicked] = useState<Block>();
  const { week, run, play } = usePlayWeeks(n);
  const joined = weeks.some((w) => w.counts[0]);
  if (!joined) {
    return <Stage aside={<StageHead title={title} menu={menu} />}>
      <div className="app-stage-wait"><Notice kind="empty">Nobody did {chart.event} for the first time in these weeks. Choose other dates or another event.</Notice></div>
    </Stage>;
  }
  const exists = (b?: Block): b is Block => b !== undefined && weeks[b.row]?.counts[b.col] !== undefined;
  // the oldest week that anyone joined in has the most to tell
  const first = weeks.findIndex((w) => w.counts[0]);
  const over = newestFullWeek(answer.weeks.slice(first).map((w) => w.day)); // not a week in progress, which looks like people leaving
  const selected = exists(picked) ? picked : { row: first, col: over };
  const when = nameWeek(answer.weeks[week].day);
  const last = nameWeek(answer.weeks[n - 1].day);
  const active = activeIn(weeks, n - 1);
  const fresh = weeks[n - 1].counts[0];
  const did = words.did.toLowerCase();
  const city = <BlockCity key="blocks" weeks={weeks} selected={selected} onSelect={setPicked} run={run} words={words} />;
  const table = <RetentionTable key="table" weeks={weeks} words={words} />; // taller than the blocks from 15 weeks on
  return (
    <Stage aside={<>
      <StageNumber title={title} menu={menu} value={count(activeIn(weeks, week))}>people active {when}, of those who {did} in {n === 1 ? 'this week' : `these ${n} weeks`}</StageNumber>
      <BlockKey items={[
        { tone: 'new', label: `${count(fresh)} ${did} ${last}` },
        { tone: 'now', label: `${count(active - fresh)} came back ${last}` },
        { tone: 'past', label: 'Active in earlier weeks' },
      ]} />
      <Readout {...describeBlock(weeks, selected, words)} />
      <div className="mf-stage-end">
        <Switch label="View" value={view} onChange={setView} options={[{ value: 'blocks', label: 'Blocks' }, { value: 'table', label: 'Table' }]} />
        {view === 'blocks' && n > 1 && <Button kind="stage" icon="play" className="mf-play" onClick={play}>Play the weeks</Button>}
      </div>
    </>}>
      {n > 14 ? (view === 'blocks' ? city : table) : <Views show={view === 'blocks' ? 0 : 1}>{[city, table]}</Views>}
    </Stage>
  );
}

function SeriesStage({ title, menu, chart, range, answer, name }: { title?: string; menu?: ReactNode; chart: ChartOf<'trend' | 'users'>; range: Range; answer: Part<'series'>; name: (e: string) => string }) {
  const trend = chart.type === 'trend';
  const { value, sentence, versus } = summary(chart, range, answer);
  return (
    <Stage aside={<>
      <StageNumber title={title ?? (trend ? name(chart.event) : 'Weekly active people')} menu={menu} value={count(value)}>{sentence}</StageNumber>
      {versus && <p className="mf-soft">{versus.change} vs {versus.against}{trend && <i className="mf-line-key" aria-hidden="true" />}</p>}
    </>}>
      <Bars {...bars(chart, answer, range)} height={280} />
    </Stage>
  );
}

/** The main number of a chart over time, and what it compares with. */
export function summary(chart: ChartOf<'trend' | 'users'>, range: Range, { points, total, before }: Part<'series'>) {
  if (chart.type === 'trend') {
    const by = change(total, before);
    return { value: total, sentence: `times in ${range.weekly ? `${points.length} weeks` : points.length === 1 ? 'one day' : `${points.length} days`}`, versus: by === undefined ? undefined : { change: by, up: total >= before, against: periodBefore(range) } };
  }
  // people of several weeks cannot be added up, so this is one week and the one before it
  const at = newestFullWeek(points.map((p) => p.day));
  const { value, day } = points[at];
  const previous = at ? points[at - 1].value : points[points.length - 1].before;
  const by = day <= today() ? change(value, previous) : undefined;
  return { value, sentence: `people active ${nameWeek(day)}`, versus: by === undefined ? undefined : { change: by, up: value >= previous, against: 'the week before' } };
}

/** What Bars needs to draw a chart over time. */
export function bars(chart: ChartOf<'trend' | 'users'>, { points, before }: Part<'series'>, range: Range) {
  const trend = chart.type === 'trend';
  const per = !trend || range.weekly ? 'per week' : 'per day';
  return {
    points: points.map((p) => ({ label: showDay(p.day), value: p.value, before: trend && before ? p.before : undefined })),
    tone: trend && guessSignup([chart.event]) ? 'new' as const : 'accent' as const,
    label: trend ? `${chart.event} ${per}` : `Active people ${per}`,
  };
}
