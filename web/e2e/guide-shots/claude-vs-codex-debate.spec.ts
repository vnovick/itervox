// Shots for site/src/content/docs/guides/claude-vs-codex-debate.mdx: the
// Agents page's Planner Codex template (comment-only, on Codex), the two
// planners' and the moderator's comments on an issue, and the Automations
// page's Debate Moderator template in the editor.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { agentsMocks, agentsScenario } from './fixtures/agents';
import { debateTemplatesScenario } from './fixtures/claude-vs-codex-debate';
import { issueMocks, issueScenario } from './fixtures/issue-detail';
import { makeIssue } from '../../src/test/fixtures/issues';

const ID = 'DEMO-27';
const issue = makeIssue({
  identifier: ID,
  title: 'Move order totals to integer cents',
  state: 'Todo',
  labels: ['planning'],
  url: 'https://example.com/acme/shop/issues/27',
  description: 'Totals are floats today and drift by a cent on large carts. Pick a migration plan.',
  comments: [
    {
      author: 'itervox',
      createdAt: '2026-11-14T09:10:00Z',
      body: 'ITERVOX PLAN CLAUDE\n\n**Approach:** add `total_cents` beside `total`, backfill, switch reads, drop `total` a release later.\n\n**Risks:** two columns drift during the window; the backfill locks `orders` on large tables.\n\n**Verify:** `make test`, plus a backfill dry run on a copy of production data.',
    },
    {
      author: 'itervox',
      createdAt: '2026-11-14T09:14:00Z',
      body: 'ITERVOX PLAN CODEX\n\n**Approach:** convert in one migration behind a feature flag; the API keeps returning decimals until the flag flips.\n\n**Risks:** one long migration; rollback needs the old column restored.\n\n**Verify:** migration up/down test, and the checkout e2e suite with the flag on and off.',
    },
    {
      author: 'itervox',
      createdAt: '2026-11-14T09:20:00Z',
      body: 'Debate decision: take the Claude plan (two columns, backfill in batches) with the Codex flag for the API switch. Lower lock risk, and the flag gives a clean rollback. A human approves before implementation starts.',
    },
  ],
});

defineGuideShots('claude-vs-codex-debate', [
  {
    slug: '01-planner-template',
    scenario: agentsScenario,
    mocks: agentsMocks,
    route: '/agents',
    ready: async (p) => {
      await p.getByRole('button', { name: /Planner Codex/ }).click();
      await expect(p.getByRole('dialog').locator('#profile-backend-select')).toHaveValue('codex');
    },
    crop: (p) => p.getByRole('dialog'),
    viewport: { width: 1280, height: 980 },
  },
  {
    slug: '02-debate-comments',
    scenario: issueScenario(issue),
    mocks: issueMocks(ID, null),
    route: `/?issue=${ID}`,
    ready: (p) => expect(p.getByText(/Debate decision/).first()).toBeVisible(),
    crop: (p) => p.getByTestId('issue-review-thread'),
    viewport: { width: 1440, height: 1400 },
  },
  {
    slug: '03-moderator-automation',
    scenario: debateTemplatesScenario,
    mocks: agentsMocks,
    route: '/automations',
    viewport: { width: 1280, height: 1040 },
    ready: async (p) => {
      await p.getByRole('button', { name: /^Debate Moderator/ }).click();
      const dialog = p.getByRole('dialog');
      await expect(dialog.locator('#automation-trigger-select')).toHaveValue(
        'tracker_comment_added',
      );
      // The editor scrolls inside the dialog: show its instructions and the
      // label filter (the trigger is above them).
      const labels = dialog.locator('#automation-filter-labels');
      await labels.evaluate((el) => el.scrollIntoView({ block: 'center' }));
      await expect(dialog.getByText('planning').first()).toBeInViewport();
    },
    crop: (p) => p.getByRole('dialog'),
  },
]);
