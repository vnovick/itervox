// itervox.dev video: the live dashboard — what needs you, the fleet and the
// board — then a running issue's Now panel, and a message to its agent.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { dashboardMocks, dashboardScenario, RUNNING, RUNNING_TITLE } from './fixtures/dashboard';

defineGuideVideo({
  slug: 'dashboard',
  scenario: dashboardScenario,
  mocks: dashboardMocks,
  ready: (p) => expect(p.getByRole('region', { name: 'Issues' })).toBeVisible(),
  script: async (p, d) => {
    d.poster();
    await d.pause(1600);
    await d.scrollTo(p.getByRole('region', { name: 'Issues' }), 1400);
    await d.point(p.getByText('Needs an approved plan').first());
    await d.pause(700);
    await d.click(p.getByRole('button', { name: RUNNING_TITLE }).first(), 1800);
    const dialog = p.getByRole('dialog', { name: RUNNING });
    await expect(dialog).toBeVisible();
    await d.pause(1200);
    await d.type(
      dialog.getByRole('textbox', { name: `Message to the agent on ${RUNNING}` }),
      'Keep the old greeting as a fallback for one release.',
    );
    await d.click(dialog.getByRole('button', { name: 'Send', exact: true }), 1800);
    await d.click(dialog.getByRole('tab', { name: 'Changes' }), 1400);
    await d.click(
      dialog
        .getByRole('list', { name: 'Changed files' })
        .getByRole('button', { name: /internal\/greeting\/greeting\.go \+/ }),
      2600,
    );
  },
});
