const paths = {
  down: 'M3 5l4 4 4-4',
  plus: 'M7 2v10M2 7h10',
  close: 'M3 3l8 8M11 3l-8 8',
  check: 'M2.5 7.5l3 3 6-7',
  play: 'M3 1L12 7L3 13Z',
  more: 'M1.5 7h.01M7 7h.01M12.5 7h.01',
};
export type IconName = keyof typeof paths;

/** Icons sit beside words. An icon alone needs a label on its button. */
export function Icon({ name, size = 12 }: { name: IconName; size?: number }) {
  const solid = name === 'play';
  return (
    <svg className="mf-icon" width={size} height={size} viewBox="0 0 14 14" fill={solid ? 'currentColor' : 'none'}
      stroke={solid ? 'none' : 'currentColor'} strokeWidth={name === 'more' ? 2.4 : 1.6} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d={paths[name]} />
    </svg>
  );
}
