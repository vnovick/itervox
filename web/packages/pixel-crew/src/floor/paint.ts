// Drawing helpers shared by the Floor's layers: rectangles in logical
// pixels, cheap glow (layered translucent rectangles instead of canvas
// shadow blur, which is slow), monospace text, and seeded noise.

import type { Context2D } from '../surface';

export interface Painter {
  ctx: Context2D;
  s: number;
  R: (x: number, y: number, w: number, h: number, c: string) => void;
  /** A soft glow around a rectangle: the core plus two wider faint layers. */
  halo: (x: number, y: number, w: number, h: number, c: string, strength?: number) => void;
  /** Real blurred glow: for cached layers only, never per frame. */
  blur: (c: string, radius: number) => void;
  noBlur: () => void;
  text: (str: string, x: number, y: number, c: string, size: number) => void;
}

export const FONT = '"IBM Plex Mono", ui-monospace, SFMono-Regular, Menlo, monospace';

export function makePainter(ctx: Context2D, s: number): Painter {
  const R = (x: number, y: number, w: number, h: number, c: string) => {
    ctx.fillStyle = c;
    ctx.fillRect(x * s, y * s, w * s, h * s);
  };
  return {
    ctx,
    s,
    R,
    halo: (x, y, w, h, c, strength = 1) => {
      const a = ctx.globalAlpha;
      ctx.globalAlpha = a * 0.16 * strength;
      R(x - 2, y - 2, w + 4, h + 4, c);
      ctx.globalAlpha = a * 0.3 * strength;
      R(x - 1, y - 1, w + 2, h + 2, c);
      ctx.globalAlpha = a;
      R(x, y, w, h, c);
    },
    blur: (c, radius) => {
      ctx.shadowColor = c;
      ctx.shadowBlur = radius * s;
    },
    noBlur: () => {
      ctx.shadowBlur = 0;
    },
    text: (str, x, y, c, size) => {
      ctx.fillStyle = c;
      ctx.font = `600 ${String(size * s)}px ${FONT}`;
      ctx.fillText(str, x * s, y * s);
    },
  };
}

/** Deterministic noise in [0, 1). */
export function noise(n: number): number {
  const x = Math.sin(n * 127.1 + 311.7) * 43758.5453;
  return x - Math.floor(x);
}

/** A neon's brightness: mostly steady, with brief dips. */
export function flicker(t: number, seed: number): number {
  const slot = Math.floor(t / 90);
  const n = noise(slot * 0.37 + seed * 13.1);
  if (n > 0.985) return 0.25;
  if (n > 0.95) return 0.7;
  return 0.92 + 0.08 * Math.sin(t / 300 + seed);
}
