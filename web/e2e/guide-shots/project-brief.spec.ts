// Shots for site/src/content/docs/guides/project-brief.mdx: Memory →
// Knowledge, a project's approved brief with a stale section and the
// proposal waiting for approval.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { briefMocks as mocks, briefScenario as scenario } from './fixtures/project-brief';

defineGuideShots('project-brief', [
  {
    slug: '01-knowledge-tab',
    scenario,
    mocks,
    route: '/memory',
    viewport: { width: 1200, height: 1300 },
    ready: async (p) => {
      await p.getByRole('tab', { name: 'Knowledge' }).click();
      await expect(p.getByTestId('knowledge-proposal')).toBeVisible();
    },
    crop: (p) => p.getByTestId('knowledge-checkout'),
  },
]);
