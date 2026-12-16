import { useSyncExternalStore } from 'react';

// One animation clock for every pixel person on the page: two frames at
// 2.5 fps, started by the first subscriber and stopped by the last. With
// reduced motion the frame stays 0 (still sprites, bubbles kept).
const FRAME_MS = 400;
let frame = 0;
let timer: ReturnType<typeof setInterval> | null = null;
const listeners = new Set<() => void>();

export function reducedMotion(): boolean {
  // jsdom and some embedded views have no matchMedia: animate there.
  try {
    return window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  } catch {
    return false;
  }
}

function subscribe(cb: () => void): () => void {
  listeners.add(cb);
  if (!timer && !reducedMotion()) {
    timer = setInterval(() => {
      frame++;
      for (const l of listeners) l();
    }, FRAME_MS);
  }
  return () => {
    listeners.delete(cb);
    if (listeners.size === 0 && timer) {
      clearInterval(timer);
      timer = null;
    }
  };
}

export function useCrewFrame(): number {
  return useSyncExternalStore(
    subscribe,
    () => frame,
    () => 0,
  );
}
