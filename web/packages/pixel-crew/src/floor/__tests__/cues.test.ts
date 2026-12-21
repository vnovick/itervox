import { describe, expect, it } from 'vitest';
import { newEffects } from '../effects';
import { computeFloorLayout, type FloorAgent, type FloorInput } from '../layout';
import {
  CUE_MAX_MS,
  CUE_QUEUE_MAX,
  FOLLOW_GAP,
  HELD_AFTER_MS,
  SAY_TEXT_MAX,
  collapse,
  newMotion,
  playCue,
  retarget,
  step,
  type FloorCue,
  type FloorMotion,
  type Placed,
} from '../motion';

const agent = (identifier: string, over: Partial<FloorAgent> = {}): FloorAgent => ({
  identifier,
  profile: 'default',
  backend: 'claude',
  state: 'running',
  ...over,
});

const input = (over: Partial<FloorInput> = {}): FloorInput => ({
  slots: 4,
  local: [],
  remote: [],
  help: [],
  lobby: [],
  ...over,
});

/** A motion already at rest on `inp`'s layout. */
function settled(inp: FloorInput): { m: FloorMotion; L: ReturnType<typeof computeFloorLayout> } {
  const L = computeFloorLayout(inp, 0, 'landscape');
  const m = newMotion();
  retarget(m, L);
  step(m, 0);
  return { m, L };
}

const run = (m: FloorMotion, ms: number, dt = 20, now = 0) => {
  let out: Placed[] = [];
  for (let t = 0; t < ms; t += dt) out = step(m, dt, { now: now + t });
  return out;
};

const who = (ps: Placed[], key: string) => ps.find((pl) => (pl.p.key ?? pl.p.identifier) === key);

describe('cues', () => {
  it('walk a person to someone else’s desk carrying a page, then back', () => {
    const { m, L } = settled(input({ local: [agent('A-1'), agent('A-2'), agent('A-3')] }));
    const target = L.people.find((p) => p.identifier === 'A-3');
    const fx = newEffects();
    const cue: FloorCue = {
      id: 1,
      who: 'A-1',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'A-3' } },
        { do: 'burst', kind: 'handoff' },
        { do: 'wait', ms: 400 },
      ],
    };
    expect(playCue(m, cue, fx, 0)).toBe(true);
    let ps = step(m, 20, { fx });
    expect(who(ps, 'A-1')?.carry).toBe('page');
    let reached = false;
    for (let i = 0; i < 200 && !reached; i++) {
      ps = step(m, 20, { fx, now: i * 20 });
      const a = who(ps, 'A-1');
      reached = a?.x === target?.x && a?.y === target?.y;
    }
    expect(reached).toBe(true);
    step(m, 20, { fx, now: 5000 });
    expect(fx.bursts.map((b) => b.kind)).toEqual(['handoff']);
    // The cue ends; the person drops the page and walks back to their own desk.
    ps = run(m, 3000);
    const home = L.people.find((p) => p.identifier === 'A-1');
    expect(who(ps, 'A-1')).toMatchObject({ x: home?.x, y: home?.y, carry: null });
  });

  it('pass the baton: the worker walks up to the reviewer coming in and hands over the page', () => {
    const { m } = settled(input({ local: [agent('A-1', { key: 'A-1:worker' }), agent('A-2')] }));
    // The worker's run ends and its reviewer starts: the worker leaves for
    // the elevator while the reviewer steps out of it.
    const next = computeFloorLayout(
      input({ local: [agent('A-1', { key: 'A-1:reviewer', state: 'reviewing' }), agent('A-2')] }),
      0,
      'landscape',
    );
    retarget(m, next);
    const fx = newEffects();
    expect(
      playCue(
        m,
        {
          id: 1,
          who: 'A-1:worker',
          steps: [
            { do: 'carry', item: 'page' },
            { do: 'walk', to: { person: 'A-1:reviewer', follow: true } },
            { do: 'give', to: 'A-1:reviewer' },
            { do: 'burst', kind: 'handoff' },
            { do: 'wait', ms: 400 },
          ],
        },
        fx,
      ),
    ).toBe(true);
    let ps: Placed[] = [];
    let handed: { x: number; gap: number } | null = null;
    for (let i = 0; i < 200 && !handed; i++) {
      ps = step(m, 20, { fx, now: i * 20 });
      const w = who(ps, 'A-1:worker');
      const r = who(ps, 'A-1:reviewer');
      if (w && r?.carry === 'page') handed = { x: r.x, gap: Math.hypot(w.x - r.x, w.y - r.y) };
    }
    // They met on the way (the reviewer was still walking), close together.
    expect(handed).not.toBeNull();
    expect(handed?.gap).toBeLessThanOrEqual(FOLLOW_GAP + 3);
    const desk = next.people.find((p) => p.key === 'A-1:reviewer');
    expect(handed?.x).not.toBe(desk?.x);
    expect(who(ps, 'A-1:worker')?.carry).toBeNull();
    expect(fx.bursts.map((b) => b.kind)).toEqual(['handoff']);
    // The reviewer carries the page to the desk and keeps it there a moment.
    let atDesk = 0;
    for (let i = 0; i < 400; i++) {
      ps = step(m, 20, { fx, now: 4000 + i * 20 });
      const r = who(ps, 'A-1:reviewer');
      if (r?.x === desk?.x && r?.y === desk?.y) {
        if (r?.carry !== 'page') break;
        atDesk += 20;
      } else expect(r?.carry).toBe('page');
    }
    expect(atDesk).toBeGreaterThan(0);
    expect(atDesk).toBeLessThanOrEqual(HELD_AFTER_MS + 20);
    // Then the worker is gone, the reviewer at its desk with nothing in hand.
    ps = run(m, 10_000);
    expect(m.walkers.has('A-1:worker')).toBe(false);
    expect(who(ps, 'A-1:reviewer')).toMatchObject({ x: desk?.x, y: desk?.y, carry: null });
  });

  it('pass the baton across rooms well inside CUE_MAX_MS (the dashboard’s layout)', () => {
    const worker = agent('D-1', { key: 'D-1:worker' });
    const reviewer = agent('D-1', { key: 'D-1:reviewer', state: 'reviewing' });
    const room = {
      slots: 3,
      remote: [{ host: 'ssh-a.example.com', agents: [agent('D-2', { state: 'reviewing' })] }],
      help: [agent('D-3', { state: 'input' })],
      lobby: [agent('D-4', { state: 'paused' }), agent('D-5', { state: 'plan' })],
    };
    const { m } = settled(input({ ...room, local: [null, worker] }));
    retarget(m, computeFloorLayout(input({ ...room, local: [reviewer] }), 0, 'landscape'));
    // The cue starts a moment after the snapshot (the feed is read after it).
    run(m, 400);
    playCue(m, {
      id: 1,
      who: 'D-1:worker',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'D-1:reviewer', follow: true } },
        { do: 'give', to: 'D-1:reviewer' },
        { do: 'wait', ms: 400 },
      ],
    });
    let at = -1;
    for (let t = 0; t < CUE_MAX_MS && at < 0; t += 20)
      if (who(step(m, 20), 'D-1:reviewer')?.carry === 'page') at = t;
    expect(at).toBeGreaterThan(0);
    expect(at).toBeLessThan(CUE_MAX_MS * 0.75);
  });

  it('hand nothing over to someone who is not there', () => {
    const { m } = settled(input({ local: [agent('A-1')] }));
    playCue(m, {
      id: 1,
      who: 'A-1',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'NOPE', follow: true } },
        { do: 'give', to: 'NOPE' },
      ],
    });
    const ps = run(m, 200);
    expect(who(ps, 'A-1')?.carry).toBeNull();
    expect(m.walkers.get('A-1')?.cue).toBeNull();
  });

  it('keep someone seated while a cue holds them at the desk the snapshot moved them from', () => {
    const { m } = settled(input({ local: [agent('A-1'), agent('A-2')] }));
    expect(who(step(m, 20), 'A-1')?.seated).toBe(true);
    playCue(m, { id: 1, who: 'A-1', steps: [{ do: 'wait', ms: 800 }] });
    // The run failed: the snapshot sends A-1 to the lobby.
    retarget(
      m,
      computeFloorLayout(
        input({ local: [agent('A-2')], lobby: [agent('A-1', { state: 'retrying' })] }),
        0,
        'landscape',
      ),
    );
    let ps = run(m, 400);
    expect(who(ps, 'A-1')).toMatchObject({ seated: true, walking: false });
    // The cue ends: up and off to the lobby, standing.
    ps = run(m, 700);
    expect(who(ps, 'A-1')?.seated).toBe(false);
    ps = run(m, 10_000);
    expect(who(ps, 'A-1')).toMatchObject({ seated: false, walking: false });
  });

  it('last at most CUE_MAX_MS, then the snapshot takes over', () => {
    const { m, L } = settled(input({ local: [agent('A-1')] }));
    playCue(m, { id: 1, who: 'A-1', steps: [{ do: 'wait', ms: 60_000 }] });
    let ps = run(m, CUE_MAX_MS - 100);
    expect(who(ps, 'A-1')?.carry).toBeNull();
    ps = run(m, 400);
    // The cue is over (no longer busy): an errand or nothing, never stuck.
    const home = L.people[0];
    expect(who(ps, 'A-1')).toMatchObject({ x: home.x, y: home.y });
    expect(m.walkers.get('A-1')?.cue).toBeNull();
  });

  it('say a bubble, its text cut to SAY_TEXT_MAX characters', () => {
    const { m } = settled(input({ help: [agent('A-1', { state: 'input' })] }));
    playCue(m, {
      id: 1,
      who: 'A-1',
      steps: [
        { do: 'say', icon: 'q', text: 'Which of the two export formats should the API keep?' },
      ],
    });
    const ps = step(m, 20);
    const say = who(ps, 'A-1')?.say;
    expect(say?.icon).toBe('q');
    expect(say?.text).toHaveLength(SAY_TEXT_MAX);
    expect(say?.text?.endsWith('…')).toBe(true);
    // The bubble goes after its time.
    expect(who(run(m, 3000), 'A-1')?.say).toBeNull();
  });

  it('give way to the snapshot: a person moved by it goes to the new spot once the cue ends', () => {
    const inp = input({ local: [agent('A-1'), agent('A-2')] });
    const { m } = settled(inp);
    playCue(m, { id: 1, who: 'A-1', steps: [{ do: 'wait', ms: 1000 }] });
    step(m, 20);
    // The snapshot moves A-1 to the help desk mid-cue.
    const moved = computeFloorLayout(
      input({ local: [agent('A-2')], help: [agent('A-1', { state: 'input' })] }),
      0,
      'landscape',
    );
    retarget(m, moved);
    const during = who(step(m, 20), 'A-1');
    const spot = moved.people.find((p) => p.identifier === 'A-1');
    expect(during?.x === spot?.x && during?.y === spot?.y).toBe(false);
    const after = who(run(m, 8000), 'A-1');
    expect(after).toMatchObject({ x: spot?.x, y: spot?.y });
  });

  it('let a person who left the snapshot finish their errand, then leave', () => {
    const { m, L } = settled(input({ local: [agent('A-1'), agent('A-2')] }));
    playCue(m, {
      id: 1,
      who: 'A-1',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'A-2' } },
        { do: 'wait', ms: 300 },
      ],
    });
    step(m, 20);
    retarget(m, computeFloorLayout(input({ local: [agent('A-2')] }), 0, 'landscape'));
    // Still on the floor, carrying the page, while the errand plays.
    expect(who(step(m, 20), 'A-1')?.carry).toBe('page');
    expect(who(step(m, 20), 'A-1')?.alpha).toBe(1);
    // Then off to the elevator and gone.
    run(m, 12_000);
    expect(m.walkers.has('A-1')).toBe(false);
    expect(L.people).toHaveLength(2);
  });

  it('keep at most CUE_QUEUE_MAX waiting per person, the newest', () => {
    const { m } = settled(input({ local: [agent('A-1')] }));
    for (let id = 1; id <= CUE_QUEUE_MAX + 3; id++)
      playCue(m, { id, who: 'A-1', steps: [{ do: 'wait', ms: 100 }] });
    const queued = m.walkers.get('A-1')?.queue.map((c) => c.id);
    expect(queued).toEqual([4, 5, 6]);
  });

  it('drop a cue for someone not on the floor', () => {
    const { m } = settled(input({ local: [agent('A-1')] }));
    expect(playCue(m, { id: 1, who: 'NOPE', steps: [{ do: 'wait', ms: 100 }] })).toBe(false);
  });

  it('play a floor cue’s bursts at once (fireworks over the city)', () => {
    const { m } = settled(input({ local: [agent('A-1')] }));
    const fx = newEffects();
    const ok = playCue(
      m,
      { id: 9, who: null, steps: [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }] },
      fx,
      500,
    );
    expect(ok).toBe(true);
    expect(fx.bursts).toEqual([expect.objectContaining({ kind: 'fireworks', start: 500, y: 8 })]);
  });

  it('collapse a backlog: cues and bursts dropped, everyone at the end state', () => {
    const { m, L } = settled(input({ local: [agent('A-1'), agent('A-2')] }));
    const fx = newEffects();
    playCue(m, {
      id: 1,
      who: 'A-1',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'A-2' } },
      ],
    });
    playCue(
      m,
      { id: 2, who: null, steps: [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }] },
      fx,
    );
    run(m, 300);
    // A-2 leaves the snapshot while the tab is hidden.
    retarget(m, computeFloorLayout(input({ local: [agent('A-1')] }), 0, 'landscape'));
    collapse(m, fx);
    const ps = step(m, 20);
    expect(fx.bursts).toEqual([]);
    expect(ps.map((pl) => pl.p.identifier)).toEqual(['A-1']);
    const home = L.people.find((p) => p.identifier === 'A-1');
    expect(ps[0]).toMatchObject({ x: home?.x, y: home?.y, carry: null, say: null });
  });

  it('show only end states when a step is long (reduced motion paints with a huge dt)', () => {
    const { m, L } = settled(input({ local: [agent('A-1'), agent('A-2')] }));
    playCue(m, {
      id: 1,
      who: 'A-1',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'A-2' } },
      ],
    });
    step(m, 1e9);
    const ps = step(m, 1e9);
    const home = L.people.find((p) => p.identifier === 'A-1');
    expect(who(ps, 'A-1')).toMatchObject({ x: home?.x, y: home?.y, carry: null });
  });

  it('key people by FloorAgent.key, so a worker and its reviewer are two people', () => {
    const { m } = settled(
      input({
        local: [
          agent('A-1', { key: 'A-1:worker' }),
          agent('A-1', { key: 'A-1:reviewer', state: 'reviewing' }),
        ],
      }),
    );
    expect([...m.walkers.keys()].sort()).toEqual(['A-1:reviewer', 'A-1:worker']);
    expect(
      playCue(m, {
        id: 1,
        who: 'A-1:worker',
        steps: [{ do: 'walk', to: { person: 'A-1:reviewer' } }],
      }),
    ).toBe(true);
  });
});
