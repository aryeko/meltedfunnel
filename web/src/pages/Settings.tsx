import { useEffect, useState } from 'react';
import { count } from '../format';
import { inProject, request } from '../lib/api';
import type { Deletion, Key, List, Project } from '../lib/api';
import { useGet } from '../lib/data';
import { showDay, showMoment } from '../lib/dates';
import { newKeys } from '../lib/keys';
import { ConfirmDialog, NameDialog } from '../parts/Dialogs';
import { useTitle } from '../parts/useTitle';
import { Button, CopyButton } from '../ui/Button';
import { Card, Notice } from '../ui/Card';
import { Dialog } from '../ui/Dialog';
import { PageTitle } from '../ui/Header';
import { CodeBlock, DataTable, FactList } from '../ui/Lists';
import { Select } from '../ui/Select';

const kinds = { write: 'Sends events', read: 'Asks questions', delete: 'Deletes people' };
const states = { pending: 'Waiting', hidden: 'Gone from charts', wiped: 'Gone from the disk' };

export interface SettingsProps { project: Project; onNewProject: () => void; onLogout: () => Promise<void> }

export function Settings({ project, onNewProject, onLogout }: SettingsProps) {
  useTitle('Settings');
  const { data, error, reload } = useGet<List<Key>>(inProject(project.id, '/keys/'));
  const [kind, setKind] = useState<Key['kind']>(project.is_demo ? 'read' : 'write');
  const [creating, setCreating] = useState(false);
  const [made, setMade] = useState<Key>();
  const [ending, setEnding] = useState<Key>();
  return (
    <>
      <PageTitle title="Settings" detail={project.name} />
      <div className="mf-cards">
        <Card title="Keys" grow={2} basis={480}>
          <p className="mf-label">Your app sends events with a write key, which people can find in its code. A read key can ask everything about this project, so keep it secret. Your server can delete a person with a delete key, which is secret too.</p>
          {error ? <Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{error}</Notice>
            : !data ? <Notice kind="loading">Loading</Notice>
              : <DataTable caption="Keys of this project" head={['Name', 'What it does', 'Ends with', 'Created', 'Action']} words={[1, 2, 3]}
                rows={data.results.map((k) => [k.name, kinds[k.kind], <span key="hint" className="text-time">{k.hint}</span>, showDay(k.created_at),
                  <Button key="end" aria-label={`Revoke ${k.name}`} onClick={() => setEnding(k)}>Revoke</Button>])} />}
          <div className="mf-row"><Button kind="solid" onClick={() => setCreating(true)}>Create a key</Button></div>
        </Card>
        <Deletions project={project.id} />
        <Card title="This project" fit>
          <FactList items={[{ label: 'Project ID', value: project.id }, { label: 'Server', value: location.origin }]} />
          <div className="mf-row">
            <Button onClick={onNewProject}>New project</Button>
            <Button onClick={onLogout}>Log out</Button>
          </div>
        </Card>
      </div>
      {creating && (
        <NameDialog title="Create a key" verb="Create key" onClose={() => setCreating(false)} onSave={async (name) => {
          const key = await request<Key>('POST', inProject(project.id, '/keys/'), { kind, name });
          if (kind === 'write') newKeys.set(project.id, key.value!);
          setCreating(false);
          setMade(key);
          reload();
        }}>
          <Select label="What it does" value={kind} onChange={(k) => setKind(k as Key['kind'])}
            options={(project.is_demo ? ['read', 'delete'] as const : ['write', 'read', 'delete'] as const).map((k) => ({ value: k, label: kinds[k] }))} />
        </NameDialog>
      )}
      {made && (
        <Dialog open onClose={() => setMade(undefined)} title={`Copy ${made.name} now`} actions={<>
          <Button onClick={() => setMade(undefined)}>Done</Button>
          <CopyButton kind="solid" text={made.value!}>Copy key</CopyButton>
        </>}>
          <p>This is the only time that the key is shown.</p>
          <CodeBlock label="Key">{made.value!}</CodeBlock>
        </Dialog>
      )}
      {ending && (
        <ConfirmDialog title={`Revoke ${ending.name}?`} verb="Revoke key" onClose={() => setEnding(undefined)} onConfirm={async () => {
          await request('DELETE', inProject(project.id, `/keys/${ending.id}/`));
          setEnding(undefined);
          reload();
        }}>Everything that uses the key ending with {ending.hint} stops working at once. This cannot be undone.</ConfirmDialog>
      )}
    </>
  );
}

/** Who was deleted, without their IDs. */
function Deletions({ project }: { project: number }) {
  const { data, error, reload } = useGet<List<Deletion>>(inProject(project, '/persons/deletion_status/'));
  const waiting = data?.results.some((d) => d.status === 'pending');
  useEffect(() => {
    if (!waiting) return;
    const again = setInterval(reload, 2000);
    return () => clearInterval(again);
  }, [waiting, reload]);
  if (!error && !data?.results.length) return null;
  return (
    <Card title="Deleted people" note="In UTC" grow={2} basis={480}>
      {error ? <Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{error}</Notice>
        : <DataTable caption="Requests to delete people, the newest first" head={['Asked', 'State', 'IDs', 'Events']} words={[1]}
          rows={data!.results.map((d) => [showMoment(d.created_at), states[d.status], count(d.distinct_ids), d.status === 'pending' ? '' : count(d.events)])} />}
    </Card>
  );
}
