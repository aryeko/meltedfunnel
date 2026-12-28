const whole = new Intl.NumberFormat('en-US');

/** 25733 becomes "25,733". */
export const count = (n: number) => whole.format(n);

/** A share as whole percent. Never rounds a real but tiny share to "0%", or an incomplete one to "100%". */
export function percent(part: number, of: number): string {
  if (!of) return '0%';
  const p = (part / of) * 100;
  if (p > 0 && p < 0.5) return '<1%';
  if (p < 100 && p >= 99.5) return '>99%';
  return `${Math.round(p)}%`;
}

/** The end of an axis that starts at 0 and has one line in the middle. Both are whole numbers. */
export function axisTop(max: number): number {
  if (max <= 10) return Math.max(2, Math.ceil(max / 2) * 2);
  const unit = 10 ** Math.floor(Math.log10(max));
  const step = [1, 1.2, 1.6, 2, 3, 4, 5, 6, 8, 10].find((s) => s * unit >= max)!;
  return Math.round(step * unit);
}

/** The step that loses the largest share of the people who reached the step before it, or -1. */
export function biggestDrop(values: number[]): number {
  let worst = -1;
  let share = 0;
  for (let i = 1; i < values.length; i++) {
    const lost = values[i - 1] ? (values[i - 1] - values[i]) / values[i - 1] : 0;
    if (lost > share) [worst, share] = [i, lost];
  }
  return worst;
}
