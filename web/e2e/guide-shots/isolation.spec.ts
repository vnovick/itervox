// Shots for site/src/content/docs/guides/isolation.mdx: a sandboxed run
// (bubblewrap, egress allowlist) in the issue panel, its log with the
// refused upload and the refused push, and the project-wide isolation and
// egress defaults on the Settings page.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { settingsMatrixScenario } from '../fixtures/scenarios';
import {
  ISSUE,
  allSettings,
  filterSettings,
  mocks,
  scenario,
  settingsMocks,
} from './fixtures/isolation';

// A narrow window keeps the settings card near the docs column's width.
const SETTINGS = { route: '/settings', viewport: { width: 820, height: 1200 } };

defineGuideShots('isolation', [
  {
    slug: '01-sandboxed-run',
    scenario,
    mocks,
    route: `/?issue=${ISSUE}`,
    ready: (p) => expect(p.getByTestId('issue-detail-isolation-badge')).toBeVisible(),
    // A short window cuts the panel under its Now card (the badge, the
    // run's step and the blocked operation).
    crop: (p) => p.getByRole('dialog', { name: ISSUE }),
    viewport: { width: 1100, height: 470 },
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
  {
    ...SETTINGS,
    slug: '03-isolation-setting',
    scenario: settingsMatrixScenario,
    mocks: settingsMocks({ 'agent.isolation': 'process' }),
    ready: (p) => filterSettings(p, 'isolation', 'Isolation'),
    crop: allSettings,
  },
  {
    ...SETTINGS,
    slug: '04-egress-settings',
    scenario: settingsMatrixScenario,
    mocks: settingsMocks({
      'agent.egress': 'allowlist',
      'agent.egress_allow': ['registry.example.com', 'docs.example.com'],
    }),
    ready: (p) => filterSettings(p, 'egress', 'Network egress'),
    crop: allSettings,
  },
]);
