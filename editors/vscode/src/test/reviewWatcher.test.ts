import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { Found } from '../discovery';
import { ReviewWatcher, activityKey, type ReviewState } from '../reviewWatcher';
import { readReviewSnapshot } from '../readiness';
import { problemMessage } from '../status';

const BASE = 'http://127.0.0.1:8090';
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

interface FakeDaemon {
  paths: string[];
  state: Record<string, unknown>;
  issues: unknown[];
  stateStatus: number;
  issuesStatus: number;
  count(path: string): number;
  fetchFn: typeof fetch;
}

/** A fake daemon: GET /api/v1/state and GET /api/v1/issues, counted. */
function daemon(): FakeDaemon {
  const paths: string[] = [];
  const d: FakeDaemon = {
    paths,
    state: {
      running: [] as unknown[],
      completionState: 'In Review',
      activeStates: ['Todo'],
      terminalStates: ['Done'],
      history: [] as unknown[],
    } as Record<string, unknown>,
    issues: [
      {
        identifier: 'ENG-42',
        title: 'Add CSV export',
        state: 'In Review',
        orchestratorState: 'idle',
      },
      { identifier: 'ENG-7', title: 'Fix it', state: 'Todo', orchestratorState: 'idle' },
    ] as unknown[],
    stateStatus: 200,
    issuesStatus: 200,
    count: (p: string) => paths.filter((x) => x === p).length,
    fetchFn: (async (input: string | URL | Request) => {
      const path = new URL(String(input)).pathname;
      paths.push(path);
      if (path === '/api/v1/state')
        return d.stateStatus === 200
          ? new Response(JSON.stringify(d.state), { status: 200 })
          : new Response(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }), {
              status: d.stateStatus,
            });
      if (path === '/api/v1/issues')
        return d.issuesStatus === 200
          ? new Response(JSON.stringify(d.issues), { status: 200 })
          : new Response(
              JSON.stringify({ error: { code: 'fetch_failed', message: 'tracker down' } }),
              { status: d.issuesStatus },
            );
      return new Response('{}', { status: 404 });
    }) as typeof fetch,
  };
  return d;
}

const found: Found = {
  kind: 'found',
  folder: { id: 'file:///work/demo', name: 'demo' },
  base: BASE,
  token: 'tok',
  tokenFrom: 'stored',
};

function watcher(d: ReturnType<typeof daemon>, opts: { now?: () => number } = {}) {
  const changes: ReviewState[] = [];
  const w = new ReviewWatcher({
    discover: async () => found,
    onChange: (s) => changes.push(s),
    fetch: d.fetchFn,
    pokeMs: 5,
    intervalMs: 60_000,
    ...opts,
  });
  return { w, changes };
}

describe('ReviewWatcher', () => {
  it('lists the ready issues from the state and the issue list', async () => {
    const d = daemon();
    const { w, changes } = watcher(d);
    await w.poll();
    assert.deepEqual(
      w.state.ready.map((r) => [r.identifier, r.branch, r.why]),
      [['ENG-42', 'itervox/eng-42', 'completion-state']],
    );
    assert.equal(w.state.problem, undefined);
    assert.equal(changes.length, 1);
    assert.deepEqual(d.paths, ['/api/v1/state', '/api/v1/issues']);
  });

  it('reads the issue list (the tracker) again only when runs, waits or pull requests change', async () => {
    let now = 0;
    const d = daemon();
    const { w, changes } = watcher(d, { now: () => now });
    await w.poll();
    await w.poll();
    now = 60_000;
    await w.poll();
    assert.equal(d.count('/api/v1/state'), 3);
    assert.equal(d.count('/api/v1/issues'), 1, 'the state did not change: the list is kept');
    assert.equal(changes.length, 1, 'nothing new to show');
    // ENG-7's run starts: read again (and it is not ready, it is working).
    d.state.running = [{ identifier: 'ENG-7', kind: 'worker' }];
    await w.poll();
    assert.equal(d.count('/api/v1/issues'), 2);
    // ENG-7's run ends with an open PR, and the tracker has it in review.
    d.state.running = [];
    d.state.history = [
      {
        identifier: 'ENG-7',
        finishedAt: '2026-12-18T12:00:00Z',
        status: 'succeeded',
        prUrl: 'https://x/pull/7',
        prOutcome: 'open',
      },
    ];
    d.issues = [
      ...d.issues.slice(0, 1),
      { identifier: 'ENG-7', title: 'Fix it', state: 'In Review', orchestratorState: 'idle' },
    ];
    await w.poll();
    assert.equal(d.count('/api/v1/issues'), 3);
    assert.deepEqual(
      w.state.ready.map((r) => r.identifier),
      ['ENG-7', 'ENG-42'],
    );
    // Over five minutes on, the list is read whatever the state says.
    now = 6 * 60_000 + 1;
    await w.poll();
    assert.equal(d.count('/api/v1/issues'), 4);
    // A forced read (Refresh, a command that needs the list) reads it too.
    await w.poll(true);
    assert.equal(d.count('/api/v1/issues'), 5);
  });

  it('catches a tracker move that lags the end of a run', async () => {
    let now = 0;
    const d = daemon();
    d.state.running = [{ identifier: 'ENG-7', kind: 'worker' }];
    const { w } = watcher(d, { now: () => now });
    await w.poll();
    // The run ends; the daemon moves ENG-7 to review a few seconds later.
    now = 1_000;
    d.state.running = [];
    d.state.history = [
      { identifier: 'ENG-7', finishedAt: '2026-12-18T12:00:00Z', status: 'succeeded' },
    ];
    await w.poll();
    assert.deepEqual(
      w.state.ready.map((r) => r.identifier),
      ['ENG-42'],
      'the list still has ENG-7 in Todo',
    );
    now = 11_000;
    d.issues = [
      d.issues[0],
      { identifier: 'ENG-7', title: 'Fix it', state: 'In Review', orchestratorState: 'idle' },
    ];
    await w.poll();
    assert.deepEqual(
      w.state.ready.map((r) => r.identifier).sort(),
      ['ENG-42', 'ENG-7'],
      'read again while the move settles: ENG-7 is ready seconds later, not at the five-minute read',
    );
    // Once it has settled, an unchanged state reads the list no more.
    const reads = d.count('/api/v1/issues');
    now = 40_000;
    await w.poll();
    assert.equal(d.count('/api/v1/issues'), reads);
  });

  it('reads the state every few seconds while a change settles, then every minute', async () => {
    const d = daemon();
    d.state.running = [{ identifier: 'ENG-7', kind: 'worker' }];
    const { w } = watcher(d);
    const w2 = new ReviewWatcher({
      discover: async () => found,
      onChange: () => undefined,
      fetch: d.fetchFn,
      pokeMs: 5,
      intervalMs: 60_000,
      settleMs: 150,
      settleStepMs: 15,
    });
    void w;
    w2.start();
    for (let i = 0; i < 50 && d.count('/api/v1/state') < 1; i++) await sleep(5);
    d.state.running = [];
    w2.poke();
    await sleep(120);
    const during = d.count('/api/v1/state');
    assert.ok(during >= 4, `reads every step while settling (got ${String(during)})`);
    await sleep(150);
    const after = d.count('/api/v1/state');
    await sleep(80);
    assert.equal(d.count('/api/v1/state'), after, 'back to the minute interval once settled');
    w2.stop();
  });

  it('keeps the last list, and says why, while the daemon cannot be read', async () => {
    const d = daemon();
    const { w } = watcher(d);
    await w.poll();
    d.issuesStatus = 500;
    await w.poll(true);
    assert.deepEqual(
      w.state.ready.map((r) => r.identifier),
      ['ENG-42'],
    );
    assert.match(w.state.problem?.text ?? '', /could not list the issues \(500: tracker down\)/);
    d.issuesStatus = 200;
    d.stateStatus = 401;
    await w.poll(true);
    assert.equal(
      w.state.problem?.text,
      'The daemon refused the token stored with Itervox: Set access token.',
    );
    assert.deepEqual(
      w.state.ready.map((r) => r.identifier),
      ['ENG-42'],
    );
  });

  it('reads soon after a poke, and nothing after stop', async () => {
    const d = daemon();
    const { w } = watcher(d);
    w.start();
    for (let i = 0; i < 50 && d.count('/api/v1/state') < 1; i++) await sleep(5);
    const before = d.count('/api/v1/state');
    w.poke();
    w.poke();
    await sleep(60);
    assert.equal(d.count('/api/v1/state'), before + 1, 'two pokes close together are one read');
    w.stop();
    w.poke();
    await sleep(60);
    assert.equal(d.count('/api/v1/state'), before + 1);
  });

  it('keys what can change readiness, and nothing else', () => {
    const a = readReviewSnapshot({ running: [{ identifier: 'X', kind: 'worker' }], tokens: 1 });
    const b = readReviewSnapshot({ running: [{ identifier: 'X', kind: 'worker' }], tokens: 9 });
    const c = readReviewSnapshot({ running: [{ identifier: 'X', kind: 'reviewer' }] });
    assert.ok(a && b && c);
    assert.equal(activityKey(a), activityKey(b));
    assert.notEqual(activityKey(a), activityKey(c));
  });
});

describe('problemMessage', () => {
  it('says in the view what is wrong and what to do, without markup', () => {
    assert.equal(
      problemMessage({
        level: 'warn',
        text: 'The daemon needs an access token.',
        hint: 'Create one with `itervox token create --name vscode`, then run Itervox: Set access token.',
      }),
      'The daemon needs an access token. Create one with itervox token create --name vscode, then run Itervox: Set access token.',
    );
  });
});
