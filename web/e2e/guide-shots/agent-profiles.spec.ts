// Shots for site/src/content/docs/guides/agent-profiles.mdx: the Agents
// page with a small team of profiles, the profile editor, its daemon
// actions, the prompt editor's suggestions and reference check, the Code
// Review Agent and Available Models cards, and an issue's profile picker.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import {
  MISSING_SKILL,
  PROFILE_ISSUE,
  profilesMocks as mocks,
  profilesScenario as scenario,
} from './fixtures/agent-profiles';
import { hideTopBar } from './fixtures/agents';

const dialog = (p: Page) => p.getByRole('dialog');
const actions = (p: Page) => p.getByRole('group', { name: 'Daemon Actions' });
// The CodeMirror editor, not the read-only textarea shown while it loads.
const instructions = (p: Page) => dialog(p).locator('.cm-content[aria-label="INSTRUCTIONS.md"]');

async function editCoder(p: Page) {
  await expect(p.getByRole('heading', { name: 'Agents', level: 1 })).toBeVisible();
  await p.locator('#profile-coder').getByRole('button', { name: 'Edit' }).click();
  await expect(dialog(p).locator('#profile-name-input')).toHaveValue('coder');
}

defineGuideShots('agent-profiles', [
  {
    slug: '01-agents-page',
    scenario,
    mocks,
    route: '/agents',
    live: true,
    ready: (p) => expect(p.getByTestId('profile-record-coder')).toContainText('PRs merged'),
  },
  {
    slug: '02-profile-editor',
    scenario,
    mocks,
    route: '/agents',
    viewport: { width: 1440, height: 1000 },
    ready: async (p) => {
      await editCoder(p);
      await expect(actions(p)).toBeVisible();
    },
    crop: dialog,
  },
  {
    slug: '03-daemon-actions',
    scenario,
    mocks,
    route: '/agents',
    ready: async (p) => {
      await editCoder(p);
      await expect(actions(p).getByText('Search memory')).toBeVisible();
    },
    crop: actions,
  },
  {
    slug: '04-prompt-editor',
    scenario,
    mocks,
    route: '/agents',
    viewport: { width: 1440, height: 1100 },
    ready: async (p) => {
      await editCoder(p);
      const editor = instructions(p);
      await expect(editor).toBeVisible();
      await editor.scrollIntoViewIfNeeded();
      await editor.click();
      await p.keyboard.press('ControlOrMeta+End');
      await p.keyboard.type(
        `\n- Deploy a preview with the \`${MISSING_SKILL}\` skill.\n- Hand the diff to /`,
      );
      await expect(p.getByRole('listbox', { name: 'INSTRUCTIONS.md suggestions' })).toBeVisible();
      await expect(dialog(p).locator('.cm-lintRange-warning')).toBeVisible();
    },
    // Both editors: the suggestion's description opens to the left of the list.
    crop: (p) =>
      instructions(p).locator('xpath=ancestor::div[contains(@class,"xl:grid-cols-2")][1]'),
  },
  {
    slug: '05-reviewer-and-models',
    scenario,
    mocks,
    route: '/agents',
    viewport: { width: 1440, height: 1400 },
    ready: async (p) => {
      await expect(p.getByRole('heading', { name: 'Code Review Agent' })).toBeVisible();
      await expect(p.getByTestId('models-card')).toContainText('gpt-5.3-codex');
      await hideTopBar(p);
    },
    crop: (p) => p.locator('section[aria-labelledby="section-reviewer"]').locator('..'),
  },
  {
    slug: '06-issue-profile-picker',
    scenario,
    mocks,
    route: `/?issue=${PROFILE_ISSUE}`,
    ready: (p) =>
      expect(p.getByTestId('issue-profile-capabilities')).toContainText('Claude can use'),
    crop: (p) => p.getByTestId('issue-profile-capabilities').locator('xpath=ancestor::div[2]'),
  },
]);
