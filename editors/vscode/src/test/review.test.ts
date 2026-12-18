import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { DaemonClient, HttpResult } from '../client';
import { parseHunks, type ChangedFile } from '../git';
import {
  DRAFTS_KEY,
  Drafts,
  agentOnlyReason,
  commentPlace,
  commentProblem,
  commentableLines,
  cutUtf8,
  diffTitle,
  docFile,
  docQuery,
  docRev,
  docsFor,
  filesText,
  quoteLines,
  readDocQuery,
  readDrafts,
  readyText,
  reviewContinuePath,
  reviewRequest,
  sendReview,
  sentText,
  type DraftComment,
  type ReviewRequest,
} from '../review';

const MB = 'a'.repeat(40);
const HEAD = 'b'.repeat(40);

/** A Memento over a Map, stored as JSON as VS Code keeps it. */
function storage() {
  const m = new Map<string, unknown>();
  return {
    m,
    get: <T>(key: string) => m.get(key) as T | undefined,
    update: async (key: string, value: unknown) => {
      m.set(key, JSON.parse(JSON.stringify(value)) as unknown);
    },
  };
}

const comment = (over: Partial<DraftComment> = {}): DraftComment => ({
  id: 'c1',
  path: 'src/export.ts',
  side: 'RIGHT',
  line: 12,
  body: 'Name it exportCsv.',
  quote: '+export function csv() {',
  head: HEAD,
  ...over,
});

describe('drafts', () => {
  it('keeps comments per issue in the workspace storage, until removed or cleared', async () => {
    const s = storage();
    const d = new Drafts(s);
    const meta = { title: 'Add CSV export', branch: 'itervox/eng-42' };
    const { id: _id, ...rest } = comment();
    const a = await d.add('ENG-42', meta, rest);
    const b = await d.add('ENG-42', meta, { ...rest, line: 30, body: 'And test it.' });
    await d.add('ENG-7', {}, { ...rest, path: 'b.ts' });
    assert.notEqual(a.id, b.id);
    assert.equal(d.count('ENG-42'), 2);
    assert.deepEqual(
      d.all().map((x) => [x.identifier, x.comments.length]),
      [
        ['ENG-42', 2],
        ['ENG-7', 1],
      ],
    );
    assert.equal(d.get('ENG-42')?.branch, 'itervox/eng-42');
    // A new Drafts over the same storage (the editor reloaded) has them.
    assert.equal(new Drafts(s).count('ENG-42'), 2);
    await d.remove('ENG-42', [a.id]);
    assert.deepEqual(
      d.get('ENG-42')?.comments.map((c) => c.body),
      ['And test it.'],
    );
    await d.remove('ENG-42', [b.id]);
    assert.equal(d.get('ENG-42'), undefined, 'the draft goes with its last comment');
    await d.clear('ENG-7');
    assert.deepEqual(s.m.get(DRAFTS_KEY), {});
  });

  it('drops what does not read as a draft', () => {
    const raw = {
      'ENG-1': {
        comments: [comment(), { ...comment(), side: 'MIDDLE' }, { ...comment(), line: 0 }],
      },
      'not an id!': { comments: [comment()] },
      'ENG-2': { comments: [] },
      'ENG-3': { comments: [{ ...comment(), startLine: 14 }] },
    };
    const d = readDrafts(raw);
    assert.deepEqual(Object.keys(d), ['ENG-1', 'ENG-3']);
    assert.equal(d['ENG-1'].comments.length, 1);
    assert.equal(d['ENG-3'].comments[0].startLine, undefined, 'a range must start before its end');
  });

  it('refuses an empty, an oversized or a 51st comment', () => {
    assert.equal(commentProblem('ok', 0), null);
    assert.equal(commentProblem('  ', 0), 'Type a comment first.');
    assert.match(commentProblem('x'.repeat(8 * 1024 + 1), 0) ?? '', /at most 8 KiB/);
    assert.match(commentProblem('ok', 50) ?? '', /at most 50 comments/);
  });
});

describe('agentOnlyReason', () => {
  const HEAD = 'b'.repeat(40);
  const c = (over: Partial<DraftComment>): DraftComment => ({
    id: 'x',
    path: 'a.ts',
    side: 'RIGHT',
    line: 1,
    body: 'b',
    quote: '',
    head: HEAD,
    ...over,
  });

  it('lets on the pull request only the lines of its head commit', () => {
    assert.equal(agentOnlyReason(c({}), undefined), null, 'a comment on the diff from git');
    assert.equal(agentOnlyReason(c({ worktree: 'clean' }), HEAD), null);
    assert.equal(
      agentOnlyReason(c({ worktree: 'clean' }), 'f'.repeat(40)),
      'not the pull request’s head',
    );
    assert.equal(
      agentOnlyReason(c({ worktree: 'clean' }), undefined),
      'the pull request’s head is not known',
    );
    assert.equal(agentOnlyReason(c({ worktree: 'changed' }), HEAD), 'lines not committed');
    assert.equal(agentOnlyReason(c({ worktree: 'untracked' }), HEAD), 'a new file, not committed');
  });

  it('keeps how a worktree file stood with its draft comment', () => {
    const drafts = readDrafts({
      'ENG-1': {
        comments: [
          { ...c({}), worktree: 'untracked' },
          { ...c({ id: 'y' }), worktree: 'sideways' },
        ],
      },
    });
    assert.deepEqual(
      drafts['ENG-1'].comments.map((x) => x.worktree),
      ['untracked', undefined],
    );
  });
});

describe('reviewRequest', () => {
  it('sends what the dashboard’s review draft sends, by file and line', () => {
    const req = reviewRequest(
      [
        comment({ id: 'c3', path: 'src/z.ts', line: 3, body: '  Last  ' }),
        comment({ id: 'c2', line: 14, startLine: 12, quote: '+a\n b\n+c' }),
        comment({ id: 'c1', side: 'LEFT', line: 40, quote: '-gone' }),
        comment({ id: 'c4', path: 'src/a.ts', line: 1, quote: '' }),
      ],
      '  Overall: fine.  ',
      { moveToActive: true, alsoPostOnPR: false },
    );
    assert.deepEqual(req, {
      comments: [
        { path: 'src/a.ts', line: 1, side: 'RIGHT', body: 'Name it exportCsv.' },
        {
          path: 'src/export.ts',
          line: 40,
          side: 'LEFT',
          body: 'Name it exportCsv.',
          quote: '-gone',
        },
        {
          path: 'src/export.ts',
          line: 14,
          side: 'RIGHT',
          startLine: 12,
          startSide: 'RIGHT',
          body: 'Name it exportCsv.',
          quote: '+a\n b\n+c',
        },
        {
          path: 'src/z.ts',
          line: 3,
          side: 'RIGHT',
          body: 'Last',
          quote: '+export function csv() {',
        },
      ],
      note: 'Overall: fine.',
      moveToActive: true,
      alsoPostOnPR: false,
    } satisfies ReviewRequest);
    const long = reviewRequest([comment({ quote: 'é'.repeat(3000) })], '', {
      moveToActive: false,
      alsoPostOnPR: true,
    });
    assert.equal(
      Buffer.byteLength(long.comments[0].quote ?? ''),
      4096,
      'the quote is cut to 4 KiB',
    );
    assert.equal(long.moveToActive, false);
    assert.equal(long.alsoPostOnPR, true);
  });
});

describe('sendReview', () => {
  const client = (res: HttpResult | null) => {
    const calls: { path: string; body: unknown }[] = [];
    const c: DaemonClient = {
      base: 'http://127.0.0.1:8090',
      get: async () => null,
      post: async (path, body) => {
        calls.push({ path, body });
        return res;
      },
      abort: () => undefined,
    };
    return { c, calls };
  };
  const req = reviewRequest([comment()], '', { moveToActive: true, alsoPostOnPR: true });
  const err = (status: number, code: string, message = code): HttpResult => ({
    status,
    body: JSON.stringify({ error: { code, message } }),
  });

  it('posts the request to review-continue, escaped as the dashboard does', async () => {
    const { c, calls } = client({
      status: 202,
      body: JSON.stringify({
        agent: { delivery: 'queued', movedTo: 'Todo', queuedAt: '2026-12-18T12:00:00Z' },
        pr: {
          posted: false,
          prUrl: 'https://x/pull/1',
          error: 'pr_closed',
          message: 'the pull request is closed or merged',
        },
      }),
    });
    const res = await sendReview(c, 'owner/repo#12', req);
    assert.deepEqual(calls, [
      { path: '/api/v1/issues/owner%2Frepo%2312/review-continue', body: req },
    ]);
    assert.equal(reviewContinuePath('ENG-42'), '/api/v1/issues/ENG-42/review-continue');
    assert.deepEqual(res, {
      ok: true,
      delivery: 'queued',
      movedTo: 'Todo',
      pr: { posted: false, message: 'the pull request is closed or merged' },
    });
    const steered = await sendReview(
      client({ status: 202, body: '{"agent":{"delivery":"steered","runId":"r1","messages":2}}' }).c,
      'ENG-42',
      req,
    );
    assert.deepEqual(steered, { ok: true, delivery: 'steered', messages: 2 });
    // A 2xx the extension cannot read is still taken.
    assert.deepEqual(await sendReview(client({ status: 202, body: 'ok' }).c, 'ENG-42', req), {
      ok: true,
      delivery: '',
    });
  });

  it('never claims success on a refusal or no answer', async () => {
    const cases: [HttpResult | null, Record<string, unknown>][] = [
      [err(401, 'unauthorized'), { why: 'unauthorized' }],
      [err(403, 'insufficient_scope'), { why: 'scope' }],
      [err(403, 'forbidden_host'), { why: 'refused', status: 403, code: 'forbidden_host' }],
      [err(409, 'input_required'), { why: 'waiting' }],
      [err(409, 'run_changed'), { why: 'run-changed' }],
      [err(404, 'no_live_run'), { why: 'run-ended' }],
      [err(409, 'draining'), { why: 'draining' }],
      [
        err(409, 'issue_closed', 'the issue is in a terminal state'),
        { why: 'cannot-continue', message: 'the issue is in a terminal state' },
      ],
      [err(404, 'not_found'), { why: 'not-found' }],
      [err(503, 'not_configured'), { why: 'busy', code: 'not_configured' }],
      [err(503, 'orchestrator_busy'), { why: 'busy', code: 'orchestrator_busy' }],
      [
        err(400, 'bad_request', 'comment 0: body is required'),
        { why: 'invalid', message: 'comment 0: body is required' },
      ],
      [
        { status: 500, body: 'oops' },
        { why: 'refused', status: 500, code: '' },
      ],
      [null, { why: 'unreachable' }],
    ];
    for (const [res, want] of cases)
      assert.deepEqual(
        await sendReview(client(res).c, 'ENG-42', req),
        { ok: false, ...want },
        JSON.stringify(want),
      );
  });

  it('sends nothing without a comment or a note', async () => {
    const { c, calls } = client({ status: 202, body: '{}' });
    const empty = reviewRequest([], '   ', { moveToActive: true, alsoPostOnPR: false });
    assert.equal((await sendReview(c, 'ENG-42', empty)).ok, false);
    assert.equal(calls.length, 0);
  });

  it('says what happens next, for a live run and for a new one', () => {
    assert.equal(
      sentText('ENG-42', { delivery: 'steered' }),
      'Sent to ENG-42: its running agent gets your review as one message.',
    );
    assert.equal(
      sentText('ENG-42', { delivery: 'steered', messages: 3 }),
      'Sent to ENG-42: its running agent gets your review in 3 messages.',
    );
    assert.equal(
      sentText('ENG-42', { delivery: 'queued', movedTo: 'Todo' }),
      'Sent to ENG-42: it moves to Todo, and a new run continues with your review.',
    );
    assert.equal(
      sentText('ENG-42', { delivery: 'queued' }),
      'Sent to ENG-42: a new run continues on its branch with your review.',
    );
  });
});

describe('the diff documents', () => {
  const renamed: ChangedFile = {
    status: 'R',
    path: 'new dir/name ä.ts',
    oldPath: 'old name.ts',
    additions: 1,
    deletions: 0,
    binary: false,
  };

  it('name both sides in their URI query, and read them back', () => {
    const { base, head } = docsFor('owner/repo#12', MB, HEAD, renamed);
    for (const d of [base, head]) assert.deepEqual(readDocQuery(docQuery(d)), d);
    assert.equal(docFile(base), 'old name.ts');
    assert.equal(docFile(head), 'new dir/name ä.ts');
    assert.equal(docRev(base), MB);
    assert.equal(docRev(head), HEAD);
    const added = docsFor('ENG-1', MB, HEAD, { ...renamed, status: 'A', oldPath: undefined });
    assert.equal(docRev(added.base), null, 'an added file has no base side');
    const deleted = docsFor('ENG-1', MB, HEAD, { ...renamed, status: 'D', oldPath: undefined });
    assert.equal(docRev(deleted.head), null, 'a deleted file has no head side');
    for (const q of [
      'issue=ENG-1&side=head&base=x&head=y&status=M&path=a',
      `issue=bad id&side=head&base=${MB}&head=${HEAD}&status=M&path=a`,
      `issue=ENG-1&side=left&base=${MB}&head=${HEAD}&status=M&path=a`,
      `issue=ENG-1&side=head&base=${MB}&head=${HEAD}&status=X&path=a`,
      `issue=ENG-1&side=head&base=${MB}&head=${HEAD}&status=M&path=`,
    ])
      assert.equal(readDocQuery(q), null, q);
  });

  it('takes comments on the diff’s hunks and quotes the lines as diff lines', () => {
    const h = parseHunks('@@ -1,4 +1,5 @@\n a\n-b\n+B\n+B2\n c\n d\n');
    const { base, head } = docsFor('ENG-1', MB, HEAD, {
      ...renamed,
      status: 'M',
      oldPath: undefined,
    });
    assert.deepEqual(commentableLines(base, h), [[1, 4]]);
    assert.deepEqual(commentableLines(head, h), [[1, 5]]);
    assert.equal(quoteLines('a\nB\nB2\nc\nd\n', 1, 3, 'RIGHT', h), ' a\n+B\n+B2');
    assert.equal(quoteLines('a\r\nb\r\nc\r\nd\r\n', 2, 2, 'LEFT', h), '-b');
    const added = docsFor('ENG-1', MB, HEAD, { ...renamed, status: 'A', oldPath: undefined });
    assert.deepEqual(
      commentableLines(added.base, h),
      [],
      'no comments on a side that is not there',
    );
  });

  it('cuts text on a character boundary', () => {
    assert.equal(cutUtf8('héllo', 2), 'h');
    assert.equal(cutUtf8('héllo', 3), 'hé');
    assert.equal(cutUtf8('hello', 10), 'hello');
  });
});

describe('texts', () => {
  const files: ChangedFile[] = [
    { status: 'M', path: 'src/export.ts', additions: 100, deletions: 8, binary: false },
    { status: 'A', path: 'src/csv.ts', additions: 20, deletions: 0, binary: false },
  ];
  it('says what the views and notifications show', () => {
    assert.equal(diffTitle('src/lib/export.ts', 'ENG-42'), 'export.ts (ENG-42)');
    assert.equal(filesText(files), '2 files, +120 \u22128');
    assert.equal(filesText(files.slice(1)), '1 file, +20 \u22120');
    assert.equal(commentPlace({ path: 'a.ts', line: 3, side: 'RIGHT' }), 'a.ts:3');
    assert.equal(
      commentPlace({ path: 'a.ts', line: 5, startLine: 3, side: 'LEFT' }),
      'a.ts:3\u20135 (base)',
    );
    assert.equal(
      readyText('ENG-42', 'Add CSV [export](command:x)', files),
      'ENG-42 is ready for your review: Add CSV [export] (command:x) · 2 files, +120 \u22128',
    );
    assert.equal(readyText('ENG-42', '', undefined), 'ENG-42 is ready for your review');
  });
});
