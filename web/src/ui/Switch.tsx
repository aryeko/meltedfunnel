export interface SwitchProps<T extends string> {
  /** Two or three views of the same numbers. */
  options: { value: T; label: string }[];
  value: T;
  onChange: (value: T) => void;
  label: string;
}

/** Switches between views of the same numbers, on a stage. */
export function Switch<T extends string>({ options, value, onChange, label }: SwitchProps<T>) {
  return (
    <div className="mf-switch" role="group" aria-label={label}>
      {options.map((o) => (
        <button key={o.value} type="button" className="text-small-strong" aria-pressed={o.value === value} onClick={() => onChange(o.value)}>{o.label}</button>
      ))}
    </div>
  );
}
