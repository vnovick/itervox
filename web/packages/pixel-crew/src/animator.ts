// Animates avatar canvases without a framework: every registered canvas is
// redrawn from the atlas on the shared sprite clock, but only while it is
// on screen, only if its state moves at all, and only when its bitmap
// actually changes (one clearRect and one drawImage). React (or anything
// else) mounts the canvas and calls register / update / dispose; nothing
// re-renders on a tick.

import { spriteAtlas, type SpriteSpec, type Surface } from './atlas';
import { onSpriteFrame, spriteFrame } from './clock';
import { PERSON_W, SPRITE_H, SPRITE_W } from './sprite';
import { observeVisibility } from './visible';

interface Entry {
  canvas: HTMLCanvasElement;
  ctx: CanvasRenderingContext2D | null;
  spec: SpriteSpec;
  animated: boolean;
  visible: boolean;
  drawn: Surface | null | undefined;
  stopObserving: () => void;
}

const entries = new Set<Entry>();
let unsubscribe: (() => void) | null = null;

function draw(e: Entry, frame: number) {
  const surface = spriteAtlas.get(e.spec, frame);
  if (surface === e.drawn) return;
  e.drawn = surface;
  const ctx = e.ctx;
  if (!ctx) return;
  ctx.clearRect(0, 0, e.canvas.width, e.canvas.height);
  if (!surface) return;
  ctx.imageSmoothingEnabled = false;
  const w = e.spec.bubble ? SPRITE_W : PERSON_W;
  ctx.drawImage(surface, 0, 0, w, SPRITE_H, 0, 0, e.canvas.width, e.canvas.height);
}

function tick(frame: number) {
  for (const e of entries) if (e.animated && e.visible) draw(e, frame);
}

function syncClock() {
  let need = false;
  for (const e of entries)
    if (e.animated) {
      need = true;
      break;
    }
  if (need && !unsubscribe) unsubscribe = onSpriteFrame(tick);
  else if (!need && unsubscribe) {
    unsubscribe();
    unsubscribe = null;
  }
}

export interface AgentHandle {
  update(spec: SpriteSpec): void;
  dispose(): void;
}

/**
 * Keeps `canvas` showing `spec`, animated. The canvas's own width and height
 * set the scale (the sprite is drawn to fill them).
 */
export function animateAgent(canvas: HTMLCanvasElement, spec: SpriteSpec): AgentHandle {
  let ctx: CanvasRenderingContext2D | null;
  try {
    ctx = canvas.getContext('2d');
  } catch {
    ctx = null;
  }
  const e: Entry = {
    canvas,
    ctx,
    spec,
    animated: spriteAtlas.isAnimated(spec),
    visible: true,
    drawn: undefined,
    stopObserving: () => undefined,
  };
  entries.add(e);
  e.stopObserving = observeVisibility(canvas, (visible) => {
    e.visible = visible;
    if (visible) draw(e, spriteFrame());
  });
  draw(e, spriteFrame());
  syncClock();
  return {
    update(next) {
      e.spec = next;
      e.animated = spriteAtlas.isAnimated(next);
      e.drawn = undefined;
      draw(e, spriteFrame());
      syncClock();
    },
    dispose() {
      e.stopObserving();
      entries.delete(e);
      syncClock();
    },
  };
}

/** How many canvases are animated right now (for tests and diagnostics). */
export function animatedCount(): number {
  let n = 0;
  for (const e of entries) if (e.animated) n++;
  return n;
}
