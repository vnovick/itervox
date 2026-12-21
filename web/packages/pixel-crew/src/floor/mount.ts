// The Floor without React: mountFloor puts the two canvases and the
// overlay into a host element and keeps them drawn the way the React Floor
// does: the same desks, zoom, motion, cues and effects, the shared clock,
// nothing drawn while off screen, one still frame under reduced motion.
// For pages without React (the itervox.dev landing page) and the
// <itervox-floor> element.

import { onSceneFrame, reducedMotion } from '../clock';
import { PERSON_W } from '../sprite';
import { observeVisibility } from '../visible';
import { newEffects } from './effects';
import {
  computeFloorLayout,
  keepDesks,
  type FloorInput,
  type FloorLayout,
  type FloorOrientation,
  type FloorPerson,
} from './layout';
import { collapse, newMotion, playCue, retarget, step, type FloorCue, type Placed } from './motion';
import { drawBackground, drawForeground, newSceneCache } from './scene';
import { nextZoom, type Zoom } from './zoom';

/** Under this many CSS pixels wide, `orientation: 'auto'` is portrait. */
export const PORTRAIT_BELOW = 600;
/** A longer gap between two frames means the floor was hidden: the backlog collapses. */
export const BACKLOG_MS = 1500;
/** Fog, scanlines and vignette over the canvases, composited by the browser. */
export const OVERLAY_BACKGROUND = [
  'linear-gradient(to bottom, transparent 55%, rgba(124, 58, 237, 0.09))',
  'repeating-linear-gradient(to bottom, rgba(0, 0, 0, 0.13) 0, rgba(0, 0, 0, 0.13) 1px, transparent 1px, transparent 3px)',
  'radial-gradient(ellipse at center, transparent 45%, rgba(0, 0, 0, 0.62) 100%)',
].join(', ');

export function devicePixelRatio(): number {
  return typeof window === 'undefined' ? 1 : Math.max(1, window.devicePixelRatio || 1);
}

/** The canvas's default accessible name: how many agents are on the floor. */
export function floorLabel(agents: number): string {
  return `The floor: ${String(agents)} ${agents === 1 ? 'agent' : 'agents'}.`;
}

/** The orientation `wanted` resolves to in a box `boxW` CSS pixels wide. */
export function orientationFor(
  wanted: 'auto' | FloorOrientation | undefined,
  boxW: number,
): FloorOrientation {
  if (wanted && wanted !== 'auto') return wanted;
  return boxW > 0 && boxW < PORTRAIT_BELOW ? 'portrait' : 'landscape';
}

/** The person drawn under the pointer at (clientX, clientY) on a canvas showing `layout`. */
export function personAt(
  placed: readonly Placed[],
  layout: FloorLayout,
  rect: { left: number; top: number; width: number; height: number },
  clientX: number,
  clientY: number,
): FloorPerson | null {
  const x = ((clientX - rect.left) / rect.width) * layout.w;
  const y = ((clientY - rect.top) / rect.height) * layout.h;
  return (
    placed.find(
      (pl) =>
        pl.alpha === 1 && x >= pl.x - 2 && x <= pl.x + PERSON_W && y >= pl.y - 8 && y <= pl.y + 26,
    )?.p ?? null
  );
}

export interface FloorViewOptions {
  /** 'auto' (default) is portrait under PORTRAIT_BELOW CSS pixels wide, else landscape. */
  orientation?: 'auto' | FloorOrientation;
  /** Accessible description of the canvas (default: how many agents are on it). */
  label?: string;
  /** A person was clicked. */
  onSelect?: (identifier: string) => void;
}

/** A mounted Floor. */
export interface FloorView {
  /** Who is where now: people walk to their new places. */
  update(input: FloorInput): void;
  /**
   * Plays cues (motion.ts): each id once, in id order. Skipped while the
   * floor is off screen and under reduced motion.
   */
  play(cues: readonly FloorCue[]): void;
  /** Stops drawing and removes what mountFloor added to the host. */
  destroy(): void;
}

/** Mounts a Floor showing `input` at the end of `host`. */
export function mountFloor(
  host: HTMLElement,
  input: FloorInput,
  opts: FloorViewOptions = {},
): FloorView {
  const doc = host.ownerDocument;
  const box = doc.createElement('div');
  box.style.overflowX = 'auto';
  box.setAttribute('data-testid', 'pixel-floor');
  const stage = doc.createElement('div');
  stage.style.position = 'relative';
  const bg = doc.createElement('canvas');
  bg.setAttribute('aria-hidden', 'true');
  Object.assign(bg.style, { position: 'absolute', inset: '0', imageRendering: 'pixelated' });
  const fg = doc.createElement('canvas');
  fg.setAttribute('role', 'img');
  Object.assign(fg.style, {
    position: 'relative',
    display: 'block',
    imageRendering: 'pixelated',
    cursor: opts.onSelect ? 'pointer' : 'default',
  });
  const overlay = doc.createElement('div');
  overlay.setAttribute('aria-hidden', 'true');
  Object.assign(overlay.style, {
    position: 'absolute',
    inset: '0',
    pointerEvents: 'none',
    background: OVERLAY_BACKGROUND,
  });
  stage.append(bg, fg, overlay);
  box.append(stage);
  host.append(box);

  const motion = newMotion();
  const fx = newEffects();
  const cache = newSceneCache();
  const bctx = bg.getContext('2d');
  const fctx = fg.getContext('2d');
  let given = input;
  let desks: ReadonlyMap<string, number> = new Map();
  let zoom: Zoom | null = null;
  let layout: FloorLayout | null = null;
  let dev = 1;
  let boxW = -1;
  let placed: Placed[] = [];
  let visible = true;
  let lastNow: number | null = null;
  let played = -Infinity;
  let stopFrames: (() => void) | null = null;
  let gone = false;

  const paint = (now: number, dt: number) => {
    if (!bctx || !fctx || !layout) return;
    // Back from a hidden tab or from off screen: jump to the end state.
    if (lastNow !== null && now - lastNow > BACKLOG_MS) collapse(motion, fx);
    lastNow = now;
    placed = step(motion, dt, { fx, now });
    drawBackground(bctx, layout, dev, now, cache);
    drawForeground(fctx, layout, dev, now, placed, null, cache, fx);
  };

  /** Draws now, then on the shared clock while on screen; once under reduced motion. */
  const run = () => {
    stopFrames?.();
    stopFrames = null;
    if (gone) return;
    cache.bgKey = '';
    if (reducedMotion()) {
      paint(0, 1e9);
      return;
    }
    paint(performance.now(), 0);
    if (visible) stopFrames = onSceneFrame(paint);
  };

  const relayout = () => {
    // People keep their desk when someone else leaves.
    const kept = keepDesks(desks, given.local, given.slots);
    desks = kept.desks;
    const shown: FloorInput = { ...given, local: kept.local };
    boxW = box.clientWidth;
    const dpr = devicePixelRatio();
    const orient = orientationFor(opts.orientation, boxW);
    zoom = nextZoom(zoom, shown, boxW, dpr, orient);
    dev = zoom.dev > 0 ? zoom.dev : Math.round(3 * dpr);
    layout = computeFloorLayout(shown, boxW > 0 ? (boxW * dpr) / dev : 0, orient);
    const w = layout.w * dev;
    const h = layout.h * dev;
    if (fg.width !== w || fg.height !== h) {
      bg.width = fg.width = w;
      bg.height = fg.height = h;
    }
    const cssW = `${String(w / dpr)}px`;
    const cssH = `${String(h / dpr)}px`;
    for (const el of [stage, bg, fg]) {
      el.style.width = cssW;
      el.style.height = cssH;
    }
    fg.setAttribute('aria-label', opts.label ?? floorLabel(layout.people.length));
    fg.dataset.orientation = layout.orientation;
    retarget(motion, layout);
    run();
  };

  const onClick = (e: MouseEvent) => {
    if (!layout) return;
    const p = personAt(placed, layout, fg.getBoundingClientRect(), e.clientX, e.clientY);
    if (p) opts.onSelect?.(p.identifier);
  };
  if (opts.onSelect) fg.addEventListener('click', onClick);

  relayout();
  const stopVisible = observeVisibility(fg, (on) => {
    if (on === visible) return;
    visible = on;
    run();
  });
  // Only a new width matters: the height follows from it.
  const ro =
    typeof ResizeObserver === 'undefined'
      ? null
      : new ResizeObserver(() => {
          if (box.clientWidth !== boxW) relayout();
        });
  ro?.observe(box);

  return {
    update(next) {
      given = next;
      relayout();
    },
    play(cues) {
      const fresh = cues.filter((c) => c.id > played).sort((a, b) => a.id - b.id);
      if (fresh.length === 0) return;
      played = fresh[fresh.length - 1].id;
      if (!visible || reducedMotion()) return;
      const now = performance.now();
      for (const c of fresh) playCue(motion, c, fx, now);
    },
    destroy() {
      gone = true;
      stopFrames?.();
      stopFrames = null;
      stopVisible();
      ro?.disconnect();
      fg.removeEventListener('click', onClick);
      box.remove();
    },
  };
}
