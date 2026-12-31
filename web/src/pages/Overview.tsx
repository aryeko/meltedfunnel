import { useState } from 'react';
import { inProject, request } from '../lib/api';
import type { Board, Insight, List, Project } from '../lib/api';
import { fromQuery } from '../lib/chart';
import type { Chart } from '../lib/chart';
import { useGet } from '../lib/data';
import { resolve, showRange } from '../lib/dates';
import type { Range } from '../lib/dates';
import { go, useAddress } from '../lib/router';
import { readView, sameView, toBoardFilters, viewOf, writeExploration, writeView } from '../lib/view';
import type { View } from '../lib/view';
import { humanize } from '../lib/words';
import { ChartCard } from '../parts/ChartCard';
import { DateSelect } from '../parts/DateSelect';
import { ConfirmDialog, NameDialog } from '../parts/Dialogs';
import { Filters } from '../parts/Filters';
import { KeptFrom } from '../parts/KeptFrom';
import { ChartStage } from '../parts/Stages';
import { useChart } from '../parts/useChart';
import { useTitle } from '../parts/useTitle';
import { Button } from '../ui/Button';
import { Card, Notice } from '../ui/Card';
import { PageTitle } from '../ui/Header';
import { Menu } from '../ui/Menu';
import { FirstRun } from './FirstRun';

export interface OverviewProps { project: Project; projects: Project[]; board?: number }

/** The boards of a project, or how to start when there is none. */
export function Overview({ project, projects, board }: OverviewProps) {
  const boards = useGet<List<Omit<Board, 'tiles'>>>(inProject(project.id, '/dashboards/'));
  if (boards.error) return <Card><Notice kind="error" action={<Button onClick={boards.reload}>Try again</Button>}>{boards.error}</Notice></Card>;
  if (!boards.data) return <Notice kind="loading">Loading</Notice>;
  const id = board ?? boards.data.results[0]?.id;
  if (!id) return <FirstRun project={project} projects={projects} onBoard={boards.reload} />;
  return <BoardPage key={id} project={project} id={id} boards={boards.data.results} onChange={boards.reload} />;
}

const small = () => matchMedia('(max-width: 760px)').matches;

/** A phone starts with half of a long board, because twelve weeks of blocks are too small to touch there. */
function startView(b: Board): View {
  const saved = viewOf(b.filters);
  const weeks = /^-(\d+)w$/.exec(saved.dates.from);
  return small() && weeks && Number(weeks[1]) > 6 ? { ...saved, dates: { from: '-6w' } } : saved;
}

type Ask = { kind: 'new' | 'rename' | 'delete' };

function BoardPage({ project, id, boards, onChange }: { project: Project; id: number; boards: { id: number; name: string }[]; onChange: () => void }) {
  const path = `/p/${project.id}/boards/${id}`;
  const { data: board, error, reload } = useGet<Board>(inProject(project.id, `/dashboards/${id}/`));
  const { search } = useAddress();
  const [ask, setAsk] = useState<Ask>();
  const [failed, setFailed] = useState<string>();
  useTitle(board?.name ?? 'Overview');
  if (error) return <Card><Notice kind="error" action={<Button onClick={() => go(`/p/${project.id}`)}>Go to the first board</Button>}>{error}</Notice></Card>;
  if (!board) return <Notice kind="loading">Loading</Notice>;

  const saved = viewOf(board.filters);
  const view = readView(search, startView(board));
  const range = resolve(view.dates);
  const changed = [...search.keys()].length > 0 && !sameView(view, saved);
  const show = (v: View) => go(sameView(v, saved) && !small() ? path : `${path}?${writeView(v)}`, { replace: true });
  const keep = async () => {
    setFailed(undefined);
    try {
      await request('PATCH', inProject(project.id, `/dashboards/${id}/`), { filters: toBoardFilters(view) });
      reload();
    } catch (e) { setFailed((e as Error).message); }
  };

  const charts = board.tiles.map((t) => ({ insight: t.insight, chart: fromQuery(t.insight.query) }));
  const events = [...new Set(charts.flatMap(({ chart: c }) => (c.type === 'funnel' ? c.steps : c.type === 'users' ? [] : [c.event])))];
  // one chart stands on the stage: who stays, else how far people get, else the first one
  const main = charts.find((c) => c.chart.type === 'retention') ?? charts.find((c) => c.chart.type === 'funnel') ?? charts[0];
  const common = { project, range, view, onChange: reload };
  const explore = `/p/${project.id}/explore`;
  const close = () => setAsk(undefined);

  return (
    <>
      <PageTitle title={board.name} detail={showRange(range)}>
        <Menu label="Boards" items={[
          ...boards.map((b) => ({ label: b.name, current: b.id === id, onSelect: () => go(`/p/${project.id}/boards/${b.id}`) })),
          { label: 'New board', apart: true, onSelect: () => setAsk({ kind: 'new' }) },
          { label: 'Rename this board', apart: true, onSelect: () => setAsk({ kind: 'rename' }) },
          { label: 'Delete this board', apart: true, danger: true, onSelect: () => setAsk({ kind: 'delete' }) },
        ]} />
        <DateSelect hideLabel value={view.dates} onChange={(dates) => show({ ...view, dates })} />
        <Filters project={project.id} events={events} value={view.filters} onChange={(filters) => show({ ...view, filters })} />
        {changed && <Button onClick={keep}>Keep this view</Button>}
        <Button kind={main ? 'solid' : 'line'} onClick={() => go(explore)}>New chart</Button>
      </PageTitle>
      <KeptFrom first={project.events_from} charts={charts.map((c) => c.chart)} range={range} />
      {failed && <p className="mf-error" role="alert">{failed}</p>}
      {main ? <Tile key={main.insight.id} {...common} {...main} stage /> : (
        <Card><Notice kind="empty" action={<Button kind="solid" onClick={() => go(explore)}>Make the first chart</Button>}>This board is empty.</Notice></Card>
      )}
      {charts.length > 1 && <div className="mf-cards">{charts.filter((c) => c !== main).map((c) => <Tile key={c.insight.id} {...common} {...c} />)}</div>}

      {ask?.kind === 'new' && <NameDialog title="New board" verb="Create board" onClose={close} onSave={async (name) => {
        const made = await request<Board>('POST', inProject(project.id, '/dashboards/'), { name, filters: { date_from: '-12w', properties: [] } });
        onChange();
        go(`/p/${project.id}/boards/${made.id}`);
      }} />}
      {ask?.kind === 'rename' && <NameDialog title="Rename this board" verb="Rename" name={board.name} onClose={close} onSave={async (name) => {
        await request('PATCH', inProject(project.id, `/dashboards/${id}/`), { name });
        close(); reload(); onChange();
      }} />}
      {ask?.kind === 'delete' && <ConfirmDialog title={`Delete ${board.name}?`} verb="Delete board" onClose={close} onConfirm={async () => {
        await request('DELETE', inProject(project.id, `/dashboards/${id}/`));
        onChange();
        go(`/p/${project.id}`);
      }}>Its {charts.length === 1 ? 'chart goes' : `${charts.length} charts go`} with it. The events stay. This cannot be undone.</ConfirmDialog>}
    </>
  );
}

interface TileProps { project: Project; range: Range; view: View; insight: Insight; chart: Chart; stage?: boolean; onChange: () => void }

function Tile({ project, range, view, insight, chart, stage, onChange }: TileProps) {
  const [ask, setAsk] = useState<'rename' | 'delete'>();
  const both = { ...chart, filters: [...view.filters, ...chart.filters] };
  const loaded = useChart(project.id, both, range);
  const path = inProject(project.id, `/insights/${insight.id}/`);
  const menu = <Menu more label={`Options for ${insight.name}`} items={[
    // without the board's filters, or saving there would make them the chart's own
    { label: 'Open in Explore', onSelect: () => go(`/p/${project.id}/explore?${writeExploration({ chart, dates: view.dates, insight: insight.id })}`) },
    { label: 'Refresh', onSelect: loaded.reload },
    { label: 'Rename', onSelect: () => setAsk('rename') },
    { label: 'Delete', danger: true, onSelect: () => setAsk('delete') },
  ]} />;
  const close = () => setAsk(undefined);
  return (
    <>
      {stage ? <ChartStage {...loaded} title={insight.name} menu={menu} name={humanize} /> : <ChartCard {...loaded} title={insight.name} chart={chart} menu={menu} />}
      {ask === 'rename' && <NameDialog title="Rename this chart" verb="Rename" name={insight.name} onClose={close}
        onSave={async (name) => { await request('PATCH', path, { name }); close(); onChange(); }} />}
      {ask === 'delete' && <ConfirmDialog title={`Delete ${insight.name}?`} verb="Delete chart" onClose={close}
        onConfirm={async () => { await request('DELETE', path); onChange(); }}>The events stay. This cannot be undone.</ConfirmDialog>}
    </>
  );
}
