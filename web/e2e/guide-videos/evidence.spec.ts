// Video for site/src/content/docs/guides/evidence.mdx: an issue's Evidence
// tab. What ran (runs, model, gates), what was checked (signed checks,
// reviewer verdicts, guardrail refusals, the push lane), who approved, and
// the pull request.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, studioSnapshot } from './fixtures/studio';
import { installIssueData } from './fixtures/issue';

const ID = 'DEMO-7';
const PR = 'https://github.com/acme/shop/pull/41';
const DIGEST = 'b7e2c94a1f03d86e5a7c21b9f40e3d58c6a17f92e04b8d3c5f61a27e9d0c4b83';

function report() {
  const t = (min: number) => ago(min);
  return {
    identifier: ID,
    title: 'Fix rounding in the tax total',
    generatedAt: t(0),
    scope: 'admin',
    runs: [
      {
        runId: 'run-demo-7-1',
        kind: 'worker',
        profile: 'coder',
        backend: 'claude',
        profileModel: 'claude-sonnet-4-6',
        status: 'succeeded',
        startedAt: t(70),
        finishedAt: t(52),
        elapsedMs: 18 * 60_000,
        turnCount: 6,
        promptDigest: DIGEST,
        promptParts: { soul: 'a1', template: 'b2' },
        rulesHash: 'c3',
        ruleIds: ['pnpm', 'small-prs'],
        memoryIds: ['m-4'],
        playbook: 'bugfix',
        steers: [{ at: t(60), delivery: 'live', text: 'Round once, at the end.' }],
        branchName: 'itervox/demo-7',
        prUrl: PR,
        checks: {
          evidence: { required: ['tests'], failed: [], passed: true, checkedAt: t(53) },
          signed: {
            required: ['test', 'lint'],
            passed: true,
            checkedAt: t(53),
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
        startedAt: t(50),
        finishedAt: t(44),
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
          recordedAt: t(44),
          reasons: 2,
          comments: 1,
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
            startedAt: t(54),
            durationMs: 41_000,
          },
          {
            name: 'lint',
            passed: true,
            exitCode: 0,
            verified: true,
            startedAt: t(53),
            durationMs: 6_200,
          },
        ],
        sealed: true,
        verified: true,
      },
    ],
    guardrailBlocks: [{ at: t(58), kind: 'force_push' }],
    pushLane: {
      lane: 'auto',
      pathsTotal: 2,
      pathsKept: 2,
      truncated: false,
      writerBackends: ['claude'],
      runId: 'run-demo-7-1',
      updatedAt: t(53),
    },
    approvals: [
      {
        at: t(64),
        kind: 'input',
        decision: 'answered',
        via: 'dashboard',
        runId: 'run-demo-7-1',
        actor: 'dashboard:ops',
        actorName: 'ops',
      },
    ],
    pullRequests: [{ url: PR, branch: 'itervox/demo-7', state: 'recorded', recordedAt: t(52) }],
    limits: {
      feedSince: t(60 * 24 * 7),
      feedMaxAgeHours: 168,
      historyRuns: 2,
      reviewsSessionOnly: true,
    },
  };
}

const live = new Live({
  snapshot: studioSnapshot({ capabilities: ['run_context', 'issue_evidence'] }),
  issues: ISSUES,
  logs: {},
});

defineGuideVideo('evidence', {
  slug: 'evidence-report',
  title: 'The evidence report of an issue',
  caption:
    'Open an issue’s Evidence tab: what ran, what was checked, who approved, and the pull request, in one report.',
  targetGuide: 'site/src/content/docs/guides/evidence.mdx',
  targetSection: 'Open the report',
  crew: true,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    live.restart();
    live.install(api);
    installIssueData(api, { [ID]: { evidence: report } });
  },
  ready: (p) => expect(p.getByText('Ready for review')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say('DEMO-7 is ready for review', 'Before you merge: what happened on the way here?', {
      numbered: false,
      hold: 1200,
    });
    const attention = p.getByText('Ready for review').locator('xpath=..');
    await v.click(attention.getByRole('button', { name: /Open/ }).first(), { after: 1200 });
    const panel = p.getByRole('dialog').filter({ hasText: 'Fix rounding in the tax total' });
    await v.say('Open the Evidence tab');
    await v.click(panel.getByRole('tab', { name: 'Evidence' }), { after: 1200 });
    const ev = panel.getByTestId('issue-evidence');
    await expect(ev).toBeVisible();

    await v.say('What ran', 'Each run: profile, backend and model, turns, outcome, gates');
    await v.zoom(panel.getByTestId('evidence-run').first(), { max: 1.6 });
    v.poster();
    await v.hold(3400);
    await v.unzoom();

    await v.say(
      'What was checked',
      'Signed checks, the reviewer’s verdict, guardrail refusals, the push lane',
    );
    const checks = panel.getByTestId('evidence-signed').first();
    await v.reveal(checks);
    await v.zoom(checks.locator('xpath=ancestor::*[contains(@class, "space-y")][1]'), { max: 1.5 });
    await v.hold(3600);
    await v.unzoom();

    await v.say(
      'Who approved, and the pull request',
      'Every answer and approval: when, how, by whom',
    );
    const pr = panel.getByTestId('evidence-pr');
    await v.reveal(pr);
    await v.highlight(panel.getByTestId('evidence-approval').first(), 1600);
    await v.highlight(pr, 1800);
    await v.say('The same report from the terminal', 'itervox evidence DEMO-7 --json', {
      numbered: false,
    });
    await v.hold(2000);
  },
});
