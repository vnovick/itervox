import { describe, expect, it } from 'vitest';
import {
  DOOR_W,
  computeFloorLayout as layoutFromInput,
  moving,
  newMotion,
  retarget,
  roomAt,
  step,
} from '@itervox/pixel-crew';
import type { TrackerIssue } from '../../../../types/schemas';
import { activityMap } from '../crewActivity';
import { toFloorInput, type CrewSnap } from '../floorInput';

// The itervox side of the Floor end to end: issues and snapshot fields in,
// through toFloorInput, to the package's layout and walking.
const computeFloorLayout = (issues: TrackerIssue[], s: CrewSnap | null) =>
  layoutFromInput(toFloorInput(issues, s));

const issue = (identifier: string, orchestratorState = 'idle'): TrackerIssue =>
  ({ identifier, title: identifier, orchestratorState }) as unknown as TrackerIssue;

const snap = (over: Partial<CrewSnap> = {}): CrewSnap => ({
  running: [],
  retrying: [],
  paused: [],
  inputRequired: [],
  maxConcurrentAgents: 3,
  sshHosts: [],
  loaded: true,
  ...over,
});

describe('computeFloorLayout', () => {
  it('seats running agents, lights their desks and sends others to the help desk and lobby', () => {
    const issues = [issue('A-1', 'running'), issue('A-2'), issue('A-3')];
    const s = snap({
      running: [
        { identifier: 'A-1', backend: 'claude', lastEvent: 'tool_use' },
      ] as CrewSnap['running'],
      inputRequired: [{ identifier: 'A-2', profile: 'default' }] as CrewSnap['inputRequired'],
      retrying: [{ identifier: 'A-3' }] as CrewSnap['retrying'],
    });
    const L = computeFloorLayout(issues, s);
    const byId = Object.fromEntries(L.people.map((p) => [p.identifier, p]));
    expect(byId['A-1'].seated).toBe(true);
    expect(byId['A-1'].state).toBe('running');
    expect(L.desks.filter((d) => d.glow !== null)).toHaveLength(1);
    expect(L.desks).toHaveLength(3);
    expect(byId['A-2'].state).toBe('input');
    expect(byId['A-3'].state).toBe('retrying');
    const lobby = L.rooms.find((r) => r.kind === 'lobby');
    expect(lobby).toBeDefined();
    expect(L.elevator.x).toBeGreaterThan(byId['A-3'].x);
    expect(L.rooms.every((r) => r.y >= 30)).toBe(true);
  });

  it('seats a delegating agent with its sub-agents, and none for those waiting', () => {
    const t = '2026-12-17T10:00:00Z';
    const issues = [issue('A-1', 'running'), issue('A-2', 'running'), issue('A-3')];
    const s = snap({
      running: [
        { identifier: 'A-1', backend: 'claude' },
        { identifier: 'A-2', backend: 'codex' },
      ] as CrewSnap['running'],
      retrying: [{ identifier: 'A-3' }] as CrewSnap['retrying'],
    });
    const activity = activityMap([
      {
        identifier: 'A-1',
        runId: 'r1',
        lastTool: 'Task',
        lastToolAt: t,
        updatedAt: t,
        subagents: 2,
      },
      { identifier: 'A-2', runId: 'r2', lastTool: 'apply_patch', lastToolAt: t, updatedAt: t },
      { identifier: 'A-3', runId: 'r3', subagents: 1 },
    ]);
    const L = layoutFromInput(toFloorInput(issues, s, activity));
    const byId = Object.fromEntries(L.people.map((p) => [p.identifier, p]));
    expect([byId['A-1'].state, byId['A-1'].helpers]).toEqual(['delegating', 2]);
    expect([byId['A-2'].state, byId['A-2'].helpers]).toEqual(['editing', 0]);
    // A retrying issue waits in the lobby with no helpers, whatever its row says.
    expect([byId['A-3'].state, byId['A-3'].helpers]).toEqual(['retrying', 0]);
  });

  it('marks an SSH room busy only while a remote agent works', () => {
    const run = [
      { identifier: 'R-1', backend: 'codex', workerHost: 'gpu-1' },
    ] as CrewSnap['running'];
    const busy = computeFloorLayout([issue('R-1', 'running')], snap({ running: run }));
    expect(busy.rooms.find((r) => r.kind === 'ssh')?.busy).toBe(true);
    const idle = computeFloorLayout(
      [],
      snap({ sshHosts: [{ host: 'gpu-1' }] as CrewSnap['sshHosts'] }),
    );
    expect(idle.rooms.find((r) => r.kind === 'ssh')?.busy).toBe(false);
  });
});

describe('floor motion', () => {
  const run = (ids: string[]) =>
    computeFloorLayout(
      ids.map((id) => issue(id, 'running')),
      snap({
        running: ids.map((identifier) => ({
          identifier,
          backend: 'claude',
        })) as CrewSnap['running'],
      }),
    );

  it('places the first layout as is, then walks newcomers out of the elevator', () => {
    const m = newMotion();
    retarget(m, run(['A-1']));
    expect(step(m, 0)[0].walking).toBe(false);
    const L = run(['A-1', 'A-2']);
    retarget(m, L);
    const newcomer = step(m, 0).find((p) => p.p.identifier === 'A-2');
    expect(newcomer).toMatchObject({ x: L.elevator.x, y: L.elevator.y, walking: true });
    for (let i = 0; i < 2000 && moving(m); i++) step(m, 50);
    expect(moving(m)).toBe(false);
    const seated = step(m, 0).find((p) => p.p.identifier === 'A-2');
    expect(seated).toMatchObject({ x: seated?.p.x, y: seated?.p.y, walking: false });
  });

  it('walks a person who left into the elevator, fades them and drops them', () => {
    const m = newMotion();
    retarget(m, run(['A-1']));
    const L = run([]);
    retarget(m, L);
    let last = step(m, 0);
    expect(last[0].p.x).toBe(L.elevator.x);
    for (let i = 0; i < 400 && last.length > 0; i++) last = step(m, 50);
    expect(last).toHaveLength(0);
    expect(moving(m)).toBe(false);
  });

  it('a person who comes back before leaving turns around', () => {
    const m = newMotion();
    const L = run(['A-1']);
    retarget(m, L);
    retarget(m, run([]));
    step(m, 200);
    retarget(m, L);
    for (let i = 0; i < 2000 && moving(m); i++) step(m, 50);
    expect(step(m, 0)[0]).toMatchObject({ x: L.people[0].x, y: L.people[0].y, alpha: 1 });
  });

  it('walks between rooms only through doors, never through a wall', () => {
    const m = newMotion();
    const start = run(['A-1']);
    retarget(m, start);
    // A-1 stops running and waits in the lobby to retry.
    const L = computeFloorLayout(
      [issue('A-1')],
      snap({ retrying: [{ identifier: 'A-1' }] as CrewSnap['retrying'] }),
    );
    retarget(m, L);
    let prev: { x: number; y: number } = start.people[0];
    let crossings = 0;
    for (let i = 0; i < 2000 && moving(m); i++) {
      const [pl] = step(m, 10);
      const a = roomAt(L, prev);
      const b = roomAt(L, pl);
      if (a !== b) {
        crossings++;
        const room = a ?? b;
        expect(room).not.toBeNull();
        if (room) {
          const off = Math.min(...room.doors.map((d) => Math.abs(pl.x + 7 - d.x)));
          expect(off).toBeLessThanOrEqual(DOOR_W / 2);
        }
      }
      prev = pl;
    }
    expect(crossings).toBe(2); // out of the local room, into the lobby
    expect(step(m, 0)[0]).toMatchObject({ x: L.people[0].x, y: L.people[0].y });
  });

  it('someone waiting in the lobby goes on errands and comes back', () => {
    const L = computeFloorLayout(
      [issue('W-1')],
      snap({ retrying: [{ identifier: 'W-1' }] as CrewSnap['retrying'] }),
    );
    const m = newMotion();
    retarget(m, L);
    const home = L.people[0];
    let away = false;
    for (let i = 0; i < 4000; i++) {
      const [pl] = step(m, 10);
      if (pl.x !== home.x || pl.y !== home.y) away = true;
      if (away && !moving(m)) break;
    }
    expect(away).toBe(true);
    expect(step(m, 0)[0]).toMatchObject({ x: home.x, y: home.y, alpha: 1 });
  });

  it('a seated agent stays at the desk', () => {
    const m = newMotion();
    const L = run(['A-1']);
    retarget(m, L);
    for (let i = 0; i < 3000; i++) step(m, 10);
    expect(step(m, 0)[0]).toMatchObject({ x: L.people[0].x, y: L.people[0].y, walking: false });
  });
});

describe('toFloorInput: people, items and mail', () => {
  it('makes a worker and its reviewer two people, keyed by run kind', () => {
    const s = (kind: string) =>
      snap({ running: [{ identifier: 'A-1', kind, backend: 'claude' }] as CrewSnap['running'] });
    expect(toFloorInput([issue('A-1', 'running')], s('worker')).local[0]?.key).toBe('A-1:worker');
    expect(toFloorInput([issue('A-1', 'running')], s('reviewer')).local[0]?.key).toBe(
      'A-1:reviewer',
    );
    const waiting = toFloorInput([issue('A-2')], snap({ paused: ['A-2'] }));
    expect(waiting.lobby[0].key).toBe('A-2:worker');
  });

  it('hands a striped page to an issue waiting to retry after an error', () => {
    const input = toFloorInput(
      [issue('A-1'), issue('A-2')],
      snap({
        retrying: [
          { identifier: 'A-1', error: 'agent exited 1' },
          { identifier: 'A-2' },
        ] as CrewSnap['retrying'],
      }),
    );
    expect(input.lobby.map((a) => [a.identifier, a.carry])).toEqual([
      ['A-1', 'partial'],
      ['A-2', undefined],
    ]);
  });

  it('gives a held approval a ticket at the help desk', () => {
    const input = toFloorInput(
      [issue('A-1'), issue('A-2')],
      snap({
        inputRequired: [
          { identifier: 'A-1', guardrailApproval: true, context: '' },
          { identifier: 'A-2', context: 'Which?' },
        ] as CrewSnap['inputRequired'],
      }),
    );
    expect(input.help.map((a) => [a.state, a.carry])).toEqual([
      ['approval', 'ticket'],
      ['input', undefined],
    ]);
  });

  it('shows a run held for an approval once, at the help desk, not at a desk too', () => {
    const input = toFloorInput(
      [issue('A-1', 'running'), issue('A-2', 'running'), issue('R-1', 'running')],
      snap({
        running: [
          { identifier: 'A-1', profile: 'default', backend: 'claude', kind: 'worker' },
          { identifier: 'A-2', profile: 'default', backend: 'claude', kind: 'worker' },
          {
            identifier: 'R-1',
            profile: 'default',
            backend: 'claude',
            kind: 'worker',
            workerHost: 'ssh-a',
          },
        ] as CrewSnap['running'],
        inputRequired: [
          { identifier: 'A-1', guardrailApproval: true, context: '' },
          { identifier: 'R-1', guardrailApproval: true, context: '' },
        ] as CrewSnap['inputRequired'],
      }),
    );
    expect(input.local.map((a) => a?.identifier)).toEqual(['A-2']);
    expect(input.remote).toEqual([{ host: 'ssh-a', agents: [] }]);
    expect(input.help.map((a) => a.identifier)).toEqual(['A-1', 'R-1']);
    const keys = layoutFromInput(input).people.map((p) => p.key);
    expect(new Set(keys).size).toBe(keys.length);
  });

  it('puts steering mail on working agents’ desks only', () => {
    const input = toFloorInput(
      [issue('A-1', 'running'), issue('A-2')],
      snap({
        running: [{ identifier: 'A-1', backend: 'claude' }] as CrewSnap['running'],
        paused: ['A-2'],
      }),
      undefined,
      new Map([
        ['A-1', 'queued'],
        ['A-2', 'dropped'],
      ]),
    );
    expect(input.local[0]?.mail).toBe('queued');
    expect(input.lobby[0].mail).toBeUndefined();
  });
});
