import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { KeyboardEvent, MouseEvent } from 'react';
import { count, percent } from '../format';
import type { BlockTone } from '../ui/Stage';

/** People who joined in one week: counts[0] joined, counts[k] were active k weeks later. */
export interface Cohort { label: string; counts: number[] }
export interface Block { row: number; col: number }
/** What people did to be counted in a week, for retention that starts from another event than a signup. */
export interface CohortWords { did: string; doing: string }
export const SIGNED_UP: CohortWords = { did: 'Signed up', doing: 'signing up' };
export const STARTED: CohortWords = { did: 'Started', doing: 'starting' };

type Point = [number, number];
type Project = (x: number, y: number, z?: number) => Point;
const U = 46; // px along one side of a floor tile
const GAP = 0.1; // of a tile, on each side of a block
const TALLEST = 560; // px on screen, as in blocks.css
const project: Project = (x, y, z = 0) => [(x - y) * U * 0.866, (x + y) * U * 0.5 - z];
const path = (p: Point[]) => 'M' + p.map(([x, y]) => `${x.toFixed(1)} ${y.toFixed(1)}`).join('L');

function Floor({ n }: { n: number }) {
  const edge: Point[] = [project(-0.35, -0.35), project(n + 0.35, -0.35)];
  for (let k = 0; k < n; k++) edge.push(project(n - k + 0.35, k + 1.35), project(n - k - 0.65, k + 1.35));
  edge.push(project(-0.35, n + 0.35));
  let grid = '';
  for (let k = 0; k <= n; k++) {
    const q = Math.min(n, n - k + 1);
    grid += path([project(k, 0), project(k, q)]) + path([project(0, k), project(q, k)]);
  }
  return <><path d={path(edge) + 'Z'} className="mf-floor" /><path d={grid} className="mf-floor-grid" /></>;
}

/** The outline of one block and its visible faces. */
function shape(x: number, y: number, z: number) {
  const d = 1 - 2 * GAP;
  const [l, t] = [x + GAP, y + GAP];
  const [a, b, c, e] = [project(l, t, z), project(l + d, t, z), project(l + d, t + d, z), project(l, t + d, z)];
  const [A, B, C] = [project(l, t + d), project(l + d, t + d), project(l + d, t)];
  return {
    outline: path([a, b, C, B, A, e]) + 'Z',
    top: path([a, b, c, e]) + 'Z',
    left: path([e, c, B, A]) + 'Z',
    right: path([c, b, C, B]) + 'Z',
    edge: path([e, c, b]),
    wire: path([e, A, B, C, b, a]) + 'Z' + path([e, c, b]) + path([c, B]),
  };
}

export function Faces({ id }: { id: string }) {
  return (
    <defs>
      {(['new', 'now', 'past', 'dim'] as const).map((t) => ['left', 'right'].map((s) => (
        <linearGradient key={t + s} id={`${id}-${t}-${s}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor={`var(--block-${t}-${s})`} />
          <stop offset="1" stopColor={`var(--block-${t}-${s}-end)`} />
        </linearGradient>
      )))}
      <filter id={`${id}-blur`} x="-10%" y="-10%" width="120%" height="130%"><feGaussianBlur stdDeviation="5" /></filter>
    </defs>
  );
}

/** IDs from useId hold characters that url(#...) does not take. */
export const useSvgId = () => 'mf' + useId().replace(/[^a-zA-Z0-9]/g, '');

function Cube({ id, x, y, z, tone, on }: { id: string; x: number; y: number; z: number; tone: BlockTone; on?: boolean }) {
  const s = shape(x, y, z);
  const clip = `${id}-${x}-${y}`;
  // the still outline takes the pointer: if the lifted faces did, a block would flicker at its lower edge
  return (
    <g className={`mf-block${on ? ' is-on' : ''}`} data-row={y} data-col={x}>
      <path d={s.outline} fill="transparent" />
      <clipPath id={clip}><path d={s.outline} /></clipPath>
      <g className="mf-lift">
        <g clipPath={`url(#${clip})`}>
          <g className="mf-rise" style={{ ['--z' as string]: `${Math.round(z + U)}px`, ['--w' as string]: x + y }}>
            <path d={s.left} fill={`url(#${id}-${tone}-left)`} />
            <path d={s.right} fill={`url(#${id}-${tone}-right)`} />
            <path d={s.top} fill={`var(--block-${tone}-top)`} />
            <path d={s.edge} fill="none" stroke={`var(--block-${tone}-edge)`} strokeWidth="1.2" strokeLinejoin="round" />
          </g>
        </g>
        {on && <path className="mf-block-ring" d={s.outline} />}
      </g>
    </g>
  );
}

export interface BlockCityProps {
  /** Oldest week first. Each week has one count fewer than the one before it. */
  weeks: Cohort[];
  selected?: Block;
  /** Pointing, tapping and the arrow keys all call this. Show the block in a Readout. */
  onSelect?: (b: Block) => void;
  /** Index of one week to pick out; all others turn into the dim tone. */
  focus?: number;
  /** From usePlayWeeks: plays the weeks again, slower. */
  run?: number;
  words?: CohortWords;
  label?: string;
}

/** Retention as a city. Along the right edge of the floor time passes; along the left one, signup weeks follow each other. */
export function BlockCity({ weeks, selected, onSelect, focus, run = 0, words = SIGNED_UP, label = `People active by week and weeks since ${words.doing}` }: BlockCityProps) {
  const id = useSvgId();
  const n = weeks.length;
  const svg = useRef<SVGSVGElement>(null);
  const [width, setWidth] = useState(920);
  useLayoutEffect(() => {
    if (!svg.current) return;
    const watch = new ResizeObserver(([e]) => { if (e.contentRect.width) setWidth(Math.round(e.contentRect.width)); });
    watch.observe(svg.current);
    return () => watch.disconnect();
  }, [n > 0]);
  const peak = 210 * Math.max(1, n / 12); // more weeks make a wider drawing, so its blocks grow with it
  const max = useMemo(() => Math.max(1, ...weeks.flatMap((w) => w.counts)), [weeks]);
  const height = (v: number) => Math.max(2, (v / max) * peak);
  if (!n) return null;

  const blocks: Block[] = [];
  for (let s = 0; s < n; s++) for (let col = 0; col <= s; col++) if (weeks[s - col].counts[col] !== undefined) blocks.push({ row: s - col, col });
  const say = (l: string) => (width < 600 ? l : `${words.did} ${l}`);
  const [first, last] = [say(weeks[0].label), say(weeks[n - 1].label)];
  // the first week can be lower than the ones in front of it, which must not cover its label
  const [fx] = project(0.5, 0.5);
  const fy = Math.min(...weeks.slice(0, 4).map((w, y) => project(0.5, y + 0.5, height(w.counts[0]))[1]));
  const highest = Math.min(...weeks.map((w, y) => project(GAP, y + GAP, height(w.counts[0]))[1]));
  const frame = (fs: number) => {
    const left = project(0, n)[0] - 22 - last.length * fs * 0.48;
    const top = Math.min(highest, fy - fs * 1.75 - U * 0.4) - 8;
    return [left, top, project(n, 0)[0] + 28 - left, n * U * 0.5 + fs * 3.6 + 22 - top];
  };
  // text stays about 11.6 px on screen, whatever the width of the chart and the number of weeks
  let fs = 14;
  let scale = 1;
  for (let i = 0; i < 6; i++) {
    const [, , w, h] = frame(fs);
    scale = Math.min(width / w, TALLEST / h, 1.3);
    fs = 11.6 / scale;
  }
  const box = frame(fs);
  // few weeks: air at the sides instead of giant blocks
  const air = Math.max(0, width / 1.3 - box[2]);
  box[0] -= air / 2;
  box[2] += air;
  const every = Math.ceil(20 / (U * 1.732 * scale));

  const tone = ({ row, col }: Block): BlockTone => {
    if (focus !== undefined) return row !== focus ? 'dim' : col ? 'now' : 'new';
    return !col ? 'new' : row + col === n - 1 ? 'now' : 'past';
  };
  const point = (e: MouseEvent) => {
    const b = (e.target as Element).closest<SVGGElement>('.mf-block');
    if (!b) return;
    const [row, col] = [Number(b.dataset.row), Number(b.dataset.col)];
    if (row !== selected?.row || col !== selected?.col) onSelect?.({ row, col });
  };
  const key = (e: KeyboardEvent) => {
    const by: Record<string, [number, number]> = { ArrowRight: [0, 1], ArrowLeft: [0, -1], ArrowDown: [1, 0], ArrowUp: [-1, 0] };
    if (!by[e.key]) return;
    e.preventDefault();
    const from = selected ?? { row: 0, col: 0 };
    const to = { row: from.row + by[e.key][0], col: from.col + by[e.key][1] };
    if (weeks[to.row]?.counts[to.col] !== undefined) onSelect?.(to);
  };
  const [lx, ly] = project(0.5, n - 0.5, height(weeks[n - 1].counts[0]));
  const [ax, ay] = project(n / 2, n / 2);

  return (
    <svg ref={svg} className={`mf-city${run ? ' is-playing' : ''}`} viewBox={box.map((v) => v.toFixed(0)).join(' ')} onMouseOver={point} onClick={point}
      {...(onSelect ? { role: 'application', tabIndex: 0, onKeyDown: key, 'aria-roledescription': 'chart', 'aria-label': `${label}. Arrow keys move between blocks.` } : { role: 'img', 'aria-label': label })}>
      <Faces id={id} />
      <Floor n={n} />
      <g key={run}>
        <g className="mf-shadows" filter={`url(#${id}-blur)`}>
          {blocks.map(({ row, col }) => {
            const r = 0.35 + (height(weeks[row].counts[col]) / U) * 0.42;
            return <path key={`${row}-${col}`} style={{ ['--w' as string]: row + col }}
              d={path([project(col + GAP, row + 1 - GAP), project(col + 1 - GAP, row + 1 - GAP), project(col + 1 - GAP + r, row + 1 - GAP + 0.12), project(col + 1 - GAP + r, row + GAP + 0.12), project(col + 1 - GAP, row + GAP)]) + 'Z'} />;
          })}
        </g>
        {blocks.map((b) => <Cube key={`${b.row}-${b.col}`} id={id} x={b.col} y={b.row} z={height(weeks[b.row].counts[b.col])} tone={tone(b)} on={b.row === selected?.row && b.col === selected?.col} />)}
      </g>
      <g className="mf-city-text" fontSize={fs} aria-hidden="true">
        {weeks.map((_, x) => {
          if (x % every) return null;
          const [px, py] = project(x + 0.5, n - 0.5 - x);
          return <text key={x} x={px} y={py + U * 0.5 + fs * 1.35} textAnchor="middle">{x || 'new'}</text>;
        })}
        <text x={ax} y={ay + U * 0.5 + fs * 2.9} textAnchor="middle">weeks since {words.doing}</text>
        <text x={lx - U * 0.8} y={ly + fs * 0.4} textAnchor="end">{last}</text>
        {n > 1 && <text x={fx} y={fy - fs * 0.75 - U * 0.4} textAnchor="middle">{first}</text>}
      </g>
    </svg>
  );
}

/** The words for a Readout about one block. */
export function describeBlock(weeks: Cohort[], { row, col }: Block, words = SIGNED_UP) {
  const { label, counts } = weeks[row];
  const [v, all] = [counts[col], counts[0]];
  return {
    value: percent(v, all),
    title: `${words.did} ${label}`,
    detail: col ? `${count(v)} of ${count(all)} active ${col} week${col > 1 ? 's' : ''} later` : `${count(v)} ${v === 1 ? 'person' : 'people'} joined`,
  };
}

const outline = [343, 330, 396, 412, 460, 505, 548, 583, 601, 650, 775, 698]; // a made-up project, only for its shape
const fade = [1, 0.47, 0.36, 0.3, 0.27, 0.25, 0.24, 0.235, 0.23, 0.225, 0.22, 0.215];

/** The first run: a city of outlines. The yellow one waits for the first person. */
export function EmptyCity({ arrived }: { arrived?: boolean }) {
  const id = useSvgId();
  const n = 12;
  const z = (row: number, col: number) => outline[row] * fade[col] * 0.27;
  const wires = [];
  for (let s = 0; s < n; s++) for (let col = 0; col <= s; col++) if (s !== n - 1 || col) wires.push(<path key={`${s}-${col}`} className="mf-wire" d={shape(col, s - col, z(s - col, col)).wire} />);
  const x0 = project(0, n)[0] - 22;
  return (
    <svg className="mf-city" viewBox={`${x0.toFixed(0)} -137 ${(project(n, 0)[0] + 28 - x0).toFixed(0)} ${n * U * 0.5 + 137 + 22}`} aria-hidden="true">
      <Faces id={id} />
      <Floor n={n} />
      {wires}
      {arrived ? <Cube id={id} x={0} y={n - 1} z={z(n - 1, 0)} tone="new" /> : <path className="mf-wire mf-wire--next mf-pulse" d={shape(0, n - 1, z(n - 1, 0)).wire} />}
    </svg>
  );
}

const still = () => matchMedia('(prefers-reduced-motion: reduce)').matches;

/**
 * "Play the weeks". While it plays, week is the one that rises now, so the big number can follow it; otherwise it is the last one.
 * Pass run to BlockCity. The play button hides itself when the system asks for less motion.
 */
export function usePlayWeeks(n: number) {
  const [week, setWeek] = useState(n - 1);
  const [run, setRun] = useState(0);
  const timer = useRef(0);
  const stop = () => clearInterval(timer.current);
  useEffect(() => { stop(); setWeek(n - 1); return stop; }, [n]);
  const play = () => {
    stop();
    if (still() || n < 2) return;
    let w = 0;
    setWeek(0);
    setRun((r) => r + 1);
    timer.current = window.setInterval(() => { setWeek(++w); if (w >= n - 1) stop(); }, 280);
  };
  return { week: Math.min(week, n - 1), run, play };
}

/** Everyone from these weeks who was active in one calendar week. */
export const activeIn = (weeks: Cohort[], week: number) => weeks.slice(0, week + 1).reduce((sum, w, row) => sum + (w.counts[week - row] ?? 0), 0);
