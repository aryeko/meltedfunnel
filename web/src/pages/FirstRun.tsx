import { useEffect, useState } from 'react';
import { EmptyCity } from '../charts/BlockCity';
import { inProject, request } from '../lib/api';
import type { List, Project } from '../lib/api';
import { toQuery } from '../lib/chart';
import type { Chart } from '../lib/chart';
import { useAction } from '../lib/data';
import { newKeys } from '../lib/keys';
import { go } from '../lib/router';
import { guessSignup } from '../lib/words';
import { useTitle } from '../parts/useTitle';
import { Button, CopyButton } from '../ui/Button';
import { Card, Status } from '../ui/Card';
import { CodeBlock } from '../ui/Lists';
import { Select } from '../ui/Select';
import { Stage } from '../ui/Stage';

export interface FirstRunProps { project: Project; projects: Project[]; onBoard: () => void }

/** Shows how to send the first event, notices when it arrives, and makes the first board. */
export function FirstRun({ project, projects, onBoard }: FirstRunProps) {
  useTitle('Get started');
  const events = useFirstEvents(project.id);
  const arrived = !!events?.length;
  const demo = projects.find((p) => p.is_demo && p.id !== project.id);
  const key = newKeys.get(project.id);
  const [command] = useState(() => firstEvent(key));
  const tag = scriptTag(key);
  return (
    <>
      <Stage wide aside={<>
        <h1 className="text-stage-title">{arrived ? 'The first block is in place' : 'Your first signup places the first block'}</h1>
        <p className="mf-stage-lead text-lead">{arrived ? 'Events are coming in. Now make a board to look at them.' : 'Add the script to your site, or send one event yourself, and the yellow outline fills in.'}</p>
      </>}>
        <EmptyCity arrived={arrived} />
      </Stage>
      <div className="mf-cards">
        {arrived ? <FirstBoard project={project.id} events={events} onBoard={onBoard} /> : (
          <>
            <Card title="Add it to your website" grow={2} basis={480}>
              <p>Paste this into the head of every page. Page views then come in by themselves.</p>
              <CodeBlock label="Script tag">{tag}</CodeBlock>
              {!key && <p>Put in a write key of this project. You can create one in Settings.</p>}
              <div className="mf-row app-middle">
                <CopyButton kind="solid" text={tag}>Copy script tag</CopyButton>
                {!key && <Button onClick={() => go(`/p/${project.id}/settings`)}>Create a write key</Button>}
                <Status waiting>Waiting for the first event</Status>
              </div>
              <p className="mf-label">Then call <code>{"meltedfunnel.capture('signed_up')"}</code> when someone signs up, and <code>{"meltedfunnel.identify('user_123')"}</code> when they log in.</p>
            </Card>
            <Card title="Or send one event from a terminal" grow={2} basis={480}>
              <CodeBlock label="Command">{command}</CodeBlock>
              <div className="mf-row"><CopyButton text={command}>Copy command</CopyButton></div>
            </Card>
          </>
        )}
        {demo && (
          <Card title="Or look around first" fit>
            <p className="mf-label">The demo project is a made-up app with 26 weeks of visits, signups and orders, and a finished board.</p>
            <div className="mf-row"><Button onClick={() => go(`/p/${demo.id}`)}>Open the demo project</Button></div>
          </Card>
        )}
      </div>
    </>
  );
}

/** Asks every two seconds until there are events. */
function useFirstEvents(project: number) {
  const [names, setNames] = useState<string[]>();
  useEffect(() => {
    const stop = new AbortController();
    let timer = 0;
    const ask = async () => {
      const list = await request<List<{ name: string }>>('GET', inProject(project, '/event_definitions/'), undefined, stop.signal).catch(() => undefined);
      if (stop.signal.aborted) return;
      if (list) setNames(list.results.map((e) => e.name));
      if (!list?.results.length) timer = window.setTimeout(ask, 2000);
    };
    ask();
    return () => { stop.abort(); clearTimeout(timer); };
  }, [project]);
  return names;
}

function FirstBoard({ project, events, onBoard }: { project: number; events: string[]; onBoard: () => void }) {
  const [signup, setSignup] = useState(guessSignup(events) ?? events[0]);
  const { busy, error, run } = useAction();
  const create = () => run(async () => {
    const charts: [string, Chart][] = [
      ['Who stays', { type: 'retention', event: signup, filters: [] }],
      ['New people', { type: 'trend', event: signup, filters: [] }],
      ['Weekly active people', { type: 'users', filters: [] }],
    ];
    await request('POST', inProject(project, '/dashboards/'), {
      name: 'Weekly review', filters: { date_from: '-28d', properties: [] }, tiles: charts.map(([name, c]) => ({ insight: { name, query: toQuery(c) } })),
    });
    onBoard();
  });
  return (
    <Card title="Make your first board" grow={2} basis={480}>
      <p>Which event means that someone is new? The board shows how many of them come back each week.</p>
      <div className="mf-row">
        <Select label="Event" options={events.map((e) => ({ value: e, label: e }))} value={signup} onChange={setSignup} />
        <Button kind="solid" busy={busy} onClick={create}>Create the board</Button>
      </div>
      {error && <p className="mf-error" role="alert">{error}</p>}
    </Card>
  );
}

/** Calls that a page makes before the script has loaded wait in q, and do nothing if it never does. */
function scriptTag(key = '[YOUR WRITE KEY]'): string {
  return `<script>
  window.meltedfunnel = { q: [] };
  for (const m of ['capture', 'identify', 'reset', 'register', 'opt_in_capturing', 'opt_out_capturing'])
    meltedfunnel[m] = (...a) => meltedfunnel.q.push([m, ...a]);
</script>
<script async src="${location.origin}/mf.js" data-key="${key}"></script>`;
}

function firstEvent(key = '[YOUR WRITE KEY]'): string {
  const now = new Date().toISOString().replace(/\.\d+/, '');
  return `curl ${location.origin}/i/v1/analytics/events \\
  -H 'Authorization: Bearer ${key}' \\
  -H 'Content-Type: application/json' \\
  -d '{"created_at": "${now}",
       "batch": [{"event": "signed_up",
                  "uuid": "${newId()}",
                  "distinct_id": "user_123",
                  "timestamp": "${now}",
                  "properties": {"country": "DE"}}]}'`;
}

/** A UUID version 7. crypto.randomUUID is missing on plain http, which is how many people run this. */
function newId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  let now = Date.now();
  for (let i = 5; i >= 0; i--) { bytes[i] = now % 256; now = Math.floor(now / 256); }
  bytes[6] = 0x70 | (bytes[6] & 0x0f);
  bytes[8] = 0x80 | (bytes[8] & 0x3f);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('').replace(/^(.{8})(.{4})(.{4})(.{4})/, '$1-$2-$3-$4-');
}
