// The Floor's zoom: how many device pixels draw one floor pixel. A whole
// number, so every pixel is sharp. It leaves room for a few more people at
// the help desk and in the lobby when that costs at most one step, and
// while the box keeps its size it only shrinks, when what is on the floor
// no longer fits: people arriving rarely zoom the floor, and never back and
// forth. Shared by the React Floor and mountFloor.

import {
  computeFloorLayout,
  type FloorAgent,
  type FloorInput,
  type FloorOrientation,
} from './layout';

/** Stand-ins for the people who may yet arrive. */
const SPARE: FloorAgent = { identifier: '', profile: '', backend: '', state: 'queued' };

/** `input` with one more at the help desk and two more in the lobby. */
export function withSpare(input: FloorInput): FloorInput {
  return { ...input, help: [...input.help, SPARE], lobby: [...input.lobby, SPARE, SPARE] };
}

/** The largest zoom (1..4 per CSS pixel) at which `w` floor pixels fit in `devW` device pixels. */
export function fitZoom(devW: number, w: number, dpr: number): number {
  return Math.max(1, Math.min(Math.round(4 * dpr), Math.floor(devW / w)));
}

/** What the zoom was chosen for, and the zoom. */
export interface Zoom {
  boxW: number;
  dpr: number;
  orient: FloorOrientation;
  dev: number;
}

/**
 * The zoom for `input` in a box `boxW` CSS pixels wide, given the last one
 * (`prev`, or null): chosen afresh when the box, the pixel ratio or the
 * orientation changed, else kept unless the floor no longer fits. 0 while
 * the box has no width yet.
 */
export function nextZoom(
  prev: Zoom | null,
  input: FloorInput,
  boxW: number,
  dpr: number,
  orient: FloorOrientation,
): Zoom {
  const same = prev?.boxW === boxW && prev.dpr === dpr && prev.orient === orient;
  if (boxW <= 0) return same && prev.dev === 0 ? prev : { boxW, dpr, orient, dev: 0 };
  const devW = boxW * dpr;
  const base = computeFloorLayout(input, 0, orient).w;
  if (!prev || !same) {
    const roomy = computeFloorLayout(withSpare(input), 0, orient).w;
    return {
      boxW,
      dpr,
      orient,
      dev: Math.max(fitZoom(devW, roomy, dpr), fitZoom(devW, base, dpr) - 1),
    };
  }
  const fits = fitZoom(devW, base, dpr);
  return fits < prev.dev ? { ...prev, dev: fits } : prev;
}
