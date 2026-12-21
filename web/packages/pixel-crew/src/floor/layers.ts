// The Floor's cached layers. Everything that does not move is drawn once
// into an off-screen bitmap and then copied each frame with one drawImage:
//  - sky: gradient, skyline and lit windows (rebuilt when windows change,
//    every 2.5 s)
//  - base: floors, grids, the hallway, furniture, the elevator housing
//  - neon: each room's tube and sign, blurred once, faded per frame
//  - billboard sign, and the overlay (fog, scanlines, vignette)
//  - small sprites: a person's ground glow per colour, label text
// Real blur (shadowBlur) only ever runs here, while a layer is built.

import { context2d, makeSurface, type Surface } from '../surface';
import { WINDOW_H, type FloorLayout, type FloorRoom, type RoomKind } from './layout';
import { FONT, makePainter, noise, type Painter } from './paint';

export const NEON: Record<RoomKind, string> = {
  local: '#ff3cac',
  ssh: '#22d3ee',
  help: '#fbbf24',
  lobby: '#a78bfa',
};

/** Every cached bitmap for one floor at one scale. */
export interface Layers {
  key: string;
  base: Surface | null;
  neon: { room: FloorRoom; surface: Surface | null; pad: number }[];
  overlay: Surface | null;
  billboard: Surface | null;
  sky: Surface | null;
  skySlot: number;
  blobs: Map<string, Surface | null>;
  labels: Map<string, Surface | null>;
  ticker: { text: string; surface: Surface | null; w: number };
}

const signatures = new WeakMap<FloorLayout, string>();

/** What the static layers depend on: the rooms and desks, not the people. */
function signature(L: FloorLayout, s: number): string {
  let sig = signatures.get(L);
  if (!sig) {
    sig = JSON.stringify([
      L.w,
      L.h,
      L.orientation,
      L.rooms.map((r) => [r.kind, r.name, r.x, r.y, r.w, r.h, r.doors]),
      L.desks.map((d) => [d.x, d.y]),
      L.elevator,
      L.hall,
      L.billboard,
    ]);
    signatures.set(L, sig);
  }
  return `${sig}@${String(s)}`;
}

function layer(L: FloorLayout, s: number, draw: (P: Painter) => void): Surface | null {
  const surface = makeSurface(L.w * s, L.h * s);
  const ctx = context2d(surface);
  if (!ctx) return null;
  draw(makePainter(ctx, s));
  return surface;
}

/** The layers for `L` at scale `s`, rebuilt only when the rooms change. */
export function layersFor(prev: Layers | null, L: FloorLayout, s: number): Layers {
  const key = signature(L, s);
  if (prev?.key === key) return prev;
  return {
    key,
    base: layer(L, s, (P) => {
      drawBase(P, L);
    }),
    neon: L.rooms.map((room) => neonFor(room, s)),
    overlay: layer(L, s, (P) => {
      drawOverlay(P, L);
    }),
    billboard: L.billboard ? billboardSign(L.billboard, s) : null,
    sky: null,
    skySlot: -1,
    blobs: prev?.key.endsWith(`@${String(s)}`) ? prev.blobs : new Map<string, Surface | null>(),
    labels: prev?.key.endsWith(`@${String(s)}`) ? prev.labels : new Map<string, Surface | null>(),
    ticker: { text: '', surface: null, w: 0 },
  };
}

interface Building {
  x: number;
  w: number;
  h: number;
  layer: number;
}
const skylines = new Map<number, Building[]>();
function skyline(w: number): Building[] {
  const hit = skylines.get(w);
  if (hit) return hit;
  const out: Building[] = [];
  for (let layerNo = 0; layerNo < 3; layerNo++) {
    let x = -8;
    let i = 0;
    while (x < w + 8) {
      const bw = 10 + Math.floor(noise(layerNo * 100 + i) * 22);
      const bh = 8 + Math.floor(noise(layerNo * 200 + i) * (12 + layerNo * 5));
      out.push({ x, w: bw, h: bh, layer: layerNo });
      x += bw + 1 + Math.floor(noise(layerNo * 300 + i) * 4);
      i++;
    }
  }
  skylines.set(w, out);
  return out;
}

/** The sky with its skyline; windows switch on and off every 2.5 s. */
export function skyFor(layers: Layers, L: FloorLayout, s: number, t: number): Surface | null {
  const slot = Math.floor(t / 2500);
  if (layers.skySlot === slot && layers.sky) return layers.sky;
  const surface = layers.sky ?? makeSurface(L.w * s, WINDOW_H * s);
  const ctx = context2d(surface);
  if (!ctx) return null;
  const { R } = makePainter(ctx, s);
  const sky = ctx.createLinearGradient(0, 0, 0, WINDOW_H * s);
  sky.addColorStop(0, '#070a1f');
  sky.addColorStop(1, '#2a0f3d');
  ctx.fillStyle = sky;
  ctx.fillRect(0, 0, L.w * s, WINDOW_H * s);
  const tones = ['#130f2e', '#0d0b22', '#080716'];
  for (const b of skyline(L.w)) {
    const top = WINDOW_H - b.h;
    R(b.x, top, b.w, b.h, tones[b.layer]);
    for (let wy = top + 2; wy < WINDOW_H - 1; wy += 3)
      for (let wx = b.x + 1; wx < b.x + b.w - 1; wx += 3) {
        const n = noise(wx * 3.1 + wy * 7.7 + b.layer);
        if (n < 0.55) continue;
        if (noise(slot + wx + wy * 0.5) <= 0.08) continue;
        R(wx, wy, 1, 1, n > 0.9 ? '#ff79c6' : n > 0.75 ? '#7dd3fc' : '#fde68a55');
      }
  }
  layers.sky = surface;
  layers.skySlot = slot;
  return surface;
}

function drawBase(P: Painter, L: FloorLayout) {
  const { R, ctx, s } = P;
  R(0, 0, L.w, L.h, '#05060f');
  // The window's sill and its cyan edge.
  R(0, WINDOW_H, L.w, 3, '#141a2e');
  P.blur('#22d3ee', 6);
  R(0, WINDOW_H + 3, L.w, 1, '#22d3ee55');
  P.noBlur();
  // Rooms: a dark floor and a faint grid in the room's neon.
  for (const room of L.rooms) {
    const c = NEON[room.kind];
    R(room.x, room.y, room.w, room.h, '#0a0f1d');
    ctx.globalAlpha = 0.09;
    for (let gx = 0; gx < room.w; gx += 8) R(room.x + gx, room.y, 1 / s, room.h, c);
    for (let gy = 0; gy < room.h; gy += 8) R(room.x, room.y + gy, room.w, 1 / s, c);
    ctx.globalAlpha = 1;
  }
  // The hallway's floor.
  const H = L.hall;
  R(H.x, H.y + 1, H.w, H.h - 2, '#070a16');
  P.blur('#22d3ee', 3);
  if (L.orientation === 'portrait') R(H.x + H.w - 2, H.y, 1 / s, H.h, '#22d3ee44');
  else R(H.x, H.y + H.h - 2, H.w, 1 / s, '#22d3ee44');
  P.noBlur();
  // Desks: the slab and a dark screen (a lit one is drawn over it).
  for (const d of L.desks) {
    R(d.x + 6, d.y + 7, 14, 10, '#0b1222');
    R(d.x + 7, d.y + 8, 12, 8, '#111827');
  }
  // Server racks in remote rooms.
  for (const room of L.rooms.filter((r) => r.kind === 'ssh')) {
    const rx = room.x + room.w - 12;
    const ry = room.y + 16;
    R(rx, ry, 8, Math.min(34, room.h - 22), '#111827');
    R(rx, ry, 8, 1, '#334155');
  }
  const help = L.rooms.find((r) => r.kind === 'help');
  if (help) {
    R(help.x + 6, help.y + help.h - 18, help.w - 12, 9, '#1a2133');
    P.blur('#fbbf24', 6);
    R(help.x + 6, help.y + help.h - 10, help.w - 12, 1, '#fbbf24');
    P.noBlur();
  }
  const lobby = L.rooms.find((r) => r.kind === 'lobby');
  if (lobby) {
    const vx = lobby.x + 8;
    const vy = lobby.y + 18;
    R(vx, vy, 20, Math.min(40, lobby.h - 22), '#17122b');
    P.blur('#ff3cac', 6);
    R(vx + 2, vy + 3, 16, 22, '#ff3cac33');
    P.noBlur();
    const cans = ['#f472b6', '#67e8f9', '#fde047', '#a78bfa'];
    for (let k = 0; k < 4; k++) R(vx + 4, vy + 6 + k * 5, 12, 2, cans[k]);
    R(vx + 6, vy + 30, 8, 4, '#0b0b14');
    R(lobby.x + 34, lobby.y + lobby.h - 14, Math.max(0, lobby.w - 70), 3, '#1f2937');
    R(lobby.x + lobby.w / 2 - 6, lobby.y + lobby.h - 6, 12, 2, '#1e293b');
    // Elevator housing; its doors are drawn per frame.
    const ex = L.elevator.x - 4;
    const ey = lobby.y + 12;
    R(ex - 2, ey - 2, 26, 46, '#0f172a');
    R(ex, ey, 22, 42, '#020617');
    P.blur('#a78bfa', 6);
    ctx.strokeStyle = '#a78bfa88';
    ctx.lineWidth = Math.max(1, s * 0.7);
    ctx.strokeRect((ex - 2) * s, (ey - 2) * s, 26 * s, 46 * s);
    P.noBlur();
  }
  if (L.billboard) {
    const bb = L.billboard;
    R(bb.x + 6, bb.y + 8, bb.w - 12, bb.h - 16, '#090b18');
  }
}

/** A desk's front, which hides a seated person's legs. */
export function drawDeskFront(P: Painter, x: number, y: number) {
  P.R(x - 3, y + 16, 28, 7, '#1a2133');
  P.R(x - 3, y + 16, 28, 1, '#334155');
}

/** A room's neon tube and sign, blurred once; faded per frame. */
function neonFor(room: FloorRoom, s: number) {
  const pad = 10;
  const surface = makeSurface((room.w + pad * 2) * s, (room.h + pad * 2) * s);
  const ctx = context2d(surface);
  if (ctx) {
    const c = NEON[room.kind];
    const P = makePainter(ctx, s);
    P.blur(c, 8);
    ctx.strokeStyle = c;
    ctx.lineWidth = Math.max(1, s * 0.7);
    ctx.strokeRect(pad * s + 0.5, pad * s + 0.5, room.w * s - 1, room.h * s - 1);
    P.text(room.name, pad + 5, pad + 10, c, 6);
    P.noBlur();
    // Doorways: a gap in the tube, and lit posts on each side.
    for (const d of room.doors) {
      const dx = d.x - room.x + pad;
      const dy = d.y - room.y + pad;
      ctx.globalCompositeOperation = 'destination-out';
      if (d.wall === 'h') P.R(dx - 10, dy - 2, 20, 4, '#000');
      else P.R(dx - 2, dy - 10, 4, 20, '#000');
      ctx.globalCompositeOperation = 'source-over';
      P.blur(c, 6);
      if (d.wall === 'h') {
        P.R(dx - 11, dy - 3, 1, 6, c);
        P.R(dx + 10, dy - 3, 1, 6, c);
      } else {
        P.R(dx - 3, dy - 11, 6, 1, c);
        P.R(dx - 3, dy + 10, 6, 1, c);
      }
      P.noBlur();
    }
  }
  return { room, surface: ctx ? surface : null, pad };
}

function billboardSign(bb: NonNullable<FloorLayout['billboard']>, s: number): Surface | null {
  const surface = makeSurface(bb.w * s, bb.h * s);
  const ctx = context2d(surface);
  if (!ctx) return null;
  const P = makePainter(ctx, s);
  ctx.textAlign = 'center';
  P.blur('#ff3cac', 10);
  P.text('ITERVOX', bb.w / 2, bb.h / 2 - 2, '#ff79c6', Math.min(18, Math.floor(bb.w / 9)));
  P.blur('#22d3ee', 6);
  P.text('NIGHT SHIFT', bb.w / 2, bb.h / 2 + 10, '#67e8f9', 6);
  P.noBlur();
  return surface;
}

function drawOverlay(P: Painter, L: FloorLayout) {
  const { ctx, s } = P;
  const W = L.w * s;
  const H = L.h * s;
  const fog = ctx.createLinearGradient(0, H * 0.55, 0, H);
  fog.addColorStop(0, '#7c3aed00');
  fog.addColorStop(1, '#7c3aed18');
  ctx.fillStyle = fog;
  ctx.fillRect(0, 0, W, H);
  ctx.fillStyle = '#00000022';
  for (let y = 0; y < H; y += 3) ctx.fillRect(0, y, W, 1);
  const v = ctx.createRadialGradient(W / 2, H / 2, H / 3, W / 2, H / 2, Math.max(W, H) * 0.7);
  v.addColorStop(0, '#00000000');
  v.addColorStop(1, '#000000aa');
  ctx.fillStyle = v;
  ctx.fillRect(0, 0, W, H);
}

/** A soft round glow on the floor under a person, one bitmap per colour. */
export function glowBlob(layers: Layers, colour: string, s: number): Surface | null {
  const hit = layers.blobs.get(colour);
  if (hit !== undefined) return hit;
  const r = 14 * s;
  const surface = makeSurface(r * 2, r * 2);
  const ctx = context2d(surface);
  if (ctx) {
    const g = ctx.createRadialGradient(r, r, 0, r, r, r);
    g.addColorStop(0, `${colour}55`);
    g.addColorStop(1, `${colour}00`);
    ctx.fillStyle = g;
    ctx.fillRect(0, 0, r * 2, r * 2);
  }
  const out = ctx ? surface : null;
  layers.blobs.set(colour, out);
  return out;
}

/** A hallway lamp's pool of light: a soft round glow, one per scale. */
export function lampBlob(layers: Layers, s: number): Surface | null {
  const key = `lamp@${String(s)}`;
  const hit = layers.blobs.get(key);
  if (hit !== undefined) return hit;
  const r = 22 * s;
  const surface = makeSurface(r * 2, r * 2);
  const ctx = context2d(surface);
  if (ctx) {
    const g = ctx.createRadialGradient(r, r, 0, r, r, r);
    g.addColorStop(0, 'rgba(165,180,252,0.22)');
    g.addColorStop(1, 'rgba(165,180,252,0)');
    ctx.fillStyle = g;
    ctx.fillRect(0, 0, r * 2, r * 2);
  }
  const out = ctx ? surface : null;
  layers.blobs.set(key, out);
  return out;
}

/** A label's text as a bitmap (5 px monospace), one per text and colour. */
export function labelBitmap(
  layers: Layers,
  str: string,
  colour: string,
  s: number,
): Surface | null {
  const key = `${str}|${colour}`;
  const hit = layers.labels.get(key);
  if (hit !== undefined) return hit;
  if (layers.labels.size > 400) layers.labels.clear();
  const size = 5 * s;
  const font = `600 ${String(size)}px ${FONT}`;
  const probe = context2d(makeSurface(1, 1));
  if (probe) probe.font = font;
  const w = Math.ceil(probe ? probe.measureText(str).width : str.length * size * 0.6) + 2;
  const surface = makeSurface(w, size * 1.4);
  const ctx = context2d(surface);
  if (ctx) {
    ctx.font = font;
    ctx.fillStyle = colour;
    ctx.textBaseline = 'alphabetic';
    ctx.fillText(str, 1, size);
  }
  const out = ctx ? surface : null;
  layers.labels.set(key, out);
  return out;
}

/**
 * A speech bubble with `str` in it (5 px monospace on the neon bubble's
 * dark fill, an amber tube around it and a tail at the bottom left), one
 * per text. Its size in device pixels is the surface's; the caller divides
 * by `s` for logical pixels.
 */
export function sayBitmap(layers: Layers, str: string, s: number): Surface | null {
  const key = `say|${str}`;
  const hit = layers.labels.get(key);
  if (hit !== undefined) return hit;
  if (layers.labels.size > 400) layers.labels.clear();
  const size = 5 * s;
  const font = `600 ${String(size)}px ${FONT}`;
  const probe = context2d(makeSurface(1, 1));
  if (probe) probe.font = font;
  const textW = Math.ceil(probe ? probe.measureText(str).width : str.length * size * 0.6);
  const w = textW + 6 * s;
  const h = size + 6 * s;
  const surface = makeSurface(w, h);
  const ctx = context2d(surface);
  if (ctx) {
    const body = h - 2 * s;
    ctx.fillStyle = '#fbbf24';
    ctx.fillRect(0, 0, w, body);
    ctx.fillRect(2 * s, body, 2 * s, s);
    ctx.fillRect(2 * s, body + s, s, s);
    ctx.fillStyle = '#0a1022';
    ctx.fillRect(s, s, w - 2 * s, body - 2 * s);
    ctx.fillRect(3 * s, body - s, s, s);
    ctx.font = font;
    ctx.fillStyle = '#f8fafc';
    ctx.textBaseline = 'alphabetic';
    ctx.fillText(str, 3 * s, s + size * 0.95);
  }
  const out = ctx ? surface : null;
  layers.labels.set(key, out);
  return out;
}

/** The billboard ticker's text strip, rebuilt when the counts change. */
export function tickerBitmap(layers: Layers, text: string, s: number) {
  if (layers.ticker.text === text) return layers.ticker;
  const size = 5 * s;
  const font = `600 ${String(size)}px ${FONT}`;
  const probe = context2d(makeSurface(1, 1));
  if (probe) probe.font = font;
  const w = Math.ceil(probe ? probe.measureText(text).width : text.length * size * 0.6) + 1;
  const surface = makeSurface(w, size * 1.4);
  const ctx = context2d(surface);
  if (ctx) {
    ctx.font = font;
    ctx.fillStyle = '#fbbf24';
    ctx.fillText(text, 0, size);
  }
  layers.ticker = { text, surface: ctx ? surface : null, w };
  return layers.ticker;
}
