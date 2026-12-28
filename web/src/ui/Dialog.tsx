import { useEffect, useId, useRef } from 'react';
import type { ReactNode } from 'react';

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  /** A question or a short statement, such as "Revoke this key?". */
  title: string;
  children: ReactNode;
  /** Buttons, the way out first and the main action last. */
  actions: ReactNode;
}

/** The browser's own dialog: it holds the focus, closes with Escape, and gives the focus back. */
export function Dialog({ open, onClose, title, children, actions }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null);
  const id = useId();
  useEffect(() => {
    const d = ref.current!;
    if (open && !d.open) d.showModal();
    if (!open && d.open) d.close();
  }, [open]);
  return (
    <dialog ref={ref} className="mf-dialog text-body" aria-labelledby={id} onCancel={(e) => { e.preventDefault(); onClose(); }}
      onMouseDown={(e) => { if (e.target === ref.current) onClose(); }}>
      {open && (
        <div className="mf-dialog-body">
          <h2 id={id} className="text-title">{title}</h2>
          {children}
          <div className="mf-dialog-actions">{actions}</div>
        </div>
      )}
    </dialog>
  );
}
