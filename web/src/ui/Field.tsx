import { useId } from 'react';
import type { InputHTMLAttributes, Ref } from 'react';

export interface FieldProps extends InputHTMLAttributes<HTMLInputElement> {
  label: string;
  hideLabel?: boolean;
  /** Says what is wrong and what to do about it. */
  error?: string;
  hint?: string;
  inputRef?: Ref<HTMLInputElement>;
}

export function Field({ label, hideLabel, error, hint, inputRef, className = '', ...rest }: FieldProps) {
  const id = useId();
  const about = error || hint;
  return (
    <div className={`mf-field ${className}`}>
      <label htmlFor={id} className={hideLabel ? 'mf-unseen' : 'mf-label text-small'}>{label}</label>
      <input ref={inputRef} {...rest} id={id} className="mf-input text-body" aria-invalid={error ? true : undefined} aria-describedby={about ? `${id}-about` : undefined} />
      {about && <p id={`${id}-about`} role={error ? 'alert' : undefined} className={`text-small ${error ? 'mf-error' : 'mf-label'}`}>{about}</p>}
    </div>
  );
}
