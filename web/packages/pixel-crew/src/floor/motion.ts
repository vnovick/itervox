// Where each person is between layouts. People walk from room to room the
// way people do: along the room's aisle, out through its door, down the
// hallway and in through the other room's door. Newcomers step out of the
// elevator; people who left walk into it and fade. Someone waiting in the
// lobby or at the help desk does not stand still: now and then they fetch
// something from the vending machine, stroll, or pace. Plain data so it
// can be tested; the randomness is seeded by the person's identifier.

import type { FloorLayout, FloorPerson, FloorRoom } from './layout';

/** A person as drawn this frame. */
export interface Placed {
  p: FloorPerson;
  x: number;
  y: number;
  walking: boolean;
  /** 1 on the floor, fading to 0 as a leaver steps into the elevator. */
  alpha: number;
}

const SPEED = 80; // logical px per second
const FADE_MS = 600;

export interface Waypoint {
  x: number;
  y: number;
  /** Stand here this long before walking on. */
  wait?: number;
}
interface Walker {
  p: FloorPerson;
  x: number;
  y: number;
  /** Waypoints still ahead; the last one is p's spot. */
  path: Waypoint[];
  wait: number;
  leaving: boolean;
  fade: number; // ms spent fading at the elevator
  idle: number; // ms standing at their spot
  errands: number;
}

export interface FloorMotion {
  walkers: Map<string, Walker>;
  layout: FloorLayout | null;
}

export function newMotion(): FloorMotion {
  return { walkers: new Map(), layout: null };
}

function hash(str: string, salt: number): number {
  let h = 2166136261 ^ salt;
  for (let i = 0; i < str.length; i++) h = Math.imul(h ^ str.charCodeAt(i), 16777619);
  return ((h >>> 0) % 10000) / 10000;
}

/** The room a person stands in, by the middle of their body. */
export function roomAt(L: FloorLayout, pt: { x: number; y: number }): FloorRoom | null {
  const cx = pt.x + 7;
  const cy = pt.y + 3;
  return L.rooms.find((r) => cx >= r.x && cx <= r.x + r.w && cy >= r.y && cy <= r.y + r.h) ?? null;
}

/** A person's x when they pass through a door (the sprite is 18 px wide). */
const doorXs = (r: FloorRoom | null, fallback: number) =>
  r ? r.doors.map((d) => d.x - 7) : [fallback];

/** The way from one spot to another: aisles, doors and the hallway. */
export function route(L: FloorLayout, from: Waypoint, to: Waypoint): Waypoint[] {
  if (from.x === to.x && from.y === to.y) return [];
  const a = roomAt(L, from);
  const b = roomAt(L, to);
  const pts: Waypoint[] = [];
  if (a && a === b) {
    pts.push({ x: from.x, y: a.aisleY }, { x: to.x, y: a.aisleY });
  } else if (L.orientation === 'portrait') {
    // Out through the right-wall door at aisle height, along the hallway
    // down the right side, in through the other room's door.
    const cx = L.hall.walk;
    if (a) pts.push({ x: from.x, y: a.aisleY }, { x: cx, y: a.aisleY });
    else pts.push({ x: cx, y: from.y });
    if (b) pts.push({ x: cx, y: b.aisleY }, { x: to.x, y: b.aisleY });
    else pts.push({ x: cx, y: to.y });
  } else {
    // The pair of doors that makes the shortest walk.
    let out = from.x;
    let into = to.x;
    let best = Infinity;
    for (const da of doorXs(a, from.x))
      for (const db of doorXs(b, to.x)) {
        const cost = Math.abs(from.x - da) + Math.abs(da - db) + Math.abs(db - to.x);
        if (cost < best) {
          best = cost;
          out = da;
          into = db;
        }
      }
    if (a) pts.push({ x: from.x, y: a.aisleY }, { x: out, y: a.aisleY });
    pts.push({ x: out, y: L.hall.walk }, { x: into, y: L.hall.walk });
    if (b) pts.push({ x: into, y: b.aisleY }, { x: to.x, y: b.aisleY });
  }
  pts.push({ x: to.x, y: to.y });
  // Drop the points the walker is already at and repeats.
  const out: Waypoint[] = [];
  let at = { x: from.x, y: from.y };
  for (const p of pts) {
    if (p.x === at.x && p.y === at.y) continue;
    out.push(p);
    at = p;
  }
  return out;
}

/** Applies a new layout: targets move, newcomers start at the elevator. */
export function retarget(m: FloorMotion, L: FloorLayout): void {
  const first = m.layout === null;
  m.layout = L;
  const seen = new Set<string>();
  for (const p of L.people) {
    seen.add(p.identifier);
    const w = m.walkers.get(p.identifier);
    if (w) {
      const moved = w.leaving || w.p.x !== p.x || w.p.y !== p.y;
      w.p = p;
      w.leaving = false;
      w.fade = 0;
      if (moved) {
        w.path = route(L, w, p);
        w.wait = 0;
        w.idle = 0;
      }
    } else {
      const start = first ? p : L.elevator;
      m.walkers.set(p.identifier, {
        p,
        x: start.x,
        y: start.y,
        path: route(L, start, p),
        wait: 0,
        leaving: false,
        fade: 0,
        idle: 0,
        errands: 0,
      });
    }
  }
  for (const [id, w] of m.walkers)
    if (!seen.has(id) && !w.leaving) {
      w.leaving = true;
      w.path = route(L, w, L.elevator);
      w.wait = 0;
      w.p = { ...w.p, x: L.elevator.x, y: L.elevator.y, seated: false };
    }
}

const FIDGETS = new Set(['retrying', 'queued', 'plan', 'input', 'approval']);

/** An errand for someone who has stood still long enough, or null. */
function errand(L: FloorLayout, w: Walker): Waypoint[] | null {
  if (w.p.seated || !FIDGETS.has(w.p.state)) return null;
  const room = roomAt(L, w.p);
  if (!room) return null;
  const roll = hash(w.p.identifier, w.errands * 7 + 1);
  const home = { x: w.p.x, y: w.p.y };
  const there = (to: Waypoint, wait: number): Waypoint[] => {
    const go = route(L, home, to);
    go[go.length - 1].wait = wait;
    return [...go, ...route(L, to, home)];
  };
  if (room.kind === 'lobby') {
    if (roll < 0.4) return there(L.vending, 2200);
    // A stroll across the lobby and back.
    const span = room.w - 70;
    const x = Math.round(room.x + 30 + hash(w.p.identifier, w.errands * 13 + 5) * span);
    return there({ x, y: room.aisleY }, 1200);
  }
  // At the help desk: pace a few steps and back.
  const dx = roll < 0.5 ? -10 : 10;
  return there({ x: Math.max(room.x + 4, home.x + dx), y: home.y }, 700);
}

/** Advances everyone by dt milliseconds and returns where they stand. */
export function step(m: FloorMotion, dt: number): Placed[] {
  const out: Placed[] = [];
  const L = m.layout;
  for (const [id, w] of m.walkers) {
    let budget = (SPEED * dt) / 1000;
    if (w.wait > 0) {
      w.wait -= dt;
      budget = 0;
    }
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
      if (w.x === to.x && w.y === to.y) {
        w.path.shift();
        if (to.wait) {
          w.wait = to.wait;
          break;
        }
      }
    }
    const arrived = w.path.length === 0;
    if (w.leaving && arrived) {
      w.fade += dt;
      if (w.fade >= FADE_MS) {
        m.walkers.delete(id);
        continue;
      }
    }
    if (!w.leaving && arrived && L) {
      w.idle += dt;
      const due = 6000 + hash(w.p.identifier, w.errands) * 9000;
      if (w.idle > due) {
        w.idle = 0;
        w.path = errand(L, w) ?? [];
        w.errands++;
      }
    }
    out.push({
      p: w.p,
      x: Math.round(w.x),
      y: Math.round(w.y),
      walking: !arrived && w.wait <= 0,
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
