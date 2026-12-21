// Shots for site/src/content/docs/guides/new-task.mdx: the New task form
// started from a saved template (its placeholders filled in), and a local
// task's instructions in the issue detail, still editable.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { TASK, mocks, scenario } from './fixtures/new-task';

defineGuideShots('new-task', [
  {
    slug: '01-template',
    scenario,
    mocks,
    viewport: { width: 1100, height: 1000 },
    ready: async (p) => {
      await p
        .getByRole('button', { name: /New task/ })
        .first()
        .click();
      const form = p.getByRole('form', { name: 'New task' });
      await form.getByRole('combobox', { name: 'Template' }).selectOption('upgrade');
      await form.getByRole('textbox', { name: 'Value for package' }).fill('lodash');
      await form.getByRole('textbox', { name: 'Value for version' }).fill('4.17.21');
      await expect(form.getByRole('radio', { name: /Local issue/ })).toBeChecked();
    },
    crop: (p) => p.getByRole('form', { name: 'New task' }),
  },
  {
    slug: '02-task-instructions',
    scenario,
    mocks,
    route: `/?issue=${TASK}`,
    viewport: { width: 1440, height: 680 },
    ready: async (p) => {
      const panel = p.getByRole('dialog', { name: TASK });
      await expect(panel.getByTestId('issue-task-instructions')).toBeVisible();
      await expect(panel.getByRole('button', { name: 'Edit instructions' })).toBeVisible();
    },
    crop: (p) => p.getByRole('dialog', { name: TASK }),
    pad: 0,
  },
]);
