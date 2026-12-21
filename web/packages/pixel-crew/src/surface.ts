// Off-screen canvases for caches: OffscreenCanvas where the browser has it,
// a detached <canvas> otherwise, null where there is no canvas at all
// (server rendering, jsdom). Callers treat null as "draw nothing".

export type Surface = HTMLCanvasElement | OffscreenCanvas;
export type Context2D = CanvasRenderingContext2D | OffscreenCanvasRenderingContext2D;

export function makeSurface(w: number, h: number): Surface | null {
  const width = Math.max(1, Math.ceil(w));
  const height = Math.max(1, Math.ceil(h));
  if (typeof OffscreenCanvas !== 'undefined') return new OffscreenCanvas(width, height);
  if (typeof document === 'undefined') return null;
  const c = document.createElement('canvas');
  c.width = width;
  c.height = height;
  return c;
}

export function context2d(s: Surface | null): Context2D | null {
  if (!s) return null;
  try {
    return s.getContext('2d') as Context2D | null;
  } catch {
    return null;
  }
}
