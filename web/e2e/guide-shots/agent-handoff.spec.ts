// Shot for site/src/content/docs/guides/agent-handoff.mdx: the issue
// detail's Now panel while the reviewer runs, listing the handoffs the
// researcher and the implementer left (one of them partial).

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { issueMocks, issueScenario } from './fixtures/issue-detail';
import { makeRunningIssue } from '../../src/test/fixtures/issues';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';

const ID = 'DEMO-42';
const issue = makeRunningIssue({
  identifier: ID,
  title: 'Round the tax total per line item',
  state: 'Reviewing',
  agentProfile: 'reviewer',
  agentBackend: 'claude',
  url: 'https://example.com/acme/shop/issues/42',
  branchName: 'itervox/demo-42',
});

defineGuideShots('agent-handoff', [
  {
    slug: '01-prior-handoffs',
    scenario: issueScenario(issue, {
      running: [
        makeRunningRow({
          identifier: ID,
          backend: 'claude',
          sessionId: 'sess-demo-42',
          lastEvent: 'tool_use:Read',
        }),
      ],
    }),
    mocks: issueMocks(
      ID,
      {
        profile: 'reviewer',
        currentStep: 'Checking the change against the research brief.',
        lastToolCall: {
          name: 'Read',
          target: '.itervox/handoff/2026-11-14T09-58-12.406Z_implementer.md',
          at: '2026-11-14T10:00:00Z',
        },
        toolCalls: 7,
        turnCount: 2,
        totalTokens: 18_900,
      },
      {
        changedFiles: [
          { path: 'src/checkout/tax.ts', status: 'M', additions: 21, deletions: 6 },
          { path: 'src/checkout/tax.test.ts', status: 'M', additions: 34, deletions: 0 },
        ],
        handoffs: [
          {
            title: 'Research: where the tax total is rounded',
            path: '.itervox/handoff/2026-11-14T09-30-45.120Z_researcher.md',
          },
          {
            title: 'Implementation: per-line rounding (first try)',
            path: '.itervox/handoff/2026-11-14T09-41-02.884Z_implementer.partial.md',
            partial: true,
          },
          {
            title: 'Implementation: per-line rounding with tests',
            path: '.itervox/handoff/2026-11-14T09-58-12.406Z_implementer.md',
          },
        ],
      },
    ),
    route: `/?issue=${ID}`,
    ready: (p) => expect(p.getByText('Prior handoffs')).toBeVisible(),
    crop: (p) => p.getByTestId('issue-now-panel'),
  },
]);
