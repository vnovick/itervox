// itervox.dev video: the companion window from a drafted plan to the review
// of the finished change — read the flow, open a step, answer a question,
// approve, then read the change against the plan.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { draftScenario, ISSUE, liveMocks } from '../guide-shots/fixtures/plan-and-review';

defineGuideVideo({
  slug: 'plan-and-review',
  scenario: draftScenario,
  mocks: liveMocks,
  route: `/companion/${ISSUE}?mode=plan`,
  ready: (p) => expect(p.getByTestId('plan-step-s4')).toBeVisible(),
  script: async (p, d) => {
    d.poster();
    await d.pause(1400);
    await d.point(p.getByText('Find comment by key', { exact: true }));
    await d.pause(600);
    await d.click(p.getByTestId('plan-step-s3'), 1400);
    await d.click(
      p.getByTestId('plan-question-q2').getByRole('button', { name: /Every comment/ }),
      600,
    );
    await d.click(
      p.getByTestId('plan-question-q2').getByRole('button', { name: /The last 50/ }),
      900,
    );
    await d.point(p.getByText('Done means', { exact: true }));
    await d.pause(900);
    await d.click(p.getByRole('button', { name: 'Approve & dispatch' }), 1800);
    await d.click(p.getByRole('tab', { name: 'Review' }), 1600);
    await d.point(p.getByText('not planned: go.sum'));
    await d.pause(800);
    await d.click(p.getByRole('button', { name: 'flush.go', exact: true }), 2200);
    await d.scrollTo(p.getByRole('heading', { name: /Evidence/i }).first(), 2500);
  },
});
