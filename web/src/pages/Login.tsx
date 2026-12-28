import { useState } from 'react';
import type { FormEvent } from 'react';
import { request } from '../lib/api';
import { useAction } from '../lib/data';
import { useTitle } from '../parts/useTitle';
import { Button } from '../ui/Button';
import { Field } from '../ui/Field';
import { Logo } from '../ui/Header';

export function Login({ onDone }: { onDone: () => void }) {
  useTitle('Log in');
  const [password, setPassword] = useState('');
  const { busy, error, run } = useAction();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    run(async () => { await request('POST', '/login', { password }); onDone(); });
  };
  return (
    <main className="app-login text-body">
      <Logo size={48} />
      <h1 className="text-page-title">Log in to meltedfunnel</h1>
      <form onSubmit={submit}>
        <Field label="Password" type="password" name="password" autoComplete="current-password" autoFocus value={password} error={error} onChange={(e) => setPassword(e.target.value)} />
        <Button type="submit" kind="solid" busy={busy} disabled={!password}>{busy ? 'Logging in' : 'Log in'}</Button>
      </form>
      <p className="mf-label">The password is ADMIN_PASSWORD from the server's settings. Without one, the first start makes it up and writes it to the server's log.</p>
    </main>
  );
}
