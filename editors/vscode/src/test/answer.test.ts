import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { answer, provideInputPath, type Answer } from '../answer';
import type { DaemonClient, HttpResult } from '../client';
import type { NeedsYouRow } from '../summary';
import { ago } from './sample';

const question: NeedsYouRow = {
  kind: 'question',
  identifier: 'DEMO-4',
  sessionId: 'session-4',
  summary: 'Which of the two formats should stay?',
  waitingSince: ago(90_000),
};
const approval: NeedsYouRow = {
  kind: 'approval',
  identifier: 'DEMO-7',
  sessionId: 'session-7',
  summary: 'Run `terraform apply`?',
  waitingSince: ago(30_000),
};

interface Call {
  method: 'GET' | 'POST';
  path: string;
  body?: unknown;
}

/** A client over canned answers: the lane GET /api/v1/state shows, and how the POST answers. */
function fakeClient(opts: {
  lane?: NeedsYouRow[];
  state?: HttpResult | null;
  post?: HttpResult | null;
}): { client: DaemonClient; calls: Call[] } {
  const calls: Call[] = [];
  const client: DaemonClient = {
    base: 'http://127.0.0.1:8090',
    async get(path) {
      calls.push({ method: 'GET', path });
      if (opts.state !== undefined) return opts.state;
      return { status: 200, body: JSON.stringify({ running: [], needsYou: opts.lane ?? [] }) };
    },
    async post(path, body) {
      calls.push({ method: 'POST', path, body });
      return opts.post === undefined ? { status: 202, body: '{"ok":true}' } : opts.post;
    },
    abort() {},
  };
  return { client, calls };
}

const err = (status: number, code: string): HttpResult => ({
  status,
  body: JSON.stringify({ error: { code, message: code } }),
});

describe('answer', () => {
  it('sends a reply to the question it was typed for, after reading the lane again', async () => {
    const { client, calls } = fakeClient({ lane: [approval, question] });
    const res = await answer(client, question, { kind: 'reply', text: '  Keep JSON.  ' });
    assert.deepEqual(res, { ok: true });
    assert.deepEqual(calls, [
      { method: 'GET', path: '/api/v1/state' },
      {
        method: 'POST',
        path: '/api/v1/issues/DEMO-4/provide-input',
        body: { message: 'Keep JSON.' },
      },
    ]);
  });

  it('approves and rejects with the words the daemon decides on', async () => {
    for (const [a, message] of [
      [{ kind: 'approve' }, 'approve'],
      [{ kind: 'reject' }, 'reject'],
    ] as [Answer, string][]) {
      const { client, calls } = fakeClient({ lane: [approval] });
      assert.deepEqual(await answer(client, approval, a), { ok: true });
      assert.deepEqual(calls[1], {
        method: 'POST',
        path: '/api/v1/issues/DEMO-7/provide-input',
        body: { message },
      });
    }
  });

  it('sends nothing when the issue now waits on something else', async () => {
    // The question was answered elsewhere and an approval took its place:
    // a reply such as "ok, JSON" would approve it.
    const now: NeedsYouRow = { ...approval, identifier: 'DEMO-4' };
    const { client, calls } = fakeClient({ lane: [now] });
    const res = await answer(client, question, { kind: 'reply', text: 'ok, JSON' });
    assert.deepEqual(res, { ok: false, why: 'changed', now: { ...now, title: undefined } });
    assert.deepEqual(
      calls.map((c) => c.method),
      ['GET'],
    );
  });

  it('sends nothing when the issue waits on nothing now', async () => {
    const { client, calls } = fakeClient({ lane: [approval] });
    assert.deepEqual(await answer(client, question, { kind: 'reply', text: 'JSON' }), {
      ok: false,
      why: 'gone',
    });
    assert.equal(calls.length, 1);
  });

  it('never sends typed text to an approval, nor Approve to a question', async () => {
    for (const [row, a] of [
      [approval, { kind: 'reply', text: 'ok' }],
      [question, { kind: 'approve' }],
      [question, { kind: 'reject' }],
      [question, { kind: 'reply', text: '   ' }],
      [{ ...approval, kind: 'other' }, { kind: 'approve' }],
    ] as [NeedsYouRow, Answer][]) {
      const { client, calls } = fakeClient({ lane: [row] });
      assert.deepEqual(await answer(client, row, a), { ok: false, why: 'mismatch' });
      assert.equal(calls.length, 0, JSON.stringify(a));
    }
  });

  it('escapes the identifier in the path as the dashboard does', () => {
    assert.equal(provideInputPath('#12'), '/api/v1/issues/%2312/provide-input');
    assert.equal(
      provideInputPath('owner/repo#12'),
      '/api/v1/issues/owner%2Frepo%2312/provide-input',
    );
    assert.equal(provideInputPath('local:7'), '/api/v1/issues/local%3A7/provide-input');
  });

  it('says why the daemon refused', async () => {
    const cases: [HttpResult | null, unknown][] = [
      [err(401, 'unauthorized'), { ok: false, why: 'unauthorized' }],
      [err(403, 'insufficient_scope'), { ok: false, why: 'scope' }],
      [err(409, 'inline_input_enabled'), { ok: false, why: 'inline-input' }],
      [err(503, 'orchestrator_busy'), { ok: false, why: 'busy' }],
      [err(404, 'not_found'), { ok: false, why: 'refused', status: 404, code: 'not_found' }],
      [err(409, 'draining'), { ok: false, why: 'refused', status: 409, code: 'draining' }],
      [null, { ok: false, why: 'unreachable', sent: true }],
    ];
    for (const [post, want] of cases) {
      const { client } = fakeClient({ lane: [question], post });
      assert.deepEqual(await answer(client, question, { kind: 'reply', text: 'JSON' }), want);
    }
  });

  it('sends nothing when the lane cannot be read', async () => {
    for (const [state, want] of [
      [null, { ok: false, why: 'unreachable', sent: false }],
      [err(401, 'unauthorized'), { ok: false, why: 'unauthorized' }],
      [
        { status: 200, body: '<html>' },
        { ok: false, why: 'refused', status: 200, code: 'not_a_snapshot' },
      ],
    ] as [HttpResult | null, unknown][]) {
      const { client, calls } = fakeClient({ state });
      assert.deepEqual(await answer(client, question, { kind: 'reply', text: 'JSON' }), want);
      assert.deepEqual(
        calls.map((c) => c.method),
        ['GET'],
      );
    }
  });
});
