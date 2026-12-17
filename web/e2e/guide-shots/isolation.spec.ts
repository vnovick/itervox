// Shots for site/src/content/docs/guides/isolation.mdx: a sandboxed run
// (bubblewrap, egress allowlist) in the issue panel, and its log with the
// refused upload and the refused push.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { ISSUE, mocks, scenario } from './fixtures/isolation';

defineGuideShots('isolation', [
  {
    slug: '01-sandboxed-run',
    scenario,
    mocks,
    route: `/?issue=${ISSUE}`,
    ready: (p) => expect(p.getByTestId('issue-detail-isolation-badge')).toBeVisible(),
    crop: (p) => p.getByRole('dialog', { name: ISSUE }),
  },
  {
    slug: '02-egress-refused-log',
    scenario,
    mocks,
    route: `/logs/${ISSUE}`,
    ready: async (p) => {
      await expect(p.getByText(/egress refused: uploads\.example\.com:443/).first()).toBeVisible();
      // The mock closes the log stream after its frames, which the page
      // reports as a dropped stream; a daemon keeps it open.
      await p.addStyleTag({ content: '[data-testid="logs-error-state"]{display:none!important}' });
    },
    crop: (p) => p.getByTestId('logs-context-strip').locator('xpath=..'),
  },
]);
