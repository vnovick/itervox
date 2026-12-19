// The Floor's layout: a pure function from who is where (FloorInput) to
// rooms, desks, doors, the hallway and where each person stands, in logical
// pixels. Two arrangements:
//  - landscape: a top row (local room, a room per remote host, a billboard
//    on the free wall) over the hallway, over a bottom row (help desk,
//    lobby with the elevator). Doors sit in the walls facing the hallway.
//  - portrait (phones): the rooms stacked top to bottom with a hallway
//    running down the right side; each room's door is in its right wall.
// The window band with the city outside runs across the top in both.

import { WORKING_STATES, visorFor, type CrewState } from '../sprite';

/** One agent on the floor. */
export interface FloorAgent {
  /** The work item it is on (an issue identifier); also its label and key. */
  identifier: string;
  title?: string;
  profile: string;
  backend: string;
  state: CrewState;
  /**
   * Sub-agents this agent has running. Up to 3 show as small holograms of
   * it at its desk; 0 or absent shows none.
   */
  helpers?: number;
  /**
   * Who this is, when one work item can have several agents (its worker
   * and then its reviewer): each key is its own person, who walks in and
   * out on their own. Defaults to `identifier`. Cues name people by it.
   */
  key?: string;
  /** Something the agent holds while the snapshot says so (a partial page while it waits to retry). */
  carry?: 'page' | 'partial' | 'envelope' | 'ticket';
  /** A steering message for this agent: waiting on its desk, or dropped (greyed). */
  mail?: 'queued' | 'dropped';
}

/** Who is where. Anything that does not fit is counted in `more`. */
export interface FloorInput {
  /** Desks in the local room. */
  slots: number;
  /** The capacity shown on the local room's sign (defaults to `slots`). */
  capacity?: number;
  /**
   * Agents at the local desks, in desk order; null leaves that desk empty
   * (keepDesks uses it, so people keep their desk when someone leaves).
   */
  local: (FloorAgent | null)[];
  /** A room per remote host (at most 3 shown), with its agents. */
  remote: { host: string; agents: FloorAgent[] }[];
  /** Agents waiting on a person. */
  help: FloorAgent[];
  /** Agents waiting their turn (queued, retrying, paused, held). */
  lobby: FloorAgent[];
  more?: number;
}

export type FloorOrientation = 'landscape' | 'portrait';

export const WINDOW_H = 30;
const DESK_W = 38;
const MAX_LOCAL = 8;
const MAX_HOSTS = 3;
const MAX_ROW = 6;
const SLOT_W = 60;
/** Where the lobby's waiting line starts, clear of the vending machine. */
const LOBBY_LINE = 70;
/** The hallway between the rooms. */
const HALL = 26;
/** A doorway: a person (18 px wide) fits with room to spare. */
export const DOOR_W = 20;

export type RoomKind = 'local' | 'ssh' | 'help' | 'lobby';
/** A doorway's centre and the wall it is in: 'h' top/bottom, 'v' left/right. */
export interface FloorDoor {
  x: number;
  y: number;
  wall: 'h' | 'v';
}
export interface FloorRoom {
  kind: RoomKind;
  name: string;
  x: number;
  y: number;
  w: number;
  h: number;
  /** Working agents in a remote room: packets run to the main floor. */
  busy?: boolean;
  doors: FloorDoor[];
  /** Where people walk inside the room (a person's y). */
  aisleY: number;
}
export interface FloorDesk {
  x: number;
  y: number;
  /** The occupant's visor colour while it works, else null (screen off). */
  glow: string | null;
}
export interface FloorPerson extends FloorAgent {
  title: string;
  x: number;
  y: number;
  seated: boolean;
}
export interface FloorLayout {
  orientation: FloorOrientation;
  w: number;
  h: number;
  rooms: FloorRoom[];
  desks: FloorDesk[];
  people: FloorPerson[];
  elevator: { x: number; y: number };
  /**
   * The hallway: its rectangle, and the line people walk along it — a y for
   * a landscape hallway (they walk along x), an x for a portrait one.
   */
  hall: { x: number; y: number; w: number; h: number; walk: number };
  /** Where a lobby idler stands to use the vending machine. */
  vending: { x: number; y: number };
  /** Free wall at the end of the top row: a neon billboard goes there. */
  billboard: { x: number; y: number; w: number; h: number } | null;
  more: number;
}

function place(a: FloorAgent, x: number, y: number, seated: boolean): FloorPerson {
  return { ...a, title: a.title ?? a.identifier, x, y, seated };
}

function deskGlow(a: FloorAgent | undefined): string | null {
  return a && WORKING_STATES.includes(a.state) ? visorFor(a.backend) : null;
}

/**
 * The layout for `input`. `minW` stretches it (the lobby in landscape, every
 * room in portrait) so the floor fills its container.
 */
export function computeFloorLayout(
  input: FloorInput,
  minW = 0,
  orientation: FloorOrientation = 'landscape',
): FloorLayout {
  return orientation === 'portrait' ? portrait(input, minW) : landscape(input, minW);
}

/**
 * `local` with everyone at the desk `prev` gave them (by key, see
 * FloorAgent.key), so nobody changes desks when someone else leaves;
 * newcomers take the free desks in order. Returns the desk list for
 * FloorInput.local (null: an empty desk) and the assignment to pass as
 * `prev` next time.
 */
export function keepDesks(
  prev: ReadonlyMap<string, number>,
  local: readonly (FloorAgent | null)[],
  slots: number,
): { local: (FloorAgent | null)[]; desks: Map<string, number> } {
  const agents = local.filter((a): a is FloorAgent => a !== null);
  const size = Math.max(1, Math.min(MAX_LOCAL, Math.max(slots, agents.length)));
  const out: (FloorAgent | null)[] = Array.from({ length: size }, () => null);
  const desks = new Map<string, number>();
  const rest: FloorAgent[] = [];
  for (const a of agents) {
    const key = a.key ?? a.identifier;
    const at = prev.get(key);
    if (at !== undefined && at < size && out[at] === null && !desks.has(key)) {
      out[at] = a;
      desks.set(key, at);
    } else rest.push(a);
  }
  let free = 0;
  for (const a of rest) {
    while (free < size && out[free] !== null) free++;
    if (free >= size) break;
    out[free] = a;
    desks.set(a.key ?? a.identifier, free);
  }
  while (out.length > 0 && out[out.length - 1] === null) out.pop();
  return { local: out, desks };
}

function landscape(input: FloorInput, minW: number): FloorLayout {
  const slots = Math.max(1, Math.min(MAX_LOCAL, Math.max(input.slots, input.local.length)));
  const cap = input.capacity ?? input.slots;
  const localCols = Math.min(4, slots);
  const topY = WINDOW_H + 6;
  const topH = 30 + Math.ceil(slots / 4) * 48;
  const rooms: FloorRoom[] = [];
  const desks: FloorDesk[] = [];
  const people: FloorPerson[] = [];

  // Top-row rooms open onto the hallway through their bottom wall; people
  // walk along an aisle under the last row of desks.
  const topRoom = (kind: RoomKind, name: string, rx: number, w: number): FloorRoom => ({
    kind,
    name,
    x: rx,
    y: topY,
    w,
    h: topH,
    doors: [{ x: rx + Math.round(w / 2), y: topY + topH, wall: 'h' }],
    aisleY: topY + topH - 22,
  });
  let x = 4;
  rooms.push(topRoom('local', `LOCAL // ${String(cap)} SLOTS`, x, 14 + localCols * DESK_W));
  for (let i = 0; i < slots; i++) {
    const dx = x + 9 + (i % 4) * DESK_W;
    const dy = topY + 24 + Math.floor(i / 4) * 48;
    const a = input.local[i] ?? undefined;
    desks.push({ x: dx, y: dy, glow: deskGlow(a) });
    if (a) people.push(place(a, dx, dy, true));
  }
  x += 14 + localCols * DESK_W + 6;
  for (const host of input.remote.slice(0, MAX_HOSTS)) {
    const here = host.agents.slice(0, 4);
    const cols = Math.max(1, here.length);
    const name = `REMOTE // ${host.host}`;
    // Wide enough for its sign (6 px monospace, about 3.7 px a character).
    const w = Math.max(70, 24 + cols * DESK_W, Math.ceil(name.length * 3.7) + 12);
    const room: FloorRoom = { ...topRoom('ssh', name, x, w), busy: false };
    rooms.push(room);
    for (let i = 0; i < cols; i++) {
      const dx = x + 9 + i * DESK_W;
      const dy = topY + 24;
      const a = i < here.length ? here[i] : undefined;
      const glow = deskGlow(a);
      if (glow) room.busy = true;
      desks.push({ x: dx, y: dy, glow });
      if (a) people.push(place(a, dx, dy, true));
    }
    x += w + 6;
  }

  // Bottom row: the help desk and the lobby.
  const help = input.help.slice(0, MAX_ROW);
  const lobby = input.lobby.slice(0, MAX_ROW);
  const hallY = topY + topH;
  const by = hallY + HALL;
  const helpW = Math.max(110, 20 + help.length * SLOT_W);
  // Room for the vending machine and its customer, the line, and the
  // elevator with its door.
  const lobbyMin = 120 + Math.max(2, lobby.length) * SLOT_W;
  const w = Math.max(x, 4 + helpW + 6 + lobbyMin + 4, 360, Math.floor(minW));
  const lobbyX = 4 + helpW + 6;
  const lobbyW = w - lobbyX - 4;
  // Bottom-row rooms open onto the hallway through their top wall; people
  // walk along the line where they stand.
  rooms.push({
    kind: 'help',
    name: 'HELP DESK',
    x: 4,
    y: by,
    w: helpW,
    h: 74,
    doors: [{ x: 4 + helpW - 18, y: by, wall: 'h' }],
    aisleY: by + 24,
  });
  rooms.push({
    kind: 'lobby',
    name: 'LOBBY',
    x: lobbyX,
    y: by,
    w: lobbyW,
    h: 74,
    // One door by the waiting line, one by the elevator.
    doors: [
      { x: lobbyX + 109, y: by, wall: 'h' },
      { x: lobbyX + lobbyW - 62, y: by, wall: 'h' },
    ],
    aisleY: by + 24,
  });
  help.forEach((a, i) => {
    people.push(place(a, 14 + i * SLOT_W, by + 24, false));
  });
  lobby.forEach((a, i) => {
    people.push(place(a, lobbyX + LOBBY_LINE + i * SLOT_W, by + 24, false));
  });
  return {
    orientation: 'landscape',
    w,
    h: by + 78,
    rooms,
    desks,
    people,
    elevator: { x: lobbyX + lobbyW - 26, y: by + 24 },
    hall: { x: 4, y: hallY, w: w - 8, h: HALL, walk: hallY + 10 },
    vending: { x: lobbyX + 30, y: by + 26 },
    billboard: w - 4 - x >= 80 ? { x, y: topY, w: w - 4 - x, h: topH } : null,
    more:
      (input.more ?? 0) +
      Math.max(0, input.lobby.length - lobby.length) +
      Math.max(0, input.help.length - help.length),
  };
}

/** Phones: rooms stacked, a hallway down the right side, doors in its wall. */
function portrait(input: FloorInput, minW: number): FloorLayout {
  const PER_ROW = 4;
  const LINE_W = 44;
  const slots = Math.max(1, Math.min(MAX_LOCAL, Math.max(input.slots, input.local.length)));
  const cap = input.capacity ?? input.slots;
  const w = Math.max(200, Math.floor(minW));
  const hallW = 24;
  const roomW = w - 8 - hallW - 4;
  const hallX = 4 + roomW + 4;
  const rooms: FloorRoom[] = [];
  const desks: FloorDesk[] = [];
  const people: FloorPerson[] = [];
  let y = WINDOW_H + 6;
  const room = (kind: RoomKind, name: string, h: number, aisleY: number): FloorRoom => {
    const r: FloorRoom = {
      kind,
      name,
      x: 4,
      y,
      w: roomW,
      h,
      doors: [{ x: 4 + roomW, y: aisleY + 3, wall: 'v' }],
      aisleY,
    };
    rooms.push(r);
    y += h + 6;
    return r;
  };
  const deskRows = Math.ceil(slots / PER_ROW);
  const local = room(
    'local',
    `LOCAL // ${String(cap)} SLOTS`,
    30 + deskRows * 48,
    y + 30 + deskRows * 48 - 22,
  );
  for (let i = 0; i < slots; i++) {
    const dx = local.x + 9 + (i % PER_ROW) * DESK_W;
    const dy = local.y + 24 + Math.floor(i / PER_ROW) * 48;
    const a = input.local[i] ?? undefined;
    desks.push({ x: dx, y: dy, glow: deskGlow(a) });
    if (a) people.push(place(a, dx, dy, true));
  }
  for (const host of input.remote.slice(0, MAX_HOSTS)) {
    const here = host.agents.slice(0, PER_ROW);
    const r: FloorRoom = { ...room('ssh', `REMOTE // ${host.host}`, 78, y + 56), busy: false };
    rooms[rooms.length - 1] = r;
    here.forEach((a, i) => {
      const dx = r.x + 9 + i * DESK_W;
      const glow = deskGlow(a);
      if (glow) r.busy = true;
      desks.push({ x: dx, y: r.y + 24, glow });
      people.push(place(a, dx, r.y + 24, true));
    });
    if (here.length === 0) desks.push({ x: r.x + 9, y: r.y + 24, glow: null });
  }
  const perLine = Math.max(1, Math.floor((roomW - 40) / LINE_W));
  const help = input.help.slice(0, MAX_ROW);
  const helpRows = Math.max(1, Math.ceil(help.length / perLine));
  const helpRoom = room('help', 'HELP DESK', 44 + helpRows * 30, y + 24);
  help.forEach((a, i) => {
    people.push(
      place(
        a,
        helpRoom.x + 10 + (i % perLine) * LINE_W,
        helpRoom.y + 24 + Math.floor(i / perLine) * 30,
        false,
      ),
    );
  });
  // The lobby: the vending machine on the left, the line, the elevator by
  // the door on the right.
  const lobbyPerLine = Math.max(1, Math.floor((roomW - 40 - 34) / LINE_W));
  const lobby = input.lobby.slice(0, MAX_ROW);
  const lobbyRows = Math.max(1, Math.ceil(lobby.length / lobbyPerLine));
  const lobbyRoom = room('lobby', 'LOBBY', 50 + lobbyRows * 30, y + 24);
  lobby.forEach((a, i) => {
    people.push(
      place(
        a,
        lobbyRoom.x + 36 + (i % lobbyPerLine) * LINE_W,
        lobbyRoom.y + 24 + Math.floor(i / lobbyPerLine) * 30,
        false,
      ),
    );
  });
  const h = y - 6 + 4;
  return {
    orientation: 'portrait',
    w,
    h,
    rooms,
    desks,
    people,
    elevator: { x: lobbyRoom.x + lobbyRoom.w - 24, y: lobbyRoom.aisleY },
    hall: { x: hallX, y: WINDOW_H + 6, w: hallW, h: h - WINDOW_H - 10, walk: hallX + 3 },
    vending: { x: lobbyRoom.x + 22, y: lobbyRoom.aisleY + 2 },
    billboard: null,
    more:
      (input.more ?? 0) +
      Math.max(0, input.lobby.length - lobby.length) +
      Math.max(0, input.help.length - help.length),
  };
}
