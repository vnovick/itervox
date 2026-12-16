// Paints the Floor view: a night city through the window (skyline, rain,
// passing lights), rooms with neon signs that hum and flicker, holo
// monitors, server racks, data packets from remote rooms to the main floor,
// the help desk's projector, the lobby's vending machine and steam vent, the
// elevator, and over everything scanlines, fog and a vignette. Pure drawing:
// the component owns time, positions and the canvas.

import {
  SPRITE_H,
  SPRITE_W,
  VISOR,
  crewIdentity,
  crewSprite,
  paintGrid,
} from '../../../../components/itervox/pixel/sprite';
import { WINDOW_H, type FloorLayout, type FloorPerson, type RoomKind } from './floorLayout';

export interface Placed {
  p: FloorPerson;
  x: number;
  y: number;
  walking: boolean;
  /** 1 on the floor, fading to 0 as a leaver steps into the elevator. */
  alpha: number;
}

const NEON: Record<RoomKind, string> = {
  local: '#ff3cac',
  ssh: '#22d3ee',
  help: '#fbbf24',
  lobby: '#a78bfa',
};

/** Deterministic noise in [0, 1). */
function noise(n: number): number {
  const x = Math.sin(n * 127.1 + 311.7) * 43758.5453;
  return x - Math.floor(x);
}

/** A neon's brightness: mostly steady, with brief dips. */
function flicker(t: number, seed: number): number {
  const slot = Math.floor(t / 90);
  const n = noise(slot * 0.37 + seed * 13.1);
  if (n > 0.985) return 0.25;
  if (n > 0.95) return 0.7;
  return 0.92 + 0.08 * Math.sin(t / 300 + seed);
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
  for (let layer = 0; layer < 3; layer++) {
    let x = -8;
    let i = 0;
    while (x < w + 8) {
      const bw = 10 + Math.floor(noise(layer * 100 + i) * 22);
      const bh = 8 + Math.floor(noise(layer * 200 + i) * (12 + layer * 5));
      out.push({ x, w: bw, h: bh, layer });
      x += bw + 1 + Math.floor(noise(layer * 300 + i) * 4);
      i++;
    }
  }
  skylines.set(w, out);
  return out;
}

const spriteCache = new Map<string, HTMLCanvasElement>();
function sprite(p: FloorPerson, frame: number, s: number): HTMLCanvasElement {
  const f = frame % 12;
  const key = `${p.identifier}|${p.profile}|${p.backend}|${p.state}|${String(f)}|${String(s)}`;
  const hit = spriteCache.get(key);
  if (hit) return hit;
  if (spriteCache.size > 600) spriteCache.clear();
  const c = document.createElement('canvas');
  c.width = SPRITE_W * s;
  c.height = SPRITE_H * s;
  const ctx = c.getContext('2d');
  if (ctx)
    paintGrid(
      ctx,
      crewSprite(crewIdentity(p.profile, p.backend, p.identifier), p.state, f, true, 'neon'),
      SPRITE_W,
      s,
    );
  spriteCache.set(key, c);
  return c;
}

export function drawScene(
  ctx: CanvasRenderingContext2D,
  L: FloorLayout,
  s: number,
  t: number,
  placed: readonly Placed[],
  focus: string | null,
): void {
  const frame = Math.floor(t / 400);
  const R = (x: number, y: number, w: number, h: number, c: string) => {
    ctx.fillStyle = c;
    ctx.fillRect(x * s, y * s, w * s, h * s);
  };
  const glow = (c: string, blur: number) => {
    ctx.shadowColor = c;
    ctx.shadowBlur = blur * s;
  };
  const noGlow = () => {
    ctx.shadowBlur = 0;
  };
  const text = (str: string, x: number, y: number, c: string, size: number) => {
    ctx.fillStyle = c;
    ctx.font = `600 ${String(size * s)}px "IBM Plex Mono", ui-monospace, monospace`;
    ctx.fillText(str, x * s, y * s);
  };
  ctx.globalAlpha = 1;
  noGlow();
  R(0, 0, L.w, L.h, '#05060f');

  // --- The window: night sky, skyline, rain, passing lights.
  const sky = ctx.createLinearGradient(0, 0, 0, WINDOW_H * s);
  sky.addColorStop(0, '#070a1f');
  sky.addColorStop(1, '#2a0f3d');
  ctx.fillStyle = sky;
  ctx.fillRect(0, 0, L.w * s, WINDOW_H * s);
  const tones = ['#130f2e', '#0d0b22', '#080716'];
  for (const b of skyline(L.w)) {
    const drift = b.layer === 0 ? (t / 4000) % 1 : 0; // the far layer slides
    const top = WINDOW_H - b.h;
    R(b.x - drift, top, b.w, b.h, tones[b.layer]);
    for (let wy = top + 2; wy < WINDOW_H - 1; wy += 3)
      for (let wx = b.x + 1; wx < b.x + b.w - 1; wx += 3) {
        const n = noise(wx * 3.1 + wy * 7.7 + b.layer);
        if (n < 0.55) continue;
        const on = noise(Math.floor(t / 2500) + wx + wy * 0.5) > 0.08;
        if (on) R(wx - drift, wy, 1, 1, n > 0.9 ? '#ff79c6' : n > 0.75 ? '#7dd3fc' : '#fde68a55');
      }
  }
  // A light crossing every few seconds.
  const car = ((t / 1000) * 55) % (L.w + 160);
  glow('#ff3cac', 4);
  R(car - 80, 9 + 2 * Math.sin(t / 900), 3, 1, '#ff79c6');
  R(L.w - (car - 80) * 0.7, 15, 2, 1, '#67e8f9');
  noGlow();
  // Rain on the glass.
  ctx.globalAlpha = 0.35;
  for (let i = 0; i < Math.round(L.w / 6); i++) {
    const speed = 70 + noise(i) * 60;
    const y = ((noise(i * 3) * 100 + (t / 1000) * speed) % (WINDOW_H + 6)) - 6;
    const x = (noise(i * 5) * L.w + y * 0.4) % L.w;
    R(x, y, 1 / s, 4, '#7dd3fc');
  }
  ctx.globalAlpha = 1;
  // Mullions and the sill.
  for (let mx = 0; mx < L.w; mx += 48) R(mx, 0, 2, WINDOW_H, '#0a0c18');
  R(0, WINDOW_H, L.w, 3, '#141a2e');
  glow('#22d3ee', 6);
  R(0, WINDOW_H + 3, L.w, 1, '#22d3ee55');
  noGlow();

  // --- Rooms: dark floor, a faint neon grid, a neon tube around, a sign.
  L.rooms.forEach((room, ri) => {
    const c = NEON[room.kind];
    R(room.x, room.y, room.w, room.h, '#0a0f1d');
    ctx.globalAlpha = 0.09;
    for (let gx = 0; gx < room.w; gx += 8) R(room.x + gx, room.y, 1 / s, room.h, c);
    for (let gy = 0; gy < room.h; gy += 8) R(room.x, room.y + gy, room.w, 1 / s, c);
    ctx.globalAlpha = 1;
    const f = flicker(t, ri + 1);
    ctx.globalAlpha = f;
    glow(c, 8);
    ctx.strokeStyle = c;
    ctx.lineWidth = Math.max(1, s * 0.7);
    ctx.strokeRect(room.x * s + 0.5, room.y * s + 0.5, room.w * s - 1, room.h * s - 1);
    text(room.name, room.x + 5, room.y + 10, c, 6);
    noGlow();
    ctx.globalAlpha = 1;
  });

  // The billboard on the free wall: a flickering sign and a ticker.
  const bb = L.billboard;
  if (bb) {
    R(bb.x + 6, bb.y + 8, bb.w - 12, bb.h - 16, '#090b18');
    const cx = bb.x + bb.w / 2;
    const f = flicker(t, 7);
    ctx.textAlign = 'center';
    ctx.globalAlpha = f;
    glow('#ff3cac', 10);
    text('ITERVOX', cx, bb.y + bb.h / 2 - 2, '#ff79c6', Math.min(18, Math.floor(bb.w / 9)));
    glow('#22d3ee', 6);
    text('NIGHT SHIFT', cx, bb.y + bb.h / 2 + 10, '#67e8f9', 6);
    noGlow();
    ctx.globalAlpha = 1;
    const working = placed.filter((pl) => pl.p.seated).length;
    const waiting = placed.length - working;
    const tick = `${String(working)} AT DESKS  //  ${String(waiting)} WAITING  //  `;
    ctx.save();
    ctx.beginPath();
    ctx.rect((bb.x + 8) * s, (bb.y + bb.h - 18) * s, (bb.w - 16) * s, 8 * s);
    ctx.clip();
    ctx.textAlign = 'left';
    ctx.font = `600 ${String(5 * s)}px "IBM Plex Mono", ui-monospace, monospace`;
    const span = ctx.measureText(tick).width / s;
    const run = ((t / 1000) * 18) % span;
    for (let k = 0; k < bb.w / span + 1; k++)
      text(tick, bb.x + 8 - run + k * span, bb.y + bb.h - 12, '#fbbf24', 5);
    ctx.restore();
    ctx.textAlign = 'left';
  }

  // Server racks and the packets they send to the main floor.
  const localRoom = L.rooms.find((r) => r.kind === 'local');
  for (const room of L.rooms.filter((r) => r.kind === 'ssh')) {
    const rx = room.x + room.w - 12;
    const ry = room.y + 16;
    R(rx, ry, 8, 34, '#111827');
    R(rx, ry, 8, 1, '#334155');
    for (let i = 0; i < 6; i++) {
      const on = noise(Math.floor(t / (room.busy ? 120 : 600)) + i * 9 + room.x) > 0.4;
      R(rx + 2, ry + 4 + i * 5, 1, 1, on ? (i % 3 === 0 ? '#fbbf24' : '#4ade80') : '#14532d');
      R(rx + 5, ry + 4 + i * 5, 1, 1, on && room.busy ? '#22d3ee' : '#164e63');
    }
    if (localRoom) {
      const y = room.y + 3;
      const x0 = localRoom.x + localRoom.w;
      const x1 = rx + 4;
      R(x0, y, x1 - x0, 1, '#1e293b');
      if (room.busy) {
        glow('#22d3ee', 5);
        for (let k = 0; k < 3; k++) {
          const u = ((t / 1400 + k / 3) % 1) * (x1 - x0);
          R(x1 - u, y - 0.5, 2, 2, '#67e8f9');
        }
        noGlow();
      }
    }
  }

  // Desks: a dark slab, a neon strip under it, a holo monitor. A desk
  // lights up once its occupant has sat down, not while they walk over.
  const lit = (d: { x: number; y: number; glow: string | null }) =>
    placed.some((pl) => pl.p.seated && !pl.walking && pl.p.x === d.x && pl.p.y === d.y)
      ? d.glow
      : null;
  for (const desk of L.desks) {
    const d = { ...desk, glow: lit(desk) };
    if (d.glow) {
      ctx.globalAlpha = 0.18;
      R(d.x - 6, d.y + 4, 34, 20, d.glow);
      ctx.globalAlpha = 1;
    }
    R(d.x + 6, d.y + 7, 14, 10, '#0b1222');
    if (d.glow) {
      ctx.globalAlpha = 0.85;
      R(d.x + 7, d.y + 8, 12, 8, '#083344');
      for (let k = 0; k < 4; k++) {
        const len = 3 + Math.floor(noise(Math.floor(t / 180) + k * 3 + d.x) * 8);
        R(d.x + 8, d.y + 9 + k * 2, len, 1, k === 0 ? '#a5f3fc' : '#22d3ee');
      }
      ctx.globalAlpha = 1;
    } else R(d.x + 7, d.y + 8, 12, 8, '#111827');
  }
  const deskFront = (x: number, y: number, c: string | null) => {
    R(x - 3, y + 16, 28, 7, '#1a2133');
    R(x - 3, y + 16, 28, 1, '#334155');
    if (c) {
      glow(c, 6);
      R(x - 1, y + 22, 24, 1, c);
      noGlow();
    }
  };

  // The help desk's counter and projector.
  const help = L.rooms.find((r) => r.kind === 'help');
  if (help) {
    R(help.x + 6, help.y + help.h - 18, help.w - 12, 9, '#1a2133');
    glow('#fbbf24', 6);
    R(help.x + 6, help.y + help.h - 10, help.w - 12, 1, '#fbbf24');
    noGlow();
    if (placed.some((pl) => pl.p.state === 'input' || pl.p.state === 'approval')) {
      const pulse = 0.4 + 0.3 * Math.sin(t / 250);
      ctx.globalAlpha = pulse;
      glow('#fbbf24', 8);
      R(help.x + help.w - 22, help.y + 18, 10, 10, '#fbbf2444');
      ctx.strokeStyle = '#fbbf24';
      ctx.strokeRect((help.x + help.w - 22) * s, (help.y + 18) * s, 10 * s, 10 * s);
      noGlow();
      ctx.globalAlpha = 1;
    }
  }

  // The lobby: vending machine, bench, steam vent, elevator.
  const lobby = L.rooms.find((r) => r.kind === 'lobby');
  if (lobby) {
    const vx = lobby.x + 8;
    const vy = lobby.y + 18;
    R(vx, vy, 20, 40, '#17122b');
    glow('#ff3cac', 6);
    R(vx + 2, vy + 3, 16, 22, '#ff3cac33');
    noGlow();
    for (let k = 0; k < 4; k++)
      R(vx + 4, vy + 6 + k * 5, 12, 2, ['#f472b6', '#67e8f9', '#fde047', '#a78bfa'][k]);
    R(vx + 6, vy + 30, 8, 4, '#0b0b14');
    R(lobby.x + 34, lobby.y + lobby.h - 14, lobby.w - 70, 3, '#1f2937');
    // Steam: a few puffs rising from a floor grate.
    const gx = lobby.x + lobby.w / 2;
    R(gx - 6, lobby.y + lobby.h - 6, 12, 2, '#1e293b');
    for (let k = 0; k < 4; k++) {
      const u = (t / 2600 + k / 4) % 1;
      ctx.globalAlpha = 0.18 * (1 - u);
      ctx.fillStyle = '#cbd5e1';
      ctx.beginPath();
      ctx.arc(
        (gx + Math.sin(u * 6 + k) * 3) * s,
        (lobby.y + lobby.h - 7 - u * 30) * s,
        (2 + u * 5) * s,
        0,
        Math.PI * 2,
      );
      ctx.fill();
    }
    ctx.globalAlpha = 1;
    // Elevator: doors part when someone is near.
    const ex = L.elevator.x - 4;
    const ey = lobby.y + 12;
    const near = placed.reduce(
      (m, pl) => Math.min(m, Math.abs(pl.x - L.elevator.x) + Math.abs(pl.y - L.elevator.y)),
      99,
    );
    const open = Math.max(0, Math.min(1, 1 - (near - 4) / 20));
    R(ex - 2, ey - 2, 26, 46, '#0f172a');
    R(ex, ey, 22, 42, '#020617');
    const half = 11 * (1 - open);
    R(ex, ey, half, 42, '#3b4a63');
    R(ex + 22 - half, ey, half, 42, '#3b4a63');
    R(ex + half - 1, ey, 1, 42, '#64748b');
    R(ex + 22 - half, ey, 1, 42, '#64748b');
    glow('#a78bfa', 6);
    ctx.strokeStyle = '#a78bfa88';
    ctx.strokeRect((ex - 2) * s, (ey - 2) * s, 26 * s, 46 * s);
    noGlow();
    glow('#a78bfa', 5);
    R(ex + 8, ey - 5, 6, 2, open > 0 ? '#4ade80' : '#a78bfa');
    noGlow();
  }

  // --- People, then the desk fronts (over seated legs), then the labels.
  const sorted = [...placed].sort((a, b) => a.y - b.y);
  for (const pl of sorted) {
    const { p } = pl;
    const visor = VISOR[p.backend] ?? '#9db7ff';
    const seat = p.seated && !pl.walking;
    const bob = pl.walking
      ? Math.floor(t / 140) % 2
      : !seat && Math.floor(t / 900 + noise(p.identifier.length)) % 3 === 0
        ? -1
        : 0;
    ctx.globalAlpha = pl.alpha;
    const g = ctx.createRadialGradient(
      (pl.x + 7) * s,
      (pl.y + 16) * s,
      0,
      (pl.x + 7) * s,
      (pl.y + 16) * s,
      14 * s,
    );
    g.addColorStop(0, `${visor}55`);
    g.addColorStop(1, `${visor}00`);
    ctx.fillStyle = g;
    ctx.fillRect((pl.x - 8) * s, (pl.y + 4) * s, 30 * s, 24 * s);
    ctx.drawImage(sprite(p, frame, s), (pl.x - 2) * s, (pl.y - 8 + bob) * s);
    glow(visor, 6);
    ctx.globalAlpha = pl.alpha * 0.35;
    R(pl.x + 2, pl.y + 2 + bob, 10, 2, visor);
    noGlow();
    ctx.globalAlpha = 1;
  }
  for (const d of L.desks) deskFront(d.x, d.y, lit(d));
  for (const pl of sorted) {
    const seat = pl.p.seated && !pl.walking;
    const hot = focus === pl.p.identifier;
    ctx.globalAlpha = pl.alpha;
    if (hot) glow('#e0f2fe', 6);
    text(pl.p.identifier, pl.x - 1, pl.y + (seat ? 31 : 23), hot ? '#ffffff' : '#94a3b8', 5);
    noGlow();
    ctx.globalAlpha = 1;
  }

  // --- Atmosphere: fog, scanlines, vignette.
  const fog = ctx.createLinearGradient(0, L.h * s * 0.55, 0, L.h * s);
  fog.addColorStop(0, '#7c3aed00');
  fog.addColorStop(
    1,
    `#7c3aed${(18 + Math.round(6 * Math.sin(t / 2200))).toString(16).padStart(2, '0')}`,
  );
  ctx.fillStyle = fog;
  ctx.fillRect(0, 0, L.w * s, L.h * s);
  ctx.fillStyle = '#00000022';
  for (let y = 0; y < L.h * s; y += 3) ctx.fillRect(0, y, L.w * s, 1);
  const v = ctx.createRadialGradient(
    (L.w * s) / 2,
    (L.h * s) / 2,
    (L.h * s) / 3,
    (L.w * s) / 2,
    (L.h * s) / 2,
    L.w * s * 0.7,
  );
  v.addColorStop(0, '#00000000');
  v.addColorStop(1, '#000000aa');
  ctx.fillStyle = v;
  ctx.fillRect(0, 0, L.w * s, L.h * s);
}
