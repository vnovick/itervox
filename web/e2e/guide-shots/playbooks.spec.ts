// Shots for site/src/content/docs/guides/playbooks.mdx: the issue detail's
// Playbook picker, the run's decision log, and the steering chips of a
// running bug fix.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { issueMocks, issueScenario } from './fixtures/issue-detail';
import {
  PLAYBOOK_ID as ID,
  PLAYBOOK_TITLE,
  installPlaybookData,
} from '../guide-videos/fixtures/playbooks';
import { makeRunningIssue } from '../../src/test/fixtures/issues';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';
import type { MockApiHandle } from '../fixtures/mockApi';

const issue = makeRunningIssue({
  identifier: ID,
  title: PLAYBOOK_TITLE,
  state: 'In Progress',
  agentProfile: 'coder',
  agentBackend: 'claude',
  labels: ['bug', 'checkout'],
  url: 'https://example.com/acme/shop/issues/21',
  description:
    'Opening checkout with an empty cart shows a blank page and a TypeError in the console.',
  playbook: 'bug-fix',
  playbookSource: 'label',
});

const scenario = issueScenario(issue, {
  running: [
    makeRunningRow({
      identifier: ID,
      state: 'In Progress',
      backend: 'claude',
      sessionId: 'sess-demo-21',
      lastEvent: 'tool_use:Bash',
    }),
  ],
});

function mocks(api: MockApiHandle) {
  installPlaybookData(api);
  issueMocks(ID, {
    profile: 'coder',
    playbook: 'bug-fix',
    currentStep: 'Running the new empty-cart test against the fix.',
    lastToolCall: { name: 'Bash', target: 'pnpm test checkout/tax', at: '2026-11-14T10:00:00Z' },
  })(api);
}

defineGuideShots('playbooks', [
  {
    slug: '01-playbook-picker',
    scenario,
    mocks,
    route: `/?issue=${ID}`,
    ready: (p) =>
      expect(p.getByTestId('issue-playbook-summary')).toHaveText(
        /bug-fix playbook \(from a label\)/,
      ),
    crop: (p) => p.getByTestId('issue-playbook').locator('..'),
  },
  {
    slug: '02-decisions',
    scenario,
    mocks,
    route: `/?issue=${ID}`,
    ready: (p) => expect(p.getByText('Keep the fix in tax.ts only')).toBeVisible(),
    crop: (p) => p.getByTestId('decisions-timeline'),
  },
  {
    slug: '03-steering-chips',
    scenario,
    mocks,
    route: `/?issue=${ID}`,
    ready: (p) =>
      expect(
        p.getByRole('group', { name: 'Steering phrases' }).getByText('Reproduce first'),
      ).toBeVisible(),
    crop: (p) => p.getByTestId('issue-steer-box'),
  },
]);
