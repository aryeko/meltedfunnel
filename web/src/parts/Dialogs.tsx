import { useState } from 'react';
import type { ReactNode } from 'react';
import { useAction } from '../lib/data';
import { Button } from '../ui/Button';
import { Dialog } from '../ui/Dialog';
import { Field } from '../ui/Field';

export interface NameDialogProps {
  title: string;
  /** What the main button does: "Rename", "Create board". */
  verb: string;
  name?: string;
  onClose: () => void;
  onSave: (name: string) => Promise<void>;
  /** More controls above the name. */
  children?: ReactNode;
}

/** Asks for a name. Show it only while it is open, so that it starts fresh. */
export function NameDialog({ title, verb, name: before = '', onClose, onSave, children }: NameDialogProps) {
  const [name, setName] = useState(before);
  const { busy, error, run } = useAction();
  const save = () => run(() => onSave(name.trim()));
  return (
    <Dialog open onClose={onClose} title={title} actions={<>
      <Button onClick={onClose}>Cancel</Button>
      <Button kind="solid" busy={busy} disabled={!name.trim()} onClick={save}>{verb}</Button>
    </>}>
      {children}
      <Field label="Name" value={name} maxLength={200} error={error} autoFocus autoComplete="off" onChange={(e) => setName(e.target.value)}
        onKeyDown={(e) => { if (e.key === 'Enter' && name.trim()) { e.preventDefault(); save(); } }} />
    </Dialog>
  );
}

export interface ConfirmDialogProps {
  title: string;
  verb: string;
  onClose: () => void;
  onConfirm: () => Promise<void>;
  children: ReactNode;
}

/** For what cannot be undone. */
export function ConfirmDialog({ title, verb, onClose, onConfirm, children }: ConfirmDialogProps) {
  const { busy, error, run } = useAction();
  return (
    <Dialog open onClose={onClose} title={title} actions={<>
      <Button onClick={onClose} autoFocus>Cancel</Button>
      <Button kind="danger" busy={busy} onClick={() => run(onConfirm)}>{verb}</Button>
    </>}>
      <p>{children}</p>
      {error && <p className="mf-error" role="alert">{error}</p>}
    </Dialog>
  );
}
