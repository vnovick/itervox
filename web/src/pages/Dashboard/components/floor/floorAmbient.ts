// The Floor's life between the state changes: searchlights, a train and
// the odd lightning flash outside; the hallway's chase lights and lamp
// pools; doors that slide open for whoever walks through; a patrol drone
// over the hallway and a cleaning bot in the lobby; legs and swinging arms
// on people on their feet; code bits rising from busy screens and z's from
// sleepers. Everything is a function of time and positions.

import { DOOR_W, WINDOW_H, type FloorLayout, type FloorRoom } from './floorLayout';
import { flicker, noise, type Painter } from './floorPaint';
import type { Placed } from './floorScene';

/** Searchlights, a passing train and the occasional lightning flash. */
export function drawSkyLife(P: Painter, L: FloorLayout, t: number): void {
  const { ctx, s, R, glow, noGlow } = P;
  ctx.save();
  ctx.beginPath();
  ctx.rect(0, 0, L.w * s, WINDOW_H * s);
  ctx.clip();
  // Two searchlights sweeping from behind the skyline.
  for (const [k, base] of [
    [0, 0.22],
    [1, 0.71],
  ] as const) {
    const x0 = L.w * base;
    const a = -Math.PI / 2 + Math.sin(t / (3400 + k * 900) + k * 2) * 0.55;
    const len = WINDOW_H * 2;
    const spread = 0.06;
    const g = ctx.createLinearGradient(x0 * s, WINDOW_H * s, x0 * s, 0);
    g.addColorStop(0, k ? '#67e8f933' : '#f0abfc33');
    g.addColorStop(1, '#ffffff00');
    ctx.fillStyle = g;
    ctx.beginPath();
    ctx.moveTo(x0 * s, WINDOW_H * s);
    ctx.lineTo((x0 + Math.cos(a - spread) * len) * s, (WINDOW_H + Math.sin(a - spread) * len) * s);
    ctx.lineTo((x0 + Math.cos(a + spread) * len) * s, (WINDOW_H + Math.sin(a + spread) * len) * s);
    ctx.closePath();
    ctx.fill();
  }
  // A train on the elevated line every quarter minute.
  const period = 15000;
  const u = (t % period) / period;
  const trainW = 70;
  const tx = -trainW + u * (L.w + trainW) * 2.2;
  if (tx < L.w) {
    const ty = WINDOW_H - 9;
    R(0, ty + 4, L.w, 1, '#1e1b3a');
    R(tx, ty, trainW, 4, '#151a33');
    glow('#fde68a', 4);
    for (let wx = tx + 2; wx < tx + trainW - 2; wx += 4) R(wx, ty + 1, 2, 1, '#fde68a');
    noGlow();
    R(tx + trainW - 1, ty + 1, 1, 2, '#f87171');
  }
  ctx.restore();
  // Lightning, now and then.
  if (noise(Math.floor(t / 120) * 0.71) > 0.996) {
    ctx.globalAlpha = 0.25;
    R(0, 0, L.w, WINDOW_H, '#e0e7ff');
    ctx.globalAlpha = 1;
  }
}

/** The hallway between the rows: a dark floor, lamp pools, chase lights. */
export function drawHall(P: Painter, L: FloorLayout, t: number): void {
  const { ctx, s, R, glow, noGlow } = P;
  const { y, h } = L.hall;
  R(4, y + 1, L.w - 8, h - 2, '#070a16');
  for (let lx = 30; lx < L.w; lx += 70) {
    const f = flicker(t, lx);
    const g = ctx.createRadialGradient(lx * s, (y + h / 2) * s, 0, lx * s, (y + h / 2) * s, 22 * s);
    g.addColorStop(0, `rgba(165,180,252,${String(0.22 * f)})`);
    g.addColorStop(1, 'rgba(165,180,252,0)');
    ctx.fillStyle = g;
    ctx.fillRect((lx - 22) * s, y * s, 44 * s, h * s);
  }
  // Floor guide lights chasing toward the elevator.
  for (let lx = 8; lx < L.w - 8; lx += 6) {
    const a = Math.max(0, Math.sin(lx * 0.35 - t / 160));
    ctx.globalAlpha = 0.15 + 0.6 * a * a;
    R(lx, y + h - 4, 2, 1, '#22d3ee');
  }
  ctx.globalAlpha = 1;
  glow('#22d3ee', 3);
  R(4, y + h - 2, L.w - 8, 1 / s, '#22d3ee44');
  noGlow();
}

/** Doors: a gap in the room's wall with panels that slide aside. */
export function drawDoors(
  P: Painter,
  L: FloorLayout,
  placed: readonly Placed[],
  neon: (room: FloorRoom) => string,
): void {
  const { R, glow, noGlow } = P;
  const half = DOOR_W / 2;
  for (const room of L.rooms)
    for (const { x, y } of room.doors) {
      const c = neon(room);
      const near = placed.reduce(
        (m, pl) => Math.min(m, Math.abs(pl.x + 7 - x) + Math.abs(pl.y + 3 - y)),
        99,
      );
      const open = Math.max(0, Math.min(1, 1 - (near - 10) / 16));
      // Clear the wall and lay a threshold.
      R(x - half, y - 2, half * 2, 4, '#0a0f1d');
      R(x - half, y - 1, half * 2, 2, '#111a2e');
      // Panels slide into the wall on each side.
      const pw = half * (1 - open);
      R(x - half, y - 1, pw, 2, `${c}aa`);
      R(x + half - pw, y - 1, pw, 2, `${c}aa`);
      // Posts and the status light.
      glow(c, 6);
      R(x - half - 1, y - 3, 1, 6, c);
      R(x + half, y - 3, 1, 6, c);
      noGlow();
      const on = open > 0.05;
      glow(on ? '#4ade80' : '#f87171', 4);
      R(x - 1, y + (y === room.y ? -4 : 2), 2, 1, on ? '#4ade80' : '#f8717199');
      noGlow();
    }
}

/** A drone patrolling the hallway with a scan cone. */
export function drawDrone(P: Painter, L: FloorLayout, t: number): void {
  const { ctx, s, R, glow, noGlow } = P;
  const span = L.w - 40;
  const u = 0.5 - 0.5 * Math.cos((t / 14000) * Math.PI * 2);
  const x = 20 + u * span;
  const y = L.hall.y + 5 + Math.sin(t / 380) * 1.2;
  // Scan cone, sweeping a little.
  const sweep = Math.sin(t / 700) * 4;
  ctx.globalAlpha = 0.12 + 0.05 * Math.sin(t / 90);
  ctx.fillStyle = '#67e8f9';
  ctx.beginPath();
  ctx.moveTo((x + 3) * s, (y + 3) * s);
  ctx.lineTo((x - 5 + sweep) * s, (L.hall.y + L.hall.h - 3) * s);
  ctx.lineTo((x + 11 + sweep) * s, (L.hall.y + L.hall.h - 3) * s);
  ctx.closePath();
  ctx.fill();
  ctx.globalAlpha = 1;
  R(x, y, 7, 3, '#1e293b');
  R(x + 1, y - 1, 5, 1, '#334155');
  const blade = Math.floor(t / 60) % 2;
  R(x - 2 + blade, y - 2, 3, 1 / s, '#94a3b8');
  R(x + 6 - blade, y - 2, 3, 1 / s, '#94a3b8');
  glow('#22d3ee', 5);
  R(x + 2 + (Math.floor(t / 500) % 3), y + 1, 1, 1, '#67e8f9');
  noGlow();
  glow('#f87171', 3);
  if (Math.floor(t / 600) % 2) R(x + 6, y, 1, 1, '#f87171');
  noGlow();
}

/** A cleaning bot doing slow laps of the lobby floor. */
export function drawBot(P: Painter, lobby: FloorRoom, t: number): void {
  const { R, glow, noGlow } = P;
  const span = lobby.w - 90;
  if (span < 20) return;
  const u = (t / 22000) % 1;
  const tri = u < 0.5 ? u * 2 : 2 - u * 2;
  const x = lobby.x + 34 + tri * span;
  const y = lobby.y + lobby.h - 9;
  R(x, y, 8, 3, '#273449');
  R(x + 1, y - 1, 6, 1, '#3b4a63');
  glow('#4ade80', 4);
  if (Math.floor(t / 400) % 2) R(x + (u < 0.5 ? 6 : 1), y, 1, 1, '#4ade80');
  noGlow();
  // A clean, faintly shiny trail.
  P.ctx.globalAlpha = 0.08;
  R(u < 0.5 ? x - 18 : x + 8, y + 2, 18, 1, '#a5f3fc');
  P.ctx.globalAlpha = 1;
}

/** Legs and arms for people on their feet; a stride while they walk. */
export function drawLegs(P: Painter, pl: Placed, t: number, bob: number): void {
  const { R } = P;
  const stride = pl.walking ? Math.floor(t / 140) % 2 : 0;
  const y = pl.y + 14 + bob;
  const pants = '#1f2340';
  const shoe = '#0b0d1a';
  // Left leg, right leg: the forward one a pixel longer.
  R(pl.x + 3, y, 3, 3 + stride, pants);
  R(pl.x + 8, y, 3, 4 - stride, pants);
  R(pl.x + 2, y + 3 + stride, 4, 1, shoe);
  R(pl.x + 8, y + 4 - stride, 4, 1, shoe);
  if (pl.walking) {
    // Arms swing against the legs.
    R(pl.x, y - 5 + stride, 1, 3, '#2b3150');
    R(pl.x + 13, y - 4 - stride, 1, 3, '#2b3150');
  }
}

/** Code bits rising from busy screens; z's from people asleep. */
export function drawBreath(P: Painter, placed: readonly Placed[], t: number): void {
  const { ctx, R, text } = P;
  for (const pl of placed) {
    const seed = pl.p.identifier.length * 7.3 + pl.p.identifier.charCodeAt(0);
    const seat = pl.p.seated && !pl.walking;
    if (seat && (pl.p.state === 'running' || pl.p.state === 'reviewing')) {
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
