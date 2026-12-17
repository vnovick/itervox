// Drawing helpers shared by the Floor's scene and ambience: rectangles in
// logical pixels, neon glow, monospace text, and seeded noise.

export interface Painter {
  ctx: CanvasRenderingContext2D;
  s: number;
  R: (x: number, y: number, w: number, h: number, c: string) => void;
  glow: (c: string, blur: number) => void;
  noGlow: () => void;
  text: (str: string, x: number, y: number, c: string, size: number) => void;
}

export function makePainter(ctx: CanvasRenderingContext2D, s: number): Painter {
  return {
    ctx,
    s,
    R: (x, y, w, h, c) => {
      ctx.fillStyle = c;
      ctx.fillRect(x * s, y * s, w * s, h * s);
    },
    glow: (c, blur) => {
      ctx.shadowColor = c;
      ctx.shadowBlur = blur * s;
    },
    noGlow: () => {
      ctx.shadowBlur = 0;
    },
    text: (str, x, y, c, size) => {
      ctx.fillStyle = c;
      ctx.font = `600 ${String(size * s)}px "IBM Plex Mono", ui-monospace, monospace`;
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
