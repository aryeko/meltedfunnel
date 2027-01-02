import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { BlockCity, describeBlock } from '../charts/BlockCity';
import type { Block } from '../charts/BlockCity';
import { count, percent } from '../format';
import { askEvents, inProject, request } from '../lib/api';
import type { Board, List, Person, Project, StoredEvent } from '../lib/api';
import { fromQuery } from '../lib/chart';
import type { Chart } from '../lib/chart';
import { useGet, useLoad } from '../lib/data';
import { addDays, clock, daysBetween, monday, resolve, showDay, showLongDay, showMoment, today } from '../lib/dates';
import type { Range } from '../lib/dates';
import { nameWeek, newestFullWeek } from '../lib/headline';
import { Link, go } from '../lib/router';
import { guessSignup, humanize } from '../lib/words';
import { ConfirmDialog } from '../parts/Dialogs';
import { joinWords } from '../parts/Stages';
import { useChart } from '../parts/useChart';
import { useTitle } from '../parts/useTitle';
import { Button } from '../ui/Button';
import { Card, Notice } from '../ui/Card';
import { Field } from '../ui/Field';
import { PageTitle } from '../ui/Header';
import { EventList, FactList } from '../ui/Lists';
import type { EventItem } from '../ui/Lists';
import { BlockKey, Readout, Stage, StageNumber } from '../ui/Stage';

const pathOf = (project: number, id: string) => `/p/${project}/people/${encodeURIComponent(id)}`;

function Find({ project }: { project: number }) {
  const [id, setId] = useState('');
  const find = (e: FormEvent) => { e.preventDefault(); if (id.trim()) go(pathOf(project, id.trim())); };
  return (
    <form className="mf-row app-find" role="search" onSubmit={find}>
      <Field label="Find a person by any ID" hideLabel placeholder="Find by any ID" value={id} autoComplete="off" spellCheck={false} onChange={(e) => setId(e.target.value)} />
      <Button type="submit" kind="solid">Find</Button>
    </form>
  );
}

/** The latest events of everyone, as a way in. */
export function People({ project }: { project: Project }) {
  useTitle('People');
  const day = today();
  const { data, error, loading, reload } = useLoad(`${project.id} ${day}`, (signal) => askEvents(project.id, { after: `${addDays(day, -90)}T00:00:00Z`, before: `${addDays(day, 1)}T00:00:00Z`, limit: 50 }, signal));
  return (
    <>
      <PageTitle title="People" detail="and what they did last"><Find project={project.id} /></PageTitle>
      <Card title="Latest events" note="Newest first, in UTC">
        {error ? <Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{error}</Notice>
          : !data ? <Notice kind="loading">Loading</Notice>
            : !data.events.length ? <Notice kind="empty">No events in the last 90 days.</Notice>
              : <>
                <Events events={data.events} link={project.id} />
                <div className="mf-row"><Button busy={loading} onClick={reload}>{loading ? 'Loading' : 'Load the newest'}</Button></div>
              </>}
      </Card>
    </>
  );
}

function Events({ events, signup, own, link }: { events: StoredEvent[]; signup?: string; own?: string; link?: number }) {
  // what sets an event apart comes first: its path or plan, not the browser that all of them have
  const often = new Map<string, number>();
  for (const e of events) for (const k of Object.keys(e.properties)) often.set(k, (often.get(k) ?? 0) + 1);
  const days: { label: string; events: EventItem[] }[] = [];
  for (const e of events) {
    const label = showLongDay(e.timestamp);
    if (days.at(-1)?.label !== label) days.push({ label, events: [] });
    const joined = signup ? e.event === signup : !!guessSignup([e.event]);
    days.at(-1)!.events.push({
      key: e.uuid + e.timestamp, time: clock(e.timestamp), name: e.event === '$identify' ? humanize(e.event) : e.event, detail: detail(e, often),
      id: link ? <Link className="app-link" href={pathOf(link, e.distinct_id)}>{e.distinct_id}</Link> : e.distinct_id,
      kind: joined ? 'signup' : own && e.distinct_id !== own ? 'anonymous' : undefined,
    });
  }
  return <EventList days={days} />;
}

function detail({ event, properties }: StoredEvent, often: Map<string, number>): string {
  if (event === '$identify' && typeof properties.$anon_distinct_id === 'string') return `${properties.$anon_distinct_id} is the same person`;
  return Object.entries(properties).sort(([a], [b]) => often.get(a)! - often.get(b)!).map(([k, v]) => `${k}: ${typeof v === 'string' ? v : JSON.stringify(v)}`).join(', ');
}

/** One person: how their signup week does, what they did, and their IDs. */
export function PersonPage({ project, id }: { project: Project; id: string }) {
  useTitle(id);
  const { data, error, reload } = useGet<List<Person>>(inProject(project.id, `/persons/?distinct_id=${encodeURIComponent(id)}`));
  const person = data?.results[0];
  const [asking, setAsking] = useState(false);
  const [deleted, setDeleted] = useState(false);
  const joining = useSignupEvent(project.id);
  const own = person?.distinct_ids[0];
  const { data: first } = useLoad(person && joining ? `${project.id} ${own} ${joining}` : null, (signal) =>
    askEvents(project.id, { personId: own, event: joining, orderBy: ['timestamp ASC'], limit: 1, after: justBefore(person!.first_seen_at), before: justAfter(person!.last_seen_at) }, signal));
  if (error) return <Card><Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{error}</Notice></Card>;
  if (!data) return <Notice kind="loading">Loading</Notice>;
  if (deleted) {
    return (
      <>
        <PageTitle title="This person is being deleted"><Find project={project.id} /></PageTitle>
        <Card><Notice kind="empty" action={<Button onClick={() => go(`/p/${project.id}/settings`)}>See all deletions</Button>}>They leave the charts within seconds, and are wiped the next night.</Notice></Card>
      </>
    );
  }
  if (!person) {
    return (
      <>
        <PageTitle title="Nobody has this ID" detail={id}><Find project={project.id} /></PageTitle>
        <Card><Notice kind="empty" action={<Button onClick={() => go(`/p/${project.id}/people`)}>See the latest events</Button>}>IDs must match exactly, and new events take about a second to show up.</Notice></Card>
      </>
    );
  }
  const joined = first?.events[0]?.timestamp;
  const others = person.distinct_ids.slice(1);
  return (
    <>
      <PageTitle title={own!} detail={joined ? `${joinWords(joining!).did.toLowerCase()} ${showDay(joined)}` : `first seen ${showDay(person.first_seen_at)}`}><Find key={id} project={project.id} /></PageTitle>
      {joined && <TheirWeek project={project.id} event={joining!} joined={joined.slice(0, 10)} />}
      <div className="mf-cards">
        <Card title="Everything they did" note="Newest first, in UTC" grow={2} basis={480}><Timeline key={own} project={project.id} person={person} signup={joining} /></Card>
        <Card title="Who they are" fit>
          <FactList items={[
            { label: others.length ? 'Known ID' : 'ID', value: own },
            ...(others.length ? [{ label: 'Other IDs', value: <>{others.map((o) => <div key={o}>{o}</div>)}</> }] : []),
            { label: 'First seen', value: showMoment(person.first_seen_at) },
            { label: 'Last seen', value: showMoment(person.last_seen_at) },
            { label: 'Events', value: count(person.event_count) },
          ]} />
          <div className="mf-row"><Button onClick={() => setAsking(true)}>Delete this person</Button></div>
        </Card>
      </div>
      {asking && (
        <ConfirmDialog title={`Delete ${own}?`} verb="Delete person" onClose={() => setAsking(false)} onConfirm={async () => {
          await request('POST', inProject(project.id, '/persons/bulk_delete/'), { distinct_ids: [own], delete_events: true });
          setAsking(false);
          setDeleted(true);
        }}>
          {person.event_count === 1 ? 'Their only event goes' : `All ${count(person.event_count)} events go`}{others.length ? `, from all ${person.distinct_ids.length} IDs` : ''}. If your app sends this ID again, a new person starts. This cannot be undone.
        </ConfirmDialog>
      )}
    </>
  );
}

/** The event that the first board counts signups with, else a guess by name. */
function useSignupEvent(project: number): string | undefined {
  const boards = useGet<List<Board>>(inProject(project, '/dashboards/')).data?.results;
  const board = useGet<Board>(boards?.[0] ? inProject(project, `/dashboards/${boards[0].id}/`) : null).data;
  const names = useGet<List<{ name: string }>>(inProject(project, '/event_definitions/')).data?.results.map((e) => e.name);
  if (!boards || (boards[0] && !board)) return undefined;
  const chart = board?.tiles.map((t) => fromQuery(t.insight.query)).find((c) => c.type === 'retention');
  return chart?.event ?? (names && guessSignup(names));
}

// The API leaves out both ends of a time span, so to include a moment, ask from just before it to just after it.
const justBefore = (moment: string) => new Date(Date.parse(moment) - 1).toISOString();
const justAfter = (moment: string) => new Date(Date.parse(moment) + 1).toISOString();

const PAGE = 50;

function Timeline({ project, person, signup }: { project: number; person: Person; signup?: string }) {
  const [shown, setShown] = useState(0);
  const [events, setEvents] = useState<StoredEvent[]>([]);
  const { data, error, loading, reload } = useLoad(`${project} ${shown}`, (signal) =>
    askEvents(project, { personId: person.distinct_ids[0], after: justBefore(person.first_seen_at), before: justAfter(person.last_seen_at), limit: PAGE, offset: shown }, signal));
  useEffect(() => {
    // an event that arrives late moves the others to a later page, so they can come twice
    if (data) setEvents((old) => { const seen = new Set(old.map((e) => e.uuid + e.timestamp)); return [...old, ...data.events.filter((e) => !seen.has(e.uuid + e.timestamp))]; });
  }, [data]);
  return (
    <>
      <Events events={events} signup={signup} own={person.distinct_ids[0]} />
      {error ? <Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{error}</Notice>
        : loading && !events.length ? <Notice kind="loading">Loading</Notice>
          : data?.more && <div className="mf-row"><Button busy={loading} onClick={() => setShown(shown + PAGE)}>{loading ? 'Loading' : 'Show earlier events'}</Button></div>}
    </>
  );
}

const WEEKS = 12;

/** The last 12 weeks if they signed up in them, else the 12 weeks from their signup on. */
function weeksAround(joined: string): Range {
  const last = resolve({ from: `-${WEEKS}w` });
  const week = monday(joined);
  if (week > last.to) return { from: addDays(week, -7 * (WEEKS - 1)), to: addDays(week, 6), weekly: true };
  if (week >= last.from) return last;
  return { from: week, to: addDays(week, 7 * WEEKS - 1), weekly: true };
}

function TheirWeek({ project, event, joined }: { project: number; event: string; joined: string }) {
  const range = weeksAround(joined);
  const chart: Chart = { type: 'retention', event, filters: [] };
  const { data, error, reload } = useChart(project, chart, range);
  const [picked, setPicked] = useState<Block>();
  const wait = <h2 className="text-title">Their signup week</h2>;
  if (error || data?.answer.type !== 'retention') {
    return <Stage aside={wait}><div className="app-stage-wait">{error ? <Notice kind="error" action={<Button kind="stage" onClick={reload}>Try again</Button>}>{error}</Notice> : <Notice kind="loading">Loading</Notice>}</div></Stage>;
  }
  const weeks = data.answer.weeks.map((w) => ({ label: showDay(w.day), counts: w.counts }));
  const row = daysBetween(range.from, monday(joined)) / 7;
  const { counts } = weeks[row];
  const words = joinWords(event);
  const did = words.did.toLowerCase();
  // the newest week that is over, so that a week in progress does not look like people leaving
  const col = newestFullWeek(counts.map((_, k) => addDays(monday(joined), 7 * k)));
  const when = nameWeek(addDays(monday(joined), 7 * col));
  return (
    <Stage aside={<>
      {col ? <StageNumber title="Their signup week" value={percent(counts[col], counts[0])}>of the {count(counts[0])} people who {did} that week were active {when}</StageNumber>
        : <StageNumber title="Their signup week" value={count(counts[0])}>{counts[0] === 1 ? 'person' : 'people'} {did} {when}. Next week shows who comes back.</StageNumber>}
      <BlockKey items={[
        { tone: 'new', label: `${count(counts[0])} ${did} the week of ${weeks[row].label}` },
        ...(col ? [{ tone: 'now' as const, label: `${count(counts[col])} active ${col} ${col === 1 ? 'week' : 'weeks'} later` }] : []),
      ]} />
      <Readout {...describeBlock(weeks, picked ?? { row, col }, words)} />
    </>}>
      <BlockCity weeks={weeks} focus={row} selected={picked ?? { row, col }} onSelect={setPicked} words={words} />
    </Stage>
  );
}
