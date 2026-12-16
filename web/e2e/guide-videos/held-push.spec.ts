// itervox.dev video: an agent asked to fix a red build tries to push a
// change to the CI workflow; the push is held as a Pipeline change, and the
// operator sends it back with a reason instead of approving it.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { heldMocks, heldScenario, ISSUE } from '../guide-shots/fixtures/lanes';

defineGuideVideo({
  slug: 'held-push',
  scenario: heldScenario,
  mocks: heldMocks,
  ready: (p) =>
    expect(
      p.getByTestId('attention-inbox').getByText(/Pipeline change: the agent wants/),
    ).toBeVisible(),
  script: async (p, d) => {
    const inbox = p.getByTestId('attention-inbox');
    await d.pause(1200);
    await d.point(inbox.getByText(/Pipeline change: the agent wants/));
    await d.pause(1400);
    await d.click(p.getByRole('button', { name: `Reply to ${ISSUE}` }), 1400);
    d.poster();
    await d.point(inbox.getByTestId('pipeline-change-notice'));
    await d.pause(1600);
    await d.type(
      p.getByRole('textbox', { name: `Reply to the agent on ${ISSUE}` }),
      'Rejected: fix the code, not the pipeline. The CI config stays as it is.',
      900,
    );
    await d.click(p.getByRole('button', { name: `Send reply to ${ISSUE}` }), 2600);
  },
});
