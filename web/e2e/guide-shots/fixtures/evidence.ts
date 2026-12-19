// Evidence report guide: DEMO-7's Evidence tab after a worker run and a
// reviewer on another backend. What ran (with the gates), what was checked
// (signed checks, the review, a refused force push, the push lane), who
// approved (a rejected pipeline push, an answered question) and the pull
// request. Generic data only.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue } from '../../../src/test/fixtures/issues';
import { makeSnapshot } from '../../../src/test/fixtures/snapshots';
import { fixed, quietIssuePanels, runContext } from './common';

export const ISSUE = 'DEMO-7';
const PR = 'https://github.com/acme/app/pull/41';
const DIGEST = 'b7e2c94a1f03d86e5a7c21b9f40e3d58c6a17f92e04b8d3c5f61a27e9d0c4b83';

/** An ISO time `min` minutes after 09:00 UTC on the fixture day. */
const at = (min: number) => new Date(Date.UTC(2026, 10, 14, 9, min)).toISOString();

const REPORT = {
  identifier: ISSUE,
  title: 'Fix rounding in the tax total',
  generatedAt: at(80),
  scope: 'admin',
  runs: [
    {
      runId: 'run-demo-7-1',
      kind: 'worker',
      profile: 'coder',
      backend: 'claude',
      profileModel: 'claude-sonnet-4-6',
      status: 'succeeded',
      startedAt: at(2),
      finishedAt: at(20),
      elapsedMs: 18 * 60_000,
      turnCount: 6,
      promptDigest: DIGEST,
      promptParts: { soul: 'a1', template: 'b2' },
      rulesHash: 'c3',
      ruleIds: ['pnpm', 'small-prs'],
      memoryIds: ['m-4'],
      playbook: 'bugfix',
      steers: [{ at: at(9), delivery: 'live', text: 'Round once, at the end.' }],
      branchName: 'itervox/demo-7',
      prUrl: PR,
      checks: {
        evidence: { required: ['tests'], failed: [], passed: true, checkedAt: at(19) },
        signed: {
          required: ['test', 'lint'],
          passed: true,
          checkedAt: at(19),
          attestRunId: 'att-demo-7-coder',
        },
      },
    },
    {
      runId: 'run-demo-7-2',
      kind: 'reviewer',
      profile: 'reviewer',
      backend: 'codex',
      profileModel: 'gpt-5.3-codex',
      status: 'succeeded',
      startedAt: at(22),
      finishedAt: at(28),
      elapsedMs: 6 * 60_000,
      turnCount: 2,
    },
  ],
  reviews: {
    verdicts: [
      {
        profile: 'reviewer',
        verdict: 'approve',
        backend: 'codex',
        recordedAt: at(28),
        reasons: 2,
        comments: 3,
      },
    ],
    outcome: { blocked: false, approvals: 1, blocks: 0, quorum: 'any_block' },
  },
  signedChecks: [
    {
      attestRunId: 'att-demo-7-coder',
      profile: 'coder',
      checks: [
        {
          name: 'test',
          passed: true,
          exitCode: 0,
          verified: true,
          startedAt: at(18),
          durationMs: 41_000,
        },
        {
          name: 'lint',
          passed: true,
          exitCode: 0,
          verified: true,
          startedAt: at(19),
          durationMs: 6_200,
        },
      ],
      sealed: true,
      verified: true,
    },
  ],
  guardrailBlocks: [{ at: at(12), kind: 'force_push' }],
  pushLane: {
    lane: 'auto',
    pathsTotal: 2,
    pathsKept: 2,
    truncated: false,
    writerBackends: ['claude'],
    runId: 'run-demo-7-1',
    updatedAt: at(19),
  },
  approvals: [
    {
      at: at(14),
      kind: 'guardrail',
      push: true,
      pathsTotal: 2,
      decision: 'rejected',
      via: 'dashboard',
      runId: 'run-demo-7-1',
      actor: 'dashboard:tok_demo3d4e5f',
      actorName: 'ops laptop',
    },
    {
      at: at(6),
      kind: 'input',
      decision: 'answered',
      via: 'tracker',
      runId: 'run-demo-7-1',
      actor: 'tracker:demo-user',
    },
  ],
  pullRequests: [{ url: PR, branch: 'itervox/demo-7', state: 'recorded', recordedAt: at(20) }],
  limits: { feedSince: at(0), feedMaxAgeHours: 168, historyRuns: 2, reviewsSessionOnly: true },
};

export const scenario: Scenario = {
  snapshot: makeSnapshot({ capabilities: ['run_context', 'issue_evidence'] }),
  issues: [
    makeIssue({
      identifier: ISSUE,
      title: 'Fix rounding in the tax total',
      state: 'In Review',
      agentProfile: 'coder',
      agentBackend: 'claude',
      branchName: 'itervox/demo-7',
    }),
    makeIssue({ identifier: 'DEMO-8', title: 'Document the export API', state: 'Todo' }),
  ],
  logs: {},
};

export function mocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  fixed(api, /\/api\/v1\/issues\/[^/]+\/evidence$/, REPORT);
  fixed(
    api,
    /\/api\/v1\/issues\/[^/]+\/context$/,
    runContext({ identifier: ISSUE, run: { live: false, profile: 'coder', outcome: 'succeeded' } }),
  );
}
