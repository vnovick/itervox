import { describe, expect, it } from 'vitest';
import type { TrackerIssue } from '../../../../../types/schemas';
import { computeFloorLayout, type CrewSnap } from '../floorLayout';
import { moving, newMotion, retarget, step } from '../floorMotion';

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
    for (let i = 0; i < 200 && moving(m); i++) step(m, 50);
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
    for (let i = 0; i < 200 && moving(m); i++) step(m, 50);
    expect(step(m, 0)[0]).toMatchObject({ x: L.people[0].x, y: L.people[0].y, alpha: 1 });
  });
});
