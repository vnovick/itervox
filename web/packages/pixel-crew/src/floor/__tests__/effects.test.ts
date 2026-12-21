import { describe, expect, it } from 'vitest';
import { drawBreath } from '../ambient';
import {
  BURST_MS,
  MAX_BURSTS,
  MAX_PARTICLES,
  addBurst,
  burstParticles,
  clearEffects,
  drawEffects,
  drawParticles,
  newEffects,
  steamParticles,
  type Burst,
  type BurstKind,
} from '../effects';
import type { FloorPerson } from '../layout';
import type { Placed } from '../motion';
import { makePainter, noise, type Painter } from '../paint';
import type { CrewState } from '../../sprite';

/** A 2D context that logs what is drawn, with the style and alpha of each draw. */
function recorder() {
  const calls: string[] = [];
  const st = { fillStyle: '', globalAlpha: 1, font: '' };
  const r = (n: number) => String(Math.round(n * 1e6) / 1e6);
  const ctx = {
    get fillStyle() {
      return st.fillStyle;
    },
    set fillStyle(v: string) {
      st.fillStyle = v;
    },
    get globalAlpha() {
      return st.globalAlpha;
    },
    set globalAlpha(v: number) {
      st.globalAlpha = v;
    },
    get font() {
      return st.font;
    },
    set font(v: string) {
      st.font = v;
    },
    textAlign: 'left',
    fillRect: (x: number, y: number, w: number, h: number) =>
      calls.push(`rect ${r(x)} ${r(y)} ${r(w)} ${r(h)} ${st.fillStyle} ${r(st.globalAlpha)}`),
    beginPath: () => undefined,
    arc: (x: number, y: number, rad: number) => calls.push(`arc ${r(x)} ${r(y)} ${r(rad)}`),
    fill: () => calls.push(`fill ${st.fillStyle} ${r(st.globalAlpha)}`),
    fillText: (t: string, x: number, y: number) =>
      calls.push(`text ${t} ${r(x)} ${r(y)} ${st.fillStyle} ${st.font} ${r(st.globalAlpha)}`),
  };
  return { ctx: ctx as unknown as CanvasRenderingContext2D, calls };
}

const KINDS = Object.keys(BURST_MS) as BurstKind[];
const burst = (kind: BurstKind, over: Partial<Burst> = {}): Burst => ({
  kind,
  x: 100,
  y: 60,
  start: 1000,
  seed: 7,
  ...over,
});

describe('bursts', () => {
  it('draw the same particles for the same time and seed', () => {
    for (const kind of KINDS)
      for (const t of [1000, 1000 + BURST_MS[kind] / 3, 1000 + BURST_MS[kind] - 1]) {
        const a = burstParticles(burst(kind), t);
        expect(a.length, kind).toBeGreaterThan(0);
        expect(burstParticles(burst(kind), t)).toEqual(a);
      }
  });

  it('vary with the seed where the pattern is random', () => {
    for (const kind of ['sparks', 'fireworks', 'handoff'] as const) {
      const t = 1000 + BURST_MS[kind] / 2;
      expect(burstParticles(burst(kind, { seed: 8 }), t)).not.toEqual(
        burstParticles(burst(kind), t),
      );
    }
  });

  it('draw nothing before they start or once they have ended', () => {
    for (const kind of KINDS) {
      expect(burstParticles(burst(kind), 999)).toEqual([]);
      expect(burstParticles(burst(kind), 1000 + BURST_MS[kind])).toEqual([]);
    }
  });

  it('keep at most MAX_BURSTS, dropping the oldest', () => {
    const fx = newEffects();
    for (let i = 0; i < MAX_BURSTS + 8; i++) addBurst(fx, burst('sparks', { seed: i }));
    expect(fx.bursts).toHaveLength(MAX_BURSTS);
    expect(fx.bursts[0].seed).toBe(8);
    expect(fx.bursts[MAX_BURSTS - 1].seed).toBe(MAX_BURSTS + 7);
    clearEffects(fx);
    expect(fx.bursts).toHaveLength(0);
  });

  it('draw at most MAX_PARTICLES in a frame, newest first', () => {
    const fx = newEffects();
    for (let i = 0; i < MAX_BURSTS; i++) addBurst(fx, burst('sparks', { seed: i }));
    const { ctx, calls } = recorder();
    const all = [...fx.bursts].reverse().flatMap((b) => burstParticles(b, 1400));
    const drawn = drawEffects(makePainter(ctx, 1), fx, 1400);
    expect(all.length).toBeGreaterThan(MAX_PARTICLES);
    expect(drawn).toBe(MAX_PARTICLES);
    // The newest MAX_PARTICLES: a glowing rectangle is three fills (halo), a puff one arc.
    const kept = all.slice(0, MAX_PARTICLES);
    const rects = kept.reduce((k, p) => k + (p.r !== undefined ? 0 : p.g ? 3 : 1), 0);
    expect(calls.filter((c) => c.startsWith('rect'))).toHaveLength(rects);
    expect(calls.filter((c) => c.startsWith('arc'))).toHaveLength(
      kept.filter((p) => p.r !== undefined).length,
    );
  });

  it('glow where they mark something, so they read at any scale', () => {
    for (const kind of ['sparks', 'fireworks', 'stamp-ok', 'bulb', 'handoff'] as const) {
      const ps = burstParticles(burst(kind), 1000 + BURST_MS[kind] / 4);
      expect(
        ps.some((p) => (p.g ?? 0) > 0),
        kind,
      ).toBe(true);
    }
  });

  it('flash the sky band as a firework shell opens, across the whole width', () => {
    const fx = burst('fireworks', { x: 300, y: 8 });
    const opening = burstParticles(fx, 1000 + 400);
    expect(opening).toContainEqual(expect.objectContaining({ x: 0, y: 0, w: 600 }));
    const later = burstParticles(fx, 1000 + 1200);
    expect(later.some((p) => p.w === 600)).toBe(false);
  });

  it('press the stamp onto the desk page, clear of the state bubble', () => {
    // A seated person's page is at (x+16, y+11), 4 × 5; the bubble at x+15..29, y-8..0.
    const ps = burstParticles(burst('stamp-ok'), 1000 + 600);
    const top = Math.min(...ps.map((p) => p.y));
    const left = Math.min(...ps.map((p) => p.x));
    const right = Math.max(...ps.map((p) => p.x + p.w));
    expect(top).toBeGreaterThan(60);
    expect(left).toBeLessThanOrEqual(100 + 16);
    expect(right).toBeGreaterThanOrEqual(100 + 20);
  });

  it('are dropped once they have ended', () => {
    const fx = newEffects();
    addBurst(fx, burst('reply'));
    addBurst(fx, burst('fireworks'));
    const { ctx } = recorder();
    drawEffects(makePainter(ctx, 1), fx, 1000 + BURST_MS.reply + 1);
    expect(fx.bursts.map((b) => b.kind)).toEqual(['fireworks']);
  });
});

// The ambient emitters moved from ambient.ts to effects.ts. These are the
// pre-move versions, verbatim, to prove the move draws exactly the same.
const CODE_BITS: ReadonlySet<CrewState> = new Set<CrewState>([
  'running',
  'searching',
  'editing',
  'command',
  'reviewing',
]);
function legacyBreath(P: Painter, placed: readonly Placed[], t: number): void {
  const { ctx, R, text } = P;
  for (const pl of placed) {
    const seed = pl.p.identifier.length * 7.3 + pl.p.identifier.charCodeAt(0);
    if (pl.p.seated && !pl.walking && CODE_BITS.has(pl.p.state)) {
      for (let k = 0; k < 4; k++) {
        const u = (t / 1700 + k / 4 + noise(seed + k)) % 1;
        ctx.globalAlpha = 0.9 * (1 - u);
        const bx = pl.x + 8 + Math.round(noise(seed + k * 3 + Math.floor(t / 1700)) * 10);
        R(bx, pl.y + 6 - u * 18, 1, 1, k % 2 ? '#67e8f9' : '#a5f3fc');
      }
    }
    if (pl.p.state === 'paused') {
      for (let k = 0; k < 2; k++) {
        const u = (t / 2600 + k / 2) % 1;
        ctx.globalAlpha = 0.8 * (1 - u);
        text('z', pl.x + 13 + u * 5, pl.y - 6 - u * 12, '#cbd5e1', 4 + Math.round(u * 2));
      }
    }
  }
  ctx.globalAlpha = 1;
}
function legacySteam(P: Painter, lobby: { x: number; y: number; w: number; h: number }, t: number) {
  const { ctx, s } = P;
  const gx = lobby.x + lobby.w / 2;
  ctx.fillStyle = '#cbd5e1';
  for (let k = 0; k < 4; k++) {
    const u = (t / 2600 + k / 4) % 1;
    ctx.globalAlpha = 0.18 * (1 - u);
    ctx.beginPath();
    ctx.arc(
      (gx + Math.sin(u * 6 + k) * 3) * s,
      (lobby.y + lobby.h - 7 - u * 30) * s,
      (2 + u * 5) * s,
      0,
      Math.PI * 2,
    );
    ctx.fill();
  }
  ctx.globalAlpha = 1;
}

const person = (identifier: string, state: CrewState, seated: boolean): FloorPerson => ({
  identifier,
  title: identifier,
  profile: 'default',
  backend: 'claude',
  state,
  x: 40,
  y: 50,
  seated,
});
const placed = (p: FloorPerson, x: number, y: number, walking = false): Placed => ({
  p,
  x,
  y,
  walking,
  seated: p.seated && !walking,
  alpha: 1,
  carry: null,
  say: null,
});

describe('ambient emitters on the effects layer', () => {
  const people = [
    placed(person('DEMO-1', 'running', true), 40, 50),
    placed(person('DEMO-22', 'editing', true), 78, 50),
    placed(person('DEMO-3', 'paused', false), 140, 120),
    placed(person('DEMO-4', 'reviewing', true), 116, 50, true),
    placed(person('DEMO-5', 'queued', false), 160, 120),
  ];

  it('draw code bits and z’s exactly as before the move', () => {
    for (const s of [1, 3])
      for (const t of [0, 123, 1700, 5000.5, 98765]) {
        const before = recorder();
        legacyBreath(makePainter(before.ctx, s), people, t);
        const after = recorder();
        drawBreath(makePainter(after.ctx, s), people, t);
        expect(after.calls).toEqual(before.calls);
        expect(after.calls.length).toBeGreaterThan(0);
      }
  });

  it('draw the lobby steam exactly as before the move', () => {
    const lobby = { x: 210, y: 140, w: 180, h: 70 };
    for (const s of [1, 2])
      for (const t of [0, 640, 2600, 77777]) {
        const before = recorder();
        legacySteam(makePainter(before.ctx, s), lobby, t);
        const after = recorder();
        const P = makePainter(after.ctx, s);
        drawParticles(P, steamParticles(lobby.x + lobby.w / 2, lobby.y + lobby.h - 7, t));
        P.ctx.globalAlpha = 1;
        expect(after.calls).toEqual(before.calls);
      }
  });
});
