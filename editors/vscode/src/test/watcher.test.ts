import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { Found } from '../discovery';
import { IDLE_MS, SummaryWatcher, WATCH_MS, type WatchState } from '../watcher';
import { ago } from './sample';

const BASE = 'http://127.0.0.1:8090';

interface Call {
  path: string;
  auth?: string;
  ifNoneMatch?: string;
}

/** A fake daemon: GET /api/v1/summary with an ETag, GET /api/v1/whoami. */
function daemon() {
  const calls: Call[] = [];
  const d = {
    calls,
    summary: {
      etag: 'v1',
      projectName: 'demo',
      counts: { running: 3, inputRequired: 1 },
      needsYou: [
        {
          kind: 'question',
          identifier: 'DEMO-4',
          summary: 'Which format?',
          waitingSince: ago(90_000),
        },
      ],
    } as Record<string, unknown>,
    scope: 'operator',
    status: 200,
    down: false,
    fetchFn: (async (input: string | URL | Request, init?: RequestInit) => {
      const headers = (init?.headers ?? {}) as Record<string, string>;
      const path = new URL(String(input)).pathname;
      calls.push({ path, auth: headers.Authorization, ifNoneMatch: headers['If-None-Match'] });
      if (d.down) throw new TypeError('fetch failed');
      if (path === '/api/v1/whoami')
        return new Response(JSON.stringify({ scope: d.scope, source: 'token' }), { status: 200 });
      if (path !== '/api/v1/summary') return new Response('{}', { status: 404 });
      if (d.status !== 200)
        return new Response(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }), {
          status: d.status,
        });
      const etag = `"${String(d.summary.etag)}"`;
      if (headers['If-None-Match'] === etag) return new Response(null, { status: 304 });
      return new Response(JSON.stringify(d.summary), { status: 200, headers: { ETag: etag } });
    }) as typeof fetch,
  };
  return d;
}

const found = (token = 'tok-a'): Found => ({
  kind: 'found',
  folder: { id: 'file:///work/demo', name: 'demo' },
  base: BASE,
  token,
  tokenFrom: 'stored',
});

function watcher(d: ReturnType<typeof daemon>, discover: () => Found) {
  const changes: WatchState[] = [];
  const w = new SummaryWatcher({
    discover: async () => discover(),
    onChange: (s) => changes.push(s),
    fetch: d.fetchFn,
  });
  return { w, changes };
}

describe('SummaryWatcher', () => {
  it('reads the summary and the token’s scope, then asks with the ETag', async () => {
    const d = daemon();
    const { w, changes } = watcher(d, () => found());
    assert.equal(await w.poll(), WATCH_MS);
    assert.deepEqual(
      d.calls.map((c) => c.path),
      ['/api/v1/summary', '/api/v1/whoami'],
    );
    assert.equal(d.calls[0].auth, 'Bearer tok-a');
    assert.equal(changes.length, 1);
    assert.equal(changes[0].scope, 'operator');
    assert.equal(changes[0].summary?.waiting, 1);
    assert.equal(changes[0].summary?.needsYou[0].identifier, 'DEMO-4');

    // Nothing changed: 304, no new state, no second whoami.
    await w.poll();
    assert.deepEqual(d.calls.at(-1), {
      path: '/api/v1/summary',
      auth: 'Bearer tok-a',
      ifNoneMatch: '"v1"',
    });
    assert.equal(changes.length, 1);
    assert.equal(d.calls.filter((c) => c.path === '/api/v1/whoami').length, 1);

    // A new request: a new ETag and a new state.
    d.summary = {
      ...d.summary,
      etag: 'v2',
      counts: { running: 3, inputRequired: 2 },
      needsYou: [
        ...(d.summary.needsYou as unknown[]),
        { kind: 'approval', identifier: 'DEMO-7', summary: 'Run it?' },
      ],
    };
    await w.poll();
    assert.equal(changes.length, 2);
    assert.equal(changes[1].summary?.waiting, 2);
  });

  it('reads the scope again for another token, and reports a refused token', async () => {
    const d = daemon();
    let token = 'tok-a';
    const { w, changes } = watcher(d, () => found(token));
    await w.poll();
    token = 'tok-b';
    d.scope = 'viewer';
    await w.poll();
    const last = d.calls.slice(-2);
    assert.deepEqual(
      last.map((c) => [c.path, c.auth, c.ifNoneMatch]),
      [
        ['/api/v1/summary', 'Bearer tok-b', undefined],
        ['/api/v1/whoami', 'Bearer tok-b', undefined],
      ],
    );
    assert.equal(changes.at(-1)?.scope, 'viewer');

    d.status = 401;
    await w.poll();
    const refused = changes.at(-1);
    assert.equal(refused?.summary, undefined);
    assert.equal(
      refused?.problem?.text,
      'The daemon refused the token stored with Itervox: Set access token.',
    );
    assert.equal(refused?.problem?.action, 'setToken');
  });

  it('says when there is no daemon, and looks again less often', async () => {
    const d = daemon();
    const { w, changes } = watcher(d, () => ({ kind: 'no-daemon', folders: ['demo'] }));
    assert.equal(await w.poll(), IDLE_MS);
    assert.equal(d.calls.length, 0);
    assert.equal(changes[0].problem?.text, 'No running Itervox daemon found for demo.');
    await w.poll();
    assert.equal(changes.length, 1, 'the same state is not reported twice');
  });

  it('says when the daemon does not answer, and starts over without the ETag', async () => {
    const d = daemon();
    const { w, changes } = watcher(d, () => found());
    await w.poll();
    d.down = true;
    await w.poll();
    assert.equal(changes.at(-1)?.problem?.text, `The daemon at ${BASE} is not answering.`);
    d.down = false;
    await w.poll();
    assert.equal(d.calls.at(-1)?.ifNoneMatch, undefined);
    assert.equal(changes.at(-1)?.summary?.waiting, 1);
  });

  it('reads on a timer only between start and stop', async () => {
    const d = daemon();
    const w = new SummaryWatcher({
      discover: async () => found(),
      onChange: () => undefined,
      fetch: d.fetchFn,
      intervalMs: 20,
    });
    w.start();
    await new Promise((r) => setTimeout(r, 120));
    w.stop();
    const reads = d.calls.length;
    assert.ok(reads >= 3, `reads while started: ${String(reads)}`);
    await new Promise((r) => setTimeout(r, 100));
    assert.equal(d.calls.length, reads, 'no read after stop');
  });
});
