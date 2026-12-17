// @itervox/pixel-crew — the pixel people: a pure sprite generator. A person
// is an 18×22 grid of colours drawn from a few rectangles, with a 1 px
// outline added around whatever is drawn; a state bubble sits to the right
// (x 17..29). The profile name picks the person (same profile, same face),
// the backend tints the visor, and the state picks the pose and the bubble.
// No image files. Grids are built once per frame and cached as bitmaps by
// the atlas (atlas.ts); nothing here touches the DOM.

export const SPRITE_W = 30;
export const PERSON_W = 18;
export const SPRITE_H = 24;
/**
 * Every animation repeats within this many frames (arms 2, visor scan 8,
 * a helper's scanlines 2), so frame f looks exactly like f % FRAME_PERIOD.
 */
export const FRAME_PERIOD = 24;

export type CrewState =
  | 'running'
  | 'thinking'
  | 'searching'
  | 'editing'
  | 'command'
  | 'delegating'
  | 'input'
  | 'approval'
  | 'reviewing'
  | 'planning'
  | 'plan'
  | 'queued'
  | 'retrying'
  | 'paused'
  | 'failed'
  | 'done'
  | 'idle';

export type Pose = 'type' | 'raise' | 'still' | 'slump' | 'hop';
export type Visor = 'scan' | 'on' | 'dim' | 'off' | 'alarm';
export type IconKey =
  | 'q'
  | 'bang'
  | 'z'
  | 'dots'
  | 'term'
  | 'check'
  | 'lock'
  | 'clock'
  | 'mag'
  | 'pen'
  | 'file'
  | 'code'
  | 'pair'
  | 'gear'
  | 'eye'
  | 'hand'
  | 'bulb'
  | 'mail';

export interface StateLook {
  label: string;
  bubble: IconKey | null;
  pose: Pose;
  visor: Visor;
}

/**
 * Every state's look. `running` is work whose activity is not known yet;
 * `searching`, `editing`, `command` and `delegating` are what the agent's
 * latest tool call says it is doing, and `thinking` is the time between
 * tool calls.
 */
export const CREW_STATES: Record<CrewState, StateLook> = {
  running: { label: 'Working', bubble: 'gear', pose: 'type', visor: 'scan' },
  thinking: { label: 'Thinking', bubble: 'dots', pose: 'type', visor: 'scan' },
  searching: { label: 'Reading', bubble: 'mag', pose: 'type', visor: 'scan' },
  editing: { label: 'Editing', bubble: 'code', pose: 'type', visor: 'scan' },
  command: { label: 'Running a command', bubble: 'term', pose: 'type', visor: 'scan' },
  delegating: { label: 'Delegating', bubble: 'pair', pose: 'still', visor: 'scan' },
  input: { label: 'Needs you', bubble: 'q', pose: 'raise', visor: 'on' },
  approval: { label: 'Approval held', bubble: 'lock', pose: 'raise', visor: 'on' },
  reviewing: { label: 'Reviewing', bubble: 'eye', pose: 'type', visor: 'scan' },
  planning: { label: 'Planning', bubble: 'pen', pose: 'still', visor: 'scan' },
  plan: { label: 'Needs a plan', bubble: 'file', pose: 'still', visor: 'dim' },
  queued: { label: 'Waiting', bubble: 'dots', pose: 'still', visor: 'dim' },
  retrying: { label: 'Retrying', bubble: 'clock', pose: 'still', visor: 'dim' },
  paused: { label: 'Paused', bubble: 'z', pose: 'still', visor: 'off' },
  failed: { label: 'Failed', bubble: 'bang', pose: 'slump', visor: 'alarm' },
  done: { label: 'Done', bubble: 'check', pose: 'hop', visor: 'on' },
  idle: { label: 'Idle', bubble: null, pose: 'still', visor: 'dim' },
};

const OUT = '#0d1220';
const SKIN: readonly [string, string][] = [
  ['#f6d3b3', '#e0b08c'],
  ['#eec39a', '#cf9c6f'],
  ['#d9a066', '#b57c48'],
  ['#b9784a', '#935a33'],
  ['#8d5a3b', '#6c4029'],
  ['#5e3a26', '#452818'],
];
const HAIR = [
  '#2a2019',
  '#4a3020',
  '#7a4a2a',
  '#c58b3f',
  '#e6c87a',
  '#a9b2c3',
  '#c2453f',
  '#25335a',
];
const SHIRT = [
  '#3b6cf0',
  '#22a06b',
  '#e0603c',
  '#d4a017',
  '#14b8a6',
  '#ef4b8b',
  '#64748b',
  '#0ea5e9',
  '#8a63d2',
  '#475569',
];
const STYLES = ['short', 'bob', 'bun', 'curly', 'buzz', 'long', 'spiky', 'cap'] as const;

/** Visor colour per backend; an unknown backend gets the accent blue. */
export const VISOR: Record<string, string> = {
  claude: '#ff9e6b',
  codex: '#5ee0a0',
  opencode: '#c9b3ff',
  cursor: '#7cc8ff',
  omp: '#ffd56b',
};
export const VISOR_DEFAULT = '#9db7ff';

/**
 * The night office's own colours, for hosts that frame a sprite or the
 * Floor (a portrait's backdrop, the Floor's surround): part of the art, so
 * they do not follow a light theme.
 */
export const NIGHT = {
  /** Behind the Floor. */
  floor: '#05060f',
  /** The top of a portrait backdrop. */
  backdropTop: '#0b1024',
} as const;

/** The visor colour for a backend. */
export function visorFor(backend: string): string {
  return VISOR[backend] ?? VISOR_DEFAULT;
}

/** States in which an agent is at work (its desk lights up). */
export const WORKING_STATES: readonly CrewState[] = [
  'running',
  'thinking',
  'searching',
  'editing',
  'command',
  'delegating',
  'reviewing',
];

const ICON: Record<IconKey, readonly string[]> = {
  q: ['.###.', '#...#', '..##.', '.....', '..#..'],
  bang: ['..#..', '..#..', '..#..', '.....', '..#..'],
  z: ['####.', '..#..', '.#...', '####.', '.....'],
  dots: ['.....', '.....', '#.#.#', '.....', '.....'],
  term: ['#....', '.#...', '#....', '...##', '.....'],
  check: ['.....', '....#', '...#.', '#.#..', '.#...'],
  lock: ['.###.', '#...#', '#####', '##.##', '#####'],
  clock: ['.###.', '#.#.#', '#.###', '#...#', '.###.'],
  mag: ['.##..', '#..#.', '#..#.', '.##..', '....#'],
  pen: ['...##', '..###', '.###.', '###..', '#....'],
  file: ['###..', '#.##.', '#..#.', '#..#.', '####.'],
  code: ['.....', '.#.#.', '#...#', '.#.#.', '.....'],
  // Two people: the only 7-wide icon, centred in the bubble.
  pair: ['.#...#.', '###.###', '###.###', '.#...#.', '.#...#.'],
  gear: ['.#.#.', '#####', '##.##', '#####', '.#.#.'],
  eye: ['.....', '.###.', '#.#.#', '.###.', '.....'],
  // Cue bubbles (never a state's): a raised hand, a light bulb, an envelope.
  hand: ['#.#.#', '#.#.#', '#####', '#####', '.###.'],
  bulb: ['.###.', '#####', '#####', '.###.', '..#..'],
  mail: ['#####', '##.##', '#.#.#', '#...#', '#####'],
};
const ICON_COLOUR: Record<IconKey, string> = {
  q: '#d97706',
  bang: '#dc2626',
  z: '#64748b',
  dots: '#475569',
  term: '#1f2937',
  check: '#16a34a',
  lock: '#d97706',
  clock: '#0284c7',
  mag: '#2563eb',
  pen: '#2563eb',
  file: '#b45309',
  code: '#7c3aed',
  pair: '#0d9488',
  gear: '#475569',
  eye: '#2563eb',
  hand: '#d97706',
  bulb: '#ca8a04',
  mail: '#2563eb',
};

export interface CrewIdentity {
  profile: string;
  backend: string;
  skin: readonly [string, string];
  hair: string;
  style: (typeof STYLES)[number];
  shirt: string;
  beard: boolean;
}

/**
 * A key for how a person looks: two identities with the same key draw the
 * same pixels, so the atlas shares their bitmaps.
 */
export function identityKey(id: CrewIdentity): string {
  return `${id.skin[0]}|${id.hair}|${id.style}|${id.shirt}|${id.beard ? 'b' : '-'}|${id.backend}`;
}

/** FNV-1a, so a profile name always gives the same person. */
export function hashName(s: string): number {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return h >>> 0;
}

/** Profiles that say nothing about who works the issue. */
const UNNAMED = new Set(['', 'default']);

/**
 * The person for a profile. A named profile is always the same person; an
 * unnamed one ("default", or none) would make every issue the same face,
 * so there the issue (`seed`) picks the person instead.
 */
export function crewIdentity(profile: string, backend: string, seed = ''): CrewIdentity {
  const key =
    UNNAMED.has(profile.trim().toLowerCase()) && seed ? `issue:${seed}` : profile || 'default';
  const h = hashName(key);
  const pick = <T>(a: readonly T[], k: number): T => a[(h >>> k) % a.length];
  return {
    profile,
    backend,
    skin: pick(SKIN, 0),
    hair: pick(HAIR, 5),
    style: pick(STYLES, 10),
    shirt: pick(SHIRT, 15),
    beard: (h >>> 20) % 6 === 0,
  };
}

export function shade(hex: string, f: number): string {
  const n = parseInt(hex.slice(1), 16);
  return (
    '#' +
    [n >> 16, (n >> 8) & 255, n & 255]
      .map((v) =>
        Math.max(0, Math.min(255, Math.round(v * f)))
          .toString(16)
          .padStart(2, '0'),
      )
      .join('')
  );
}

export type Grid = (string | null)[][];

function grid(): Grid {
  return Array.from({ length: SPRITE_H }, () => Array<string | null>(SPRITE_W).fill(null));
}
function rect(g: Grid, x0: number, y0: number, x1: number, y1: number, c: string) {
  for (let y = y0; y <= y1; y++)
    for (let x = x0; x <= x1; x++)
      if (y >= 0 && y < SPRITE_H && x >= 0 && x < SPRITE_W) g[y][x] = c;
}
function px(g: Grid, x: number, y: number, c: string) {
  if (y >= 0 && y < SPRITE_H && x >= 0 && x < SPRITE_W) g[y][x] = c;
}
function outline(g: Grid, x0: number, x1: number) {
  const add: [number, number][] = [];
  for (let y = 0; y < SPRITE_H; y++)
    for (let x = x0; x <= x1; x++) {
      if (g[y][x]) continue;
      for (const [dx, dy] of [
        [1, 0],
        [-1, 0],
        [0, 1],
        [0, -1],
      ] as const) {
        const yy = y + dy;
        const xx = x + dx;
        if (yy >= 0 && yy < SPRITE_H && xx >= x0 && xx <= x1 && g[yy][xx] && g[yy][xx] !== OUT) {
          add.push([x, y]);
          break;
        }
      }
    }
  for (const [x, y] of add) g[y][x] = OUT;
}

function drawPerson(g: Grid, id: CrewIdentity, state: CrewState, f: number) {
  const look = CREW_STATES[state];
  const [sk, sd] = id.skin;
  const hr = id.hair;
  const sh = id.shirt;
  const shd = shade(sh, 0.72);
  let oy = 2;
  if (look.pose === 'hop' && f % 2) oy = 1;
  if (look.pose === 'slump') oy = 3;
  const y = (v: number) => v + oy;
  // torso, collar, lanyard and badge
  rect(g, 5, y(14), 12, y(14), sh);
  rect(g, 4, y(15), 13, y(15), sh);
  rect(g, 3, y(16), 14, 21, sh);
  rect(g, 13, y(15), 14, 21, shd);
  px(g, 7, y(14), '#e5e7eb');
  px(g, 10, y(14), '#e5e7eb');
  px(g, 8, y(14), sd);
  px(g, 9, y(14), sd);
  px(g, 7, y(15), '#1e293b');
  px(g, 7, y(16), '#1e293b');
  rect(g, 6, y(17), 7, y(18), '#f8fafc');
  px(g, 6, y(17), '#3b6cf0');
  // neck and head, lit from the left
  rect(g, 8, y(13), 9, y(13), sd);
  rect(g, 6, y(5), 11, y(5), sk);
  rect(g, 5, y(6), 12, y(11), sk);
  rect(g, 6, y(12), 11, y(12), sk);
  rect(g, 12, y(6), 12, y(11), sd);
  px(g, 4, y(9), sk);
  px(g, 13, y(9), sd);
  // hair
  const s = id.style;
  if (s === 'short' || s === 'bun' || s === 'spiky' || s === 'bob' || s === 'long') {
    rect(g, 5, y(4), 12, y(6), hr);
    px(g, 5, y(7), hr);
    px(g, 12, y(7), hr);
  }
  if (s === 'bun') rect(g, 7, y(2), 10, y(3), hr);
  if (s === 'spiky')
    for (const x of [5, 7, 8, 10, 12]) {
      px(g, x, y(3), hr);
      if (x === 7 || x === 10) px(g, x, y(2), hr);
    }
  if (s === 'bob' || s === 'long') {
    rect(g, 4, y(6), 4, y(11), hr);
    rect(g, 13, y(6), 13, y(11), hr);
  }
  if (s === 'curly') {
    for (let yy = 3; yy <= 6; yy++)
      for (let x = 4; x <= 13; x++) px(g, x, y(yy), (x + yy) % 2 ? hr : shade(hr, 1.25));
    px(g, 4, y(7), hr);
    px(g, 13, y(7), hr);
  }
  if (s === 'buzz') {
    rect(g, 6, y(5), 11, y(5), shade(hr, 1.1));
    px(g, 5, y(6), hr);
    px(g, 12, y(6), hr);
  }
  if (s === 'cap') {
    rect(g, 5, y(4), 12, y(6), shd);
    rect(g, 5, y(7), 14, y(7), sh);
    px(g, 8, y(4), '#f8fafc');
  }
  if (s === 'long') {
    rect(g, 3, y(10), 3, y(17), hr);
    rect(g, 14, y(10), 14, y(17), hr);
  }
  if (id.beard) {
    rect(g, 6, y(11), 11, y(12), hr);
    px(g, 8, y(11), sk);
    px(g, 9, y(11), sk);
  }
  // mouth
  if (state === 'done') rect(g, 7, y(11), 10, y(11), sd);
  else if (look.pose === 'raise') rect(g, 8, y(11), 9, y(11), '#7a2e2a');
  else if (state === 'failed') {
    px(g, 7, y(11), sd);
    px(g, 10, y(11), sd);
  } else rect(g, 8, y(11), 9, y(11), sd);
  // visor: the backend's colour
  const base = VISOR[id.backend] ?? VISOR_DEFAULT;
  let vc = base;
  if (look.visor === 'off') vc = '#4b5563';
  if (look.visor === 'dim') vc = shade(base, 0.62);
  if (look.visor === 'alarm') vc = f % 2 ? '#f87171' : '#7f1d1d';
  rect(g, 4, y(8), 13, y(8), shade(vc, 1.18));
  rect(g, 4, y(9), 13, y(9), vc);
  px(g, 6, y(8), '#ffffff');
  if (look.visor === 'scan') px(g, 5 + ((f * 3) % 8), y(9), '#ffffff');
  // arms
  if (look.pose === 'type') {
    const a = f % 2;
    px(g, 4, 21 - a, sk);
    px(g, 13, 20 + a, sd);
  }
  if (look.pose === 'raise') {
    rect(g, 14, y(10), 15, y(15), sh);
    rect(g, 14 + (f % 2), y(8), 15 + (f % 2), y(9), sk);
  }
}

/** Bright icon colours for the neon bubble (dark fill). */
const NEON: Record<IconKey, string> = {
  q: '#fbbf24',
  bang: '#f87171',
  z: '#94a3b8',
  dots: '#94a3b8',
  term: '#67e8f9',
  check: '#4ade80',
  lock: '#fbbf24',
  clock: '#38bdf8',
  mag: '#60a5fa',
  pen: '#60a5fa',
  file: '#fbbf24',
  code: '#c4b5fd',
  pair: '#5eead4',
  gear: '#cbd5e1',
  eye: '#93c5fd',
  hand: '#fbbf24',
  bulb: '#fde047',
  mail: '#93c5fd',
};

export type BubbleStyle = 'paper' | 'neon';

function drawBubble(g: Grid, key: IconKey, style: BubbleStyle) {
  const neon = style === 'neon';
  const fill = neon ? '#0a1022' : '#ffffff';
  const c = neon ? NEON[key] : ICON_COLOUR[key];
  rect(g, 18, 0, 28, 7, fill);
  px(g, 19, 8, fill);
  px(g, 20, 8, fill);
  px(g, 19, 9, fill);
  if (neon) {
    // A 1 px tube in the icon's colour around the callout.
    rect(g, 18, 0, 28, 0, c);
    rect(g, 18, 7, 18, 7, c);
    rect(g, 21, 7, 28, 7, c);
    rect(g, 18, 0, 18, 7, c);
    rect(g, 28, 0, 28, 7, c);
    px(g, 19, 8, c);
    px(g, 20, 8, c);
    px(g, 19, 9, c);
  }
  ICON[key].forEach((row, yy) => {
    const ox = 21 - Math.floor((row.length - 5) / 2);
    for (let xx = 0; xx < row.length; xx++) if (row[xx] === '#') px(g, ox + xx, 1 + yy, c);
  });
}

/**
 * The bubble a state shows on frame `f`; null for none. Only thinking
 * blinks: a bubble never cycles through activities the agent is not doing.
 */
export function bubbleFor(state: CrewState, f: number): IconKey | null {
  if (state === 'thinking' && f % 2) return null;
  return CREW_STATES[state].bubble;
}

/**
 * The sprite for `id` in `state` on animation frame `f`. `icon`, when
 * given, replaces the state's bubble for a moment (a cue's raised hand or
 * nod); null shows none.
 */
export function crewSprite(
  id: CrewIdentity,
  state: CrewState,
  f: number,
  withBubble: boolean,
  style: BubbleStyle = 'paper',
  icon?: IconKey | null,
): Grid {
  const g = grid();
  drawPerson(g, id, state, f);
  outline(g, 0, PERSON_W - 1);
  const b = withBubble ? (icon !== undefined ? icon : bubbleFor(state, f)) : null;
  if (b) {
    drawBubble(g, b, style);
    outline(g, PERSON_W - 1, SPRITE_W - 1);
  }
  return g;
}

/** Paints `g` (its first `width` columns) onto a 2D context at `scale`. */
export function paintGrid(
  ctx: CanvasRenderingContext2D,
  g: Grid,
  width: number,
  scale: number,
  ox = 0,
  oy = 0,
): void {
  for (let yy = 0; yy < SPRITE_H; yy++)
    for (let xx = 0; xx < width; xx++) {
      const c = g[yy][xx];
      if (!c) continue;
      ctx.fillStyle = c;
      ctx.fillRect(ox + xx * scale, oy + yy * scale, scale, scale);
    }
}

export const HELPER_W = 7;
export const HELPER_H = 10;
/** The tint of a helper hologram. */
export const HOLO = '#5eead4';

/** Mixes `hex` toward `to` by `k` (0..1). */
function mix(hex: string, to: string, k: number): string {
  const a = Number.parseInt(hex.slice(1), 16);
  const b = Number.parseInt(to.slice(1), 16);
  const m = (sh: number) => {
    const va = (a >> sh) & 255;
    const vb = (b >> sh) & 255;
    return Math.round(va + (vb - va) * k);
  };
  return `#${((1 << 24) | (m(16) << 16) | (m(8) << 8) | m(0)).toString(16).slice(1)}`;
}

/**
 * A sub-agent as a small hologram of the agent that started it: the same
 * hair, skin, shirt and visor, tinted toward HOLO, with scanlines that
 * drift on frame `f` (period 2). HELPER_W × HELPER_H, outline included.
 */
export function helperSprite(id: CrewIdentity, f: number): Grid {
  const g: Grid = Array.from({ length: HELPER_H }, () => Array<string | null>(HELPER_W).fill(null));
  const put = (x: number, y: number, c: string) => {
    if (y >= 0 && y < HELPER_H && x >= 0 && x < HELPER_W) g[y][x] = c;
  };
  const row = (y: number, x0: number, x1: number, c: string) => {
    for (let x = x0; x <= x1; x++) put(x, y, c);
  };
  const [sk] = id.skin;
  row(1, 1, 5, id.hair);
  row(2, 1, 5, sk);
  row(3, 1, 5, VISOR[id.backend] ?? VISOR_DEFAULT);
  put(2, 3, '#ffffff');
  row(4, 1, 5, sk);
  row(5, 2, 4, id.shirt);
  row(6, 1, 5, id.shirt);
  row(7, 1, 5, id.shirt);
  put(2, 8, '#1e293b');
  put(4, 8, '#1e293b');
  // A 1 px outline around the figure, inside the grid.
  const edge: [number, number][] = [];
  for (let y = 0; y < HELPER_H; y++)
    for (let x = 0; x < HELPER_W; x++) {
      if (g[y][x]) continue;
      const near = [
        [x + 1, y],
        [x - 1, y],
        [x, y + 1],
        [x, y - 1],
      ].some(([xx, yy]) => yy >= 0 && yy < HELPER_H && xx >= 0 && xx < HELPER_W && g[yy][xx]);
      if (near) edge.push([x, y]);
    }
  for (const [x, y] of edge) g[y][x] = OUT;
  // The hologram: every colour drawn toward HOLO, every other line dimmer.
  for (let y = 0; y < HELPER_H; y++)
    for (let x = 0; x < HELPER_W; x++) {
      const c = g[y][x];
      if (!c) continue;
      // The outline glows: drawn most of the way to HOLO.
      const lit = mix(c, HOLO, c === OUT ? 0.7 : 0.45);
      g[y][x] = (y + f) % 2 ? shade(lit, 0.82) : lit;
    }
  return g;
}
