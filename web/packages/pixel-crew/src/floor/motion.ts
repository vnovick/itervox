// Where each person is between layouts. People walk from room to room the
// way people do: along the room's aisle, out through its door, down the
// hallway and in through the other room's door. Newcomers step out of the
// elevator; people who left walk into it and fade. Someone waiting in the
// lobby or at the help desk does not stand still: now and then they fetch
// something from the vending machine, stroll, or pace. Plain data so it
// can be tested; the randomness is seeded by the person's identifier.
//
// Cues: a short animation for one person (walk somewhere or up to someone,
// carry a page, hand it over, say something, set off a burst, wait), queued
// per person and played in order. A cue lasts at most CUE_MAX_MS; then the person goes where the
// snapshot puts them. The snapshot always wins: a cue may delay a move,
// never change where someone ends up. A backlog (a hidden tab, a burst of
// events) collapses to the end state instead of replaying.

import type { IconKey } from '../sprite';
import { addBurst, clearEffects, type BurstKind, type Effects } from './effects';
import type { FloorLayout, FloorPerson, FloorRoom } from './layout';

/** Something a person can be seen carrying. */
export type CarryItem = 'page' | 'partial' | 'envelope' | 'ticket';

/** What a person is saying: an icon bubble, a short text bubble, or both. */
export interface Say {
  icon?: IconKey;
  text?: string;
}

/** A person as drawn this frame. */
export interface Placed {
  p: FloorPerson;
  x: number;
  y: number;
  walking: boolean;
  /**
   * Drawn sitting: at the desk they sat down at, until they leave it (a
   * cue can keep someone at their desk after the snapshot moved them).
   */
  seated: boolean;
  /** 1 on the floor, fading to 0 as a leaver steps into the elevator. */
  alpha: number;
  /**
   * What they hold: a cue's item, else one handed to them (a `give`),
   * else the snapshot's (FloorAgent.carry).
   */
  carry: CarryItem | null;
  /** A cue's bubble, shown instead of the state's while it lasts. */
  say: Say | null;
}

/** Where a cue step points: a spot, a person's place, or a named place. */
export type CueTarget =
  | { x: number; y: number }
  /**
   * That person's spot in the snapshot (their desk, their place in line);
   * with `follow`, the person themself, wherever they are walking: the walk
   * ends FOLLOW_GAP px from them.
   */
  | { person: string; follow?: boolean }
  /** The help desk counter, the elevator, the hallway, the sky over the city, the door of the room the person is in. */
  | { place: 'help' | 'elevator' | 'hall' | 'sky' | 'door' };

export type CueStep =
  | { do: 'walk'; to: CueTarget }
  | { do: 'carry'; item: CarryItem | null }
  /**
   * Hands what this person carries to `to` (a person key), who holds it
   * until they reach their spot (HELD_AFTER_MS more) or HELD_MS at most.
   */
  | { do: 'give'; to: string }
  /** A bubble for `ms` (default SAY_MS); text is cut to SAY_TEXT_MAX characters. */
  | { do: 'say'; icon?: IconKey; text?: string; ms?: number }
  /** A burst at `at` (default: where the person stands). */
  | { do: 'burst'; kind: BurstKind; at?: CueTarget }
  | { do: 'wait'; ms: number };

/** A short animation, played once. */
export interface FloorCue {
  /** Unique; a floor plays each id once (a feed sequence number works). */
  id: number;
  /** The person (FloorAgent key) it is for; null for the floor itself (only its bursts play). */
  who: string | null;
  steps: readonly CueStep[];
}

const SPEED = 80; // logical px per second
const FADE_MS = 600;
/** The longest a cue may hold a person before the snapshot takes over. */
export const CUE_MAX_MS = 4000;
/** People walk a little faster on an errand a cue sent them on. */
const CUE_SPEED = 120;
/** Cues waiting per person; past this the oldest are dropped. */
export const CUE_QUEUE_MAX = 3;
/** How long a cue's bubble shows unless the step says otherwise. */
export const SAY_MS = 2500;
/** The longest bubble text, in characters. */
export const SAY_TEXT_MAX = 40;
/** A walk that follows someone ends this close to them (logical px). */
export const FOLLOW_GAP = 20;
/** A follow plans its way again once they are this far from where it aimed (px)... */
const REAIM_PX = 40;
/** ...but at most this often (ms): planning from mid-way costs a step back to the aisle. */
const REAIM_MS = 700;
/** The longest someone holds an item handed to them (ms). */
export const HELD_MS = 6000;
/** How long they still hold it once they are at their spot (ms). */
export const HELD_AFTER_MS = 1500;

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
  /** Cues waiting their turn. */
  queue: FloorCue[];
  /** The steps left in the cue playing now, or null. */
  cue: CueStep[] | null;
  /** The playing cue's id (seeds its bursts). */
  cueId: number;
  /** How long the playing cue has run (ms). */
  cueMs: number;
  /** How long the current step has run (a wait), or whether its walk started (> 0). */
  stepMs: number;
  carry: CarryItem | null;
  /** An item someone handed them, and how much longer they hold it. */
  held: { item: CarryItem; ms: number } | null;
  /** The desk they sat down at, while they are still at it. */
  seat: Waypoint | null;
  /** Where a follow walk last planned to go. */
  aim: Waypoint | null;
  say: (Say & { ms: number }) | null;
}

export interface FloorMotion {
  walkers: Map<string, Walker>;
  layout: FloorLayout | null;
}

export function newMotion(): FloorMotion {
  return { walkers: new Map(), layout: null };
}

/** The key a person is known by: FloorAgent.key, else the identifier. */
export function personKey(p: { key?: string; identifier: string }): string {
  return p.key ?? p.identifier;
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

/** Where a person heads when nothing holds them: their spot, or the elevator. */
function home(L: FloorLayout, w: Walker): Waypoint {
  return w.leaving ? L.elevator : { x: w.p.x, y: w.p.y };
}

/** Applies a new layout: targets move, newcomers start at the elevator. */
export function retarget(m: FloorMotion, L: FloorLayout): void {
  const first = m.layout === null;
  m.layout = L;
  const seen = new Set<string>();
  for (const p of L.people) {
    const key = personKey(p);
    seen.add(key);
    const w = m.walkers.get(key);
    if (w) {
      const moved = w.leaving || w.p.x !== p.x || w.p.y !== p.y;
      w.p = p;
      w.leaving = false;
      w.fade = 0;
      // A playing cue keeps its path; the person heads here when it ends.
      if (moved && !w.cue) {
        w.path = route(L, w, p);
        w.wait = 0;
        w.idle = 0;
      }
    } else {
      const start = first ? p : L.elevator;
      m.walkers.set(key, {
        p,
        x: start.x,
        y: start.y,
        path: route(L, start, p),
        wait: 0,
        leaving: false,
        fade: 0,
        idle: 0,
        errands: 0,
        queue: [],
        cue: null,
        cueId: 0,
        cueMs: 0,
        stepMs: 0,
        carry: null,
        held: null,
        seat: null,
        aim: null,
        say: null,
      });
    }
  }
  for (const [key, w] of m.walkers)
    if (!seen.has(key) && !w.leaving) {
      w.leaving = true;
      w.p = { ...w.p, x: L.elevator.x, y: L.elevator.y, seated: false };
      if (!w.cue) {
        w.path = route(L, w, L.elevator);
        w.wait = 0;
      }
    }
}

/** The spot `to` names in `L`, seen from walker `w`; null if it is gone. */
function resolve(m: FloorMotion, L: FloorLayout, w: Walker | null, to: CueTarget): Waypoint | null {
  if ('x' in to) return { x: to.x, y: to.y };
  if ('person' in to) {
    const o = m.walkers.get(to.person);
    return o && !o.leaving ? { x: o.p.x, y: o.p.y } : null;
  }
  switch (to.place) {
    case 'elevator':
      return { x: L.elevator.x, y: L.elevator.y };
    case 'sky':
      return { x: Math.round(L.w / 2), y: 8 };
    case 'help': {
      const help = L.rooms.find((r) => r.kind === 'help');
      return help ? { x: help.x + help.w - 44, y: help.aisleY } : null;
    }
    case 'hall':
      if (!w) return null;
      return L.orientation === 'portrait'
        ? { x: L.hall.walk, y: Math.round(w.y) }
        : { x: Math.round(w.x), y: L.hall.walk };
    case 'door': {
      const room = w ? roomAt(L, w) : null;
      if (!room || room.doors.length === 0) return null;
      const d = room.doors.reduce((a, b) =>
        Math.abs(b.x - (w?.x ?? 0)) < Math.abs(a.x - (w?.x ?? 0)) ? b : a,
      );
      // The barrier spans the doorway (DOOR_W = 20) just inside it.
      return { x: d.x - 10, y: d.wall === 'h' ? d.y - 1 : d.y - 2 };
    }
  }
}

/** Ends `w`'s playing cue; it heads where the snapshot puts it. */
function endCue(L: FloorLayout | null, w: Walker): void {
  w.cue = null;
  w.cueMs = 0;
  w.stepMs = 0;
  w.aim = null;
  w.carry = null;
  if (L) {
    w.path = route(L, w, home(L, w));
    w.wait = 0;
    w.idle = 0;
  }
}

/**
 * Queues `cue` for its person and returns whether it was taken. A cue for
 * someone not on the floor (or leaving it, unless it is their own last
 * errand) is dropped; a floor cue (`who` null) plays its bursts at once.
 */
export function playCue(m: FloorMotion, cue: FloorCue, fx?: Effects, now = 0): boolean {
  const L = m.layout;
  if (!L) return false;
  if (cue.who === null) {
    let any = false;
    cue.steps.forEach((st, i) => {
      if (st.do !== 'burst' || !fx) return;
      const at = st.at ? resolve(m, L, null, st.at) : null;
      if (!at) return;
      addBurst(fx, { kind: st.kind, x: at.x, y: at.y, start: now, seed: cue.id * 13 + i });
      any = true;
    });
    return any;
  }
  const w = m.walkers.get(cue.who);
  if (!w || (w.leaving && w.path.length === 0 && w.fade > 0)) return false;
  w.queue.push(cue);
  if (w.queue.length > CUE_QUEUE_MAX) w.queue.splice(0, w.queue.length - CUE_QUEUE_MAX);
  return true;
}

/**
 * The backlog collapses: every cue, bubble and burst is dropped and
 * everyone jumps to where the snapshot puts them (leavers are gone).
 */
export function collapse(m: FloorMotion, fx?: Effects): void {
  if (fx) clearEffects(fx);
  for (const [key, w] of m.walkers) {
    if (w.leaving) {
      m.walkers.delete(key);
      continue;
    }
    w.queue = [];
    w.cue = null;
    w.cueMs = 0;
    w.stepMs = 0;
    w.aim = null;
    w.carry = null;
    w.held = null;
    w.say = null;
    w.x = w.p.x;
    w.y = w.p.y;
    w.path = [];
    w.wait = 0;
  }
}

/** Plays `w`'s cue steps that need no time, up to one that does. */
function runCue(m: FloorMotion, L: FloorLayout, w: Walker, dt: number, fx?: Effects, now = 0) {
  while (w.cue && w.cue.length > 0) {
    const st = w.cue[0];
    if (st.do === 'carry') {
      w.carry = st.item;
    } else if (st.do === 'give') {
      const o = m.walkers.get(st.to);
      if (o && o !== w && w.carry) o.held = { item: w.carry, ms: HELD_MS };
      w.carry = null;
    } else if (st.do === 'say') {
      const text = st.text?.trim();
      w.say = {
        icon: st.icon,
        text: text
          ? text.length > SAY_TEXT_MAX
            ? `${text.slice(0, SAY_TEXT_MAX - 1)}…`
            : text
          : undefined,
        ms: Math.min(st.ms ?? SAY_MS, CUE_MAX_MS),
      };
    } else if (st.do === 'burst') {
      const at = st.at ? resolve(m, L, w, st.at) : { x: Math.round(w.x), y: Math.round(w.y) };
      if (at && fx) {
        const seed = w.cueId * 13 + w.cue.length;
        addBurst(fx, { kind: st.kind, x: at.x, y: at.y, start: now, seed });
      }
    } else if (st.do === 'wait') {
      if (w.stepMs === 0) w.path = [];
      w.stepMs += dt;
      if (w.stepMs < st.ms) return;
      w.stepMs = 0;
    } else if ('person' in st.to && st.to.follow) {
      // walk up to someone, who may be walking too: head for where they
      // are, and plan again when the way runs out or they have moved far
      // from it. It ends when they are close, or gone.
      const o = m.walkers.get(st.to.person);
      if (!o || o === w) {
        endCue(L, w);
        return;
      }
      if (Math.hypot(o.x - w.x, o.y - w.y) > FOLLOW_GAP) {
        const there = { x: Math.round(o.x), y: Math.round(o.y) };
        const moved = w.aim ? Math.hypot(there.x - w.aim.x, there.y - w.aim.y) : Infinity;
        if (w.stepMs === 0 || w.path.length === 0 || (w.stepMs > REAIM_MS && moved > REAIM_PX)) {
          w.path = route(L, w, there);
          w.aim = there;
          w.wait = 0;
          w.stepMs = 1;
        } else w.stepMs += dt;
        return;
      }
      w.path = [];
      w.aim = null;
      w.stepMs = 0;
    } else {
      // walk: pick the way once, then wait until there.
      if (w.stepMs === 0) {
        const to = resolve(m, L, w, st.to);
        if (!to) {
          endCue(L, w);
          return;
        }
        w.path = route(L, w, to);
        w.wait = 0;
        w.stepMs = 1;
      }
      if (w.path.length > 0) return;
      w.stepMs = 0;
    }
    w.cue.shift();
  }
  if (w.cue) endCue(L, w);
}

const FIDGETS = new Set(['retrying', 'queued', 'plan', 'input', 'approval']);

/** An errand for someone who has stood still long enough, or null. */
function errand(L: FloorLayout, w: Walker): Waypoint[] | null {
  if (w.p.seated || !FIDGETS.has(w.p.state)) return null;
  const room = roomAt(L, w.p);
  if (!room) return null;
  const roll = hash(w.p.identifier, w.errands * 7 + 1);
  const spot = { x: w.p.x, y: w.p.y };
  const there = (to: Waypoint, wait: number): Waypoint[] => {
    const go = route(L, spot, to);
    go[go.length - 1].wait = wait;
    return [...go, ...route(L, to, spot)];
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
  return there({ x: Math.max(room.x + 4, spot.x + dx), y: spot.y }, 700);
}

export interface StepOptions {
  /** Where cue bursts go. */
  fx?: Effects;
  /** The Floor's clock now (ms): when a cue's burst starts. */
  now?: number;
}

/** Advances everyone by dt milliseconds and returns where they stand. */
export function step(m: FloorMotion, dt: number, opts: StepOptions = {}): Placed[] {
  const out: Placed[] = [];
  const L = m.layout;
  for (const [id, w] of m.walkers) {
    // The next cue starts when the last one has ended.
    if (!w.cue && w.queue.length > 0 && L) {
      const next = w.queue.shift();
      if (next) {
        w.cue = [...next.steps];
        w.cueId = next.id;
        w.cueMs = 0;
        w.stepMs = 0;
      }
    }
    if (w.cue && L) {
      w.cueMs += dt;
      if (w.cueMs > CUE_MAX_MS) endCue(L, w);
      else runCue(m, L, w, dt, opts.fx, opts.now);
    }
    if (w.say) {
      w.say.ms -= dt;
      if (w.say.ms <= 0) w.say = null;
    }
    let budget = ((w.cue ? CUE_SPEED : SPEED) * dt) / 1000;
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
    const busy = w.cue !== null || w.queue.length > 0;
    const rx = Math.round(w.x);
    const ry = Math.round(w.y);
    if (arrived && w.p.seated && rx === w.p.x && ry === w.p.y) w.seat = { x: rx, y: ry };
    else if (w.seat && (rx !== w.seat.x || ry !== w.seat.y)) w.seat = null;
    if (w.held) {
      w.held.ms -= dt;
      if (arrived && !busy) w.held.ms = Math.min(w.held.ms, HELD_AFTER_MS);
      if (w.held.ms <= 0) w.held = null;
    }
    if (w.leaving && arrived && !busy) {
      w.fade += dt;
      if (w.fade >= FADE_MS) {
        m.walkers.delete(id);
        continue;
      }
    }
    if (!w.leaving && arrived && !busy && L) {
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
      x: rx,
      y: ry,
      walking: !arrived && w.wait <= 0,
      seated: arrived && w.seat !== null,
      alpha: w.leaving && arrived && !busy ? 1 - w.fade / FADE_MS : 1,
      carry: w.carry ?? w.held?.item ?? w.p.carry ?? null,
      say: w.say ? { icon: w.say.icon, text: w.say.text } : null,
    });
  }
  return out;
}

/** True while anyone is still on the way somewhere or playing a cue. */
export function moving(m: FloorMotion): boolean {
  for (const w of m.walkers.values())
    if (w.leaving || w.path.length > 0 || w.cue !== null || w.queue.length > 0) return true;
  return false;
}
