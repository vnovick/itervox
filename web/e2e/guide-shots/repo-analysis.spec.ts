// Shots for site/src/content/docs/guides/repo-analysis.mdx: the Repo
// Analysis page's Outcomes, Prompt versions, Agent readiness, Evals and
// Hotspots sections (Capabilities and Runtime usage are in the Skills
// Inventory guide's shots).

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { agentsScenario, hideTopBar } from './fixtures/agents';
import { repoMocks } from './fixtures/repo';

const section = (key: string) => (p: import('@playwright/test').Page) =>
  p.locator(`section#${key}`);

defineGuideShots('repo-analysis', [
  {
    slug: '01-outcomes',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#outcomes',
    ready: async (p) => {
      await expect(p.getByRole('table', { name: 'Outcomes by Profile' })).toBeVisible();
      await hideTopBar(p);
    },
    crop: section('outcomes'),
  },
  {
    slug: '02-prompt-versions',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#prompts',
    ready: async (p) => {
      await expect(p.getByRole('table', { name: 'Prompt versions of coder' })).toBeVisible();
      await hideTopBar(p);
    },
    crop: section('prompts'),
  },
  {
    slug: '03-readiness',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#readiness',
    ready: async (p) => {
      await expect(p.getByRole('button', { name: 'Generate verify skill' })).toBeVisible();
      await hideTopBar(p);
    },
    crop: section('readiness'),
  },
  {
    slug: '04-evals',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#evals',
    ready: async (p) => {
      await expect(p.getByText('asks-before-a-schema-change')).toBeVisible();
      await hideTopBar(p);
    },
    crop: section('evals'),
  },
  {
    slug: '05-hotspots',
    scenario: agentsScenario,
    mocks: repoMocks,
    route: '/repo#hotspots',
    ready: async (p) => {
      await expect(p.getByText('src/checkout/tax.ts')).toBeVisible();
      await hideTopBar(p);
    },
    crop: section('hotspots'),
  },
]);
