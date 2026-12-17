// Shots for site/src/content/docs/guides/local-models.mdx: the profile
// editor's Model server field on a Claude profile, and the same field on an
// OpenCode profile, which reads its server from its own config.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { BACKEND_PROFILES, agentsMocks, agentsSnapshot } from './fixtures/agents';
import { ISSUES } from '../guide-videos/fixtures/studio';
import { makeProfileDef } from '../../src/test/fixtures/snapshots';

const local = makeProfileDef({
  command: 'claude --model qwen3-coder-30b',
  backend: 'claude',
  prompt: 'Map the dependencies of the issue and comment the order to work in.',
  instructions: 'Map the dependencies of the issue and comment the order to work in.',
  soulFile: '.itervox/agents/deps-analyzer-local/SOUL.md',
  instructionsFile: '.itervox/agents/deps-analyzer-local/INSTRUCTIONS.md',
  allowedActions: ['comment'],
  modelServer: 'http://127.0.0.1:8080',
});

const scenario = {
  snapshot: agentsSnapshot({
    availableProfiles: [...Object.keys(BACKEND_PROFILES), 'deps-analyzer-local'],
    profileDefs: { ...BACKEND_PROFILES, 'deps-analyzer-local': local },
  }),
  issues: ISSUES,
  logs: {},
};

const dialog = (p: Page) => p.getByRole('dialog');
const field = (p: Page) => dialog(p).locator('#profile-model-server-input').locator('..');

async function edit(p: Page, name: string) {
  await p.locator(`#profile-${name}`).getByRole('button', { name: 'Edit' }).click();
  await expect(dialog(p).locator('#profile-name-input')).toHaveValue(name);
}

defineGuideShots('local-models', [
  {
    slug: '01-model-server-field',
    scenario,
    mocks: agentsMocks,
    route: '/agents',
    ready: async (p) => {
      await edit(p, 'deps-analyzer-local');
      await expect(dialog(p).getByText(/longer timeouts/)).toBeVisible();
    },
    crop: field,
  },
  {
    slug: '02-opencode-own-config',
    scenario,
    mocks: agentsMocks,
    route: '/agents',
    ready: async (p) => {
      await edit(p, 'coder-opencode');
      await expect(dialog(p).getByText(/reads its model server from its own config/)).toBeVisible();
    },
    crop: field,
  },
]);
