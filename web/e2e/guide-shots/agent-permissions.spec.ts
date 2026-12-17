// Shot for site/src/content/docs/guides/agent-permissions.mdx: the issue
// detail's header while its agent runs under process isolation.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { issueMocks, issueScenario } from './fixtures/issue-detail';
import { makeRunningIssue } from '../../src/test/fixtures/issues';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';

const ID = 'DEMO-12';
const issue = makeRunningIssue({
  identifier: ID,
  title: 'Add a discount code field to checkout',
  state: 'In Progress',
  agentProfile: 'coder',
  agentBackend: 'claude',
  url: 'https://example.com/acme/shop/issues/12',
});

defineGuideShots('agent-permissions', [
  {
    slug: '01-sandboxed-run',
    scenario: issueScenario(issue, {
      running: [
        makeRunningRow({
          identifier: ID,
          state: 'In Progress',
          backend: 'claude',
          sessionId: 'sess-demo-12',
          lastEvent: 'tool_use:Edit',
          isolation: 'sandbox-exec',
        }),
      ],
    }),
    mocks: issueMocks(ID, {
      profile: 'coder',
      currentStep: 'Writing the validation for expired codes.',
    }),
    route: `/?issue=${ID}`,
    ready: (p) => expect(p.getByTestId('issue-detail-isolation-badge')).toBeVisible(),
    // A short window cuts the dialog under its title and tabs.
    crop: (p) => p.getByRole('dialog'),
    viewport: { width: 1100, height: 300 },
    pad: 16,
  },
]);
