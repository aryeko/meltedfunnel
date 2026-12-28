import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import type { KeyboardEvent } from 'react';
import { Icon } from './Icon';

export interface SelectOption { value: string; label: string; note?: string }
export interface SelectProps {
  options: SelectOption[];
  value?: string;
  onChange: (value: string) => void;
  /** The name of the setting, such as "Dates". Always read out; shown above the control unless hideLabel is set. */
  label: string;
  hideLabel?: boolean;
  /** Shown while nothing is chosen. With add, the words of the button, such as "Filter". */
  placeholder?: string;
  /** Adds something instead of showing a choice: a plus in front, no arrow. */
  add?: boolean;
  /** A search field over the options. On by itself from 9 options. */
  search?: boolean;
  /** Also takes what was typed, for values the list does not know yet. */
  free?: boolean;
  tone?: 'page' | 'stage';
  disabled?: boolean;
}

export function Select({ options, value, onChange, label, hideLabel, placeholder = 'Choose', add, free, search = free || options.length > 8, tone = 'page', disabled }: SelectProps) {
  const id = useId();
  const root = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const pop = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const [active, setActive] = useState(0);
  const [toRight, setToRight] = useState(false);
  const typed = useRef({ text: '', at: 0 });
  const chosen = options.find((o) => o.value === value);
  const typedValue = query.trim();
  const shown = query ? options.filter((o) => o.label.toLowerCase().includes(typedValue.toLowerCase())) : [...options];
  if (free && typedValue && !options.some((o) => o.label === typedValue)) shown.push({ value: typedValue, label: `Use “${typedValue}”` });

  const show = () => {
    setQuery('');
    typed.current.text = '';
    setActive(Math.max(0, options.findIndex((o) => o.value === value)));
    setOpen(true);
  };
  const hide = (focus = true) => {
    setOpen(false);
    if (focus) button.current?.focus();
  };
  const pick = (o?: SelectOption) => {
    if (!o) return;
    hide();
    onChange(o.value);
  };

  useLayoutEffect(() => {
    if (!open) return setToRight(false);
    setToRight(pop.current!.getBoundingClientRect().right > document.documentElement.clientWidth - 8);
    (search ? input.current : list.current)?.focus({ preventScroll: true });
  }, [open, search]);
  useEffect(() => {
    if (open) document.getElementById(`${id}-${active}`)?.scrollIntoView({ block: 'nearest' });
  }, [open, active, id]);

  const onKey = (e: KeyboardEvent) => {
    const last = shown.length - 1;
    const go: Record<string, number> = { ArrowDown: Math.min(last, active + 1), ArrowUp: Math.max(0, active - 1), PageDown: Math.min(last, active + 8), PageUp: Math.max(0, active - 8) };
    if (!search) Object.assign(go, { Home: 0, End: last });
    const typing = typed.current.text !== '' && e.timeStamp - typed.current.at < 700; // then a space is part of the text
    if (e.key in go) { typed.current.text = ''; setActive(go[e.key]); }
    else if (e.key === 'Enter' || (e.key === ' ' && !search && !typing)) pick(shown[active]);
    else if (e.key === 'Escape') { e.stopPropagation(); hide(); }
    else if (!search && e.key.length === 1 && !e.metaKey && !e.ctrlKey && !e.altKey) {
      const t = typed.current;
      t.text = typing ? t.text + e.key : e.key;
      t.at = e.timeStamp;
      const hit = options.findIndex((o) => o.label.toLowerCase().startsWith(t.text.toLowerCase()));
      if (hit >= 0) setActive(hit);
    } else return;
    e.preventDefault();
  };
  const activeId = shown.length ? `${id}-${active}` : undefined;

  return (
    <div ref={root} className={`mf-select mf-select--${tone}`}
      onBlur={(e) => { if (open && !root.current!.contains(e.relatedTarget)) hide(false); }}>
      <span id={`${id}-label`} className={hideLabel ? 'mf-unseen' : 'mf-label text-small'}>{label}</span>
      <button ref={button} type="button" id={`${id}-button`} disabled={disabled} className="mf-select-button text-strong"
        aria-haspopup="listbox" aria-expanded={open} aria-labelledby={`${id}-label ${id}-button`}
        onClick={() => (open ? hide() : show())}
        onKeyDown={(e) => { if (!open && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) { e.preventDefault(); show(); } }}>
        {add && <Icon name="plus" />}
        <span className="mf-select-value">{!add && value !== undefined && (chosen || free) ? (chosen?.label ?? value) : placeholder}</span>
        {!add && <Icon name="down" />}
      </button>
      {open && (
        <div ref={pop} className={`mf-pop${toRight ? ' mf-pop--right' : ''}`}>
          {search && (
            <input ref={input} className="mf-input text-body" role="combobox" aria-expanded="true" aria-controls={`${id}-list`}
              aria-activedescendant={activeId} aria-label={`Search: ${label}`} placeholder="Search" autoComplete="off" spellCheck={false}
              value={query} onKeyDown={onKey} onChange={(e) => { setQuery(e.target.value); setActive(0); }} />
          )}
          <ul ref={list} id={`${id}-list`} role="listbox" aria-labelledby={`${id}-label`} tabIndex={search ? undefined : -1}
            aria-activedescendant={search ? undefined : activeId} onKeyDown={search ? undefined : onKey}>
            {shown.map((o, i) => (
              <li key={o.value} id={`${id}-${i}`} role="option" aria-selected={o.value === value} className={`mf-option${i === active ? ' is-active' : ''}`}
                onMouseMove={() => { if (i !== active) setActive(i); }} onMouseDown={(e) => e.preventDefault()} onClick={() => pick(o)}>
                <span>{o.label}</span>
                {o.note && <span className="mf-option-note text-small">{o.note}</span>}
                {o.value === value && <Icon name="check" />}
              </li>
            ))}
          </ul>
          {!shown.length && <p className="mf-pop-none">Nothing matches “{query}”</p>}
        </div>
      )}
    </div>
  );
}
