import type { ReactNode } from 'react';
import { biggestDrop, count, percent } from '../format';
import { Scroll } from '../ui/Lists';
import { Faces, useSvgId } from './BlockCity';

export interface FunnelStep { label: string; count: number }
const words = (steps: FunnelStep[]) => `Funnel: ${steps.map((s) => `${s.label} ${count(s.count)}`).join(', ')}`;

export interface FunnelSlabsProps {
  steps: FunnelStep[];
  /** What stands above each slab instead of the name, such as a Select to change the event. */
  control?: (index: number) => ReactNode;
}

/** The funnel of Explore, on a stage: slabs in the volume of everyone who started. */
export function FunnelSlabs({ steps, control }: FunnelSlabsProps) {
  const id = useSvgId();
  const n = steps.length;
  const [W, H, D, GAP] = [1240, 280, 34, 44];
  const up = D * 0.6;
  const bw = (W - D - (n - 1) * GAP) / n;
  const all = steps[0]?.count || 1;
  const worst = biggestDrop(steps.map((s) => s.count));
  const full = H - up - 6;
  const y = H - 2;
  const cell = { flex: `0 0 ${((bw + GAP) / W) * 100}%`, maxWidth: `${((bw + GAP) / W) * 100}%` };
  const box = (x: number, z: number) => `M${x} ${y - z}L${x + D} ${y - z - up}L${x + bw + D} ${y - z - up}L${x + bw + D} ${y - up}L${x + bw} ${y}L${x} ${y}Z`;
  return (
    <Scroll label="Funnel">
      <div className="mf-slabs" style={{ minWidth: n * 170 }}>
        <div className="mf-slab-row">
          {steps.map((s, i) => (
            <div key={i} style={cell}>
              {control ? control(i) : <div className="mf-slab-name text-strong">{s.label}</div>}
              <div className="mf-slab-share text-stage-title">{percent(s.count, all)}</div>
              <div className="mf-soft">{count(s.count)} people</div>
            </div>
          ))}
        </div>
        <svg role="img" aria-label={words(steps)} viewBox={`0 0 ${W} ${H}`}>
          <Faces id={id} />
          {steps.map((s, i) => {
            const x = i * (bw + GAP) + 1;
            const z = Math.max((s.count / all) * full, 5);
            return (
              <g key={i}>
                {i > 0 && <><path className="mf-floor" d={box(x, full)} /><path className="mf-floor-grid" d={`M${x} ${y - full}L${x + bw} ${y - full}L${x + bw + D} ${y - full - up}M${x + bw} ${y - full}L${x + bw} ${y}`} /></>}
                <clipPath id={`${id}-${i}`}><path d={box(x, z)} /></clipPath>
                <g clipPath={`url(#${id}-${i})`}>
                  <g className="mf-rise" style={{ ['--z' as string]: `${Math.round(z + up)}px`, ['--w' as string]: i * 2.5 }}>
                    <path fill={`url(#${id}-now-left)`} d={`M${x} ${y - z}H${x + bw}V${y}H${x}Z`} />
                    <path fill={`url(#${id}-now-right)`} d={`M${x + bw} ${y - z}l${D} ${-up}V${y - up}L${x + bw} ${y}Z`} />
                    <path fill="var(--block-now-top)" d={`M${x} ${y - z}l${D} ${-up}h${bw}L${x + bw} ${y - z}Z`} />
                    <path fill="none" stroke="var(--block-now-edge)" strokeWidth="1.2" d={`M${x} ${y - z}H${x + bw}l${D} ${-up}`} />
                  </g>
                </g>
              </g>
            );
          })}
        </svg>
        <div className="mf-slab-row">
          {steps.map((s, i) => {
            const end = i === n - 1;
            const lost = end ? 0 : s.count - steps[i + 1].count;
            return (
              <div key={i} style={cell}>
                <div className="text-strong">{end ? `${count(s.count)} finished` : `${count(lost)} stopped here`}</div>
                <div className="mf-soft">{end ? `${percent(s.count, all)} of everyone who started` : `${percent(lost, s.count)} of this step${i + 1 === worst ? ', the biggest drop' : ''}`}</div>
              </div>
            );
          })}
        </div>
      </div>
    </Scroll>
  );
}

const TALL = 184;

/** The funnel of a board, in a card. Best with up to five steps. */
export function FunnelColumns({ steps }: { steps: FunnelStep[] }) {
  const all = steps[0]?.count || 1;
  const values = steps.map((s) => s.count);
  const worst = biggestDrop(values);
  const share = worst > 0 ? percent(values[worst - 1] - values[worst], values[worst - 1]) : '';
  // the sentence stands in the empty part of its column, or under the chart when the bar leaves no room
  const inside = worst > 0 && TALL - (values[worst] / all) * TALL >= 122;
  const said = `Biggest drop: ${share} leave before `;
  return (
    <div className="mf-columns">
      <div className="mf-columns-row" role="group" aria-label={words(steps)}>
        {steps.map((s, i) => (
          <div key={i}>
            <div className="mf-columns-name">{s.label}</div>
            <div className="text-step-number">{percent(s.count, all)}</div>
            <div className="mf-label text-small">{count(s.count)}</div>
            <div className="mf-column" style={{ height: TALL }}>
              {inside && i === worst && <span className="mf-drop">{said}this step</span>}
              <div className="mf-grow-up" style={{ height: Math.max((s.count / all) * TALL, 3), ['--i' as string]: i * 4 }} />
            </div>
          </div>
        ))}
      </div>
      {worst > 0 && !inside && <p className="mf-columns-note text-small">{said}{steps[worst].label}</p>}
    </div>
  );
}
