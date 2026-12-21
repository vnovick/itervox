import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { FloorAgent } from '../floor';
import { MAX_HOSTS, floorKey, headcount, toFloorInput } from '../floorInput';
import { readSnapshot, type Snapshot } from '../snapshot';
import { sampleState } from './sample';

const snap = (over: Record<string, unknown> = {}): Snapshot => {
  const s = readSnapshot({ running: [], ...over });
  assert.ok(s);
  return s;
};

const who = (agents: readonly FloorAgent[]) => agents.map((a) => `${a.key} ${a.state}`);

describe('toFloorInput', () => {
  it('puts someone in every room from a full snapshot', () => {
    const s = readSnapshot(sampleState());
    assert.ok(s);
    const input = toFloorInput(s);
    assert.equal(input.slots, 3);
    assert.equal(input.capacity, 3);
    assert.deepEqual(who(input.local), ['DEMO-1:worker running', 'DEMO-2:reviewer reviewing']);
    assert.deepEqual(input.remote, [
      {
        host: 'ssh-a.example.com',
        agents: [
          {
            identifier: 'DEMO-3',
            key: 'DEMO-3:worker',
            title: 'DEMO-3',
            profile: 'default',
            backend: 'claude',
            state: 'running',
          },
        ],
      },
    ]);
    assert.deepEqual(who(input.help), ['DEMO-4:worker input']);
    assert.deepEqual(who(input.lobby), ['DEMO-5:worker retrying', 'DEMO-6:worker paused']);
    assert.deepEqual(headcount(input), { working: 3, help: 1, review: 0, lobby: 2 });
  });

  it('stands the issues ready for review at the help desk, done, holding their page', () => {
    const s = readSnapshot({
      ...sampleState(),
      history: [
        {
          identifier: 'DEMO-7',
          finishedAt: '2026-12-18T11:00:00Z',
          kind: 'worker',
          profileName: 'builder',
          backend: 'codex',
          title: 'Export to CSV',
        },
      ],
    });
    assert.ok(s);
    const input = toFloorInput(s, [
      { identifier: 'DEMO-7', title: 'Add CSV export' },
      { identifier: 'DEMO-8', title: 'Fix the footer' },
      // A stale ready list never moves a running or retrying agent.
      { identifier: 'DEMO-1', title: 'Add a dark theme' },
      { identifier: 'DEMO-5', title: 'Retried' },
      // A paused issue that is ready stands at the help desk, not in the lobby.
      { identifier: 'DEMO-6', title: 'Paused' },
    ]);
    assert.deepEqual(who(input.help), [
      'DEMO-4:worker input',
      'DEMO-7:worker done',
      'DEMO-8:worker done',
      'DEMO-6:worker done',
    ]);
    const done = input.help.filter((a) => a.state === 'done');
    assert.deepEqual(
      done.map((a) => [a.title, a.carry, a.profile, a.backend]),
      [
        // Its last run's face and title; the tracker's title when no run knows one.
        ['Export to CSV', 'page', 'builder', 'codex'],
        ['Fix the footer', 'page', 'default', 'claude'],
        ['Paused', 'page', 'default', 'claude'],
      ],
    );
    assert.deepEqual(who(input.local), ['DEMO-1:worker running', 'DEMO-2:reviewer reviewing']);
    assert.deepEqual(who(input.lobby), ['DEMO-5:worker retrying']);
    assert.deepEqual(headcount(input), { working: 3, help: 1, review: 3, lobby: 1 });
  });

  it('keys a person by issue and run kind, so a worker and its reviewer are two people', () => {
    assert.equal(floorKey('DEMO-1'), 'DEMO-1:worker');
    assert.equal(floorKey('DEMO-1', ''), 'DEMO-1:worker');
    assert.equal(floorKey('DEMO-1', 'reviewer'), 'DEMO-1:reviewer');
    const input = toFloorInput(
      snap({
        running: [
          {
            identifier: 'DEMO-1',
            kind: 'automation',
            profile: 'triage',
            backend: 'codex',
            title: 'Sort the inbox',
          },
        ],
      }),
    );
    assert.deepEqual(input.local, [
      {
        identifier: 'DEMO-1',
        key: 'DEMO-1:automation',
        title: 'Sort the inbox',
        profile: 'triage',
        backend: 'codex',
        state: 'running',
      },
    ]);
  });

  it('sends a question to the help desk, and a held approval with a ticket', () => {
    const input = toFloorInput(
      snap({
        running: [
          { identifier: 'DEMO-8', kind: 'reviewer', backend: 'codex', profile: 'reviewer' },
        ],
        inputRequired: [
          { identifier: 'DEMO-7', context: 'Which one?', backend: 'claude', profile: 'builder' },
          // An approval is held while its run still runs: the same person
          // leaves the desk for the help desk.
          { identifier: 'DEMO-8', context: 'git push --force', guardrailApproval: true },
        ],
      }),
    );
    assert.deepEqual(input.local, []);
    assert.deepEqual(input.help, [
      {
        identifier: 'DEMO-7',
        key: 'DEMO-7:worker',
        title: 'DEMO-7',
        profile: 'builder',
        backend: 'claude',
        state: 'input',
      },
      {
        identifier: 'DEMO-8',
        key: 'DEMO-8:reviewer',
        title: 'DEMO-8',
        profile: 'reviewer',
        backend: 'codex',
        state: 'approval',
        carry: 'ticket',
      },
    ]);
  });

  it('puts retrying (a striped page after an error) and paused issues in the lobby', () => {
    const input = toFloorInput(
      snap({
        retrying: [{ identifier: 'DEMO-5', error: 'exit status 1' }, { identifier: 'DEMO-9' }],
        paused: ['DEMO-6', 'DEMO-5'],
      }),
    );
    assert.deepEqual(
      input.lobby.map((a) => [a.key, a.state, a.carry]),
      [
        ['DEMO-5:worker', 'retrying', 'partial'],
        ['DEMO-9:worker', 'retrying', undefined],
        ['DEMO-6:worker', 'paused', undefined],
      ],
    );
  });

  it('gives someone waiting the face and kind of their last run', () => {
    const input = toFloorInput(
      snap({
        defaultBackend: 'codex',
        retrying: [{ identifier: 'DEMO-5' }],
        paused: ['DEMO-6'],
        history: [
          {
            identifier: 'DEMO-5',
            finishedAt: '2026-12-18T10:00:00Z',
            kind: 'worker',
            profileName: 'old',
          },
          {
            identifier: 'DEMO-5',
            finishedAt: '2026-12-18T11:00:00Z',
            kind: 'reviewer',
            profileName: 'reviewer',
            backend: 'claude',
          },
          {
            identifier: 'DEMO-5',
            finishedAt: '2026-12-18T09:00:00Z',
            kind: 'worker',
            profileName: 'older',
          },
        ],
      }),
    );
    assert.deepEqual(
      input.lobby.map((a) => [a.key, a.profile, a.backend]),
      [
        ['DEMO-5:reviewer', 'reviewer', 'claude'],
        // No history: the default profile and the daemon's default backend.
        ['DEMO-6:worker', 'default', 'codex'],
      ],
    );
  });

  it('opens a room per SSH host, configured or in use, at most three', () => {
    const input = toFloorInput(
      snap({
        sshHosts: [{ host: 'ssh-a.example.com' }, { host: 'ssh-b.example.com' }],
        running: [
          { identifier: 'DEMO-1', workerHost: 'ssh-c.example.com' },
          { identifier: 'DEMO-2', workerHost: 'ssh-d.example.com' },
          { identifier: 'DEMO-3' },
        ],
      }),
    );
    assert.equal(input.remote.length, MAX_HOSTS);
    assert.deepEqual(
      input.remote.map((r) => [r.host, r.agents.map((a) => a.identifier)]),
      [
        ['ssh-a.example.com', []],
        ['ssh-b.example.com', []],
        ['ssh-c.example.com', ['DEMO-1']],
      ],
    );
    assert.deepEqual(
      input.local.map((a) => a.identifier),
      ['DEMO-3'],
    );
  });

  it('places each issue once', () => {
    const input = toFloorInput(
      snap({
        running: [{ identifier: 'DEMO-1' }, { identifier: 'DEMO-1', kind: 'reviewer' }],
        inputRequired: [{ identifier: 'DEMO-2' }, { identifier: 'DEMO-2' }],
        retrying: [{ identifier: 'DEMO-1' }, { identifier: 'DEMO-2' }],
        paused: ['DEMO-1', 'DEMO-3', 'DEMO-3'],
      }),
    );
    const all = [
      ...input.local,
      ...input.remote.flatMap((r) => r.agents),
      ...input.help,
      ...input.lobby,
    ];
    assert.deepEqual(all.map((a) => a.identifier).sort(), ['DEMO-1', 'DEMO-2', 'DEMO-3']);
  });
});

describe('readSnapshot', () => {
  it('is null for anything that is not a state snapshot', () => {
    for (const raw of [null, 'x', [], {}, { running: 'no' }]) assert.equal(readSnapshot(raw), null);
  });

  it('drops malformed rows and keeps the rest', () => {
    const s = readSnapshot({
      running: [
        null,
        7,
        { identifier: '' },
        { kind: 'worker' },
        { identifier: 'DEMO-1', backend: 3 },
      ],
      inputRequired: 'nope',
      retrying: [{ identifier: 'DEMO-2', error: '' }],
      paused: ['DEMO-3', 4, ''],
      sshHosts: [{ host: 'ssh-a.example.com' }, { host: 5 }, 'x'],
      maxConcurrentAgents: 'many',
      feedSeq: 12,
    });
    assert.ok(s);
    assert.deepEqual(s.running, [
      {
        identifier: 'DEMO-1',
        kind: 'worker',
        backend: undefined,
        profile: undefined,
        title: undefined,
        workerHost: undefined,
      },
    ]);
    assert.deepEqual(s.inputRequired, []);
    assert.deepEqual(s.retrying, [{ identifier: 'DEMO-2', error: undefined }]);
    assert.deepEqual(s.paused, ['DEMO-3']);
    assert.deepEqual(s.sshHosts, ['ssh-a.example.com']);
    assert.equal(s.maxConcurrentAgents, undefined);
    assert.equal(s.feedSeq, 12);
    // Capacity falls back to the dashboard's default.
    assert.equal(toFloorInput(s).slots, 3);
  });
});
