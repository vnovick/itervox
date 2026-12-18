import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { Found } from '../discovery';
import type { HostMessage } from '../messages';
import { CrewPoller } from '../poller';
import { SAMPLE_NOW, ago, sampleState } from './sample';

const BASE = 'http://127.0.0.1:8090';
const TOKEN = 'secret-viewer-token';

interface Call {
  url: string;
  auth: string | undefined;
}

/** A fake daemon: answers by path with `routes`, records every call. */
function daemon(routes: Record<string, () => { status: number; body: unknown }>) {
  const calls: Call[] = [];
  const fetchFn = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = String(input);
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url, auth: headers.Authorization });
    const path = new URL(url).pathname;
    const route = routes[path];
    if (!route) throw new TypeError('fetch failed');
    const { status, body } = route();
    return new Response(typeof body === 'string' ? body : JSON.stringify(body), { status });
  }) as typeof fetch;
  return { calls, fetchFn };
}

const found = (over: Partial<Extract<Found, { kind: 'found' }>> = {}): Found => ({
  kind: 'found',
  folder: { id: 'file:///work/demo', name: 'demo' },
  base: BASE,
  token: TOKEN,
  tokenFrom: 'stored',
  ...over,
});

function poller(discovered: Found, fetchFn?: typeof fetch) {
  const posted: HostMessage[] = [];
  const p = new CrewPoller({
    discover: async () => discovered,
    post: (m) => posted.push(m),
    fetch: fetchFn,
    now: () => SAMPLE_NOW,
  });
  return { p, posted, types: () => posted.map((m) => m.type) };
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe('CrewPoller', () => {
  it('polls at once and then every interval until stop(), and not after', async () => {
    const d = daemon({ '/api/v1/state': () => ({ status: 200, body: sampleState() }) });
    const p = new CrewPoller({
      discover: async () => found(),
      post: () => undefined,
      fetch: d.fetchFn,
      intervalMs: 20,
    });
    try {
      p.start();
      p.start(); // a second start does not start a second loop
      await sleep(5);
      assert.equal(d.calls.length, 1, 'the first poll is at once');
      await sleep(110);
    } finally {
      p.stop();
    }
    const polled = d.calls.length;
    // One loop: about one poll per 20 ms (two loops would make about twice as many).
    assert.ok(polled >= 2 && polled <= 8, `polls in 115 ms: ${String(polled)}`);
    await sleep(80);
    assert.equal(d.calls.length, polled, 'no poll after stop()');
  });

  it('says what to do when there is no daemon to read', async () => {
    const { p, posted } = poller({ kind: 'no-daemon', folders: ['demo'] });
    await p.poll();
    assert.equal(posted.length, 1);
    const m = posted[0];
    assert.ok(m.type === 'status');
    assert.equal(m.status.level, 'warn');
    assert.match(m.status.text, /No running Itervox daemon found for demo/);
    assert.match(m.status.hint ?? '', /Start `itervox`/);
    assert.equal(p.base, undefined);
  });

  it('posts the Floor and a connected status, with the token in the Authorization header only', async () => {
    const d = daemon({ '/api/v1/state': () => ({ status: 200, body: sampleState() }) });
    const { p, posted, types } = poller(found(), d.fetchFn);
    await p.poll();
    assert.deepEqual(types(), ['floor', 'status']);
    assert.deepEqual(d.calls, [{ url: `${BASE}/api/v1/state`, auth: `Bearer ${TOKEN}` }]);
    const floor = posted[0];
    assert.ok(floor.type === 'floor');
    assert.equal(floor.input.local.length, 2);
    const status = posted[1];
    assert.ok(status.type === 'status');
    assert.equal(status.status.level, 'ok');
    assert.equal(status.status.text, `${BASE} · 3 working · 1 waiting on you · 2 in the lobby`);
    assert.equal(p.base, BASE);
    // Nothing the page gets carries the token.
    assert.ok(!JSON.stringify(posted).includes(TOKEN));
    // The same snapshot again: nothing new to post.
    await p.poll();
    assert.equal(posted.length, 2);
  });

  it('sends no Authorization header without a token', async () => {
    const d = daemon({ '/api/v1/state': () => ({ status: 200, body: sampleState() }) });
    const { p } = poller(found({ token: '', tokenFrom: 'none' }), d.fetchFn);
    await p.poll();
    assert.equal(d.calls[0].auth, undefined);
  });

  it('asks for a viewer token on 401, naming where the refused one came from', async () => {
    const d = daemon({
      '/api/v1/state': () => ({
        status: 401,
        body: { error: { code: 'unauthorized', message: 'missing or invalid bearer token' } },
      }),
    });
    for (const [tokenFrom, text] of [
      ['none', 'The daemon needs an access token.'],
      ['env-file', 'The daemon refused ITERVOX_API_TOKEN from .itervox/.env.'],
    ] as const) {
      const { p, posted } = poller(
        found({ tokenFrom, token: tokenFrom === 'none' ? '' : TOKEN }),
        d.fetchFn,
      );
      await p.poll();
      const m = posted[0];
      assert.ok(m.type === 'status');
      assert.equal(m.status.text, text);
      assert.equal(m.status.action, 'setToken');
      assert.match(m.status.hint ?? '', /itervox token create --name vscode --scope viewer/);
    }
  });

  it('shows the daemon’s message on 403, and offers a token only for a scope problem', async () => {
    const refuse = (code: string, message: string) =>
      daemon({ '/api/v1/state': () => ({ status: 403, body: { error: { code, message } } }) });
    const scope = poller(found(), refuse('insufficient_scope', 'this route needs viewer').fetchFn);
    await scope.p.poll();
    assert.deepEqual(scope.posted[0], {
      type: 'status',
      status: {
        level: 'error',
        text: 'The daemon refused the request (403): this route needs viewer.',
        hint: 'Create a viewer token with `itervox token create --name vscode --scope viewer` in the project folder (`--scope operator` to answer agents from the editor), then run Itervox: Set access token.',
        action: 'setToken',
        base: BASE,
      },
    });
    const host = poller(found(), refuse('host_not_allowed', 'request Host is not allowed').fetchFn);
    await host.p.poll();
    const m = host.posted[0];
    assert.ok(m.type === 'status');
    assert.equal(m.status.action, undefined);
    assert.equal(
      m.status.text,
      'The daemon refused the request (403): request Host is not allowed.',
    );
  });

  it('says when the daemon does not answer, or answers with something else', async () => {
    const gone = poller(found(), daemon({}).fetchFn);
    await gone.p.poll();
    const m = gone.posted[0];
    assert.ok(m.type === 'status');
    assert.equal(m.status.text, `The daemon at ${BASE} is not answering.`);
    const html = poller(
      found(),
      daemon({ '/api/v1/state': () => ({ status: 200, body: '<html></html>' }) }).fetchFn,
    );
    await html.p.poll();
    const n = html.posted[0];
    assert.ok(n.type === 'status');
    assert.match(n.status.text, /did not answer with an Itervox state snapshot/);
  });

  it('reads the feed when feedSeq moves and posts its cues; never on the first poll', async () => {
    let state = sampleState();
    const d = daemon({
      '/api/v1/state': () => ({ status: 200, body: state }),
      '/api/v1/feed': () => ({
        status: 200,
        body: {
          events: [
            {
              seq: 41,
              ts: ago(1500),
              kind: 'run_failed',
              identifier: 'DEMO-1',
              payload: { runKind: 'worker' },
            },
            { seq: 42, ts: ago(60_000), kind: 'pr_merged', identifier: 'DEMO-9', payload: {} },
            { seq: 43, ts: ago(500), kind: 'pr_merged', identifier: 'DEMO-2', payload: {} },
          ],
          nextSeq: 43,
          headSeq: 43,
          oldestSeq: 1,
          truncated: false,
          hasMore: false,
        },
      }),
    });
    const { p, posted, types } = poller(found(), d.fetchFn);
    await p.poll();
    assert.deepEqual(types(), ['floor', 'status']);
    assert.ok(!d.calls.some((c) => c.url.includes('/feed')));

    state = { ...sampleState(), feedSeq: 43 };
    await p.poll();
    const feedCall = d.calls.find((c) => c.url.includes('/feed'));
    assert.deepEqual(feedCall, {
      url: `${BASE}/api/v1/feed?since=40&limit=200`,
      auth: `Bearer ${TOKEN}`,
    });
    const cues = posted.at(-1);
    assert.ok(cues?.type === 'cues');
    // The merge a minute ago is old news: only the failure and the new merge play.
    assert.deepEqual(
      cues.cues.map((c) => [c.who, c.steps[0]]),
      [
        ['DEMO-1:worker', { do: 'burst', kind: 'sparks' }],
        [null, { do: 'burst', kind: 'fireworks', at: { place: 'sky' } }],
      ],
    );
  });

  it('starts at the head again after stop(): no replay when the panel comes back', async () => {
    let seq = 40;
    const d = daemon({
      '/api/v1/state': () => ({ status: 200, body: { ...sampleState(), feedSeq: seq } }),
      '/api/v1/feed': () => ({ status: 200, body: { events: [], nextSeq: seq, headSeq: seq } }),
    });
    const { p } = poller(found(), d.fetchFn);
    await p.poll();
    p.stop();
    seq = 55;
    await p.poll();
    assert.ok(!d.calls.some((c) => c.url.includes('/feed')));
  });
});
