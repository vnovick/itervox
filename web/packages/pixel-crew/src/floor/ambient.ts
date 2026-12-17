// The Floor's moving parts, drawn every frame over the cached layers. Kept
// cheap on purpose: plain rectangles and a few gradients, glow faked with
// translucent rectangles (Painter.halo), never shadowBlur.
//  - outside: searchlights, a train every 15 s, flying lights, rain, the odd
//    lightning flash
//  - inside: hallway lamps and chase lights, sliding doors, rack LEDs and
//    packets, lit desks, the help desk projector, steam, the elevator, a
//    patrol drone and a cleaning bot
//  - people: legs and a stride, code bits from busy screens, z's from
//    sleepers

import { WINDOW_H, type FloorLayout } from './layout';
import type { Placed } from './motion';
import { flicker, noise, type Painter } from './paint';
import type { CrewState } from '../sprite';
import type { Surface } from '../surface';

/** Searchlights, a passing train, flying lights, rain and lightning. */
export function drawSkyLife(P: Painter, L: FloorLayout, t: number): void {
  const { ctx, s, R } = P;
  ctx.save();
  ctx.beginPath();
  ctx.rect(0, 0, L.w * s, WINDOW_H * s);
  ctx.clip();
  for (const [k, base] of [
    [0, 0.22],
    [1, 0.71],
  ] as const) {
    const x0 = L.w * base;
    const a = -Math.PI / 2 + Math.sin(t / (3400 + k * 900) + k * 2) * 0.55;
    const len = WINDOW_H * 2;
    const g = ctx.createLinearGradient(x0 * s, WINDOW_H * s, x0 * s, 0);
    g.addColorStop(0, k ? '#67e8f933' : '#f0abfc33');
    g.addColorStop(1, '#ffffff00');
    ctx.fillStyle = g;
    ctx.beginPath();
    ctx.moveTo(x0 * s, WINDOW_H * s);
    ctx.lineTo((x0 + Math.cos(a - 0.06) * len) * s, (WINDOW_H + Math.sin(a - 0.06) * len) * s);
    ctx.lineTo((x0 + Math.cos(a + 0.06) * len) * s, (WINDOW_H + Math.sin(a + 0.06) * len) * s);
    ctx.closePath();
    ctx.fill();
  }
  const u = (t % 15000) / 15000;
  const trainW = 70;
  const tx = -trainW + u * (L.w + trainW) * 2.2;
  if (tx < L.w) {
    const ty = WINDOW_H - 9;
    R(0, ty + 4, L.w, 1, '#1e1b3a');
    R(tx, ty, trainW, 4, '#151a33');
    for (let wx = tx + 2; wx < tx + trainW - 2; wx += 4) R(wx, ty + 1, 2, 1, '#fde68a');
    R(tx + trainW - 1, ty + 1, 1, 2, '#f87171');
  }
  const car = ((t / 1000) * 55) % (L.w + 160);
  P.halo(car - 80, 9 + 2 * Math.sin(t / 900), 3, 1, '#ff79c6');
  P.halo(L.w - (car - 80) * 0.7, 15, 2, 1, '#67e8f9');
  ctx.globalAlpha = 0.35;
  for (let i = 0; i < Math.round(L.w / 6); i++) {
    const speed = 70 + noise(i) * 60;
    const y = ((noise(i * 3) * 100 + (t / 1000) * speed) % (WINDOW_H + 6)) - 6;
    const x = (noise(i * 5) * L.w + y * 0.4) % L.w;
    R(x, y, 1 / s, 4, '#7dd3fc');
  }
  ctx.globalAlpha = 1;
  if (noise(Math.floor(t / 120) * 0.71) > 0.996) {
    ctx.globalAlpha = 0.25;
    R(0, 0, L.w, WINDOW_H, '#e0e7ff');
    ctx.globalAlpha = 1;
  }
  ctx.restore();
  for (let mx = 0; mx < L.w; mx += 48) R(mx, 0, 2, WINDOW_H, '#0a0c18');
}

/** Lamp pools and the guide lights chasing toward the elevator. */
export function drawHallLife(P: Painter, L: FloorLayout, t: number, lamp: Surface | null): void {
  const { ctx, R, s } = P;
  const H = L.hall;
  const along = L.orientation === 'portrait' ? H.h : H.w;
  if (lamp) {
    // A pool of light under each lamp, on the hallway floor only.
    ctx.save();
    ctx.beginPath();
    ctx.rect(H.x * s, H.y * s, H.w * s, H.h * s);
    ctx.clip();
    for (let d = 26; d < along; d += 70) {
      ctx.globalAlpha = flicker(t, d);
      const cx = L.orientation === 'portrait' ? H.x + H.w / 2 : H.x + d;
      const cy = L.orientation === 'portrait' ? H.y + d : H.y + H.h / 2;
      ctx.drawImage(lamp, (cx - 22) * s, (cy - 22) * s);
    }
    ctx.restore();
  }
  for (let d = 4; d < along - 4; d += 6) {
    const a = Math.max(0, Math.sin(d * 0.35 - t / 160));
    ctx.globalAlpha = 0.15 + 0.6 * a * a;
    if (L.orientation === 'portrait') R(H.x + H.w - 5, H.y + d, 1, 2, '#22d3ee');
    else R(H.x + d, H.y + H.h - 4, 2, 1, '#22d3ee');
  }
  ctx.globalAlpha = 1;
}

/** Door panels slide aside for whoever is near; a light shows open/shut. */
export function drawDoors(
  P: Painter,
  L: FloorLayout,
  placed: readonly Placed[],
  neon: (kind: string) => string,
): void {
  const { ctx, R } = P;
  for (const room of L.rooms)
    for (const d of room.doors) {
      let near = 99;
      for (const pl of placed)
        near = Math.min(near, Math.abs(pl.x + 7 - d.x) + Math.abs(pl.y + 3 - d.y));
      const open = Math.max(0, Math.min(1, 1 - (near - 10) / 16));
      const c = neon(room.kind);
      const pw = 10 * (1 - open);
      ctx.globalAlpha = 0.7;
      if (d.wall === 'h') {
        R(d.x - 10, d.y - 1, pw, 2, c);
        R(d.x + 10 - pw, d.y - 1, pw, 2, c);
      } else {
        R(d.x - 1, d.y - 10, 2, pw, c);
        R(d.x - 1, d.y + 10 - pw, 2, pw, c);
      }
      ctx.globalAlpha = 1;
      const on = open > 0.05;
      const lx = d.wall === 'h' ? d.x - 1 : d.x + 3;
      const ly = d.wall === 'h' ? d.y + (d.y === room.y ? -4 : 2) : d.y - 12;
      P.halo(lx, ly, 2, 1, on ? '#4ade80' : '#f87171', on ? 1 : 0.6);
    }
}

/** Rack LEDs, and packets running to the main floor from busy rooms. */
export function drawRacks(P: Painter, L: FloorLayout, t: number): void {
  const { R } = P;
  const local = L.rooms.find((r) => r.kind === 'local');
  for (const room of L.rooms) {
    if (room.kind !== 'ssh') continue;
    const rx = room.x + room.w - 12;
    const ry = room.y + 16;
    const rows = Math.min(6, Math.floor((room.h - 26) / 5));
    for (let i = 0; i < rows; i++) {
      const on = noise(Math.floor(t / (room.busy ? 120 : 600)) + i * 9 + room.x) > 0.4;
      R(rx + 2, ry + 4 + i * 5, 1, 1, on ? (i % 3 === 0 ? '#fbbf24' : '#4ade80') : '#14532d');
      R(rx + 5, ry + 4 + i * 5, 1, 1, on && room.busy ? '#22d3ee' : '#164e63');
    }
    if (!local || !room.busy) continue;
    if (L.orientation === 'portrait') {
      // Up the room's side to the main floor.
      const x = room.x + room.w - 3;
      const y0 = local.y + local.h;
      const y1 = room.y + 4;
      R(x, y0, 1, y1 - y0, '#1e293b');
      for (let k = 0; k < 3; k++) {
        const u = ((t / 1400 + k / 3) % 1) * (y1 - y0);
        P.halo(x - 0.5, y1 - u, 2, 2, '#67e8f9', 0.8);
      }
    } else {
      const y = room.y + 3;
      const x0 = local.x + local.w;
      const x1 = rx + 4;
      R(x0, y, x1 - x0, 1, '#1e293b');
      for (let k = 0; k < 3; k++) {
        const u = ((t / 1400 + k / 3) % 1) * (x1 - x0);
        P.halo(x1 - u, y - 0.5, 2, 2, '#67e8f9', 0.8);
      }
    }
  }
}

/** A lit desk: a wash of the occupant's colour and a screen of code. */
export function drawLitDesk(P: Painter, x: number, y: number, glow: string, t: number): void {
  const { ctx, R } = P;
  ctx.globalAlpha = 0.18;
  R(x - 6, y + 4, 34, 20, glow);
  ctx.globalAlpha = 0.85;
  R(x + 7, y + 8, 12, 8, '#083344');
  for (let k = 0; k < 4; k++) {
    const len = 3 + Math.floor(noise(Math.floor(t / 180) + k * 3 + x) * 8);
    R(x + 8, y + 9 + k * 2, len, 1, k === 0 ? '#a5f3fc' : '#22d3ee');
  }
  ctx.globalAlpha = 1;
}

/** The neon strip under a lit desk's front. */
export function drawDeskStrip(P: Painter, x: number, y: number, glow: string): void {
  P.halo(x - 1, y + 22, 24, 1, glow);
}

/** The help desk's projector pulses while someone is waiting. */
export function drawHelpDesk(
  P: Painter,
  L: FloorLayout,
  placed: readonly Placed[],
  t: number,
): void {
  const help = L.rooms.find((r) => r.kind === 'help');
  if (!help) return;
  if (!placed.some((pl) => pl.p.state === 'input' || pl.p.state === 'approval')) return;
  const { ctx, s, R } = P;
  ctx.globalAlpha = 0.4 + 0.3 * Math.sin(t / 250);
  const x = help.x + help.w - 22;
  const y = help.y + 18;
  R(x - 1, y - 1, 12, 12, '#fbbf2422');
  R(x, y, 10, 10, '#fbbf2444');
  ctx.strokeStyle = '#fbbf24';
  ctx.lineWidth = Math.max(1, s * 0.5);
  ctx.strokeRect(x * s, y * s, 10 * s, 10 * s);
  ctx.globalAlpha = 1;
}

/** Steam from the lobby grate, the elevator's doors and floor number. */
export function drawLobbyLife(
  P: Painter,
  L: FloorLayout,
  placed: readonly Placed[],
  t: number,
): void {
  const lobby = L.rooms.find((r) => r.kind === 'lobby');
  if (!lobby) return;
  const { ctx, s, R } = P;
  const gx = lobby.x + lobby.w / 2;
  ctx.fillStyle = '#cbd5e1';
  for (let k = 0; k < 4; k++) {
    const u = (t / 2600 + k / 4) % 1;
    ctx.globalAlpha = 0.18 * (1 - u);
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
  const ex = L.elevator.x - 4;
  const ey = lobby.y + 12;
  let near = 99;
  for (const pl of placed)
    near = Math.min(near, Math.abs(pl.x - L.elevator.x) + Math.abs(pl.y - L.elevator.y));
  const open = Math.max(0, Math.min(1, 1 - (near - 4) / 20));
  const half = 11 * (1 - open);
  R(ex, ey, half, 42, '#3b4a63');
  R(ex + 22 - half, ey, half, 42, '#3b4a63');
  R(ex + half - 1, ey, 1, 42, '#64748b');
  R(ex + 22 - half, ey, 1, 42, '#64748b');
  P.halo(ex + 8, ey - 5, 6, 2, open > 0 ? '#4ade80' : '#a78bfa', 0.8);
  ctx.textAlign = 'center';
  P.text(
    open > 0 ? 'G' : String(1 + (Math.floor(t / 1100) % 42)),
    ex + 11,
    ey - 7,
    open > 0 ? '#4ade80' : '#c4b5fd',
    4,
  );
  ctx.textAlign = 'left';
  // The cleaning bot's slow laps.
  const span = lobby.w - 90;
  if (span >= 20) {
    const v = (t / 22000) % 1;
    const tri = v < 0.5 ? v * 2 : 2 - v * 2;
    const bx = lobby.x + 34 + tri * span;
    const by = lobby.y + lobby.h - 9;
    R(bx, by, 8, 3, '#273449');
    R(bx + 1, by - 1, 6, 1, '#3b4a63');
    if (Math.floor(t / 400) % 2) P.halo(bx + (v < 0.5 ? 6 : 1), by, 1, 1, '#4ade80', 0.7);
  }
}

/** A drone patrolling the hallway with a scan cone. */
export function drawDrone(P: Painter, L: FloorLayout, t: number): void {
  const { ctx, s, R } = P;
  const H = L.hall;
  const u = 0.5 - 0.5 * Math.cos((t / 14000) * Math.PI * 2);
  const portrait = L.orientation === 'portrait';
  const x = portrait ? H.x + H.w / 2 - 3 : H.x + 16 + u * (H.w - 40);
  const y = portrait ? H.y + 12 + u * (H.h - 30) : H.y + 5 + Math.sin(t / 380) * 1.2;
  const floorY = portrait ? y + 18 : H.y + H.h - 3;
  const sweep = Math.sin(t / 700) * 4;
  ctx.globalAlpha = 0.12 + 0.05 * Math.sin(t / 90);
  ctx.fillStyle = '#67e8f9';
  ctx.beginPath();
  ctx.moveTo((x + 3) * s, (y + 3) * s);
  ctx.lineTo((x - 5 + sweep) * s, floorY * s);
  ctx.lineTo((x + 11 + sweep) * s, floorY * s);
  ctx.closePath();
  ctx.fill();
  ctx.globalAlpha = 1;
  R(x, y, 7, 3, '#1e293b');
  R(x + 1, y - 1, 5, 1, '#334155');
  const blade = Math.floor(t / 60) % 2;
  R(x - 2 + blade, y - 2, 3, 1 / s, '#94a3b8');
  R(x + 6 - blade, y - 2, 3, 1 / s, '#94a3b8');
  P.halo(x + 2 + (Math.floor(t / 500) % 3), y + 1, 1, 1, '#67e8f9', 0.8);
  if (Math.floor(t / 600) % 2) R(x + 6, y, 1, 1, '#f87171');
}

/** Legs and arms for people on their feet; a stride while they walk. */
export function drawLegs(P: Painter, pl: Placed, t: number, bob: number): void {
  const { R } = P;
  const stride = pl.walking ? Math.floor(t / 140) % 2 : 0;
  const y = pl.y + 14 + bob;
  R(pl.x + 3, y, 3, 3 + stride, '#1f2340');
  R(pl.x + 8, y, 3, 4 - stride, '#1f2340');
  R(pl.x + 2, y + 3 + stride, 4, 1, '#0b0d1a');
  R(pl.x + 8, y + 4 - stride, 4, 1, '#0b0d1a');
  if (pl.walking) {
    R(pl.x, y - 5 + stride, 1, 3, '#2b3150');
    R(pl.x + 13, y - 4 - stride, 1, 3, '#2b3150');
  }
}

/** The states whose screen gives off code bits: work at the keyboard. */
const CODE_BITS: ReadonlySet<CrewState> = new Set<CrewState>([
  'running',
  'searching',
  'editing',
  'command',
  'reviewing',
]);

/** Code bits rising from busy screens; z's from people asleep. */
export function drawBreath(P: Painter, placed: readonly Placed[], t: number): void {
  const { ctx, R, text } = P;
  for (const pl of placed) {
    const seed = pl.p.identifier.length * 7.3 + pl.p.identifier.charCodeAt(0);
    if (pl.p.seated && !pl.walking && CODE_BITS.has(pl.p.state)) {
      for (let k = 0; k < 4; k++) {
        const u = (t / 1700 + k / 4 + noise(seed + k)) % 1;
        ctx.globalAlpha = 0.9 * (1 - u);
        const bx = pl.x + 8 + Math.round(noise(seed + k * 3 + Math.floor(t / 1700)) * 10);
        R(bx, pl.y + 6 - u * 18, 1, 1, k % 2 ? '#67e8f9' : '#a5f3fc');
      }
    }
    if (pl.p.state === 'paused') {
      for (let k = 0; k < 2; k++) {
        const u = (t / 2600 + k / 2) % 1;
        ctx.globalAlpha = 0.8 * (1 - u);
        text('z', pl.x + 13 + u * 5, pl.y - 6 - u * 12, '#cbd5e1', 4 + Math.round(u * 2));
      }
    }
  }
  ctx.globalAlpha = 1;
}
