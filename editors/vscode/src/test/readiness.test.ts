import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  ReadyTracker,
  branchFor,
  latestPR,
  readIssues,
  readReviewSnapshot,
  readiness,
  readyForReview,
  slugify,
  type IssueRow,
  type ReviewSnapshot,
} from '../readiness';

const snap = (over: Record<string, unknown> = {}): ReviewSnapshot => {
  const s = readReviewSnapshot({
    running: [],
    completionState: 'In Review',
    activeStates: ['Todo', 'In Progress'],
    terminalStates: ['Done', 'Cancelled'],
    ...over,
  });
  assert.ok(s);
  return s;
};

const issue = (over: Partial<IssueRow> = {}): IssueRow => ({
  identifier: 'ENG-42',
  title: 'Add CSV export',
  state: 'In Review',
  orchestratorState: 'idle',
  ...over,
});

const run = (identifier: string, at: string, over: Record<string, unknown> = {}) => ({
  identifier,
  finishedAt: at,
  status: 'succeeded',
  kind: 'worker',
  ...over,
});

describe('readiness', () => {
  it('is ready in the tracker’s completion state, ignoring case', () => {
    assert.deepEqual(readiness(issue(), snap()), { ready: true, why: 'completion-state' });
    assert.deepEqual(readiness(issue({ state: 'in review' }), snap()), {
      ready: true,
      why: 'completion-state',
    });
    // A paused issue rests: it can be reviewed.
    assert.deepEqual(readiness(issue({ orchestratorState: 'paused' }), snap()), {
      ready: true,
      why: 'completion-state',
    });
  });

  it('is ready when its newest run left a pull request that is still open', () => {
    const s = snap({
      completionState: '',
      history: [
        run('ENG-42', '2026-12-18T10:00:00Z', {
          prUrl: 'https://github.example.com/o/r/pull/7',
          prOutcome: 'open',
        }),
      ],
    });
    assert.deepEqual(readiness(issue({ state: 'Todo' }), s), { ready: true, why: 'open-pr' });
    // ... but not in another terminal state.
    assert.deepEqual(readiness(issue({ state: 'Cancelled' }), s), {
      ready: false,
      reason: 'not-done',
    });
    // A paused issue's open PR counts too.
    const paused = snap({
      completionState: '',
      pausedWithPR: { 'ENG-42': 'https://github.example.com/o/r/pull/8' },
    });
    assert.deepEqual(readiness(issue({ state: 'Todo', orchestratorState: 'paused' }), paused), {
      ready: true,
      why: 'open-pr',
    });
  });

  it('is not ready while an agent is on it, or once its pull request is done', () => {
    const cases: [Partial<IssueRow>, Record<string, unknown>, string][] = [
      [{ orchestratorState: 'running' }, {}, 'working'],
      [{ orchestratorState: 'retrying' }, {}, 'retrying'],
      [{ orchestratorState: 'input_required' }, {}, 'waiting'],
      [{ orchestratorState: 'pending_input_resume' }, {}, 'resuming'],
      [{ orchestratorState: 'something_new' }, {}, 'busy'],
      // The list and the state are read apart: a live run in the state wins.
      [{}, { running: [{ identifier: 'ENG-42', kind: 'reviewer' }] }, 'working'],
      [{}, { retrying: [{ identifier: 'ENG-42' }] }, 'retrying'],
      [{}, { inputRequired: [{ identifier: 'ENG-42' }] }, 'waiting'],
      [
        {},
        {
          history: [
            run('ENG-42', '2026-12-18T09:00:00Z', { prUrl: 'https://x/pull/1', prOutcome: 'open' }),
            run('ENG-42', '2026-12-18T10:00:00Z', {
              prUrl: 'https://x/pull/1',
              prOutcome: 'merged',
            }),
          ],
        },
        'pr-done',
      ],
      [{ state: 'Todo' }, {}, 'not-done'],
    ];
    for (const [i, s, reason] of cases)
      assert.deepEqual(readiness(issue(i), snap(s)), { ready: false, reason }, reason);
  });

  it('takes an issue’s newest pull request', () => {
    const s = snap({
      history: [
        run('ENG-42', '2026-12-18T10:00:00Z', { prUrl: 'https://x/pull/2', prOutcome: 'open' }),
        run('ENG-42', '2026-12-18T11:00:00Z'),
        run('ENG-42', '2026-12-18T08:00:00Z', { prUrl: 'https://x/pull/1', prOutcome: 'closed' }),
        run('ENG-7', '2026-12-18T12:00:00Z', { prUrl: 'https://x/pull/9' }),
      ],
      pausedWithPR: { 'ENG-7': 'https://x/pull/9' },
    });
    assert.deepEqual(latestPR(s, 'ENG-42'), { url: 'https://x/pull/2', outcome: 'open' });
    // The outcome ledger forgot it, but the issue was paused with it open.
    assert.deepEqual(latestPR(s, 'ENG-7'), { url: 'https://x/pull/9', outcome: 'open' });
    assert.equal(latestPR(s, 'ENG-1'), undefined);
  });

  it('lists the ready issues, the most recently finished first', () => {
    const s = snap({
      history: [
        run('ENG-2', '2026-12-18T09:00:00Z'),
        run('ENG-3', '2026-12-18T11:00:00Z', { prUrl: 'https://x/pull/3', prOutcome: 'open' }),
      ],
    });
    const ready = readyForReview(
      [
        issue({ identifier: 'ENG-1', title: 'No run known' }),
        issue({ identifier: 'ENG-2', branchName: 'eng-2-fix' }),
        issue({ identifier: 'ENG-3', branchName: 'main' }),
        issue({ identifier: 'ENG-4', state: 'Todo' }),
      ],
      s,
    );
    assert.deepEqual(
      ready.map((r) => [r.identifier, r.branch, r.why, r.pr?.url ?? '']),
      [
        ['ENG-3', 'itervox/eng-3', 'completion-state', 'https://x/pull/3'],
        ['ENG-2', 'eng-2-fix', 'completion-state', ''],
        ['ENG-1', 'itervox/eng-1', 'completion-state', ''],
      ],
    );
  });

  it('reads the issue list and the snapshot defensively', () => {
    assert.equal(readIssues({ issues: [] }), null);
    assert.deepEqual(
      readIssues([
        {
          identifier: 'ENG-1',
          title: 'T',
          state: 'Todo',
          orchestratorState: 'idle',
          branchName: '',
        },
        { identifier: '' },
        null,
        { identifier: 'ENG-2', title: 3 },
      ]),
      [
        {
          identifier: 'ENG-1',
          title: 'T',
          state: 'Todo',
          orchestratorState: 'idle',
          branchName: '',
        },
        { identifier: 'ENG-2', title: '', state: '', orchestratorState: '' },
      ],
    );
    assert.equal(readReviewSnapshot({ counts: {} }), null);
    const s = readReviewSnapshot({
      running: [{ identifier: 'ENG-1' }, { kind: 'worker' }],
      history: [{ identifier: 'ENG-1', finishedAt: 'not a time', prUrl: 7 }],
      pausedWithPR: { 'ENG-2': 'https://x/pull/2', 'ENG-3': 5 },
      capabilities: ['review_continue', 4],
    });
    assert.ok(s);
    assert.deepEqual(s.running, [{ identifier: 'ENG-1', kind: 'worker' }]);
    assert.deepEqual(s.history, [
      { identifier: 'ENG-1', finishedAt: 0, prUrl: undefined, prOutcome: undefined },
    ]);
    assert.deepEqual(s.pausedWithPR, { 'ENG-2': 'https://x/pull/2' });
    assert.deepEqual(s.capabilities, ['review_continue']);
    assert.equal(readReviewSnapshot({ running: [] })?.capabilities, undefined);
  });
});

describe('the branch to review', () => {
  it('slugs the identifier as the daemon does (workspace.SlugifyIdentifier)', () => {
    // The daemon's own examples, and its rules: lower case, a hyphen for
    // anything that is not a letter or digit, none at the ends or doubled.
    assert.equal(slugify('ENG-123'), 'eng-123');
    assert.equal(slugify('My Issue #7'), 'my-issue-7');
    assert.equal(slugify('  owner/repo#12  '), 'owner-repo-12');
    assert.equal(slugify('local:7'), 'local-7');
    assert.equal(slugify('--ÄBC__9--'), 'äbc-9');
  });

  it('is the tracker’s branch name unless it is empty or a default branch', () => {
    assert.equal(branchFor('eng-42-add-csv-export', 'ENG-42'), 'eng-42-add-csv-export');
    for (const name of [undefined, '', 'main', 'master', 'develop', 'HEAD'])
      assert.equal(branchFor(name, 'ENG-42'), 'itervox/eng-42', String(name));
  });
});

describe('ReadyTracker', () => {
  it('lists the first read and announces only what becomes ready after it, again after a pause', () => {
    const t = new ReadyTracker();
    const r = (id: string) => ({ identifier: id });
    assert.deepEqual(t.update([r('A')]), { first: true, fresh: [r('A')] });
    assert.deepEqual(t.update([r('A'), r('B')]), { first: false, fresh: [r('B')] });
    assert.deepEqual(t.update([r('A'), r('B')]), { first: false, fresh: [] });
    assert.deepEqual(t.update([r('B')]), { first: false, fresh: [] });
    assert.deepEqual(t.update([r('A'), r('B')]), { first: false, fresh: [r('A')] });
  });
});
