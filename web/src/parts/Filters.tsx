import { useState } from 'react';
import { inProject, request } from '../lib/api';
import type { Property } from '../lib/api';
import { toQuery } from '../lib/chart';
import { useLoad, usePropertyNames } from '../lib/data';
import { addDays, today } from '../lib/dates';
import { showFilter } from '../lib/words';
import { Button } from '../ui/Button';
import { Dialog } from '../ui/Dialog';
import { FilterChip } from '../ui/FilterChip';
import { Select } from '../ui/Select';

export interface FiltersProps {
  project: number;
  /** Events whose properties and values are offered. */
  events: string[];
  value: Property[];
  onChange: (filters: Property[]) => void;
}

/** The filters as chips, and a button to add one. */
export function Filters({ project, events, value, onChange }: FiltersProps) {
  const names = usePropertyNames(project, events);
  const [key, setKey] = useState<string>();
  return (
    <>
      {value.map((f, i) => <FilterChip key={i} onRemove={() => onChange(value.filter((_, n) => n !== i))}>{showFilter(f)}</FilterChip>)}
      <Select add free label="Add a filter" hideLabel placeholder="Filter" options={names.map((n) => ({ value: n, label: n }))} onChange={setKey} />
      {key && <NewFilter project={project} events={events} property={key} onClose={() => setKey(undefined)} onAdd={(f) => { setKey(undefined); onChange([...value, f]); }} />}
    </>
  );
}

const operators = [{ value: 'exact', label: 'is' }, { value: 'is_not', label: 'is not' }];

function NewFilter({ project, events, property, onClose, onAdd }: { project: number; events: string[]; property: string; onClose: () => void; onAdd: (f: Property) => void }) {
  const [operator, setOperator] = useState<Property['operator']>('exact');
  const [value, setValue] = useState('');
  const { data } = useLoad(`${project} ${property} ${events.join(' ')}`, (signal) => commonValues(project, events, property, signal));
  return (
    <Dialog open onClose={onClose} title={`Filter by ${property}`} actions={<>
      <Button onClick={onClose}>Cancel</Button>
      <Button kind="solid" disabled={!value} onClick={() => onAdd({ key: property, type: 'event', operator, value })}>Add filter</Button>
    </>}>
      <div className="mf-row">
        <Select label="Condition" options={operators} value={operator} onChange={(v) => setOperator(v as Property['operator'])} />
        <Select label="Value" free options={(data ?? []).map((v) => ({ value: v, label: v }))} value={value || undefined} onChange={setValue} placeholder="Choose or type" />
      </div>
    </Dialog>
  );
}

/** The most common values in the last 28 days, to save typing. Any other can be typed. */
async function commonValues(project: number, events: string[], by: string, signal: AbortSignal): Promise<string[]> {
  const dateRange = { date_from: addDays(today(), -27), date_to: today() };
  const lists = await Promise.all(events.slice(0, 3).map((event) =>
    request<{ results: { breakdown_value: string }[] }>('POST', inProject(project, '/query/'), { query: { ...toQuery({ type: 'breakdown', event, by, limit: 50, filters: [] }), dateRange } }, signal)));
  return [...new Set(lists.flatMap((l) => l.results.map((r) => r.breakdown_value)))].filter(Boolean);
}
