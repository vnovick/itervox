// Shots for site/src/content/docs/guides/sessions.mdx: the tab list, a
// question to answer, a message to a running agent, a session started by
// hand, and New session.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { mocks, scenario } from './fixtures/sessions';

const VIEW = { width: 1280, height: 820 };
const panel = (p: Page) => p.getByRole('tabpanel');

defineGuideShots('sessions', [
  {
    slug: '01-tabs-and-reply',
    scenario,
    mocks,
    route: '/sessions?id=sess-demo-21',
    viewport: VIEW,
    live: true,
    ready: async (p) => {
      await expect(p.getByTestId('sessions-waiting')).toBeVisible();
      await expect(p.getByTestId('session-reply')).toBeVisible();
      await expect(p.getByText(/Asking before I change the form/)).toBeVisible();
      await expect(p.getByText('Live', { exact: true })).toBeVisible();
    },
  },
  {
    slug: '02-message-a-running-agent',
    scenario,
    mocks,
    route: '/sessions?id=sess-demo-12',
    viewport: VIEW,
    ready: async (p) => {
      await expect(p.getByTestId('session-composer')).toBeVisible();
      await expect(p.getByText('Prove it works')).toBeVisible();
      await expect(panel(p).getByText(/Writing the test for an unknown code/)).toBeVisible();
    },
    crop: panel,
  },
  {
    slug: '03-started-by-hand',
    scenario,
    mocks,
    route: '/sessions?id=7c1e9a40-demo-hand',
    viewport: VIEW,
    ready: async (p) => {
      await expect(p.getByTestId('session-readonly')).toBeVisible();
      await expect(panel(p).getByText(/rounded to the cent/)).toBeVisible();
    },
    crop: panel,
  },
  {
    // A tmux session itervox started: the pane's screen, the keys, the
    // message box, the attach command and Stop session.
    slug: '05-tmux-session',
    scenario,
    mocks,
    route: '/sessions?id=tmux-demo-1',
    viewport: VIEW,
    ready: async (p) => {
      await expect(panel(p).getByRole('button', { name: 'Type without Enter' })).toBeVisible();
      await expect(panel(p).getByText('tmux attach -t itervox-demo-1')).toBeVisible();
    },
    crop: panel,
  },
  {
    slug: '04-new-session',
    scenario,
    mocks,
    route: '/sessions?new=1',
    viewport: VIEW,
    ready: async (p) => {
      const form = p.getByTestId('new-session-form');
      await expect(form).toBeVisible();
      await form.getByLabel('Profile (optional)').selectOption('coder');
      await form
        .getByLabel('First prompt (optional)')
        .fill('Rename the order fixtures to match the new ids and run the tests.');
    },
    crop: (p) => p.getByTestId('new-session-form'),
  },
]);
