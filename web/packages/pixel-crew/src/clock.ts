// One clock for every pixel person and scene on the page. Sprites step at
// 2.5 frames a second; scenes (the Floor) get up to 30 frames a second.
// With only sprites listening it is a 400 ms interval (no per-frame
// wake-ups); a scene switches it to requestAnimationFrame. It stops when
// nobody listens, while the page is hidden, and under reduced motion
// (sprites then stay on frame 0 and scenes get one frame).

export const SPRITE_MS = 400;
export const SCENE_MS = 33;

type SpriteListener = (frame: number) => void;
type SceneListener = (now: number, dt: number) => void;

const sprites = new Set<SpriteListener>();
const scenes = new Set<SceneListener>();
let frame = 0;
let interval: ReturnType<typeof setInterval> | null = null;
let raf = 0;
let lastSprite = 0;
let lastScene = 0;
let watching = false;

/** The user asked for less motion (or the page cannot tell). */
export function reducedMotion(): boolean {
  try {
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  } catch {
    return false;
  }
}

function hidden(): boolean {
  return typeof document !== 'undefined' && document.hidden;
}

function stepSprites() {
  frame++;
  for (const l of sprites) l(frame);
}

function loop(now: number) {
  raf = requestAnimationFrame(loop);
  if (now - lastSprite >= SPRITE_MS) {
    lastSprite = now;
    stepSprites();
  }
  if (now - lastScene >= SCENE_MS - 1) {
    const dt = Math.min(100, now - lastScene);
    lastScene = now;
    for (const l of scenes) l(now, dt);
  }
}

function stop() {
  if (interval) clearInterval(interval);
  interval = null;
  if (raf && typeof cancelAnimationFrame !== 'undefined') cancelAnimationFrame(raf);
  raf = 0;
}

/** Starts, switches or stops the timer to match the listeners. */
function schedule() {
  stop();
  if (hidden() || reducedMotion()) return;
  if (scenes.size > 0 && typeof requestAnimationFrame !== 'undefined') {
    lastSprite = lastScene = performance.now();
    raf = requestAnimationFrame(loop);
  } else if (sprites.size > 0) {
    interval = setInterval(stepSprites, SPRITE_MS);
  }
}

function watch() {
  if (watching || typeof document === 'undefined') return;
  watching = true;
  document.addEventListener('visibilitychange', schedule);
  try {
    window.matchMedia('(prefers-reduced-motion: reduce)').addEventListener('change', () => {
      if (reducedMotion()) frame = 0;
      for (const l of sprites) l(frame);
      schedule();
    });
  } catch {
    // No matchMedia (tests, old embeds): motion stays on.
  }
}

/** The current sprite frame (0 under reduced motion). */
export function spriteFrame(): number {
  return reducedMotion() ? 0 : frame;
}

/** Calls `cb` on every sprite step; returns the unsubscribe. */
export function onSpriteFrame(cb: SpriteListener): () => void {
  watch();
  sprites.add(cb);
  if (sprites.size === 1 && scenes.size === 0) schedule();
  return () => {
    sprites.delete(cb);
    if (sprites.size === 0 && scenes.size === 0) stop();
  };
}

/** Calls `cb(now, dt)` up to 30 times a second; returns the unsubscribe. */
export function onSceneFrame(cb: SceneListener): () => void {
  watch();
  scenes.add(cb);
  if (scenes.size === 1) schedule();
  return () => {
    scenes.delete(cb);
    if (scenes.size === 0) schedule();
  };
}
