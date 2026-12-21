// Paints one frame of the Floor: the cached layers (layers.ts) copied with
// drawImage, the moving parts (ambient.ts) on top, the people from the
// sprite atlas, and the overlay last. A frame costs a handful of image
// copies plus a few hundred small rectangles; no blur, no per-pixel work.
// Pure drawing: the caller owns time, positions and the canvas.

import { drawHelper, drawSprite } from '../atlas';
import { HOLO, crewIdentity, visorFor, type CrewIdentity } from '../sprite';
import {
  drawBreath,
  drawDeskStrip,
  drawDoors,
  drawDrone,
  drawHallLife,
  drawHelpDesk,
  drawLegs,
  drawLitDesk,
  drawLobbyLife,
  drawRacks,
  drawSkyLife,
} from './ambient';
import { drawEffects, type Effects } from './effects';
import { drawCarry, drawMail } from './items';
import {
  NEON,
  drawDeskFront,
  glowBlob,
  labelBitmap,
  lampBlob,
  layersFor,
  sayBitmap,
  skyFor,
  tickerBitmap,
  type Layers,
} from './layers';
import type { FloorLayout } from './layout';
import type { Placed } from './motion';
import { flicker, makePainter, noise, type Painter } from './paint';

export type { Placed } from './motion';

/** Cached bitmaps and identities kept between frames of one floor. */
export interface SceneCache {
  layers: Layers | null;
  identities: Map<string, CrewIdentity>;
  /** What the background canvas last showed (drawBackground). */
  bgKey: string;
  bgSlot: number;
}

export function newSceneCache(): SceneCache {
  return { layers: null, identities: new Map(), bgKey: '', bgSlot: -1 };
}

function identityOf(cache: SceneCache, p: Placed['p']): CrewIdentity {
  const key = `${p.profile}|${p.backend}|${p.identifier}`;
  let id = cache.identities.get(key);
  if (!id) {
    if (cache.identities.size > 500) cache.identities.clear();
    id = crewIdentity(p.profile, p.backend, p.identifier);
    cache.identities.set(key, id);
  }
  return id;
}

/**
 * The static background (floors, furniture, the sky's skyline) into `ctx`,
 * only when it changed: new rooms, a new scale, or the windows' 2.5 s
 * switch. Returns whether it drew. With a canvas of its own under the
 * foreground, this is the only full-size drawing a floor does.
 */
export function drawBackground(
  ctx: CanvasRenderingContext2D,
  L: FloorLayout,
  s: number,
  t: number,
  cache: SceneCache,
): boolean {
  const layers = layersFor(cache.layers, L, s);
  cache.layers = layers;
  const slot = Math.floor(t / 2500);
  if (cache.bgKey === layers.key && cache.bgSlot === slot) return false;
  ctx.imageSmoothingEnabled = false;
  ctx.globalAlpha = 1;
  if (cache.bgKey !== layers.key) {
    ctx.clearRect(0, 0, L.w * s, L.h * s);
    if (layers.base) ctx.drawImage(layers.base, 0, 0);
  }
  const sky = skyFor(layers, L, s, t);
  if (sky) ctx.drawImage(sky, 0, 0);
  cache.bgKey = layers.key;
  cache.bgSlot = slot;
  return true;
}

/**
 * Everything that moves, on a transparent canvas over the background:
 * the sky's life, flickering neon, doors, desks, people, labels, the drone,
 * and the bursts in `fx` (effects.ts).
 */
export function drawForeground(
  ctx: CanvasRenderingContext2D,
  L: FloorLayout,
  s: number,
  t: number,
  placed: readonly Placed[],
  focus: string | null,
  cache: SceneCache,
  fx?: Effects,
): void {
  ctx.clearRect(0, 0, L.w * s, L.h * s);
  paintMoving(ctx, L, s, t, placed, focus, cache, fx);
}

/**
 * The whole frame on one canvas: background, the moving parts and the
 * overlay (fog, scanlines, vignette). Simplest to host; the Floor component
 * uses drawBackground + drawForeground on two canvases and CSS for the
 * overlay instead, which is cheaper.
 */
export function drawScene(
  ctx: CanvasRenderingContext2D,
  L: FloorLayout,
  s: number,
  t: number,
  placed: readonly Placed[],
  focus: string | null,
  cache: SceneCache,
  fx?: Effects,
): void {
  const layers = layersFor(cache.layers, L, s);
  cache.layers = layers;
  ctx.imageSmoothingEnabled = false;
  ctx.globalAlpha = 1;
  if (layers.base) ctx.drawImage(layers.base, 0, 0);
  const sky = skyFor(layers, L, s, t);
  if (sky) ctx.drawImage(sky, 0, 0);
  paintMoving(ctx, L, s, t, placed, focus, cache, fx);
  if (layers.overlay) ctx.drawImage(layers.overlay, 0, 0);
}

function paintMoving(
  ctx: CanvasRenderingContext2D,
  L: FloorLayout,
  s: number,
  t: number,
  placed: readonly Placed[],
  focus: string | null,
  cache: SceneCache,
  fx?: Effects,
): void {
  const layers = layersFor(cache.layers, L, s);
  cache.layers = layers;
  const P = makePainter(ctx, s);
  const frame = Math.floor(t / 400);
  ctx.imageSmoothingEnabled = false;
  ctx.globalAlpha = 1;
  ctx.shadowBlur = 0;
  drawSkyLife(P, L, t);
  // Neon tubes and signs, each flickering on its own.
  layers.neon.forEach((n, i) => {
    if (!n.surface) return;
    ctx.globalAlpha = flicker(t, i + 1);
    ctx.drawImage(n.surface, (n.room.x - n.pad) * s, (n.room.y - n.pad) * s);
  });
  ctx.globalAlpha = 1;

  drawHallLife(P, L, t, lampBlob(layers, s));
  drawDoors(P, L, placed, (k) => NEON[k as keyof typeof NEON]);

  // The billboard and its ticker.
  const bb = L.billboard;
  if (bb && layers.billboard) {
    ctx.globalAlpha = flicker(t, 7);
    ctx.drawImage(layers.billboard, bb.x * s, bb.y * s);
    ctx.globalAlpha = 1;
    const seated = placed.filter((pl) => pl.p.seated).length;
    const tick = tickerBitmap(
      layers,
      `${String(seated)} AT DESKS  //  ${String(placed.length - seated)} WAITING  //  `,
      s,
    );
    if (tick.surface && tick.w > 0) {
      ctx.save();
      ctx.beginPath();
      ctx.rect((bb.x + 8) * s, (bb.y + bb.h - 18) * s, (bb.w - 16) * s, 8 * s);
      ctx.clip();
      const span = tick.w;
      const run = ((t / 1000) * 18 * s) % span;
      for (let k = 0; k * span < (bb.w - 16) * s + span; k++)
        ctx.drawImage(tick.surface, (bb.x + 8) * s - run + k * span, (bb.y + bb.h - 17) * s);
      ctx.restore();
    }
  }

  drawRacks(P, L, t);

  // Desks light up once their occupant has sat down.
  const lit = new Map<string, string>();
  for (const d of L.desks) {
    if (!d.glow) continue;
    const sat = placed.some((pl) => pl.p.seated && !pl.walking && pl.p.x === d.x && pl.p.y === d.y);
    if (sat) {
      lit.set(`${String(d.x)},${String(d.y)}`, d.glow);
      drawLitDesk(P, d.x, d.y, d.glow, t);
    }
  }
  drawHelpDesk(P, L, placed, t);
  drawLobbyLife(P, L, placed, t);

  // People, back to front: ground glow, sprite, visor bloom, legs.
  const sorted = [...placed].sort((a, b) => a.y - b.y);
  for (const pl of sorted) {
    const { p } = pl;
    const visor = visorFor(p.backend);
    const seat = pl.seated;
    const bob = pl.walking
      ? Math.floor(t / 140) % 2
      : !seat && Math.floor(t / 900 + noise(p.identifier.length)) % 3 === 0
        ? -1
        : 0;
    ctx.globalAlpha = pl.alpha;
    const blob = glowBlob(layers, visor, s);
    if (blob) ctx.drawImage(blob, (pl.x - 7) * s, (pl.y + 2) * s);
    drawSprite(
      ctx,
      {
        identity: identityOf(cache, p),
        state: p.state,
        bubble: true,
        style: 'neon',
        // A cue's icon stands in for the state's while it lasts.
        icon: pl.say?.icon,
      },
      frame,
      (pl.x - 2) * s,
      (pl.y - 8 + bob) * s,
      s,
    );
    ctx.globalAlpha = pl.alpha * 0.35;
    P.R(pl.x + 2, pl.y + 2 + bob, 10, 2, visor);
    ctx.globalAlpha = pl.alpha;
    if (!seat) drawLegs(P, pl, t, bob);
    // Held at the side while standing; on the desk top while seated.
    if (pl.carry) drawCarry(P, pl.carry, pl.x + (seat ? 16 : 13), pl.y + (seat ? 11 : 8) + bob);
    ctx.globalAlpha = 1;
  }

  // Desk fronts over seated legs, with the strip of a lit desk.
  for (const d of L.desks) drawDeskFront(P, d.x, d.y);
  for (const [k, glow] of lit) {
    const [x, y] = k.split(',').map(Number);
    drawDeskStrip(P, x, y, glow);
  }
  // Sub-agents: small holograms of their agent, on the right of its desk.
  for (const pl of placed) {
    const n = Math.min(3, Math.max(0, Math.floor(pl.p.helpers ?? 0)));
    if (n > 0 && pl.seated) drawHelpers(ctx, P, identityOf(cache, pl.p), pl, n, t, frame);
  }
  drawBreath(P, placed, t);
  // A steering message waiting on the desk (or dropped, greyed).
  for (const pl of placed)
    if (pl.p.mail && pl.seated) {
      ctx.globalAlpha = pl.alpha;
      drawMail(P, pl.p.mail, pl.x + 16, pl.y + 11, t);
      ctx.globalAlpha = 1;
    }
  if (fx) drawEffects(P, fx, t);

  // Labels, from cached bitmaps.
  for (const pl of sorted) {
    const seat = pl.seated;
    const hot = focus === pl.p.identifier;
    const img = labelBitmap(layers, pl.p.identifier, hot ? '#ffffff' : '#94a3b8', s);
    if (!img) continue;
    ctx.globalAlpha = pl.alpha;
    if (hot) {
      ctx.globalAlpha = pl.alpha * 0.18;
      P.R(pl.x - 2, pl.y + (seat ? 26 : 18), 4 + pl.p.identifier.length * 3, 7, '#e0f2fe');
      ctx.globalAlpha = pl.alpha;
    }
    ctx.drawImage(img, (pl.x - 1) * s - 1, (pl.y + (seat ? 31 : 23)) * s - 5 * s);
    ctx.globalAlpha = 1;
  }

  drawDrone(P, L, t);

  // What people say: short text bubbles over their heads, drawn last.
  for (const pl of sorted) {
    const text = pl.say?.text;
    if (!text) continue;
    const img = sayBitmap(layers, text, s);
    if (!img) continue;
    const w = img.width / s;
    const x = Math.max(1, Math.min(L.w - w - 1, pl.x + 7 - Math.round(w / 2)));
    ctx.globalAlpha = pl.alpha;
    ctx.drawImage(img, Math.round(x) * s, Math.max(0, pl.y - 22) * s);
    ctx.globalAlpha = 1;
  }
}

/**
 * `n` holograms of `id` standing on the right of its desk, each over the
 * projector's spot on the desk top, bobbing a pixel out of step.
 */
function drawHelpers(
  ctx: CanvasRenderingContext2D,
  P: Painter,
  id: CrewIdentity,
  pl: Placed,
  n: number,
  t: number,
  frame: number,
): void {
  const { R, s } = P;
  // 6 apart, so three end clear of the next desk's agent (desks are 38 apart).
  for (let i = 0; i < n; i++) {
    const hx = pl.x + 15 + i * 6;
    const hy = pl.y + 5 - (Math.floor(t / 600 + i / 2) % 2);
    ctx.globalAlpha = pl.alpha * 0.1;
    R(hx - 1, hy - 1, 9, 12, HOLO);
    ctx.globalAlpha = pl.alpha * 0.5;
    R(hx + 1, pl.y + 15, 5, 1, HOLO);
    ctx.globalAlpha = pl.alpha * 0.16;
    R(hx + 1, hy + 9, 5, Math.max(1, pl.y + 15 - (hy + 9)), HOLO);
    ctx.globalAlpha = pl.alpha * 0.95;
    drawHelper(ctx, id, frame + i, hx * s, hy * s, s);
  }
  ctx.globalAlpha = 1;
}
