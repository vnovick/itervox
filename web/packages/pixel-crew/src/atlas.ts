// The sprite atlas: every (look, state, frame, bubble) is turned into a
// 1× bitmap once and then only copied with drawImage, scaled with nearest
// neighbour. Frames whose pixels match share one bitmap (an idle person has
// one image for all 24 frames), so a still person never redraws and memory
// stays small: a 30×24 bitmap is ~3 KB, and the cache is bounded.

import {
  FRAME_PERIOD,
  HELPER_H,
  HELPER_W,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  crewSprite,
  helperSprite,
  identityKey,
  type BubbleStyle,
  type CrewIdentity,
  type CrewState,
  type Grid,
  type IconKey,
} from './sprite';
import { context2d, makeSurface, type Surface } from './surface';

export type { Surface } from './surface';

export interface SpriteSpec {
  identity: CrewIdentity;
  state: CrewState;
  /** Draw the state bubble (adds columns 18..29). */
  bubble: boolean;
  style?: BubbleStyle;
  /** Show this icon in the bubble instead of the state's (null: none). */
  icon?: IconKey | null;
}

type SurfaceFactory = (w: number, h: number) => Surface | null;

/** FNV-1a over the grid's colours, so identical frames share a bitmap. */
function gridHash(g: Grid, width: number): number {
  let h = 2166136261;
  for (let y = 0; y < SPRITE_H; y++)
    for (let x = 0; x < width; x++) {
      const c = g[y][x];
      if (!c) {
        h = Math.imul(h ^ 0, 16777619);
        continue;
      }
      for (let i = 1; i < c.length; i++) h = Math.imul(h ^ c.charCodeAt(i), 16777619);
      h = Math.imul(h ^ 35, 16777619);
    }
  return h >>> 0;
}

export class SpriteAtlas {
  private readonly byFrame = new Map<string, Surface | null>();
  private readonly byPixels = new Map<number, Surface>();
  private readonly animated = new Map<string, boolean>();
  private readonly helpers = new Map<string, Surface | null>();

  constructor(
    private factory: SurfaceFactory = makeSurface,
    /** Bound on cached frames; the oldest tenth goes when it is passed. */
    private readonly max = 4000,
  ) {}

  /** Swap the canvas factory (tests, workers). Clears the cache. */
  setFactory(factory: SurfaceFactory): void {
    this.factory = factory;
    this.clear();
  }

  clear(): void {
    this.byFrame.clear();
    this.byPixels.clear();
    this.animated.clear();
    this.helpers.clear();
  }

  get size(): number {
    return this.byPixels.size;
  }

  private specKey(spec: SpriteSpec): string {
    const icon = spec.icon === undefined ? '' : `|i:${spec.icon ?? 'none'}`;
    return `${identityKey(spec.identity)}|${spec.state}|${spec.bubble ? 'b' : '-'}|${spec.style ?? 'paper'}${icon}`;
  }

  /** The bitmap for `spec` on animation frame `frame` (null without a canvas). */
  get(spec: SpriteSpec, frame: number): Surface | null {
    const f = ((frame % FRAME_PERIOD) + FRAME_PERIOD) % FRAME_PERIOD;
    const key = `${this.specKey(spec)}|${String(f)}`;
    const hit = this.byFrame.get(key);
    if (hit !== undefined) return hit;
    const width = spec.bubble ? SPRITE_W : PERSON_W;
    const g = crewSprite(spec.identity, spec.state, f, spec.bubble, spec.style, spec.icon);
    const h = gridHash(g, width);
    let surface = this.byPixels.get(h) ?? null;
    if (!surface) {
      surface = this.factory(width, SPRITE_H);
      const ctx = context2d(surface);
      if (surface && ctx) {
        for (let y = 0; y < SPRITE_H; y++)
          for (let x = 0; x < width; x++) {
            const c = g[y][x];
            if (!c) continue;
            ctx.fillStyle = c;
            ctx.fillRect(x, y, 1, 1);
          }
        this.byPixels.set(h, surface);
      } else surface = null;
    }
    if (this.byFrame.size >= this.max) this.evict();
    this.byFrame.set(key, surface);
    return surface;
  }

  /** The bitmap of `identity`'s sub-agent hologram on frame `frame` (period 2). */
  helper(identity: CrewIdentity, frame: number): Surface | null {
    const f = ((frame % 2) + 2) % 2;
    const key = `${identityKey(identity)}|${String(f)}`;
    const hit = this.helpers.get(key);
    if (hit !== undefined) return hit;
    const g = helperSprite(identity, f);
    let surface = this.factory(HELPER_W, HELPER_H);
    const ctx = context2d(surface);
    if (surface && ctx) {
      for (let y = 0; y < HELPER_H; y++)
        for (let x = 0; x < HELPER_W; x++) {
          const c = g[y][x];
          if (!c) continue;
          ctx.fillStyle = c;
          ctx.fillRect(x, y, 1, 1);
        }
    } else surface = null;
    if (this.helpers.size >= 512) this.helpers.clear();
    this.helpers.set(key, surface);
    return surface;
  }

  /** Whether `spec` changes between frames (an idle person does not). */
  isAnimated(spec: SpriteSpec): boolean {
    const key = this.specKey(spec);
    const hit = this.animated.get(key);
    if (hit !== undefined) return hit;
    const width = spec.bubble ? SPRITE_W : PERSON_W;
    const first = gridHash(
      crewSprite(spec.identity, spec.state, 0, spec.bubble, spec.style, spec.icon),
      width,
    );
    let moves = false;
    for (let f = 1; f < FRAME_PERIOD && !moves; f++)
      moves =
        gridHash(
          crewSprite(spec.identity, spec.state, f, spec.bubble, spec.style, spec.icon),
          width,
        ) !== first;
    this.animated.set(key, moves);
    return moves;
  }

  private evict(): void {
    let n = Math.ceil(this.max / 10);
    for (const k of this.byFrame.keys()) {
      this.byFrame.delete(k);
      if (--n <= 0) break;
    }
    // Bitmaps no frame points at any more go too.
    const live = new Set(this.byFrame.values());
    for (const [h, s] of this.byPixels) if (!live.has(s)) this.byPixels.delete(h);
  }
}

/** The shared atlas every avatar and floor draws from. */
export const spriteAtlas = new SpriteAtlas();

/**
 * Draws `spec` at (x, y) on `ctx`, `scale` device pixels per sprite pixel.
 * The caller keeps imageSmoothingEnabled off.
 */
export function drawSprite(
  ctx: CanvasRenderingContext2D,
  spec: SpriteSpec,
  frame: number,
  x: number,
  y: number,
  scale: number,
): void {
  const surface = spriteAtlas.get(spec, frame);
  if (!surface) return;
  const w = spec.bubble ? SPRITE_W : PERSON_W;
  ctx.drawImage(surface, 0, 0, w, SPRITE_H, x, y, w * scale, SPRITE_H * scale);
}

/**
 * Draws `identity`'s sub-agent hologram (HELPER_W × HELPER_H sprite pixels)
 * at (x, y) on `ctx`, `scale` device pixels per sprite pixel.
 */
export function drawHelper(
  ctx: CanvasRenderingContext2D,
  identity: CrewIdentity,
  frame: number,
  x: number,
  y: number,
  scale: number,
): void {
  const surface = spriteAtlas.helper(identity, frame);
  if (!surface) return;
  ctx.drawImage(surface, 0, 0, HELPER_W, HELPER_H, x, y, HELPER_W * scale, HELPER_H * scale);
}
