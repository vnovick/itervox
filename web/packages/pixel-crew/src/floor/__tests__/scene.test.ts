// The Floor's drawing (scene.ts, with layers.ts and ambient.ts) on a
// recording 2D context. jsdom has no canvas: without one every cached layer
// comes back null and the drawing code returns before it draws anything.
// Here each canvas the Floor makes gets a recorder of its own, so the
// cached layers are built and copied as they are in a browser, and a test
// can read what was drawn: the rooms' labels, the people's names, the
// ticker, and how often the background is repainted.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { CREW_STATES, type CrewState } from '../../sprite';
import { computeFloorLayout, type FloorAgent, type FloorInput } from '../layout';
import { newMotion, retarget, step, type Placed } from '../motion';
import { drawBackground, drawForeground, drawScene, newSceneCache } from '../scene';

type Call = { op: string; args: unknown[] };
interface Recorder {
  ctx: CanvasRenderingContext2D;
  calls: Call[];
}

/** A 2D context that records every method call; its properties hold what was set. */
function recorder(): Recorder {
  const calls: Call[] = [];
  const props: Record<string, unknown> = {
    fillStyle: '#000000',
    strokeStyle: '#000000',
    globalAlpha: 1,
    globalCompositeOperation: 'source-over',
    font: '10px sans-serif',
    textAlign: 'start',
    textBaseline: 'alphabetic',
    lineWidth: 1,
    shadowBlur: 0,
    shadowColor: 'rgba(0, 0, 0, 0)',
    imageSmoothingEnabled: true,
    filter: 'none',
  };
  const gradient = { addColorStop: () => undefined };
  const ctx = new Proxy(props, {
    get(target, key) {
      if (typeof key !== 'string') return undefined;
      if (key in target) return target[key];
      if (key === 'measureText') return (s: string) => ({ width: s.length * 7 });
      if (key.startsWith('create')) {
        return (...args: unknown[]) => {
          calls.push({ op: key, args });
          return gradient;
        };
      }
      return (...args: unknown[]) => {
        calls.push({ op: key, args });
      };
    },
    set(target, key, value) {
      if (typeof key === 'string') target[key] = value;
      return true;
    },
  }) as unknown as CanvasRenderingContext2D;
  return { ctx, calls };
}

/** Every recorder handed to a canvas the Floor made (its caches), by canvas. */
let canvases: Recorder[] = [];
let owner = new Map<unknown, Recorder>();

const agent = (
  identifier: string,
  state: CrewState,
  extra: Partial<FloorAgent> = {},
): FloorAgent => ({
  identifier,
  profile: identifier.toLowerCase(),
  backend: 'claude',
  state,
  ...extra,
});

/** A busy floor: three desks, a remote room, the help desk and the lobby. */
const busy: FloorInput = {
  slots: 3,
  local: [
    agent('DEMO-1', 'editing', { helpers: 2 }),
    agent('DEMO-2', 'thinking', { mail: 'queued' }),
    agent('DEMO-3', 'done', { carry: 'page' }),
  ],
  remote: [{ host: 'build-1', agents: [agent('DEMO-4', 'running', { backend: 'codex' })] }],
  help: [agent('DEMO-5', 'input'), agent('DEMO-6', 'approval')],
  lobby: [agent('DEMO-7', 'queued'), agent('DEMO-8', 'retrying', { carry: 'partial' })],
};

/** Everyone placed on `input`'s floor after `ms` of walking. */
function placedOn(
  input: FloorInput,
  ms: number,
  orientation: 'landscape' | 'portrait' = 'landscape',
) {
  const L = computeFloorLayout(input, 0, orientation);
  const m = newMotion();
  retarget(m, L);
  let placed: Placed[] = [];
  for (let t = 0; t <= ms; t += 50) placed = step(m, 50);
  return { L, placed };
}

/**
 * The text a frame shows: what was written on `r` itself, and the text of
 * every cached bitmap `r` copied in with drawImage (and of what they
 * copied), so a bitmap that was built but never drawn does not count.
 */
function textDrawn(r: Recorder, seen = new Set<Recorder>()): string[] {
  if (seen.has(r)) return [];
  seen.add(r);
  const out = r.calls.filter((c) => c.op === 'fillText').map((c) => String(c.args[0]));
  for (const c of r.calls) {
    const src = c.op === 'drawImage' ? owner.get(c.args[0]) : undefined;
    if (src) out.push(...textDrawn(src, seen));
  }
  return out;
}

const count = (r: Recorder, op: string) => r.calls.filter((c) => c.op === op).length;

beforeEach(() => {
  canvases = [];
  owner = new Map();
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(function (
    this: HTMLCanvasElement,
  ) {
    const r = recorder();
    canvases.push(r);
    owner.set(this, r);
    return r.ctx as never;
  });
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe('drawScene', () => {
  it('paints the rooms, the people, their names and the ticker', () => {
    const { L, placed } = placedOn(busy, 3000);
    const main = recorder();
    drawScene(main.ctx, L, 2, 1000, placed, null, newSceneCache());

    // The cached layers (floors, furniture, neon, the overlay) are built on
    // canvases of their own and copied in.
    expect(canvases.length).toBeGreaterThan(3);
    expect(count(main, 'drawImage')).toBeGreaterThan(3);
    // Everyone on the floor is drawn and named.
    expect(placed.length).toBe(8);
    const text = textDrawn(main);
    for (const id of ['DEMO-1', 'DEMO-4', 'DEMO-5', 'DEMO-7']) expect(text).toContain(id);
    // The billboard's ticker counts who is at a desk and who is waiting.
    expect(text.some((t) => /\d+ AT DESKS {2}\/\/ {2}\d+ WAITING/.test(t))).toBe(true);
  });

  it('draws a cue’s bubble with its words over the person saying them', () => {
    const { L, placed } = placedOn(busy, 3000);
    const saying = placed.map((pl) =>
      pl.p.identifier === 'DEMO-5' ? { ...pl, say: { text: 'Keep the v1 export?' } } : pl,
    );
    const r = recorder();
    drawScene(r.ctx, L, 2, 1000, saying, null, newSceneCache());
    expect(textDrawn(r)).toContain('Keep the v1 export?');
  });

  it('builds the cached layers once: the next frame makes no new canvas', () => {
    const { L, placed } = placedOn(busy, 3000);
    const cache = newSceneCache();
    drawScene(recorder().ctx, L, 2, 1000, placed, null, cache);
    const made = canvases.length;
    drawScene(recorder().ctx, L, 2, 1100, placed, null, cache);
    expect(canvases.length).toBe(made);
  });

  it('draws every crew state, at the help desk, at a desk and in the lobby, at any moment', () => {
    const states = Object.keys(CREW_STATES) as CrewState[];
    const input: FloorInput = {
      slots: 4,
      local: states.slice(0, 4).map((s, i) => agent(`L-${String(i)}`, s)),
      remote: [
        { host: 'gpu-1', agents: states.slice(4, 6).map((s, i) => agent(`R-${String(i)}`, s)) },
      ],
      help: states.slice(6, 9).map((s, i) => agent(`H-${String(i)}`, s)),
      lobby: states.slice(9).map((s, i) => agent(`Q-${String(i)}`, s)),
    };
    const { L, placed } = placedOn(input, 4000);
    const cache = newSceneCache();
    // Across a minute of moments: the neon flickers, the drone flies, the
    // windows switch; none of it may throw.
    for (let t = 0; t < 60_000; t += 1_337) {
      const r = recorder();
      expect(() => {
        drawScene(r.ctx, L, 2, t, placed, placed[0]?.p.identifier ?? null, cache);
      }).not.toThrow();
      expect(count(r, 'fillRect')).toBeGreaterThan(50);
    }
  });

  it('draws an empty floor, and a portrait one', () => {
    const empty: FloorInput = { slots: 2, local: [], remote: [], help: [], lobby: [] };
    const a = placedOn(empty, 0);
    expect(() => {
      drawScene(recorder().ctx, a.L, 1, 0, a.placed, null, newSceneCache());
    }).not.toThrow();
    const b = placedOn(busy, 2000, 'portrait');
    const r = recorder();
    drawScene(r.ctx, b.L, 2, 500, b.placed, null, newSceneCache());
    expect(textDrawn(r)).toContain('DEMO-5');
  });
});

describe('drawBackground', () => {
  it('repaints only when the rooms, the scale or the windows’ 2.5 s slot change', () => {
    const { L } = placedOn(busy, 0);
    const cache = newSceneCache();
    const r = recorder();
    expect(drawBackground(r.ctx, L, 2, 100, cache)).toBe(true);
    expect(count(r, 'clearRect')).toBe(1);
    // Same rooms, same slot: nothing to do.
    expect(drawBackground(r.ctx, L, 2, 2_000, cache)).toBe(false);
    // The windows' next slot: the sky again, without clearing the floors.
    expect(drawBackground(r.ctx, L, 2, 2_600, cache)).toBe(true);
    expect(count(r, 'clearRect')).toBe(1);
    // A new scale rebuilds the layers and repaints from scratch.
    expect(drawBackground(r.ctx, L, 3, 2_600, cache)).toBe(true);
    expect(count(r, 'clearRect')).toBe(2);
  });
});

describe('drawForeground', () => {
  it('clears its canvas first and then paints only what moves', () => {
    const { L, placed } = placedOn(busy, 3000);
    const r = recorder();
    drawForeground(r.ctx, L, 2, 1000, placed, 'DEMO-2', newSceneCache());
    expect(r.calls[0]).toEqual({ op: 'clearRect', args: [0, 0, L.w * 2, L.h * 2] });
    expect(count(r, 'fillRect')).toBeGreaterThan(20);
    expect(textDrawn(r)).toContain('DEMO-2');
  });
});
