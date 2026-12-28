import { Icon } from './Icon';

export interface FilterChipProps {
  /** The whole condition in words, such as "country is DE". */
  children: string;
  onRemove: () => void;
}

export function FilterChip({ children, onRemove }: FilterChipProps) {
  return (
    <span className="mf-chip text-strong">
      <span className="mf-chip-words">{children}</span>
      <button type="button" aria-label={`Remove filter: ${children}`} onClick={onRemove}><Icon name="close" /></button>
    </span>
  );
}
