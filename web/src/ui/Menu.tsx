import { useId, useLayoutEffect, useRef, useState } from 'react';
import type { KeyboardEvent } from 'react';
import { Icon } from './Icon';

export interface MenuItem {
  label: string;
  onSelect: () => void;
  /** The one in use, such as the open project. Gets a check mark. */
  current?: boolean;
  danger?: boolean;
  /** A line above this item. */
  apart?: boolean;
}
export interface MenuProps {
  items: MenuItem[];
  /** The words on the button. With more, only read out: name the thing, "Options for Signups". */
  label: string;
  /** Three dots instead of words, for the corner of a card. */
  more?: boolean;
}

/** A button that opens a list of places or actions. To set a value, use Select. */
export function Menu({ items, label, more }: MenuProps) {
  const id = useId();
  const root = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const pop = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  const [toRight, setToRight] = useState(false);
  const all = () => [...pop.current!.querySelectorAll<HTMLButtonElement>('button')];
  const close = () => { setOpen(false); button.current?.focus(); };

  useLayoutEffect(() => {
    if (!open) return setToRight(false);
    setToRight(pop.current!.getBoundingClientRect().right > document.documentElement.clientWidth - 8);
    (pop.current!.querySelector<HTMLButtonElement>('[aria-checked=true]') ?? all()[0])?.focus({ preventScroll: true });
  }, [open]);

  const key = (e: KeyboardEvent) => {
    const list = all();
    const at = list.indexOf(document.activeElement as HTMLButtonElement);
    const n = list.length;
    const to = { ArrowDown: (at + 1) % n, ArrowUp: (at - 1 + n) % n, Home: 0, End: n - 1 }[e.key];
    if (to !== undefined) list[to].focus();
    else if (e.key === 'Escape') { e.stopPropagation(); close(); }
    else return;
    e.preventDefault();
  };
  const radio = items.some((i) => i.current);

  return (
    <div ref={root} className="mf-select" onBlur={(e) => { if (open && !root.current!.contains(e.relatedTarget)) setOpen(false); }}>
      <button ref={button} type="button" id={id} className={more ? 'mf-more' : 'mf-select-button text-strong'} aria-label={more ? label : undefined}
        aria-haspopup="menu" aria-expanded={open} onClick={() => (open ? close() : setOpen(true))}
        onKeyDown={(e) => { if (!open && e.key === 'ArrowDown') { e.preventDefault(); setOpen(true); } }}>
        {more ? <Icon name="more" size={14} /> : <><span className="mf-select-value">{label}</span><Icon name="down" /></>}
      </button>
      {open && (
        <div ref={pop} role="menu" aria-labelledby={id} className={`mf-pop${toRight ? ' mf-pop--right' : ''}`} onKeyDown={key}>
          {items.map((i, n) => (
            <button key={n} type="button" tabIndex={-1} role={radio && !i.apart ? 'menuitemradio' : 'menuitem'} aria-checked={radio && !i.apart ? !!i.current : undefined}
              className={`mf-option text-body${i.danger ? ' mf-error' : ''}${i.apart ? ' is-apart' : ''}`} onMouseMove={(e) => e.currentTarget.focus({ preventScroll: true })}
              onClick={() => { close(); i.onSelect(); }}>
              <span>{i.label}</span>{i.current && <Icon name="check" />}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
