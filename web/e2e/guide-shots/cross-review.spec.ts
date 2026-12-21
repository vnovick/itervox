// Shots for site/src/content/docs/guides/cross-review.mdx: the issue
// detail's Review section after the Codex and the Claude reviewer ran, and
// the Agents page's Code Review Agent card (reviewer profile, auto-review).

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { issueMocks, issueScenario } from './fixtures/issue-detail';
import { agentsMocks } from './fixtures/agents';
import { crossReviewAgentsScenario } from './fixtures/cross-review';
import { makeIssue } from '../../src/test/fixtures/issues';

const ID = 'DEMO-7';
const issue = makeIssue({
  identifier: ID,
  title: 'Fix rounding in the tax total',
  state: 'In Review',
  url: 'https://example.com/acme/shop/issues/7',
  review: {
    verdicts: [
      {
        profile: 'reviewer-codex',
        verdict: 'block',
        reasons: ['missing test for an empty cart'],
        comments: [
          {
            path: 'src/checkout/tax.ts',
            line: 7,
            priority: 'P0',
            body: 'divides by the item count, which is 0 for an empty cart',
          },
          {
            path: 'src/checkout/tax.ts',
            line: 31,
            priority: 'P2',
            body: 'the rounding mode belongs in the config',
          },
        ],
        recordedAt: '2026-11-14T10:04:00Z',
      },
      {
        profile: 'reviewer',
        verdict: 'approve',
        reasons: ['per-line rounding matches the issue; tests cover it'],
        comments: [
          {
            path: 'src/checkout/tax.test.ts',
            line: 12,
            priority: 'P3',
            body: 'name the test after the case it covers',
          },
        ],
        recordedAt: '2026-11-14T10:09:00Z',
      },
    ],
    outcome: { blocked: true, approvals: 1, blocks: 1, quorum: 'any_block' },
  },
});

defineGuideShots('cross-review', [
  {
    slug: '01-review-verdicts',
    scenario: issueScenario(issue, { reviewerProfile: 'reviewer-codex' }),
    mocks: issueMocks(ID, null),
    route: `/?issue=${ID}`,
    ready: (p) => expect(p.getByText(/Blocked — 1 approve/)).toBeVisible(),
    crop: (p) => p.getByRole('region', { name: 'Review' }),
  },
  {
    slug: '02-code-review-agent',
    scenario: crossReviewAgentsScenario,
    mocks: agentsMocks,
    route: '/agents',
    viewport: { width: 1440, height: 1100 },
    ready: async (p) => {
      await expect(p.locator('#reviewer-profile-select')).toHaveValue('reviewer-codex');
      await expect(p.getByText('Auto-review after agent succeeds')).toBeVisible();
    },
    crop: (p) => p.locator('section[aria-labelledby="section-reviewer"]'),
  },
]);
