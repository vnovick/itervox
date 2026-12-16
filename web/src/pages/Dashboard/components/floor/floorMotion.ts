// Where each person is between layouts: people walk to their new spot
// (between rows by the hallway), newcomers step out of the elevator, and
// people who left the floor walk into it and fade. Plain data so it can be
// tested.

import type { FloorLayout, FloorPerson } from './floorLayout';
import type { Placed } from './floorScene';

const SPEED = 72; // logical px per second
const FADE_MS = 600;

interface Point {
  x: number;
  y: number;
}
interface Walker {
  p: FloorPerson;
  x: number;
  y: number;
  /** Waypoints still ahead; the last one is p's spot. */
  path: Point[];
  leaving: boolean;
  fade: number; // ms spent fading at the elevator
}

export interface FloorMotion {
  walkers: Map<string, Walker>;
  started: boolean;
}

export function newMotion(): FloorMotion {
  return { walkers: new Map(), started: false };
}

function route(from: Point, to: Point, corridorY: number): Point[] {
  if (from.x === to.x && from.y === to.y) return [];
  if (Math.abs(from.y - to.y) < 10) return [{ x: to.x, y: to.y }];
  return [
    { x: from.x, y: corridorY },
    { x: to.x, y: corridorY },
    { x: to.x, y: to.y },
  ];
}

/** Applies a new layout: targets move, newcomers start at the elevator. */
export function retarget(m: FloorMotion, L: FloorLayout): void {
  const seen = new Set<string>();
  for (const p of L.people) {
    seen.add(p.identifier);
    const w = m.walkers.get(p.identifier);
    if (w) {
      const moved = w.leaving || w.p.x !== p.x || w.p.y !== p.y;
      w.p = p;
      w.leaving = false;
      w.fade = 0;
      if (moved) w.path = route(w, p, L.corridorY);
    } else {
      const start = m.started ? L.elevator : p;
      m.walkers.set(p.identifier, {
        p,
        x: start.x,
        y: start.y,
        path: route(start, p, L.corridorY),
        leaving: false,
        fade: 0,
      });
    }
  }
  for (const [id, w] of m.walkers)
    if (!seen.has(id) && !w.leaving) {
      w.leaving = true;
      w.p = { ...w.p, x: L.elevator.x, y: L.elevator.y, seated: false };
      w.path = route(w, L.elevator, L.corridorY);
    }
  m.started = true;
}

/** Advances everyone by dt milliseconds and returns where they stand. */
export function step(m: FloorMotion, dt: number): Placed[] {
  const out: Placed[] = [];
  for (const [id, w] of m.walkers) {
    let budget = (SPEED * dt) / 1000;
    while (budget > 0 && w.path.length > 0) {
      const to = w.path[0];
      const dx = to.x - w.x;
      const mx = Math.sign(dx) * Math.min(Math.abs(dx), budget);
      w.x += mx;
      budget -= Math.abs(mx);
      const dy = to.y - w.y;
      const my = Math.sign(dy) * Math.min(Math.abs(dy), budget);
      w.y += my;
      budget -= Math.abs(my);
      if (w.x === to.x && w.y === to.y) w.path.shift();
    }
    const arrived = w.path.length === 0;
    if (w.leaving && arrived) {
      w.fade += dt;
      if (w.fade >= FADE_MS) {
        m.walkers.delete(id);
        continue;
      }
    }
    out.push({
      p: w.p,
      x: Math.round(w.x),
      y: Math.round(w.y),
      walking: !arrived,
      alpha: w.leaving && arrived ? 1 - w.fade / FADE_MS : 1,
    });
  }
  return out;
}

/** True while anyone is still on the way somewhere. */
export function moving(m: FloorMotion): boolean {
  for (const w of m.walkers.values()) if (w.leaving || w.path.length > 0) return true;
  return false;
}
