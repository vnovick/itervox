// Shot for site/src/content/docs/guides/settings-migration.mdx: Settings →
// All settings, the Project layer's JSON view after `itervox init --update`
// moved the tracker and hooks keys into .itervox/settings.jsonc.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { depsScenario } from './fixtures/deps';
import { settingsMigrationMocks } from './fixtures/settings-migration';

const all = (p: Page) => p.locator('section[aria-labelledby="section-all-settings"]');

defineGuideShots('settings-migration', [
  {
    slug: '01-project-settings-file',
    scenario: depsScenario(),
    mocks: settingsMigrationMocks,
    route: '/settings',
    viewport: { width: 1200, height: 1400 },
    ready: async (p) => {
      await p.addStyleTag({ content: '.sticky{position:static!important}' });
      await all(p).getByRole('tab', { name: 'Project', exact: true }).click();
      await all(p).getByRole('button', { name: 'JSON', exact: true }).click();
      await expect(all(p).locator('textarea')).toHaveValue(/"project_slug": "core"/);
    },
    crop: all,
  },
]);
