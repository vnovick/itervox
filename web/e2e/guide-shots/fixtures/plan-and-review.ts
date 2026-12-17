// Plan and review guide: a planner drafts a plan for an issue labelled
// needs-plan (held as plan_required until it is approved), the operator
// answers its question and approves or splits it, and the companion's Review
// mode reads the result against the plan. Generic data only: DEMO-n issues,
// example.com.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import { makeRunningRow, makeSnapshot } from '../../../src/test/fixtures/snapshots';
import { fixed, json, quietIssuePanels, runContext, T } from './common';

export const ISSUE = 'DEMO-7';
const TITLE = 'Retry tracker comments without posting duplicates';
// "drafted 6m ago": the plan's own times follow the clock, the rest is fixed.
const DRAFTED = new Date(Date.now() - 6 * 60_000).toISOString();

const plan = {
  version: 1,
  identifier: ISSUE,
  status: 'draft',
  revision: 1,
  createdAt: DRAFTED,
  updatedAt: DRAFTED,
  draftedBy: 'profile:planner',
  baseCommit: '4f1c2a9e0b7d4c3a8e6f5d2b1a0c9e8f7d6b5a43',
  grounded: true,
  summary:
    'Give every outgoing comment a key and look it up before a retry posts it again, so a post whose response was lost is not duplicated.',
  steps: [
    {
      id: 's1',
      title: 'Add a find-comment-by-key call to the tracker client',
      detail: 'Read the comment properties of the issue and match the key.',
      files: ['internal/tracker/client.go', 'internal/tracker/comments.go'],
      size: 'S',
    },
    {
      id: 's2',
      title: 'Write the key with each comment',
      detail: 'The outbox stamps a key on every comment it queues.',
      files: ['internal/outbox/outbox.go'],
      size: 'S',
      shared: true,
    },
    {
      id: 's3',
      title: 'Outbox: look the key up before a retry',
      files: ['internal/outbox/flush.go'],
      size: 'M',
      dependsOn: ['s1', 's2'],
    },
    {
      id: 's4',
      title: 'Test a retry after a lost response',
      files: ['internal/outbox/flush_test.go'],
      size: 'M',
      dependsOn: ['s3'],
    },
  ],
  flow: {
    nodes: [
      { id: 'n1', label: 'Agent run', status: 'unchanged' },
      { id: 'n2', label: 'Outbox', status: 'changed' },
      { id: 'n3', label: 'Comment key', status: 'new' },
      { id: 'n4', label: 'Find comment by key', status: 'new' },
      { id: 'n5', label: 'Tracker API', status: 'external' },
    ],
    edges: [
      { from: 'n1', to: 'n2', label: 'queues comment' },
      { from: 'n2', to: 'n3', label: 'stamps', new: true },
      { from: 'n2', to: 'n4', label: 'on retry', new: true },
      { from: 'n4', to: 'n5', label: 'reads keys', new: true },
      { from: 'n2', to: 'n5', label: 'posts' },
    ],
  },
  questions: [
    {
      id: 'q1',
      text: 'If the tracker refuses comment properties, what should happen?',
      options: ['Fail the comment and retry later', 'Post without a key'],
      recommended: 0,
    },
    {
      id: 'q2',
      text: 'How far back should the lookup search?',
      options: ['The last 50 comments', 'Every comment on the issue'],
      recommended: 0,
    },
  ],
  assumptions: ['The account can read the properties of its own comments.'],
  risks: ['The outbox is shared by every tracker; a slow lookup delays all comments.'],
  checks: [
    'go test -race ./internal/outbox/... ./internal/tracker/...',
    'TestRetryAfterLostResponsePostsOnce passes',
  ],
  tokens: { input: 38_200, output: 2_900 },
};

const drafting = {
  ...plan,
  status: 'drafting',
  summary: '',
  steps: [],
  flow: undefined,
  questions: [],
  assumptions: [],
  risks: [],
  checks: [],
  tokens: undefined,
};

const split = {
  ...plan,
  status: 'split',
  approvedAt: DRAFTED,
  answers: { q1: 'Fail the comment and retry later', q2: 'The last 50 comments' },
  children: [
    {
      stepId: 's1',
      issueId: 'i-8',
      identifier: 'DEMO-8',
      url: 'https://example.com/issues/DEMO-8',
    },
    {
      stepId: 's2',
      issueId: 'i-9',
      identifier: 'DEMO-9',
      url: 'https://example.com/issues/DEMO-9',
    },
    {
      stepId: 's3',
      issueId: 'i-10',
      identifier: 'DEMO-10',
      url: 'https://example.com/issues/DEMO-10',
    },
    {
      stepId: 's4',
      issueId: 'i-11',
      identifier: 'DEMO-11',
      url: 'https://example.com/issues/DEMO-11',
    },
  ],
};

const approved = { ...plan, status: 'approved', approvedAt: DRAFTED, answers: split.answers };

const diff = {
  identifier: ISSUE,
  base: 'main',
  mergeBase: '4f1c2a9e0b7d4c3a',
  hunksAllowed: true,
  source: 'worktree',
  sources: ['worktree'],
  files: [
    { path: 'internal/tracker/client.go', status: 'modified', additions: 18, deletions: 2 },
    { path: 'internal/tracker/comments.go', status: 'modified', additions: 64, deletions: 5 },
    { path: 'internal/outbox/outbox.go', status: 'modified', additions: 22, deletions: 4 },
    { path: 'internal/outbox/flush.go', status: 'modified', additions: 41, deletions: 9 },
    { path: 'internal/outbox/flush_test.go', status: 'added', additions: 96, deletions: 0 },
    { path: 'go.sum', status: 'modified', additions: 2, deletions: 2 },
  ],
};

const patch = [
  '@@ -88,9 +88,20 @@ func (f *flusher) post(ctx context.Context, c queued) error {',
  ' \tif c.attempt > 0 {',
  '-\t\treturn f.client.CreateComment(ctx, c.issue, c.body)',
  '+\t\t// A retry may follow a post whose response was lost: look the',
  '+\t\t// key up first, so the comment is not posted twice.',
  '+\t\tfound, err := f.client.FindCommentByKey(ctx, c.issue, c.key)',
  '+\t\tif err != nil {',
  '+\t\t\treturn fmt.Errorf("outbox: find comment %s: %w", c.key, err)',
  '+\t\t}',
  '+\t\tif found != nil {',
  '+\t\t\treturn nil',
  '+\t\t}',
  ' \t}',
  '+\treturn f.client.CreateComment(ctx, c.issue, c.body, c.key)',
  ' }',
].join('\n');

// The run proved the plan's checks (plan-1, plan-2) and the profile's test.
const evidence = {
  identifier: ISSUE,
  title: TITLE,
  generatedAt: T,
  scope: 'issue',
  runs: [
    {
      runId: 'run-demo-7-1',
      kind: 'worker',
      profile: 'implementer',
      backend: 'claude',
      status: 'succeeded',
      startedAt: T,
      finishedAt: T,
      elapsedMs: 1_260_000,
      turnCount: 9,
      branchName: 'itervox/demo-7',
      checks: {
        evidence: {
          required: ['test', 'plan-1', 'plan-2'],
          failed: [],
          passed: true,
          checkedAt: T,
        },
      },
    },
  ],
};

const review = {
  verdicts: [
    {
      profile: 'reviewer',
      verdict: 'request_changes',
      recordedAt: T,
      comments: [
        {
          path: 'internal/outbox/flush.go',
          line: 95,
          body: 'Wrap the lookup in the retry budget: a slow tracker should not stall the whole outbox.',
          priority: 'P1',
        },
      ],
    },
  ],
  outcome: { blocked: false, approvals: 0, blocks: 0 },
};

const board = [
  makeIssue({
    identifier: ISSUE,
    title: TITLE,
    state: 'Todo',
    labels: ['needs-plan'],
    ineligibleReason: 'plan_required',
  }),
  makeRunningIssue({
    identifier: 'DEMO-3',
    title: 'Add pagination to the orders list',
    agentProfile: 'implementer',
    agentBackend: 'codex',
  }),
  makeIssue({
    identifier: 'DEMO-5',
    title: 'Document the export API',
    state: 'Todo',
    labels: ['docs'],
  }),
  makeIssue({ identifier: 'DEMO-4', title: 'Cache the pricing lookups', state: 'In Review' }),
];

const snapshotBase = {
  capabilities: ['issue_plan', 'run_context', 'issue_evidence'],
  maxConcurrentAgents: 3,
  activeStates: ['Todo', 'In Progress'],
  completionState: 'In Review',
  terminalStates: ['Done'],
  running: [makeRunningRow({ identifier: 'DEMO-3', backend: 'codex', lastEvent: 'tool_use:Edit' })],
};

/** The issue is held as plan_required with a drafted plan waiting. */
export const draftScenario: Scenario = { snapshot: makeSnapshot(snapshotBase), issues: board };

/** The issue's work is done and in review. */
export const reviewScenario: Scenario = {
  snapshot: makeSnapshot(snapshotBase),
  issues: [
    makeIssue({
      identifier: ISSUE,
      title: TITLE,
      state: 'In Review',
      labels: ['needs-plan'],
      branchName: 'itervox/demo-7',
      review,
    }),
    ...board.slice(1),
  ],
};

function planMocks(api: MockApiHandle, body: unknown): void {
  quietIssuePanels(api);
  fixed(api, /\/api\/v1\/issues\/[^/]+\/plan$/, body);
  fixed(api, /\/api\/v1\/issues\/[^/]+\/context$/, runContext({ identifier: ISSUE, run: null }));
}

export const draftMocks = (api: MockApiHandle) => planMocks(api, plan);
export const draftingMocks = (api: MockApiHandle) => planMocks(api, drafting);
export const splitMocks = (api: MockApiHandle) => planMocks(api, split);

export function reviewMocks(api: MockApiHandle): void {
  planMocks(api, approved);
  reviewDataMocks(api);
}

/** The finished change: its diff, one file's patch, the evidence and lanes. */
function reviewDataMocks(api: MockApiHandle): void {
  api.override(/\/api\/v1\/issues\/[^/]+\/diff(\?.*)?$/, (route) => {
    const url = route.request().url();
    if (url.includes('file=')) {
      return route.fulfill(
        json({
          identifier: ISSUE,
          base: 'main',
          file: diff.files[3],
          patch,
          bytes: patch.length,
          maxBytes: 1 << 20,
        }),
      );
    }
    return route.fulfill(json(diff));
  });
  fixed(api, /\/api\/v1\/issues\/[^/]+\/evidence$/, evidence);
  fixed(api, /\/api\/v1\/issues\/[^/]+\/lanes$/, {
    identifier: ISSUE,
    base: 'main',
    mergeBase: '4f1c2a9e0b7d4c3a',
    enforced: true,
    lane: 'second_opinion',
    files: [{ ...diff.files[5], lane: 'second_opinion' }],
  });
}

/**
 * For the site's video: the draft until someone approves it (POST
 * …/plan/approve), then the approved plan, with the review data in place.
 */
export function liveMocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  fixed(api, /\/api\/v1\/issues\/[^/]+\/context$/, runContext({ identifier: ISSUE, run: null }));
  reviewDataMocks(api);
  let current: unknown = plan;
  api.override(/\/api\/v1\/issues\/[^/]+\/plan(\/approve)?$/, (route) => {
    const req = route.request();
    if (req.method() === 'POST' && req.url().endsWith('/approve')) {
      current = approved;
      return route.fulfill(json({ plan: approved, queuedAt: T, movedTo: 'In Progress' }));
    }
    return route.fulfill(json(current));
  });
}
