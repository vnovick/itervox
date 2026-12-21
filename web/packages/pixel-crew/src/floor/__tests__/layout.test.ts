import { describe, expect, it } from 'vitest';
import { DOOR_W, computeFloorLayout, keepDesks, type FloorAgent, type FloorInput } from '../layout';
import { moving, newMotion, retarget, roomAt, step } from '../motion';

const agent = (identifier: string, state: FloorAgent['state'] = 'running'): FloorAgent => ({
  identifier,
  profile: 'default',
  backend: 'claude',
  state,
});

const input = (over: Partial<FloorInput> = {}): FloorInput => ({
  slots: 3,
  local: [],
  remote: [],
  help: [],
  lobby: [],
  ...over,
});

/** Walks a motion to rest, checking each step that walls are crossed only at doors. */
function walkThroughDoors(
  L: ReturnType<typeof computeFloorLayout>,
  m: ReturnType<typeof newMotion>,
) {
  let prev = step(m, 0);
  let crossings = 0;
  for (let i = 0; i < 4000 && moving(m); i++) {
    const now = step(m, 10);
    for (const pl of now) {
      const before = prev.find((q) => q.p.identifier === pl.p.identifier);
      if (!before) continue;
      const a = roomAt(L, before);
      const b = roomAt(L, pl);
      if (a === b) continue;
      crossings++;
      const room = a ?? b;
      expect(room).not.toBeNull();
      if (!room) continue;
      const off = Math.min(
        ...room.doors.map((d) =>
          d.wall === 'h' ? Math.abs(pl.x + 7 - d.x) : Math.abs(pl.y + 3 - d.y),
        ),
      );
      expect(off).toBeLessThanOrEqual(DOOR_W / 2);
    }
    prev = now;
  }
  return crossings;
}

describe('computeFloorLayout', () => {
  it('landscape: desks per slot, a room per host, help desk and lobby below the hallway', () => {
    const L = computeFloorLayout(
      input({
        local: [agent('A-1')],
        remote: [{ host: 'gpu-1', agents: [agent('R-1', 'reviewing')] }],
        help: [agent('H-1', 'input')],
        lobby: [agent('Q-1', 'retrying'), agent('Q-2', 'paused')],
      }),
    );
    expect(L.orientation).toBe('landscape');
    expect(L.rooms.map((r) => r.kind)).toEqual(['local', 'ssh', 'help', 'lobby']);
    expect(L.desks.filter((d) => d.glow)).toHaveLength(2);
    expect(L.rooms.find((r) => r.kind === 'ssh')?.busy).toBe(true);
    const top = L.rooms[0];
    expect(L.hall.y).toBe(top.y + top.h);
    expect(L.rooms.every((r) => r.doors.every((d) => d.wall === 'h'))).toBe(true);
  });

  it('portrait: rooms stacked, the hallway down the right, doors in the right wall', () => {
    const L = computeFloorLayout(
      input({
        local: [agent('A-1'), agent('A-2')],
        remote: [{ host: 'gpu-1', agents: [agent('R-1')] }],
        help: [agent('H-1', 'input')],
        lobby: [agent('Q-1', 'retrying'), agent('Q-2', 'paused'), agent('Q-3', 'plan')],
      }),
      0,
      'portrait',
    );
    expect(L.orientation).toBe('portrait');
    expect(L.w).toBeLessThanOrEqual(220);
    for (let i = 1; i < L.rooms.length; i++)
      expect(L.rooms[i].y).toBeGreaterThan(L.rooms[i - 1].y + L.rooms[i - 1].h);
    for (const r of L.rooms) {
      expect(r.doors).toEqual([{ x: r.x + r.w, y: r.aisleY + 3, wall: 'v' }]);
      expect(r.x + r.w).toBeLessThanOrEqual(L.hall.x);
    }
    // Everyone fits inside the floor.
    for (const p of L.people) expect(p.x + 18).toBeLessThanOrEqual(L.w);
  });

  it("keeps an agent's sub-agent count, and lights the desk of every activity", () => {
    const L = computeFloorLayout(
      input({
        local: [
          { ...agent('A-1', 'delegating'), helpers: 2 },
          agent('A-2', 'searching'),
          agent('A-3', 'thinking'),
        ],
      }),
    );
    expect(L.people.map((p) => [p.identifier, p.helpers ?? 0])).toEqual([
      ['A-1', 2],
      ['A-2', 0],
      ['A-3', 0],
    ]);
    expect(L.desks.filter((d) => d.glow)).toHaveLength(3);
  });

  it('counts who did not fit', () => {
    const lobby = Array.from({ length: 9 }, (_, i) => agent(`Q-${String(i)}`, 'queued'));
    expect(computeFloorLayout(input({ lobby, more: 2 })).more).toBe(5);
  });
});

describe('keepDesks', () => {
  const ids = (local: readonly (FloorAgent | null)[]) => local.map((a) => a?.identifier ?? null);

  it('keeps everyone at their desk when someone else leaves; a newcomer takes a free one', () => {
    const first = keepDesks(new Map(), [agent('A-1'), agent('A-2'), agent('A-3')], 4);
    expect(ids(first.local)).toEqual(['A-1', 'A-2', 'A-3']);
    // A-1 finishes: A-2 and A-3 stay put, the first desk stands empty.
    const second = keepDesks(first.desks, [agent('A-2'), agent('A-3')], 4);
    expect(ids(second.local)).toEqual([null, 'A-2', 'A-3']);
    // A-4 arrives and takes the free desk.
    const third = keepDesks(second.desks, [agent('A-2'), agent('A-3'), agent('A-4')], 4);
    expect(ids(third.local)).toEqual(['A-4', 'A-2', 'A-3']);
    const L = computeFloorLayout(input({ slots: 4, local: second.local }), 0, 'landscape');
    expect(L.people.map((p) => p.identifier)).toEqual(['A-2', 'A-3']);
    expect(L.desks.filter((d) => d.glow !== null)).toHaveLength(2);
    expect(L.people[0].x).toBe(
      computeFloorLayout(input({ slots: 4, local: first.local }), 0, 'landscape').people[1].x,
    );
  });

  it('knows people by key, so a reviewer is not its worker', () => {
    const w = { ...agent('A-1'), key: 'A-1:worker' };
    const r = { ...agent('A-1', 'reviewing'), key: 'A-1:reviewer' };
    const first = keepDesks(new Map(), [agent('A-2'), w], 3);
    const next = keepDesks(first.desks, [r, agent('A-2')], 3);
    expect(next.local.map((a) => a?.key ?? a?.identifier)).toEqual(['A-2', 'A-1:reviewer']);
  });

  it('fits everyone when the desks shrink, and drops nobody it can seat', () => {
    const first = keepDesks(new Map(), [agent('A-1'), agent('A-2'), agent('A-3'), agent('A-4')], 4);
    const shrunk = keepDesks(first.desks, [agent('A-4')], 2);
    expect(ids(shrunk.local)).toEqual(['A-4']);
    expect(shrunk.desks.get('A-4')).toBe(0);
  });
});

describe('walking', () => {
  it.each(['landscape', 'portrait'] as const)(
    '%s: from a desk to the lobby only through doors',
    (o) => {
      const start = computeFloorLayout(input({ local: [agent('A-1')] }), 0, o);
      const m = newMotion();
      retarget(m, start);
      const L = computeFloorLayout(input({ lobby: [agent('A-1', 'retrying')] }), 0, o);
      retarget(m, L);
      expect(walkThroughDoors(L, m)).toBe(2);
      expect(step(m, 0)[0]).toMatchObject({ x: L.people[0].x, y: L.people[0].y });
    },
  );

  it.each(['landscape', 'portrait'] as const)('%s: a newcomer comes out of the elevator', (o) => {
    const m = newMotion();
    retarget(m, computeFloorLayout(input(), 0, o));
    const L = computeFloorLayout(input({ local: [agent('N-1')] }), 0, o);
    retarget(m, L);
    expect(step(m, 0)[0]).toMatchObject({ x: L.elevator.x, y: L.elevator.y });
    walkThroughDoors(L, m);
    expect(step(m, 0)[0]).toMatchObject({ x: L.people[0].x, y: L.people[0].y });
  });
});
