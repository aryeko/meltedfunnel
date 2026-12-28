{
const still = matchMedia('(prefers-reduced-motion: reduce)');
const $ = (id) => document.getElementById(id);
const ease = (t) => 1 - (1 - t) ** 4;
const mix = (a, b, t) => a + (b - a) * t;

/* ---- colours: read from tokens.css, so that light and dark follow the design system ---- */
const probe = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
let css, tones;
const rgb = (name) => {
  probe.clearRect(0, 0, 1, 1);
  probe.fillStyle = css.getPropertyValue(name).trim();
  probe.fillRect(0, 0, 1, 1);
  return [...probe.getImageData(0, 0, 1, 1).data].slice(0, 3);
};
const readColours = () => {
  css = getComputedStyle(document.documentElement);
  tones = {};
  for (const t of ['new', 'now', 'past', 'dim'])
    tones[t] = ['top', 'left', 'left-end', 'right', 'right-end', 'edge'].flatMap((f) => rgb(`--block-${t}-${f}`));
};
const ink = (c, i) => `rgb(${c[i] | 0} ${c[i + 1] | 0} ${c[i + 2] | 0})`;

/* ---- drawing: one unit is the side of a floor tile ---- */
const iso = (x, y, z = 0) => [(x - y) * 0.866, (x + y) * 0.5 - z];
const box = ({ x, y, z, w, h }) => {
  const o = (1 - w) / 2;
  const [l, t, r, b, u] = [x + o, y + o, x + 1 - o, y + 1 - o, z + h];
  return [iso(l, t, u), iso(r, t, u), iso(r, b, u), iso(l, b, u), iso(l, b, z), iso(r, b, z), iso(r, t, z)];
};

/** Draws floors, shadows, blocks and labels on a canvas, scaled to fit an area of it. */
class Stage {
  constructor(canvas, area, floor = '--stage-floor', line = '--stage-line') {
    Object.assign(this, { canvas, area, floorColour: floor, lineColour: line, ctx: canvas.getContext('2d') });
    this.size();
  }
  size() {
    const { width, height } = this.canvas.getBoundingClientRect();
    const d = Math.min(devicePixelRatio || 1, 2);
    [this.W, this.H] = [width, height];
    this.canvas.width = Math.round(width * d);
    this.canvas.height = Math.round(height * d);
    this.d = d;
  }
  /** Scale and offset that put blocks and floor in the area. */
  fit(blocks, cells, room = [0, 0, 0, 0]) {
    const p = blocks.filter((b) => b.w > 0.05).flatMap(box).concat(cells.flatMap(([x, y]) => [iso(x, y), iso(x + 1, y), iso(x, y + 1), iso(x + 1, y + 1)]));
    const xs = p.map((q) => q[0]), ys = p.map((q) => q[1]);
    const [x0, x1, y0, y1] = [Math.min(...xs), Math.max(...xs), Math.min(...ys), Math.max(...ys)];
    const [ax, ay, aw, ah] = this.area(this.W, this.H);
    const [t, r, b, l] = room;
    const s = Math.min((aw - l - r) / (x1 - x0), (ah - t - b) / (y1 - y0));
    return { s, x: ax + l + (aw - l - r - (x1 - x0) * s) / 2 - x0 * s, y: ay + t + (ah - t - b - (y1 - y0) * s) / 2 - y0 * s };
  }
  draw(blocks, floors, view, labels = []) {
    const { ctx, d } = this;
    const at = ([x, y]) => [x * view.s + view.x, y * view.s + view.y];
    const line = (pts, close = true) => { pts.forEach((p, i) => ctx[i ? 'lineTo' : 'moveTo'](...at(p))); if (close) ctx.closePath(); };
    ctx.setTransform(d, 0, 0, d, 0, 0);
    ctx.clearRect(0, 0, this.W, this.H);
    ctx.lineJoin = 'round';
    ctx.lineWidth = 1;
    for (const { cells, a } of floors) {
      if (a <= 0) continue;
      ctx.globalAlpha = a;
      ctx.beginPath();
      for (const [x, y] of cells) line([iso(x, y), iso(x + 1, y), iso(x + 1, y + 1), iso(x, y + 1)]);
      ctx.fillStyle = css.getPropertyValue(this.floorColour);
      ctx.fill();
      ctx.strokeStyle = css.getPropertyValue(this.lineColour);
      ctx.stroke();
    }
    const seen = blocks.filter((b) => b.w > 0.03).sort((a, b) => (a.x + a.y) - (b.x + b.y) || a.z - b.z);
    if (this.floorColour === '--stage-floor') {
      ctx.globalAlpha = 0.5;
      ctx.beginPath();
      for (const b of seen) {
        if (b.z > 0.05 || b.h < 0.12) continue;
        const o = (1 - b.w) / 2, r = 0.2 + Math.min(b.h, 6) * 0.42;
        const [l, t, e, f] = [b.x + o, b.y + o, b.x + 1 - o, b.y + 1 - o];
        line([iso(l, f), iso(e, f), iso(e + r, f + 0.12), iso(e + r, t + 0.12), iso(e, t)]);
      }
      ctx.fillStyle = css.getPropertyValue('--stage-shadow');
      ctx.fill();
    }
    ctx.globalAlpha = 1;
    this.hits = [];
    for (const b of seen) {
      const [A, B, C, E, F, G, H] = box(b);
      const c = b.c;
      const face = (pts, i, j) => {
        const g = ctx.createLinearGradient(0, at(C)[1], 0, at(G)[1] + 0.01);
        g.addColorStop(0, ink(c, i));
        g.addColorStop(1, ink(c, j));
        ctx.beginPath(); line(pts);
        ctx.fillStyle = ctx.strokeStyle = g;
        ctx.fill();
      };
      face([E, C, G, F], 3, 6);
      face([C, B, H, G], 9, 12);
      ctx.beginPath(); line([A, B, C, E]);
      ctx.fillStyle = ink(c, 0);
      ctx.fill();
      ctx.beginPath(); line([E, C, B], false);
      ctx.strokeStyle = ink(c, 15);
      ctx.stroke();
      if (b.say) { const p = new Path2D(); [A, B, H, G, F, E].forEach((q, i) => p[i ? 'lineTo' : 'moveTo'](...at(q))); p.closePath(); this.hits.push([p, b, at(B)]); }
    }
    ctx.fillStyle = css.getPropertyValue('--on-stage');
    for (const { p, text, align = 'center', dx = 0, dy = 0, size = 13, weight = 400, a = 1 } of labels) {
      if (a <= 0.01) continue;
      const [x, y] = at(iso(...p));
      ctx.globalAlpha = a;
      ctx.textAlign = align;
      ctx.font = `${weight} ${size}px Onest, system-ui, sans-serif`;
      ctx.fillText(text, x + dx, y + dy);
    }
    ctx.globalAlpha = 1;
  }
  hit(x, y) {
    for (let i = this.hits.length - 1; i >= 0; i--) if (this.ctx.isPointInPath(this.hits[i][0], x * this.d, y * this.d)) return this.hits[i];
  }
}

/* ---- the data: the app's own demo project, October 5 to December 27, 2026 ---- */
const weeks = [
  [157, 81, 50, 32, 34, 34, 34, 20, 21, 18, 14, 23], [170, 89, 63, 52, 31, 47, 29, 31, 32, 23, 20], [158, 88, 57, 48, 45, 30, 35, 30, 31, 23],
  [179, 106, 75, 64, 54, 44, 31, 37, 29], [198, 120, 76, 67, 62, 53, 36, 46], [214, 121, 89, 69, 64, 43, 55], [191, 104, 67, 63, 44, 40],
  [230, 129, 103, 76, 66], [235, 136, 95, 87], [215, 142, 94], [242, 147], [248],
];
const days = ['Oct 5', 'Oct 12', 'Oct 19', 'Oct 26', 'Nov 2', 'Nov 9', 'Nov 16', 'Nov 23', 'Nov 30', 'Dec 7', 'Dec 14', 'Dec 21'];
const funnel = [['Viewed a page', 100, '15,015'], ['Signed up', 16, '2,437'], ['Created a project', 10, '1,436'], ['Ordered', 2, '269']];
// p: viewed a page, before the login (a) or after it (p); l: logged in; s: signed up; c: created a project; t: completed a task; o: ordered
const history = [['Dec 16', 'aaa'], ['Dec 19', 'aalsppc'], ['Dec 23', 'pp'], ['Dec 25', 'pptpppptt'], ['Dec 27', 'po']];
const kinds = { a: ['past', 0.5, 'Viewed a page, not logged in'], p: ['now', 0.5, 'Viewed a page'], l: ['now', 0.9, 'Logged in'], s: ['new', 2.4, 'Signed up'], c: ['now', 1.5, 'Created a project'], t: ['now', 1, 'Completed a task'], o: ['now', 2.4, 'Ordered the Team plan'] };

const N = 128;
const tile = 0.82;
const make = (x, y, z, h, tone, say, w = tile) => ({ x, y, z, w, h, c: tones[tone], say });
const city = (focus) => {
  const blocks = [];
  weeks.forEach((counts, row) => counts.forEach((v, col) => {
    const tone = focus !== undefined ? (row !== focus ? 'dim' : col ? 'now' : 'new') : !col ? 'new' : row + col === 11 ? 'now' : 'past';
    const h = focus !== undefined && row !== focus ? 0.14 : (v / 248) * (focus === undefined ? 4.7 : 7);
    const say = col ? [`${Math.round((v / counts[0]) * 100)}% still active`, `${v} of ${counts[0]} who signed up ${days[row]}, ${col} week${col > 1 ? 's' : ''} later`] : [`${v} people`, `signed up in the week of ${days[row]}`];
    blocks.push(make(col, row, 0, h, tone, say));
  }));
  return blocks;
};
const cityFloor = weeks.flatMap((c, y) => c.map((_, x) => [x, y]));
const small = () => stage.W < 860;
const scenes = [
  () => {
    const every = small() ? 2 : 1;
    const labels = weeks.map((_, x) => ({ p: [x + 0.5, 11.5 - x], text: x ? String(x) : 'new', dy: 0.5 * unit + 20 })).filter((_, x) => x % every === 0);
    labels.push({ p: [6, 6], text: 'weeks since signing up', dy: 0.5 * unit + 44 }, { p: [0.5, 0.5, weeks[0][0] / 248 * 4.7], text: 'Signed up Oct 5', dy: -0.4 * unit - 8 });
    return { blocks: city(), cells: cityFloor, labels, room: [28, 8, 52, 8] };
  },
  () => ({
    blocks: city(0), cells: cityFloor, room: [36, 32, 16, 8],
    labels: weeks[0].map((v, x) => ({ p: [x + 0.5, 0.5, (v / 248) * 7], text: String(v), align: 'left', dx: 0.12 * unit, dy: -0.55 * unit, size: small() ? 11 : 15, weight: 500 })).filter((_, x) => !small() || x < 4 || x % 2),
  }),
  () => {
    const blocks = [], cells = [], labels = [];
    funnel.forEach(([name, n, people], k) => {
      const [ox, oy] = [k * 3.3, -k * 3.3];
      for (let i = 0; i < 9; i++) cells.push([ox + (i % 3), oy + Math.floor(i / 3)]);
      for (let i = 0; i < n; i++) blocks.push(make(ox + 2 - (i % 3), oy + 2 - Math.floor((i % 9) / 3), Math.floor(i / 9) * 0.82, 0.74, k === 1 ? 'new' : 'now', [name, `${people} people, ${n}% of everyone`], 0.88));
      const top = Math.ceil(n / 9) * 0.82;
      labels.push({ p: [ox, oy, top], text: `${n}%`, dy: -14, size: small() ? 19 : 30, weight: 500 });
      const words = small() ? name.split(/ (?=\S+$)/) : [name, `${people} people`];
      words.forEach((text, i) => labels.push({ p: [ox + 3, oy + 3], text, dy: 24 + i * 19, size: small() ? 12 : 14, weight: i || small() ? 400 : 500 }));
    });
    return { blocks, cells, labels, room: [56, 28, 52, 28] };
  },
  () => {
    const blocks = [], cells = [], labels = [];
    history.forEach(([day, did], row) => {
      const y = row * 1.7;
      labels.push({ p: [9, y + 0.5], text: day, align: 'left', dx: 0.3 * unit, dy: 0.25 * unit, size: small() ? 12 : 14 });
      for (let x = 0; x < 9; x++) cells.push([x, y]);
      [...did].forEach((k, x) => {
        blocks.push(make(x, y, 0, kinds[k][1], kinds[k][0], [kinds[k][2], day]));
        if (k === 's' || k === 'o') labels.push({ p: [x + 0.5, y + 0.5, kinds[k][1]], text: k === 's' ? 'Signed up' : 'Ordered', dy: -0.45 * unit - 8, size: small() ? 12 : 15, weight: 500 });
      });
    });
    return { blocks, cells, labels, room: [40, small() ? 46 : 60, 16, 4] };
  },
];

/* ---- the story ---- */
readColours();
const canvas = $('scene');
const pad = () => parseFloat(getComputedStyle(document.querySelector('.panel')).marginLeft);
const stage = new Stage(canvas, (W, H) => {
  if (W < 860) return [12, 12, W - 24, H - 20];
  const left = pad() + Math.min(innerWidth * 0.36, 500) + 32;
  return [left, 84, W - left - Math.max(24, pad() * 0.6), H - 116];
});
let unit = 40, scene = -1, now, before, t0 = 0, looking = false, over;
const cur = Array.from({ length: N }, () => ({ x: 6, y: 6, z: 0, w: 0, h: 0, c: tones.now }));
let view = { s: 40, x: 0, y: 0 };
const LONG = 850, SPREAD = 550;

/** Turns to a scene. Blocks travel from wherever they are, so it can change its mind midway. */
function turn(to, { first = false, jump = false } = {}) {
  scene = to;
  before = now;
  // labels need the scale, and the scale needs the blocks: build twice
  let next = scenes[to]();
  unit = stage.fit(next.blocks, next.cells, next.room).s;
  next = scenes[to]();
  next.view = stage.fit(next.blocks, next.cells, next.room);
  now = next;
  over = undefined;
  $('tip').classList.remove('on');
  cur.forEach((b, i) => {
    const target = next.blocks[i];
    if (first && target) Object.assign(b, target, { h: 0, w: target.w });
    b.from = { ...b };
    b.to = target ?? { ...b, w: 0, h: 0 };
    b.say = target?.say;
    b.wait = first ? ((b.to.x + b.to.y) / 11) * 900 : target ? ((b.to.x + b.to.z) / 14) * SPREAD : 0;
  });
  next.from = first ? next.view : { ...view };
  next.first = first;
  t0 = performance.now() - (jump || still.matches ? 1e5 : 0);
  look();
}
const look = () => { if (!looking) { looking = true; requestAnimationFrame(frame); } };
function frame() {
  looking = false;
  const t = performance.now() - t0;
  let busy = t < LONG + (now.first ? 900 : SPREAD) + 60;
  for (const b of cur) {
    const u = Math.min(Math.max((t - b.wait) / LONG, 0), 1), k = ease(u), { from, to } = b;
    for (const f of ['x', 'y', 'w', 'h']) b[f] = mix(from[f], to[f], k);
    const far = now.first ? 0 : Math.min(Math.hypot(from.x - to.x, from.y - to.y), 6);
    b.z = mix(from.z, to.z, k) + Math.sin(Math.PI * k) * far * 0.35; // a small hop on the way
    b.c = k >= 1 ? to.c : k <= 0 ? from.c : from.c.map((v, i) => mix(v, to.c[i], k));
    const up = over === b ? 1 : 0;
    b.lift = still.matches ? up : mix(b.lift ?? 0, up, 0.3);
    if (Math.abs(b.lift - up) > 0.01) busy = true; else b.lift = up;
    b.z += b.lift * 0.22;
  }
  const k = ease(Math.min(t / (LONG + 200), 1));
  view = { s: mix(now.from.s, now.view.s, k), x: mix(now.from.x, now.view.x, k), y: mix(now.from.y, now.view.y, k) };
  const shown = Math.min(Math.max((t - (now.first ? 1100 : 700)) / 400, 0), 1);
  const floors = before && before.cells !== now.cells ? [{ cells: before.cells, a: 1 - k }, { cells: now.cells, a: k }] : [{ cells: now.cells, a: 1 }];
  stage.draw(cur, floors, view, now.labels.map((l) => ({ ...l, a: shown })));
  if (busy) look();
}
const panels = [...document.querySelectorAll('.panel')];
const nearest = () => {
  // the panel that crosses this line has the stage; on phones the words pass below the blocks
  const line = innerWidth < 860 ? innerHeight * 0.8 : innerHeight * 0.5;
  let best = 0;
  panels.forEach((p, i) => { if (p.getBoundingClientRect().top <= line) best = i; });
  return Number(panels[best].dataset.scene);
};
turn(nearest(), { first: true });
addEventListener('scroll', () => { const s = nearest(); if (s !== scene) turn(s); }, { passive: true });

const point = (e) => {
  const r = canvas.getBoundingClientRect();
  const found = performance.now() - t0 > LONG + SPREAD ? stage.hit(e.clientX - r.left, e.clientY - r.top) : undefined;
  if (found?.[1] === over) return;
  over = found?.[1];
  const tip = $('tip');
  tip.classList.toggle('on', !!over);
  if (over) {
    const b = document.createElement('b');
    b.textContent = over.say[0];
    tip.replaceChildren(b, document.createElement('br'), over.say[1]);
    const [x, y] = found[2];
    tip.style.transform = `translate(${Math.max(8, Math.min(x + 10, stage.W - tip.offsetWidth - 8))}px, ${Math.max(8, y - tip.offsetHeight - 14)}px)`;
  }
  look();
};
canvas.addEventListener('pointermove', point);
canvas.addEventListener('pointerdown', point);
canvas.addEventListener('pointerleave', () => { over = undefined; $('tip').classList.remove('on'); look(); });

/* ---- the race: every block is a million events ---- */
const field = Array.from({ length: 100 }, (_, i) => [i % 10, Math.floor(i / 10)]);
const lanes = [
  { stage: new Stage($('race0'), (W, H) => [0, 0, W, H]), out: $('t0'), time: 7.4, digits: 1, read: field.map((_, i) => i), tone: 'now' },
  { stage: new Stage($('race1'), (W, H) => [0, 0, W, H]), out: $('t1'), time: 0.38, digits: 2, read: [33, 34, 35, 43, 44, 45, 53, 54, 55], tone: 'new' },
];
const drawLane = (l, sec) => {
  const done = Math.min(sec / l.time, 1);
  const blocks = field.map(([x, y], i) => {
    const turnOf = l.read.indexOf(i);
    const k = turnOf < 0 ? 0 : ease(Math.min(Math.max((sec - (turnOf / l.read.length) * l.time) / 0.25, 0), 1));
    return make(x, y, 0, 0.12 + k * 1.1, k > 0.05 ? l.tone : 'dim');
  });
  const full = field.map(([x, y]) => make(x, y, 0, 1.22, 'dim'));
  l.stage.draw(blocks, [{ cells: field, a: 1 }], l.stage.fit(full, field, [4, 4, 14, 4]));
  l.out.textContent = (done * l.time).toFixed(l.digits);
  return sec < l.time + 0.4;
};
let start = 0, racing = 0;
const race = () => {
  cancelAnimationFrame(racing);
  start = performance.now();
  const step = () => {
    const sec = (performance.now() - start) / 1000;
    let on = false;
    for (const l of lanes) on = drawLane(l, sec) || on;
    racing = on ? requestAnimationFrame(step) : 0;
  };
  step();
};
const finish = () => lanes.forEach((l) => drawLane(l, 99));
finish();
$('again').addEventListener('click', race);
const seeRace = new IntersectionObserver(([e]) => { if (e.isIntersecting) { seeRace.disconnect(); if (!still.matches) race(); } }, { threshold: 0.6 });
seeRace.observe($('race1'));

/* ---- the steps ---- */
const steps = [
  ['One Postgres table', 2, 'Every event is its own insert, and every insert waits for the disk. Each query reads the whole table.', 'step-0'],
  ['Two indexes', 5, 'Weekly users drops from 1.2 s to 0.18 s. But 16 clients still use up the CPU, and events wait in line.', 'step-1'],
  ['Many events per commit', 5, 'Without queries, twice as many events get in: 51,200 a second. With queries, nothing changes.', 'step-2'],
  ['Running totals', 100, 'Totals are kept as events arrive, each week gets its own partition, and only four queries run at once.', 'step-3'],
  ['ClickHouse for questions', 100, 'Postgres takes events, ClickHouse answers. Storing an event now takes 5 ms at p99, down from 173.', 'step-4'],
  ['Funnels, retention, people', 100, 'The hard questions stay quick. Over 100 million events, a funnel takes 0.24 s and retention 0.57 s.', 'step-5'],
];
$('list').innerHTML = steps.map(([name, share, text, dir], i) => `<li><canvas role="img" aria-label="${share} of 100 blocks are yellow"></canvas><div class="share">${share}% <small>stored</small></div><h3>${i}. ${name}</h3><p>${text}</p><a href="https://github.com/aryeko/meltedfunnel/tree/main/docs/${dir}">Read step ${i}</a></li>`).join('');
const plots = [...document.querySelectorAll('.steps canvas')].map((c) => new Stage(c, (W, H) => [0, 0, W, H], '--raised', '--line'));
const drawSteps = () => plots.forEach((p, i) => {
  // the last events are in front, where few blocks are easy to see
  const blocks = field.slice().sort((a, b) => (b[0] + b[1]) - (a[0] + a[1])).slice(0, steps[i][1]).map(([x, y]) => make(x, y, 0, 0.9, 'new'));
  p.draw(blocks, [{ cells: field, a: 1 }], p.fit(field.map(([x, y]) => make(x, y, 0, 0.9, 'new')), field, [2, 2, 2, 2]));
});
drawSteps();

/* ---- small blocks as marks ---- */
const cube = (tone, size = 22) => `<svg width="${size}" height="${size * 1.08}" viewBox="0 0 24 26" aria-hidden="true">${tone === 'wire'
  ? '<path d="M12 4l8.6 5v11L12 24.9 3.4 20V9zM3.4 9l8.6 4.9L20.6 9M12 13.9v11" fill="none" stroke="var(--ink-3)" stroke-width="1.3" stroke-linejoin="round"/>'
  : `<path d="M12 4l8.6 5-8.6 4.9L3.4 9z" fill="var(--block-${tone}-top)"/><path d="M3.4 9l8.6 4.9v11L3.4 20z" fill="var(--block-${tone}-left)"/><path d="M20.6 9L12 13.9v11l8.6-4.9z" fill="var(--block-${tone}-right)"/>`}</svg>`;
document.querySelectorAll('[data-mark] li').forEach((li) => li.insertAdjacentHTML('afterbegin', cube(li.parentElement.dataset.mark)));
document.querySelectorAll('.path li').forEach((li) => li.insertAdjacentHTML('afterbegin', cube('new', 28)));

/* ---- copy ---- */
document.querySelectorAll('.copy').forEach((b) => b.addEventListener('click', async () => {
  const text = (b.closest('.cmd') ?? b.closest('.code')).querySelector('code').textContent;
  let said = 'Copied';
  try { await navigator.clipboard.writeText(text); } catch { said = 'Select it'; }
  b.textContent = $('said').textContent = said;
  setTimeout(() => { b.textContent = 'Copy'; $('said').textContent = ''; }, 2000);
}));

/* ---- size and theme ---- */
const dark = matchMedia('(prefers-color-scheme: dark)');
const isDark = () => (document.documentElement.dataset.theme ? document.documentElement.dataset.theme === 'dark' : dark.matches);
const redraw = () => {
  readColours();
  document.querySelector('#shot img').src = `img/app-${isDark() ? 'dark' : 'light'}.webp`;
  stage.size();
  turn(scene, { jump: true });
  before = undefined;
  lanes.forEach((l) => l.stage.size());
  if (!racing) finish();
  plots.forEach((p) => p.size());
  drawSteps();
};
if (isDark()) document.querySelector('#shot img').src = 'img/app-dark.webp';
let wide = innerWidth, high = innerHeight;
addEventListener('resize', () => {
  if (innerWidth === wide && Math.abs(innerHeight - high) < 120) return; // a phone's address bar coming and going
  [wide, high] = [innerWidth, innerHeight];
  redraw();
});
dark.addEventListener('change', redraw);
const theme = new MutationObserver(redraw);
theme.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
document.fonts.ready.then(look);
}
