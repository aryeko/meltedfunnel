import { useState } from 'react';
import type { ReactNode } from 'react';
import { count, percent } from '../format';
import { inProject, request } from '../lib/api';
import type { Board, Insight, List, Project } from '../lib/api';
import { asCurl, datesOf, toQuery } from '../lib/chart';
import type { Chart, ChartType } from '../lib/chart';
import { useAction, useEventNames, useGet, usePropertyNames } from '../lib/data';
import { addDays, resolve, showDay, today } from '../lib/dates';
import { headline, showWindow, suggestName } from '../lib/headline';
import { go, useAddress } from '../lib/router';
import { readExploration, writeExploration } from '../lib/view';
import type { Exploration } from '../lib/view';
import { guessSignup, showValue } from '../lib/words';
import { DateSelect } from '../parts/DateSelect';
import { NameDialog } from '../parts/Dialogs';
import { Filters } from '../parts/Filters';
import { KeptFrom } from '../parts/KeptFrom';
import { ChartStage } from '../parts/Stages';
import { useChart } from '../parts/useChart';
import type { Drawn } from '../parts/useChart';
import { useTitle } from '../parts/useTitle';
import { Button, CopyButton } from '../ui/Button';
import { Card, Notice } from '../ui/Card';
import { PageTitle } from '../ui/Header';
import { Icon } from '../ui/Icon';
import { DataTable } from '../ui/Lists';
import { Select } from '../ui/Select';

const types: { value: ChartType; label: string }[] = [
  { value: 'trend', label: 'Trend' },
  { value: 'breakdown', label: 'Breakdown' },
  { value: 'funnel', label: 'Funnel' },
  { value: 'retention', label: 'Retention' },
  { value: 'users', label: 'Weekly people' },
];
const MAX_STEPS = 10;
const windows = ['1 hour', '1 day', '7 day', '14 day', '30 day', '90 day'];
const readWindow = (s: string) => ({ size: Number(s.split(' ')[0]), unit: s.split(' ')[1] });
const listOf = (names: string[]) => names.map((n) => ({ value: n, label: n }));

/** One place to ask anything. The address holds the whole question. */
export function Explore({ project }: { project: Project }) {
  const { search } = useAddress();
  const events = useEventNames(project.id);
  const asked = readExploration(search);
  const first = events && (guessSignup(events) ?? events[0]);
  if (!asked && !first) {
    return <><PageTitle title="Explore" /><Card><Notice kind={events ? 'empty' : 'loading'} action={events && <Button onClick={() => go(`/p/${project.id}`)}>Send the first event</Button>}>{events ? 'There are no events to explore yet.' : 'Loading'}</Notice></Card></>;
  }
  return <Question project={project} events={events ?? []} of={asked ?? { chart: { type: 'trend', event: first!, filters: [] }, dates: { from: '-28d' } }} />;
}

function Question({ project, events, of }: { project: Project; events: string[]; of: Exploration }) {
  const { chart, dates, insight } = of;
  const range = resolve(dates);
  const loaded = useChart(project.id, chart, range);
  const used = chart.type === 'funnel' ? chart.steps : chart.type === 'users' ? events.slice(0, 3) : [chart.event];
  const properties = usePropertyNames(project.id, used);
  const [saving, setSaving] = useState(false);
  const set = (change: Partial<Exploration>) => go(`/p/${project.id}/explore?${writeExploration({ ...of, ...change })}`, { replace: true });
  const say = loaded.data && headline(loaded.data.chart, loaded.data.range, loaded.data.answer);
  useTitle(say ? `${say.title} ${say.detail}` : 'Explore');

  const change = (type: ChartType) => {
    const { filters } = chart;
    const event = chart.type === 'funnel' ? chart.steps[0] : chart.type === 'users' ? guessSignup(events) ?? events[0] : chart.event;
    const next: Record<ChartType, () => Chart> = {
      trend: () => ({ type: 'trend', event, filters }),
      users: () => ({ type: 'users', filters }),
      retention: () => ({ type: 'retention', event, filters }),
      breakdown: () => ({ type: 'breakdown', event, by: properties.find((p) => /country/i.test(p)) ?? properties[0] ?? 'country', limit: 10, filters }),
      funnel: () => ({ type: 'funnel', steps: [event, events.find((e) => e !== event && !e.startsWith('$')) ?? event], window: { size: 7, unit: 'day' }, filters }),
    };
    set({ chart: next[type]() });
  };
  const step = chart.type === 'funnel' ? (i: number) => (
    <div className="app-step">
      <Select tone="stage" label={`Step ${i + 1}`} hideLabel free options={listOf(events)} value={chart.steps[i]}
        onChange={(e) => set({ chart: { ...chart, steps: chart.steps.with(i, e) } })} />
      {chart.steps.length > 2 && <button type="button" className="app-step-remove" aria-label={`Remove step ${i + 1}, ${chart.steps[i]}`}
        onClick={() => set({ chart: { ...chart, steps: chart.steps.toSpliced(i, 1) } })}><Icon name="close" /></button>}
    </div>
  ) : undefined;
  const now = chart.type === 'funnel' ? `${chart.window.size} ${chart.window.unit}` : '';
  const r = datesOf(chart, range);
  const query = { ...toQuery(chart), dateRange: { date_from: r.from, date_to: r.to } };

  return (
    <>
      <PageTitle title={say?.title ?? 'Explore'} detail={say?.detail}>
        <CopyButton text={asCurl(location.origin, project.id, query)}>Copy as API call</CopyButton>
        {insight ? <SaveChanges project={project.id} insight={insight} chart={chart} onNew={() => setSaving(true)} />
          : <Button kind="solid" onClick={() => setSaving(true)}>Save to board</Button>}
      </PageTitle>
      <div className="mf-row">
        <Select label="Chart" options={types} value={chart.type} onChange={(t) => change(t as ChartType)} />
        {(chart.type === 'trend' || chart.type === 'breakdown' || chart.type === 'retention') && (
          <Select label={chart.type === 'retention' ? 'People start with' : 'Event'} free options={listOf(events)} value={chart.event} onChange={(event) => set({ chart: { ...chart, event } })} />
        )}
        {chart.type === 'breakdown' && <Select label="By" free options={listOf(properties)} value={chart.by} onChange={(by) => set({ chart: { ...chart, by } })} />}
        <DateSelect value={dates} onChange={(d) => set({ dates: d })} />
        {chart.type === 'funnel' && (
          <Select label="Finish within" options={[...new Set([...windows, now])].map((w) => ({ value: w, label: showWindow(readWindow(w)) }))} value={now}
            onChange={(w) => set({ chart: { ...chart, window: readWindow(w) } })} />
        )}
        <Filters project={project.id} events={used} value={chart.filters} onChange={(filters) => set({ chart: { ...chart, filters } })} />
        {chart.type === 'funnel' && chart.steps.length < MAX_STEPS && (
          <Select add free label="Add a step" hideLabel placeholder="Step" options={listOf(events)} onChange={(e) => set({ chart: { ...chart, steps: [...chart.steps, e] } })} />
        )}
      </div>
      <KeptFrom first={project.events_from} charts={[chart]} range={range} />
      <ChartStage {...loaded} step={step} />
      {loaded.data && !loaded.error && <Numbers {...loaded.data} />}
      {saving && <Save project={project.id} chart={chart} onClose={() => setSaving(false)} />}
    </>
  );
}

/** The exact numbers under the chart. Retention has its table on the stage. */
function Numbers({ chart, range, answer }: Drawn) {
  let table: ReactNode;
  if (answer.type === 'funnel' && chart.type === 'funnel') {
    const all = answer.counts[0];
    table = <DataTable caption="Steps of the funnel" head={['Step', 'People', 'Of everyone who started', 'Of the step before']}
      rows={chart.steps.map((s, i) => [s, count(answer.counts[i]), all ? percent(answer.counts[i], all) : '', i && answer.counts[i - 1] ? percent(answer.counts[i], answer.counts[i - 1]) : ''])} />;
  } else if (answer.type === 'breakdown' && chart.type === 'breakdown' && answer.items.length) {
    const top = answer.items.reduce((n, i) => n + i.count, 0);
    table = <DataTable caption={`${chart.event} by ${chart.by}`} head={[chart.by, 'Times', answer.more ? `Of these ${answer.items.length}` : 'Share']}
      rows={answer.items.map((i) => [showValue(chart.by, i.value), count(i.count), percent(i.count, top)])} />;
  } else if (answer.type === 'series') {
    const users = chart.type === 'users';
    const days = users || range.weekly ? 7 : 1;
    const rows = answer.points.map((p) => [showDay(p.day) + (addDays(p.day, days) > today() ? ', so far' : ''), count(p.value), ...(users ? [] : [count(p.before)])]);
    table = <DataTable caption="Values over time, the newest first" head={[days === 7 ? 'Week of' : 'Day', ...(users ? ['People'] : ['Times', 'Same time before'])]} rows={rows.reverse()} />;
  }
  return table ? <Card>{table}</Card> : null;
}

function SaveChanges({ project, insight, chart, onNew }: { project: number; insight: number; chart: Chart; onNew: () => void }) {
  const path = inProject(project, `/insights/${insight}/`);
  const { busy, error, run } = useAction();
  const save = () => run(async () => {
    const { dashboards } = await request<Insight & { dashboards: number[] }>('PATCH', path, { query: toQuery(chart) });
    go(`/p/${project}/boards/${dashboards[0]}`);
  });
  return (
    <>
      <Button onClick={onNew}>Save as a new chart</Button>
      <Button kind="solid" busy={busy} onClick={save}>Save changes</Button>
      {error && <p className="mf-error" role="alert">{error}</p>}
    </>
  );
}

function Save({ project, chart, onClose }: { project: number; chart: Chart; onClose: () => void }) {
  const { data } = useGet<List<Omit<Board, 'tiles'>>>(inProject(project, '/dashboards/'));
  const [picked, setPicked] = useState<string>();
  const boards = data?.results ?? [];
  const board = picked ?? (boards[0] ? String(boards[0].id) : 'new');
  return (
    <NameDialog title="Save to board" verb="Save chart" name={suggestName(chart)} onClose={onClose} onSave={async (name) => {
      const insight = { name, query: toQuery(chart) };
      if (board === 'new') {
        const made = await request<Board>('POST', inProject(project, '/dashboards/'), { name: 'New board', filters: { date_from: '-12w', properties: [] }, tiles: [{ insight }] });
        go(`/p/${project}/boards/${made.id}`);
      } else {
        await request('POST', inProject(project, '/insights/'), { ...insight, dashboards: [Number(board)] });
        go(`/p/${project}/boards/${board}`);
      }
    }}>
      <p>On a board, a chart takes the board's dates. Its own filters stay.</p>
      <Select label="Board" options={[...boards.map((b) => ({ value: String(b.id), label: b.name })), { value: 'new', label: 'A new board' }]} value={board} onChange={setPicked} />
    </NameDialog>
  );
}
