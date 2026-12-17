// The Floor view's layout, a pure function of the issues and the snapshot
// fields crew mode reads: rooms, desks and where each person stands, in
// logical pixels. Above the rooms runs the window band (the city outside);
// the elevator sits at the right end of the lobby.

import type { TrackerIssue } from '../../../../types/schemas';
import {
  crewBackendFor,
  crewStateFor,
  type selectCrewSnap,
} from '../../../../components/itervox/pixel/crewState';
import type { CrewState } from '../../../../components/itervox/pixel/sprite';
import { VISOR } from '../../../../components/itervox/pixel/sprite';

export type CrewSnap = ReturnType<typeof selectCrewSnap>;

export const WINDOW_H = 30;
const DESK_W = 38;
const MAX_LOCAL = 8;
const MAX_ROW = 6;
const SLOT_W = 60;
/** Where the lobby's waiting line starts, clear of the vending machine. */
const LOBBY_LINE = 70;
/** The hallway between the two rows of rooms. */
const HALL_H = 26;
/** A doorway: a person (18 px wide) fits with room to spare. */
export const DOOR_W = 20;

export type RoomKind = 'local' | 'ssh' | 'help' | 'lobby';
export interface FloorRoom {
  kind: RoomKind;
  name: string;
  x: number;
  y: number;
  w: number;
  h: number;
  /** Working agents in an SSH room: packets run to the main floor. */
  busy?: boolean;
  /** Doorways onto the hallway: each one's centre x and the wall it is in. */
  doors: { x: number; y: number }[];
  /** Where people walk inside the room (a person's y). */
  aisleY: number;
}
export interface FloorDesk {
  x: number;
  y: number;
  /** The occupant's visor colour while it works, else null (screen off). */
  glow: string | null;
}
export interface FloorPerson {
  identifier: string;
  title: string;
  profile: string;
  backend: string;
  state: CrewState;
  x: number;
  y: number;
  seated: boolean;
}
export interface FloorLayout {
  w: number;
  h: number;
  rooms: FloorRoom[];
  desks: FloorDesk[];
  people: FloorPerson[];
  elevator: { x: number; y: number };
  /** The hallway between the two rows, where people walk between rooms. */
  corridorY: number;
  hall: { y: number; h: number };
  /** Where a lobby idler stands to use the vending machine. */
  vending: { x: number; y: number };
  /** Free wall at the end of the top row: a neon billboard goes there. */
  billboard: { x: number; y: number; w: number; h: number } | null;
  more: number;
}

const WORKING: readonly CrewState[] = ['running', 'thinking', 'reviewing'];

/** minW stretches the lobby so the floor fills its container. */
export function computeFloorLayout(
  issues: TrackerIssue[],
  snap: CrewSnap | null,
  minW = 0,
): FloorLayout {
  const byId = new Map(issues.map((i) => [i.identifier, i]));
  const person = (
    identifier: string,
    state: CrewState,
    x: number,
    y: number,
    seated: boolean,
  ): FloorPerson => {
    const issue = byId.get(identifier);
    const profile =
      issue?.agentProfile ??
      snap?.inputRequired.find((e) => e.identifier === identifier)?.profile ??
      'default';
    const backend = issue ? crewBackendFor(issue, snap) : 'claude';
    return { identifier, title: issue?.title ?? identifier, profile, backend, state, x, y, seated };
  };
  const stateOf = (identifier: string): CrewState =>
    crewStateFor(byId.get(identifier) ?? { identifier, orchestratorState: 'running' }, snap);

  const running = snap?.running ?? [];
  const local = running.filter((r) => !r.workerHost);
  const hosts = [
    ...new Set([
      ...(snap?.sshHosts ?? []).map((h) => h.host),
      ...running.flatMap((r) => (r.workerHost ? [r.workerHost] : [])),
    ]),
  ].slice(0, 3);
  const cap = snap?.maxConcurrentAgents ?? 3;
  const slots = Math.max(1, Math.min(MAX_LOCAL, Math.max(cap, local.length)));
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
    doors: [{ x: rx + Math.round(w / 2), y: topY + topH }],
    aisleY: topY + topH - 22,
  });
  let x = 4;
  rooms.push(topRoom('local', `LOCAL // ${String(cap)} SLOTS`, x, 14 + localCols * DESK_W));
  for (let i = 0; i < slots; i++) {
    const dx = x + 9 + (i % 4) * DESK_W;
    const dy = topY + 24 + Math.floor(i / 4) * 48;
    const r = i < local.length ? local[i] : undefined;
    const state = r ? stateOf(r.identifier) : null;
    const p = r && state ? person(r.identifier, state, dx, dy, true) : null;
    desks.push({
      x: dx,
      y: dy,
      glow: p && WORKING.includes(p.state) ? (VISOR[p.backend] ?? '#9db7ff') : null,
    });
    if (p) people.push(p);
  }
  x += 14 + localCols * DESK_W + 6;
  for (const host of hosts) {
    const here = running.filter((r) => r.workerHost === host).slice(0, 4);
    const cols = Math.max(1, here.length);
    // Wide enough for its sign (6 px monospace, about 3.7 px a character).
    const w = Math.max(70, 24 + cols * DESK_W, Math.ceil(`REMOTE // ${host}`.length * 3.7) + 12);
    const room: FloorRoom = { ...topRoom('ssh', `REMOTE // ${host}`, x, w), busy: false };
    rooms.push(room);
    for (let i = 0; i < cols; i++) {
      const dx = x + 9 + i * DESK_W;
      const dy = topY + 24;
      const r = i < here.length ? here[i] : undefined;
      const state = r ? stateOf(r.identifier) : null;
      const p = r && state ? person(r.identifier, state, dx, dy, true) : null;
      const working = p !== null && WORKING.includes(p.state);
      if (working) room.busy = true;
      desks.push({ x: dx, y: dy, glow: working ? (VISOR[p.backend] ?? '#9db7ff') : null });
      if (p) people.push(p);
    }
    x += w + 6;
  }

  // Bottom row: the help desk and the lobby.
  const inputs = snap?.inputRequired ?? [];
  const help = inputs.slice(0, MAX_ROW);
  const waiting: { id: string; state: CrewState }[] = [];
  for (const r of snap?.retrying ?? []) waiting.push({ id: r.identifier, state: 'retrying' });
  for (const id of snap?.paused ?? []) waiting.push({ id, state: 'paused' });
  for (const i of issues) {
    const id = i.identifier;
    if (waiting.some((w) => w.id === id) || help.some((h) => h.identifier === id)) continue;
    if (running.some((r) => r.identifier === id)) continue;
    const st = crewStateFor(i, snap);
    if (st === 'plan' || st === 'queued') waiting.push({ id, state: st });
  }
  const lobby = waiting.slice(0, MAX_ROW);
  const hallY = topY + topH;
  const by = hallY + HALL_H;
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
    doors: [{ x: 4 + helpW - 18, y: by }],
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
      { x: lobbyX + 109, y: by },
      { x: lobbyX + lobbyW - 62, y: by },
    ],
    aisleY: by + 24,
  });
  help.forEach((e, i) => {
    people.push(
      person(
        e.identifier,
        e.guardrailApproval ? 'approval' : 'input',
        14 + i * SLOT_W,
        by + 24,
        false,
      ),
    );
  });
  lobby.forEach((e, i) => {
    people.push(person(e.id, e.state, lobbyX + LOBBY_LINE + i * SLOT_W, by + 24, false));
  });
  return {
    w,
    h: by + 78,
    rooms,
    desks,
    people,
    elevator: { x: lobbyX + lobbyW - 26, y: by + 24 },
    corridorY: hallY + 10,
    hall: { y: hallY, h: HALL_H },
    vending: { x: lobbyX + 30, y: by + 26 },
    billboard: w - 4 - x >= 80 ? { x, y: topY, w: w - 4 - x, h: topH } : null,
    more: waiting.length - lobby.length + Math.max(0, inputs.length - help.length),
  };
}
