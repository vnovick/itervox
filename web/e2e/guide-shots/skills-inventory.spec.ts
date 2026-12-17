// Shots for site/src/content/docs/guides/skills-inventory.mdx: Repo
// Analysis → Capabilities (the static inventory and the analyzer's
// recommendations) and → Runtime usage and cost (the runtime analytics).

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { agentsScenario, hideTopBar } from './fixtures/agents';

const TALL = { width: 1280, height: 1500 };
import { repoMocks } from './fixtures/repo';

defineGuideShots('skills-inventory', [
  {
    slug: '01-capabilities',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#capabilities',
    ready: async (p) => {
      await expect(p.getByText('Duplicate MCP server')).toBeVisible();
      await hideTopBar(p);
    },
    crop: (p) => p.locator('section#capabilities'),
    viewport: TALL,
  },
  {
    slug: '02-runtime-usage',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#usage',
    ready: (p) => expect(p.getByText(/HOOK_STORM|hook fired 212 times/i).first()).toBeVisible(),
    crop: (p) => p.locator('section#usage'),
  },
]);
