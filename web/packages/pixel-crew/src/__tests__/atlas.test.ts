import { afterEach, describe, expect, it, vi } from 'vitest';
import { SpriteAtlas } from '../atlas';
import { animateAgent, animatedCount } from '../animator';
import { FRAME_PERIOD, crewIdentity } from '../sprite';
import { spriteAtlas } from '../atlas';

/** A stand-in canvas that counts what is drawn on it. */
function fakeSurface(w: number, h: number) {
  const calls = { fillRect: 0, drawImage: 0, clearRect: 0 };
  const ctx = {
    fillStyle: '',
    imageSmoothingEnabled: true,
    fillRect: () => {
      calls.fillRect++;
    },
    drawImage: () => {
      calls.drawImage++;
    },
    clearRect: () => {
      calls.clearRect++;
    },
  };
  return { width: w, height: h, calls, getContext: () => ctx };
}

const spec = (state: 'running' | 'idle' | 'paused', bubble = true) => ({
  identity: crewIdentity('reviewer', 'codex'),
  state,
  bubble,
});

describe('SpriteAtlas', () => {
  it('builds a frame once and serves it from the cache after', () => {
    const made: ReturnType<typeof fakeSurface>[] = [];
    const atlas = new SpriteAtlas((w, h) => {
      const s = fakeSurface(w, h);
      made.push(s);
      return s as unknown as HTMLCanvasElement;
    });
    const a = atlas.get(spec('running'), 0);
    expect(a).not.toBeNull();
    expect(atlas.get(spec('running'), 0)).toBe(a);
    // Frame f and f + FRAME_PERIOD are the same image.
    expect(atlas.get(spec('running'), FRAME_PERIOD)).toBe(a);
    expect(made).toHaveLength(1);
  });

  it('shares one bitmap between identical frames: a still person is one image', () => {
    let made = 0;
    const atlas = new SpriteAtlas((w, h) => {
      made++;
      return fakeSurface(w, h) as unknown as HTMLCanvasElement;
    });
    const first = atlas.get(spec('paused', false), 0);
    for (let f = 1; f < FRAME_PERIOD; f++) expect(atlas.get(spec('paused', false), f)).toBe(first);
    expect(made).toBe(1);
    expect(atlas.isAnimated(spec('paused', false))).toBe(false);
    expect(atlas.isAnimated(spec('running'))).toBe(true);
  });

  it('stays within its bound', () => {
    const atlas = new SpriteAtlas((w, h) => fakeSurface(w, h) as unknown as HTMLCanvasElement, 30);
    for (let i = 0; i < 40; i++)
      atlas.get(
        { identity: crewIdentity(`p${String(i)}`, 'claude'), state: 'idle', bubble: false },
        0,
      );
    expect(atlas.size).toBeLessThanOrEqual(30);
  });

  it('draws nothing (and does not throw) without a canvas', () => {
    const atlas = new SpriteAtlas(() => null);
    expect(atlas.get(spec('running'), 0)).toBeNull();
  });
});

describe('animateAgent', () => {
  afterEach(() => {
    vi.useRealTimers();
    spriteAtlas.setFactory((w, h) => fakeSurface(w, h) as unknown as HTMLCanvasElement);
  });

  it('draws a still person once, and animates a moving one only when its image changes', () => {
    vi.useFakeTimers();
    spriteAtlas.setFactory((w, h) => fakeSurface(w, h) as unknown as HTMLCanvasElement);
    const still = fakeSurface(36, 48);
    const busy = fakeSurface(60, 48);
    const a = animateAgent(still as unknown as HTMLCanvasElement, spec('paused', false));
    const b = animateAgent(busy as unknown as HTMLCanvasElement, spec('running'));
    expect(still.calls.drawImage).toBe(1);
    expect(busy.calls.drawImage).toBe(1);
    expect(animatedCount()).toBe(1);
    vi.advanceTimersByTime(400 * FRAME_PERIOD);
    expect(still.calls.drawImage).toBe(1); // never redrawn
    expect(busy.calls.drawImage).toBeGreaterThan(1);
    expect(busy.calls.drawImage).toBeLessThanOrEqual(1 + FRAME_PERIOD);
    b.dispose();
    a.dispose();
    expect(animatedCount()).toBe(0);
  });
});

describe('helper holograms', () => {
  it('caches one bitmap per agent and scanline phase', () => {
    const made: number[] = [];
    const atlas = new SpriteAtlas((w, h) => {
      made.push(w * 100 + h);
      return fakeSurface(w, h) as unknown as HTMLCanvasElement;
    });
    const id = crewIdentity('implementer', 'claude');
    const a = atlas.helper(id, 0);
    expect(atlas.helper(id, 2)).toBe(a);
    expect(atlas.helper(id, 1)).not.toBe(a);
    expect(atlas.helper(crewIdentity('reviewer', 'codex'), 0)).not.toBe(a);
    expect(made).toEqual([710, 710, 710]);
  });
});
