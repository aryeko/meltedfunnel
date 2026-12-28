import { useCallback, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { onSignedOut, request } from './lib/api';
import type { List, Project } from './lib/api';
import { useGet } from './lib/data';
import { newKeys } from './lib/keys';
import { go, useAddress } from './lib/router';
import { Explore } from './pages/Explore';
import { Login } from './pages/Login';
import { Overview } from './pages/Overview';
import { People, PersonPage } from './pages/People';
import { Settings } from './pages/Settings';
import { NameDialog } from './parts/Dialogs';
import { Button } from './ui/Button';
import { Card, Notice } from './ui/Card';
import { Header, PageTitle } from './ui/Header';
import { Menu } from './ui/Menu';

const LAST = 'meltedfunnel.project';

export function App() {
  const [out, setOut] = useState(false);
  const projects = useGet<List<Project>>('/projects/');
  const { reload } = projects;
  useEffect(() => onSignedOut(() => setOut(true)), []);
  const login = useCallback(() => { setOut(false); reload(); }, [reload]);
  if (out) return <Login onDone={login} />;
  if (projects.error) return <main className="mf-main text-body"><Card><Notice kind="error" action={<Button onClick={reload}>Try again</Button>}>{projects.error}</Notice></Card></main>;
  if (!projects.data) return null;
  return <Inside projects={projects.data.results} loading={projects.loading} reload={reload} onOut={() => setOut(true)} />;
}

function Inside({ projects, loading, reload, onOut }: { projects: Project[]; loading: boolean; reload: () => void; onOut: () => void }) {
  const { path } = useAddress();
  const [creating, setCreating] = useState(false);
  const [, p, pid, page = 'boards', rest] = path.split('/');
  const last = Number(localStorage.getItem(LAST));
  const project = p === 'p' ? projects.find((x) => String(x.id) === pid) : projects.find((x) => x.id === last) ?? projects[0];
  const main = useRef<HTMLElement>(null);
  const before = useRef(path);

  useEffect(() => { if (project) localStorage.setItem(LAST, String(project.id)); }, [project]);
  useEffect(() => { if (project && path === '/') go(`/p/${project.id}`, { replace: true }); }, [project, path]);
  // a screen reader should start at the new page, not at the link that opened it
  useEffect(() => { if (before.current !== path) main.current?.focus({ preventScroll: true }); before.current = path; }, [path]);

  const at = (to: string) => `/p/${project?.id}${to}`;
  const items = project ? [
    { label: 'Overview', href: at(''), current: page === 'boards' },
    { label: 'Explore', href: at('/explore'), current: page === 'explore' },
    { label: 'People', href: at('/people'), current: page === 'people' },
    { label: 'Settings', href: at('/settings'), current: page === 'settings' },
  ] : [];
  const logout = async () => { await request('POST', '/logout'); onOut(); };

  const show = (): ReactNode => {
    if (project && page === 'boards') return <Overview key={project.id} project={project} projects={projects} board={Number(rest) || undefined} />;
    if (project && page === 'explore') return <Explore key={project.id} project={project} />;
    if (project && page === 'people') return rest ? <PersonPage key={path} project={project} id={decode(rest)} /> : <People key={project.id} project={project} />;
    if (project && page === 'settings') return <Settings key={project.id} project={project} onNewProject={() => setCreating(true)} onLogout={logout} />;
    if (loading) return <Notice kind="loading">Loading</Notice>; // a new project is not in the list yet
    if (!projects.length) return <><PageTitle title="No projects yet" /><Card><Notice kind="empty" action={<Button kind="solid" onClick={() => setCreating(true)}>Create a project</Button>}>A project holds the events of one app.</Notice></Card></>;
    return <><PageTitle title="There is no such page" /><Card><Notice kind="empty" action={<Button onClick={() => go('/')}>Go to the overview</Button>}>The address may be mistyped, or the project is gone.</Notice></Card></>;
  };

  return (
    <>
      <Header items={items} home={project ? at('') : '/'} onNavigate={(href, e) => { e.preventDefault(); go(href); }}>
        {projects.length > 0 && <Menu label={project?.name ?? 'Projects'} items={[
          ...projects.map((x) => ({ label: x.name, current: x === project, onSelect: () => go(`/p/${x.id}`) })),
          { label: 'New project', apart: true, onSelect: () => setCreating(true) },
        ]} />}
      </Header>
      <main ref={main} tabIndex={-1} className="mf-main text-body">{show()}</main>
      {creating && <NameDialog title="New project" verb="Create project" onClose={() => setCreating(false)} onSave={async (name) => {
        const made = await request<Project>('POST', '/projects/', { name });
        newKeys.set(made.id, made.api_token!);
        setCreating(false);
        reload();
        go(`/p/${made.id}`);
      }} />}
    </>
  );
}

function decode(s: string) {
  try { return decodeURIComponent(s); } catch { return s; }
}
