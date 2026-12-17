// Shots for site/src/content/docs/guides/backends.mdx: one profile per
// backend on the Agents page, the profile editor's Backend select, and a
// custom backend's runner command.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { agentsMocks, agentsScenario } from './fixtures/agents';

const dialog = (p: Page) => p.getByRole('dialog');

async function edit(p: Page, name: string) {
  await expect(p.getByRole('heading', { name: 'Agents', level: 1 })).toBeVisible();
  await p.locator(`#profile-${name}`).getByRole('button', { name: 'Edit' }).click();
  await expect(dialog(p).locator('#profile-name-input')).toHaveValue(name);
}

defineGuideShots('backends', [
  {
    slug: '01-profiles-per-backend',
    scenario: agentsScenario,
    mocks: agentsMocks,
    route: '/agents',
    ready: (p) => expect(p.locator('#profile-coder-opencode')).toBeVisible(),
    crop: (p) => p.locator('#profile-coder').locator('..'),
  },
  {
    slug: '02-backend-select',
    scenario: agentsScenario,
    mocks: agentsMocks,
    route: '/agents',
    ready: async (p) => {
      await edit(p, 'coder-opencode');
      await expect(dialog(p).locator('#profile-backend-select')).toHaveValue('opencode');
    },
    crop: (p) => dialog(p).locator('#profile-backend-select').locator('xpath=../..'),
  },
  {
    slug: '03-custom-command',
    scenario: agentsScenario,
    mocks: agentsMocks,
    route: '/agents',
    ready: async (p) => {
      await edit(p, 'coder-mine');
      await expect(dialog(p).getByText(/Custom backend: the command reads/)).toBeVisible();
    },
    crop: (p) => dialog(p).locator('details'),
  },
]);
