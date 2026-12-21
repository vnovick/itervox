// changes.ts daemonDiff: what the daemon's diff of an issue says, and when
// it says nothing. A 200 names the base, the worktree and the pull
// request's head; 404 no_worktree says there is no worktree; any other
// answer, or none, is a failure that says nothing about the worktree (the
// caller keeps what it knew).

import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { daemonBase, daemonDiff, diffFailedText } from '../changes';
import type { DaemonClient, HttpResult } from '../client';

const client = (res: HttpResult | null): DaemonClient & { asked: string[] } => {
  const asked: string[] = [];
  return {
    asked,
    base: 'http://127.0.0.1:8090',
    get: async (path) => {
      asked.push(path);
      return res;
    },
    post: async () => null,
    abort: () => undefined,
  };
};
const error = (status: number, code: string): HttpResult => ({
  status,
  body: JSON.stringify({ error: { code, message: code } }),
});
const HEAD = 'c'.repeat(40);

describe('daemonDiff', () => {
  it('reads the base, the worktree and the pull request’s head of a 200', async () => {
    const c = client({
      status: 200,
      body: JSON.stringify({
        base: 'origin/main',
        worktreePath: '/ws/worktrees/ENG-42',
        source: 'pr',
        headSha: HEAD,
      }),
    });
    assert.deepEqual(await daemonDiff(c, 'owner/repo#12', 'worktree'), {
      ok: true,
      base: 'main',
      worktreePath: '/ws/worktrees/ENG-42',
      headSha: HEAD,
    });
    assert.deepEqual(c.asked, ['/api/v1/issues/owner%2Frepo%2312/diff?source=worktree']);
    const none = await daemonDiff(
      client({ status: 200, body: JSON.stringify({ base: '', headSha: 'not-a-commit' }) }),
      'ENG-42',
    );
    assert.deepEqual(none, { ok: true }, 'a 200 without them: none');
  });

  it('takes 404 no_worktree as no worktree', async () => {
    assert.deepEqual(await daemonDiff(client(error(404, 'no_worktree')), 'ENG-42'), { ok: true });
  });

  it('says nothing about the worktree on a timeout, a missing base, an error or no answer', async () => {
    const cases: [HttpResult | null, unknown, string][] = [
      [
        error(504, 'diff_timeout'),
        { ok: false, status: 504, code: 'diff_timeout' },
        'answered 504 (diff_timeout)',
      ],
      [
        error(404, 'base_not_found'),
        { ok: false, status: 404, code: 'base_not_found' },
        'answered 404 (base_not_found)',
      ],
      [{ status: 500, body: 'oops' }, { ok: false, status: 500 }, 'answered 500'],
      [
        error(401, 'unauthorized'),
        { ok: false, status: 401, code: 'unauthorized' },
        'answered 401 (unauthorized)',
      ],
      [null, { ok: false }, 'did not answer'],
    ];
    for (const [res, want, text] of cases) {
      const got = await daemonDiff(client(res), 'ENG-42');
      assert.deepEqual(got, want, JSON.stringify(res));
      assert.equal(got.ok ? '' : diffFailedText(got), text);
    }
    assert.equal(await daemonBase(client(error(504, 'diff_timeout')), 'ENG-42'), undefined);
  });
});
