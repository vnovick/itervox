// Lanes guide: an agent asked to fix a red build pushes a change to the CI
// workflow; the push is held as a Pipeline change, the operator rejects it
// with a reason, and the agent fixes the code instead. The Lanes view shows
// the held change's files in their lanes, with the findings that explain it.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import {
  makeInputRequiredRow,
  makeRunningRow,
  makeSnapshot,
} from '../../../src/test/fixtures/snapshots';
import { fixed, quietIssuePanels, runContext, T } from './common';

export const ISSUE = 'DEMO-1';
export const LANE_PATHS = ['.github/workflows/ci.yml', 'Makefile'];
const HELD =
  'Pipeline change: the agent wants to push changes to .github/workflows/ci.yml, Makefile (git push origin refs/heads/itervox/demo-1)';

const issues = [
  makeRunningIssue({
    identifier: ISSUE,
    title: 'Fix the failing cart total test',
    agentProfile: 'fixer',
    agentBackend: 'claude',
    branchName: 'itervox/demo-1',
    labels: ['bug'],
  }),
  makeRunningIssue({
    identifier: 'DEMO-2',
    title: 'Add pagination to the orders list',
    agentProfile: 'implementer',
    agentBackend: 'codex',
  }),
  makeIssue({ identifier: 'DEMO-3', title: 'Document the export API', state: 'Todo' }),
];

const running = [
  makeRunningRow({ identifier: ISSUE, backend: 'claude', lastEvent: 'tool_use:Bash' }),
  makeRunningRow({ identifier: 'DEMO-2', backend: 'codex', lastEvent: 'tool_use:Edit' }),
];

/** The push is held: a running issue with a guardrail approval waiting. */
export const heldScenario: Scenario = {
  snapshot: makeSnapshot({
    capabilities: ['run_context'],
    maxConcurrentAgents: 3,
    running,
    inputRequired: [
      makeInputRequiredRow({
        identifier: ISSUE,
        sessionId: `run-${ISSUE}`,
        context: HELD,
        backend: 'claude',
        profile: 'fixer',
        queuedAt: T,
        guardrailApproval: true,
        guardrailLanePaths: LANE_PATHS,
        guardrailLanePathsTotal: LANE_PATHS.length,
      }),
    ],
  }),
  issues,
  logs: {},
};

/** After the rejection: nothing waits, the agent is fixing the code. */
export const fixedScenario: Scenario = {
  snapshot: makeSnapshot({ capabilities: ['run_context'], maxConcurrentAgents: 3, running }),
  issues,
  logs: {},
};

export function heldMocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  fixed(
    api,
    /\/api\/v1\/issues\/[^/]+\/context$/,
    runContext({
      identifier: ISSUE,
      run: {
        currentStep: 'Pushing the branch; the push changes the CI workflow and the Makefile.',
        lastToolCall: { name: 'Bash', target: 'git push origin itervox/demo-1', at: T },
        pendingInput: HELD,
        pendingApproval: true,
      },
      changedFiles: [
        { path: '.github/workflows/ci.yml', status: 'M', additions: 1, deletions: 0 },
        { path: 'Makefile', status: 'M', additions: 2, deletions: 1 },
        { path: 'internal/cart/cart_test.go', status: 'M', additions: 3, deletions: 0 },
      ],
    }),
  );
}

export function fixedMocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  fixed(
    api,
    /\/api\/v1\/issues\/[^/]+\/context$/,
    runContext({
      identifier: ISSUE,
      run: {
        currentStep:
          'The pipeline push was rejected: fixing the total in cart.go and leaving the CI config as it is.',
        lastToolCall: { name: 'Edit', target: 'internal/cart/cart.go', at: T },
        toolCalls: 21,
        turnCount: 4,
        steers: [
          {
            text: 'Rejected: fix the code, not the pipeline. The CI config stays as it is.',
            at: T,
            delivery: 'delivered',
          },
        ],
      },
      changedFiles: [
        { path: 'internal/cart/cart.go', status: 'M', additions: 4, deletions: 2 },
        { path: 'internal/cart/cart_test.go', status: 'M', additions: 3, deletions: 0 },
      ],
    }),
  );
}

// The Lanes view (Changes → Lanes) while the push is held: the CI workflow
// and the Makefile in the human lane (the workflow with the finding that
// hides the failing test), the lockfile in the second-opinion lane, the
// test file in the auto lane.
const CI_FINDING = {
  kind: 'finding',
  path: '.github/workflows/ci.yml',
  line: 24,
  rule: 'ci_continue_on_error',
  message: 'failure ignored in a CI workflow (continue-on-error / allow_failure: true)',
  text: 'continue-on-error: true',
};
const LANE_REASONS = [
  CI_FINDING,
  { kind: 'lane_rule', path: '.github/workflows/ci.yml', lane: 'human', rule: '.github/**' },
  { kind: 'lane_rule', path: 'Makefile', lane: 'human', rule: 'Makefile' },
  { kind: 'lane_rule', path: 'go.sum', lane: 'second_opinion', rule: 'go.sum' },
];
const LANE_FILES = [
  {
    path: '.github/workflows/ci.yml',
    status: 'modified',
    additions: 1,
    deletions: 0,
    lane: 'human',
    rule: '.github/**',
    findings: [CI_FINDING],
  },
  {
    path: 'Makefile',
    status: 'modified',
    additions: 2,
    deletions: 1,
    lane: 'human',
    rule: 'Makefile',
    findings: [],
  },
  {
    path: 'go.sum',
    status: 'modified',
    additions: 4,
    deletions: 2,
    lane: 'second_opinion',
    rule: 'go.sum',
    findings: [],
  },
  {
    path: 'internal/cart/cart_test.go',
    status: 'modified',
    additions: 3,
    deletions: 0,
    lane: 'auto',
    findings: [],
  },
];

export function lanesViewMocks(api: MockApiHandle): void {
  heldMocks(api);
  fixed(api, /\/api\/v1\/issues\/[^/]+\/lanes$/, {
    identifier: ISSUE,
    base: 'origin/main',
    mergeBase: '7c41e09a2d5b',
    enforced: true,
    lane: 'human',
    approvalPending: true,
    textAllowed: true,
    files: LANE_FILES,
    reasons: LANE_REASONS,
    reasonsTotal: LANE_REASONS.length,
  });
  fixed(api, /\/api\/v1\/issues\/[^/]+\/diff$/, {
    identifier: ISSUE,
    base: 'origin/main',
    mergeBase: '7c41e09a2d5b',
    files: LANE_FILES.map(({ path, status, additions, deletions }) => ({
      path,
      status,
      additions,
      deletions,
    })),
    hunksAllowed: true,
    source: 'worktree',
    sources: ['worktree'],
  });
}
