import { useEffect, useRef, useState } from 'react';
import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { Icon } from './Icon';
import type { IconName } from './Icon';

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  /** line: the default. solid: the one main action of a group. danger: cannot be undone. stage: on a cobalt stage. */
  kind?: 'line' | 'solid' | 'danger' | 'stage';
  icon?: IconName;
  /** While true the button keeps its focus but does nothing. Change the words too, such as "Saving". */
  busy?: boolean;
  children: ReactNode;
}

export function Button({ kind = 'line', icon, busy, className = '', onClick, children, ...rest }: ButtonProps) {
  return (
    <button type="button" {...rest} aria-disabled={busy || undefined}
      onClick={(e) => { if (busy) e.preventDefault(); else onClick?.(e); }}
      className={`mf-button mf-button--${kind} ${kind === 'stage' ? 'text-small-strong' : 'text-strong'} ${className}`}>
      {icon && <Icon name={icon} />}
      <span>{children}</span>
    </button>
  );
}

async function copy(text: string) {
  // navigator.clipboard is missing on plain http, which is how many people run this
  if (navigator.clipboard) return navigator.clipboard.writeText(text);
  const area = document.createElement('textarea');
  area.value = text;
  area.className = 'mf-unseen';
  document.body.append(area);
  area.select();
  const ok = document.execCommand('copy');
  area.remove();
  if (!ok) throw new Error('copy failed');
}

export interface CopyButtonProps extends Omit<ButtonProps, 'onClick'> {
  /** What lands on the clipboard. */
  text: string;
}

/** Says "Copied" for two seconds, or that it did not work. */
export function CopyButton({ text, children, ...rest }: CopyButtonProps) {
  const [said, setSaid] = useState('');
  const timer = useRef(0);
  useEffect(() => () => clearTimeout(timer.current), []);
  const say = (s: string) => {
    setSaid(s);
    clearTimeout(timer.current);
    timer.current = window.setTimeout(() => setSaid(''), 2000);
  };
  return (
    <>
      <Button {...rest} onClick={() => copy(text).then(() => say('Copied'), () => say('Copy failed, select the text instead'))}>
        {said || children}
      </Button>
      <span className="mf-unseen" role="status">{said}</span>
    </>
  );
}
