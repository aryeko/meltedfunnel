import { useState } from 'react';
import { addDays, describeDates, isDay, presets, resolve, today } from '../lib/dates';
import type { Dates } from '../lib/dates';
import { Button } from '../ui/Button';
import { Dialog } from '../ui/Dialog';
import { Field } from '../ui/Field';
import { Select } from '../ui/Select';

export interface DateSelectProps { value: Dates; onChange: (d: Dates) => void; hideLabel?: boolean }

export function DateSelect({ value, onChange, hideLabel }: DateSelectProps) {
  const [open, setOpen] = useState(false);
  const options = [...presets, { value: 'custom', label: 'Choose dates' }];
  const preset = value.to ? undefined : value.from;
  const known = presets.some((p) => p.value === preset);
  // dates of one's own have no line in the list, so they get one for as long as they are chosen
  const chosen = known ? preset : 'now';
  if (!known) options.unshift({ value: 'now', label: describeDates(value) });
  return (
    <>
      <Select label="Dates" hideLabel={hideLabel} options={options} value={chosen}
        onChange={(v) => { if (v === 'custom') setOpen(true); else if (v !== 'now') onChange({ from: v }); }} />
      {open && <CustomDates value={value} onClose={() => setOpen(false)} onChange={(d) => { setOpen(false); onChange(d); }} />}
    </>
  );
}

function CustomDates({ value, onClose, onChange }: { value: Dates; onClose: () => void; onChange: (d: Dates) => void }) {
  const now = resolve(value);
  const [from, setFrom] = useState(now.from);
  const [to, setTo] = useState(now.to);
  const right = isDay(from) && isDay(to);
  const error = !right ? undefined : from > to ? 'The first day must come before the last.' : addDays(from, 3650) < to ? 'Choose at most ten years.' : undefined;
  return (
    <Dialog open onClose={onClose} title="Choose dates" actions={<>
      <Button onClick={onClose}>Cancel</Button>
      <Button kind="solid" disabled={!right || !!error} onClick={() => onChange({ from, to })}>Show these dates</Button>
    </>}>
      <div className="app-pair">
        <Field label="First day" type="date" value={from} max={today()} onChange={(e) => setFrom(e.target.value)} />
        <Field label="Last day" type="date" value={to} max={today()} onChange={(e) => setTo(e.target.value)} />
      </div>
      {error ? <p className="mf-error" role="alert">{error}</p> : <p>Days are in UTC. More than 13 weeks are shown as whole weeks, Monday to Sunday.</p>}
    </Dialog>
  );
}
