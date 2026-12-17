// The Floor's effects layer: short bursts that mark something that
// happened (sparks when a run fails, fireworks when a PR merges, a stamp on
// a reviewed page, a barrier at a door, a light bulb over a desk), and the
// ambient emitters that were inline in ambient.ts (steam from the lobby
// grate, code bits from busy screens, z's from sleepers).
//
// A particle is a closed-form function of the time and a seed: nothing
// ticks forward, so the same time and seed always draw the same pixels, a
// hidden tab resumes without replaying, and a burst costs only its own
// particles. At most MAX_BURSTS bursts live at once and at most
// MAX_PARTICLES particles are drawn per frame.

import { WINDOW_H } from './layout';
import { noise, type Painter } from './paint';

/** A short effect at a spot, played once. */
export type BurstKind =
  /** A run failed: sparks thrown up from its desk. */
  | 'sparks'
  /** A PR merged: fireworks over the city. */
  | 'fireworks'
  /** A review passed, or an approval was granted: a green stamp. */
  | 'stamp-ok'
  /** A review asked for changes: a red stamp. */
  | 'stamp-no'
  /** A guardrail blocked something: a red barrier across the door. */
  | 'barrier'
  /** A lesson was proposed: a light bulb over the desk. */
  | 'bulb'
  /** A question was answered: the reply slides across the counter. */
  | 'reply'
  /** A steering message reached the agent: the envelope opens. */
  | 'open'
  /** The baton: a page changes hands. */
  | 'handoff';

export interface Burst {
  kind: BurstKind;
  /** The spot in logical pixels: a person's top-left, a door, the sky. */
  x: number;
  y: number;
  /** When it started, on the Floor's clock (ms). */
  start: number;
  /** Varies the pattern between bursts of one kind. */
  seed: number;
}

/** One thing to draw: a rectangle, a circle (`r`) or a glyph (`text`). */
export interface Particle {
  x: number;
  y: number;
  w: number;
  h: number;
  c: string;
  /** Opacity, 0..1. */
  a: number;
  r?: number;
  text?: string;
  size?: number;
  /** A rectangle's glow (Painter.halo strength); none when unset. */
  g?: number;
}

export const MAX_BURSTS = 32;
export const MAX_PARTICLES = 256;

/** Fireworks: shells, how far apart they go up, and how long each lasts (ms). */
const SHELLS = 4;
const SHELL_GAP = 520;
const SHELL_MS = 1400;
const SHELL_RISE = 380;
/** Where the shells open, as a fraction of the sky's half-width. */
const SHELL_AT = [0.62, 1.38, 1.0, 0.34] as const;

/** How long each burst plays (ms). */
export const BURST_MS: Readonly<Record<BurstKind, number>> = {
  sparks: 1400,
  fireworks: SHELL_GAP * (SHELLS - 1) + SHELL_MS,
  'stamp-ok': 1700,
  'stamp-no': 1700,
  barrier: 2400,
  bulb: 2600,
  reply: 1100,
  open: 1100,
  handoff: 900,
};

export interface Effects {
  bursts: Burst[];
}

export function newEffects(): Effects {
  return { bursts: [] };
}

/** Adds a burst; past MAX_BURSTS the oldest are dropped. */
export function addBurst(fx: Effects, b: Burst): void {
  fx.bursts.push(b);
  if (fx.bursts.length > MAX_BURSTS) fx.bursts.splice(0, fx.bursts.length - MAX_BURSTS);
}

/** Drops every burst (a backlog collapse). */
export function clearEffects(fx: Effects): void {
  fx.bursts.length = 0;
}

const SPARK = ['#fde047', '#fb923c', '#fef3c7', '#f87171'] as const;
const SHELL = ['#f472b6', '#67e8f9', '#fde047', '#c4b5fd', '#4ade80'] as const;
const PAGE = '#e2e8f0';
const INK = '#94a3b8';
const BULB = '#fde047';

/** 1 for most of a burst, easing to 0 over its last `tail` ms. */
function fadeOut(ms: number, dur: number, tail: number): number {
  return Math.max(0, Math.min(1, (dur - ms) / tail));
}

/**
 * The particles of `b` at time `t` (none before it starts or after it
 * ends). Spots are a person's top-left (their desk's screen is 7..19 px
 * right and 8..16 px down from it), a door, or, for fireworks, the middle
 * of the sky band: its shells open across [0, 2x].
 */
export function burstParticles(b: Burst, t: number): Particle[] {
  const dur = BURST_MS[b.kind];
  const ms = t - b.start;
  if (ms < 0 || ms >= dur) return [];
  const u = ms / dur;
  const sec = ms / 1000;
  const n = (k: number) => noise(b.seed * 31.7 + k * 7.13);
  const out: Particle[] = [];
  const rect = (x: number, y: number, w: number, h: number, c: string, a: number, g?: number) => {
    out.push(
      g === undefined
        ? { x: Math.round(x), y: Math.round(y), w, h, c, a }
        : { x: Math.round(x), y: Math.round(y), w, h, c, a, g },
    );
  };
  switch (b.kind) {
    case 'sparks': {
      // The screen flashes, then blinks red; sparks fly up and out and
      // fall back with short trails, and a puff of smoke rises.
      const ox = b.x + 13;
      const oy = b.y + 10;
      if (ms < 700) {
        const blink = Math.floor(ms / 120) % 2 === 0 ? 0.6 : 0.3;
        rect(b.x + 7, b.y + 8, 12, 8, '#ef4444', blink * (1 - ms / 700), 0.8);
      }
      if (ms < 220) rect(ox - 4, oy - 3, 8, 5, '#fef9c3', 1 - ms / 220, 2);
      for (let k = 0; k < 14; k++) {
        const life = k === 0 ? 1 : 0.55 + 0.45 * n(k + 80);
        if (u >= life) continue;
        const ang = -Math.PI / 2 + (n(k) - 0.5) * 2.4;
        const v = 26 + 30 * n(k + 40);
        const vx = Math.cos(ang) * v;
        const vy = Math.sin(ang) * v + 140 * sec;
        const x = ox + vx * sec;
        const y = oy + Math.sin(ang) * v * sec + 70 * sec * sec;
        const a = 1 - u / life;
        const c = SPARK[k % SPARK.length];
        const size = u < life * 0.4 ? 2 : 1;
        rect(x - vx * 0.1, y - vy * 0.1, 1, 1, c, a * 0.2);
        rect(x - vx * 0.05, y - vy * 0.05, 1, 1, c, a * 0.45);
        rect(x, y, size, size, c, a, 1.4);
      }
      for (let k = 0; k < 2; k++) {
        const at = ms - 250 - k * 250;
        if (at < 0) continue;
        const p = at / (dur - 250 - k * 250);
        out.push({
          x: ox - 2 + k * 4 + Math.sin(p * 5 + k) * 1.5,
          y: oy - 3 - p * 16,
          w: 0,
          h: 0,
          r: 1.5 + p * 3,
          c: '#64748b',
          a: 0.4 * (1 - p),
        });
      }
      break;
    }
    case 'fireworks': {
      // Shells go up across the sky band one after another and open into
      // rings of glowing stars that droop and fade; the sky flashes in the
      // shell's colour as each one opens.
      for (let shell = 0; shell < SHELLS; shell++) {
        const at = ms - shell * SHELL_GAP;
        if (at < 0 || at >= SHELL_MS) continue;
        const sx = b.x * SHELL_AT[shell] + (n(shell) - 0.5) * 0.16 * b.x;
        const peak = b.y + Math.round(n(shell + 9) * 3);
        const colour = SHELL[Math.floor(n(shell + 3) * SHELL.length) % SHELL.length];
        if (at < SHELL_RISE) {
          // The rocket climbs from the skyline with a fading tail.
          const y = WINDOW_H - 6 - ((WINDOW_H - 6 - peak) * at) / SHELL_RISE;
          rect(sx, y + 2, 1, 3, '#fde68a', 0.35);
          rect(sx, y, 1, 2, '#fef3c7', 1, 0.9);
          continue;
        }
        const p = (at - SHELL_RISE) / (SHELL_MS - SHELL_RISE);
        if (p < 0.14) {
          rect(0, 0, b.x * 2, WINDOW_H, colour, 0.16 * (1 - p / 0.14));
          rect(sx - 1, peak - 1, 3, 3, '#ffffff', 1 - p / 0.14, 1.8);
        }
        const radius = 2 + 10 * Math.sqrt(p);
        const size = p < 0.55 ? 2 : 1;
        for (let k = 0; k < 14; k++) {
          const ang = (k / 14) * Math.PI * 2 + n(shell + 20);
          // Stars at a little under the shell's reach, so it opens like a
          // flower rather than a ring.
          const reach = 0.72 + 0.28 * n(shell * 31 + k + 50);
          const cx = Math.cos(ang) * reach;
          const cy = Math.sin(ang) * 0.8 * reach;
          const droop = 5 * p * p;
          const a = 1 - p * p;
          const c = k % 3 === 0 ? '#ffffff' : colour;
          rect(sx + cx * radius * 0.7, peak + cy * radius * 0.7 + droop, 1, 1, colour, a * 0.4);
          rect(sx + cx * radius, peak + cy * radius + droop, size, size, c, a, 1 - p);
        }
      }
      break;
    }
    case 'stamp-ok':
    case 'stamp-no': {
      // Pressed onto the page on the desk: it comes down large, lands with
      // a flash, and its ink stays until it fades.
      const c = b.kind === 'stamp-ok' ? '#4ade80' : '#f87171';
      const a = fadeOut(ms, dur, 450);
      const land = 140;
      const size = ms < land ? 13 - Math.round((4 * ms) / land) : 9;
      const x = b.x + 13 - Math.floor((size - 9) / 2);
      const y = b.y + 8 - Math.floor((size - 9) / 2);
      const glow = ms < land + 260 ? 1.4 : 0.7;
      if (ms >= land && ms < land + 160)
        rect(x - 1, y - 1, size + 2, size + 2, '#ffffff', 0.55 * (1 - (ms - land) / 160));
      rect(x, y, size, 1, c, a, glow);
      rect(x, y + size - 1, size, 1, c, a, glow);
      rect(x, y + 1, 1, size - 2, c, a, glow);
      rect(x + size - 1, y + 1, 1, size - 2, c, a, glow);
      if (ms < land) break;
      rect(x + 1, y + 1, size - 2, size - 2, c, a * 0.3);
      if (b.kind === 'stamp-ok') {
        // A check, two pixels thick.
        rect(x + 2, y + 4, 1, 2, c, a);
        rect(x + 3, y + 5, 1, 2, c, a);
        rect(x + 4, y + 4, 1, 2, c, a);
        rect(x + 5, y + 3, 1, 2, c, a);
        rect(x + 6, y + 2, 1, 2, c, a);
      } else {
        for (let d = -2; d <= 2; d++) {
          rect(x + 4 + d, y + 4 + d, 1, 1, c, a);
          rect(x + 4 + d, y + 4 - d, 1, 1, c, a);
        }
      }
      break;
    }
    case 'barrier': {
      // Red and white stripes across the doorway, blinking.
      const a = (Math.floor(ms / 250) % 2 === 0 ? 0.95 : 0.6) * fadeOut(ms, dur, 400);
      for (let k = 0; k < 5; k++) rect(b.x + k * 4, b.y, 4, 3, k % 2 ? '#f8fafc' : '#ef4444', a);
      rect(b.x - 1, b.y - 2, 1, 7, '#94a3b8', a);
      rect(b.x + 20, b.y - 2, 1, 7, '#94a3b8', a);
      break;
    }
    case 'bulb': {
      // A light bulb switches on over the head, rises a little and glows,
      // its rays pulsing.
      const a = fadeOut(ms, dur, 500) * Math.min(1, ms / 120);
      const x = b.x + 4;
      const y = b.y - 14 - Math.round(2 * u);
      rect(x + 1, y, 3, 1, BULB, a, 1.2);
      rect(x, y + 1, 5, 3, BULB, a, 1.2);
      rect(x + 1, y + 4, 3, 1, BULB, a, 1.2);
      rect(x + 1, y + 1, 1, 1, '#ffffff', a);
      rect(x + 1, y + 5, 3, 1, INK, a);
      rect(x + 2, y + 6, 1, 1, '#64748b', a);
      const reach = Math.floor(ms / 160) % 2;
      const ray = a * (0.55 + 0.45 * Math.sin(ms / 90));
      rect(x - 3 - reach, y + 2, 2, 1, '#fef08a', ray);
      rect(x + 6 + reach, y + 2, 2, 1, '#fef08a', ray);
      rect(x + 2, y - 3 - reach, 1, 2, '#fef08a', ray);
      rect(x - 2 - reach, y - 2 - reach, 1, 1, '#fef08a', ray);
      rect(x + 6 + reach, y - 2 - reach, 1, 1, '#fef08a', ray);
      break;
    }
    case 'reply': {
      // A page slides across the counter to the person.
      const ease = 1 - (1 - u) * (1 - u);
      const x = b.x + 22 - 10 * ease;
      const a = fadeOut(ms, dur, 220);
      rect(x, b.y + 8, 4, 5, PAGE, a, 0.7);
      rect(x + 1, b.y + 9, 2, 1, INK, a);
      rect(x + 1, b.y + 11, 2, 1, INK, a);
      break;
    }
    case 'open': {
      // The envelope's flap lifts and the message comes out.
      const a = fadeOut(ms, dur, 300);
      const x = b.x + 14;
      const y = b.y + 8;
      rect(x, y, 6, 4, PAGE, a, 0.6);
      if (u < 0.4) {
        rect(x + 1, y + 1, 1, 1, INK, a);
        rect(x + 2, y + 2, 2, 1, INK, a);
        rect(x + 4, y + 1, 1, 1, INK, a);
      } else {
        const rise = Math.round((3 * (u - 0.4)) / 0.6);
        rect(x + 1, y - 1, 4, 1, INK, a);
        rect(x + 2, y - 1 - rise, 2, 3, '#ffffff', a, 0.8);
      }
      break;
    }
    case 'handoff': {
      // A flash and a ring of sparkles where the page changes hands.
      if (ms < 160) rect(b.x + 7, b.y + 3, 4, 4, '#fff7cc', 1 - ms / 160, 1.6);
      for (let k = 0; k < 8; k++) {
        const ang = (k / 8) * Math.PI * 2 + n(k);
        const radius = 3 + 9 * u;
        rect(
          b.x + 9 + Math.cos(ang) * radius,
          b.y + 5 + Math.sin(ang) * radius * 0.7,
          1,
          1,
          k % 2 ? '#fde047' : '#ffffff',
          1 - u,
          1,
        );
      }
      break;
    }
  }
  return out;
}

/** Steam from the lobby grate at (gx, y): four puffs rising and widening. */
export function steamParticles(gx: number, y: number, t: number): Particle[] {
  const out: Particle[] = [];
  for (let k = 0; k < 4; k++) {
    const u = (t / 2600 + k / 4) % 1;
    out.push({
      x: gx + Math.sin(u * 6 + k) * 3,
      y: y - u * 30,
      w: 0,
      h: 0,
      r: 2 + u * 5,
      c: '#cbd5e1',
      a: 0.18 * (1 - u),
    });
  }
  return out;
}

/** Code bits rising from the screen of someone at (x, y) working. */
export function codeBitParticles(x: number, y: number, seed: number, t: number): Particle[] {
  const out: Particle[] = [];
  for (let k = 0; k < 4; k++) {
    const u = (t / 1700 + k / 4 + noise(seed + k)) % 1;
    out.push({
      x: x + 8 + Math.round(noise(seed + k * 3 + Math.floor(t / 1700)) * 10),
      y: y + 6 - u * 18,
      w: 1,
      h: 1,
      c: k % 2 ? '#67e8f9' : '#a5f3fc',
      a: 0.9 * (1 - u),
    });
  }
  return out;
}

/** Z's rising from someone at (x, y) asleep. */
export function zParticles(x: number, y: number, t: number): Particle[] {
  const out: Particle[] = [];
  for (let k = 0; k < 2; k++) {
    const u = (t / 2600 + k / 2) % 1;
    out.push({
      x: x + 13 + u * 5,
      y: y - 6 - u * 12,
      w: 0,
      h: 0,
      text: 'z',
      size: 4 + Math.round(u * 2),
      c: '#cbd5e1',
      a: 0.8 * (1 - u),
    });
  }
  return out;
}

/**
 * Draws up to `budget` particles; returns how many it drew. Leaves
 * globalAlpha at the last particle's: the caller resets it.
 */
export function drawParticles(P: Painter, ps: readonly Particle[], budget = Infinity): number {
  const { ctx, s } = P;
  let drawn = 0;
  for (const p of ps) {
    if (drawn >= budget) break;
    ctx.globalAlpha = p.a;
    if (p.text !== undefined) P.text(p.text, p.x, p.y, p.c, p.size ?? 4);
    else if (p.r !== undefined) {
      ctx.fillStyle = p.c;
      ctx.beginPath();
      ctx.arc(p.x * s, p.y * s, p.r * s, 0, Math.PI * 2);
      ctx.fill();
    } else if (p.g) P.halo(p.x, p.y, p.w, p.h, p.c, p.g);
    else P.R(p.x, p.y, p.w, p.h, p.c);
    drawn++;
  }
  return drawn;
}

/**
 * Draws every live burst at `t`, newest first, at most MAX_PARTICLES in
 * all, and drops the ones that have ended. Returns the particles drawn.
 */
export function drawEffects(P: Painter, fx: Effects, t: number): number {
  fx.bursts = fx.bursts.filter((b) => t < b.start + BURST_MS[b.kind]);
  let left = MAX_PARTICLES;
  for (let i = fx.bursts.length - 1; i >= 0 && left > 0; i--)
    left -= drawParticles(P, burstParticles(fx.bursts[i], t), left);
  P.ctx.globalAlpha = 1;
  return MAX_PARTICLES - left;
}
