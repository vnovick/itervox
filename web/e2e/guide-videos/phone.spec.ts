// Video for site/src/content/docs/guides/phone.mdx: the phone web app at
// 390×844. Needs you, answer an agent's question, approve a held pipeline
// push, then the Projects and This phone views.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { QUESTION, apiState, hubMocks, shopScenario } from '../guide-shots/fixtures/hub';
import { json } from './fixtures/studio';
import { runContext } from '../guide-shots/fixtures/common';

import { makeSnapshot } from '../../src/test/fixtures/snapshots';

let replied = false;
let approved = false;

// After the reply the daemon resumes the run: the question leaves the list.
const answered = {
  ...shopScenario,
  snapshot: {
    ...shopScenario.snapshot,
    inputRequired: shopScenario.snapshot.inputRequired.map((r) => ({
      ...r,
      state: 'pending_input_resume',
    })),
  },
};

defineGuideVideo('phone', {
  slug: 'phone-tour',
  title: 'The hub on your phone',
  caption:
    'Needs you across every project, answering a question, approving a held push, then Projects and This phone.',
  targetGuide: 'site/src/content/docs/guides/phone.mdx',
  targetSection: 'Answer, approve and steer from the phone',
  readme: false,
  viewport: { width: 390, height: 844 },
  scenario: shopScenario,
  route: '/hub/m',
  mocks: (api) => {
    api.override(/\/api\/v1\/issues\/DEMO-21\/provide-input$/, async (route) => {
      replied = true;
      api.setScenario(answered);
      await route.fulfill(json({ ok: true }));
    });
    // The approval resumes acme-api's run: its push leaves the list.
    api.override(/\/hub\/p\/acme-api\/api\/v1\/issues\/DEMO-31\/provide-input$/, async (route) => {
      approved = true;
      await route.fulfill(json({ ok: true }));
    });
    const apiAfter = makeSnapshot({ projectName: 'acme-api', capabilities: ['run_context'] });
    api.override(/\/hub\/p\/acme-api\/api\/v1\/state$/, (route) =>
      route.fulfill(json(approved ? apiAfter : apiState)),
    );
    api.override(/\/api\/v1\/issues\/DEMO-21\/context$/, (route) =>
      route.fulfill(
        json(
          runContext({
            identifier: 'DEMO-21',
            run: {
              live: true,
              profile: 'coder',
              currentStep: replied
                ? 'Your answer arrived: resuming to add the expired-code error.'
                : 'Paused to ask before changing how expired codes are handled.',
              pendingInput: replied ? undefined : QUESTION,
              turnCount: 3,
            },
            changedFiles: [
              { path: 'src/checkout/discounts.ts', status: 'M', additions: 9, deletions: 2 },
            ],
          }),
        ),
      ),
    );
    hubMocks(api);
  },
  ready: (p) => expect(p.getByText(QUESTION).first()).toBeVisible(),
  play: async (v) => {
    const p = v.page;

    await v.say('Needs you', 'every project, one list');
    await v.hold(1800);

    await v.say('Answer a question', 'acme-shop · DEMO-21');
    await v.click(p.getByRole('link', { name: 'Answer DEMO-21' }), { after: 1200 });
    await expect(p.getByRole('heading', { name: 'DEMO-21' })).toBeVisible();
    const reply = p.getByPlaceholder(/Type your reply/);
    await v.type(reply, 'Show an error: "This code has expired."', { delay: 45 });
    await v.hold(700);
    await v.click(p.getByRole('button', { name: /Reply & Resume Agent/ }), { after: 1400 });

    await v.say('Back to the hub');
    await v.click(p.getByRole('link', { name: 'Back to the hub' }), {
      after: 1200,
    });

    await v.say('Approve a held push', 'acme-api · a pipeline change');
    await v.click(p.getByRole('link', { name: 'Answer DEMO-31' }), { after: 1400 });
    const approve = p.getByRole('button', { name: /^Approve/ }).first();
    await expect(approve).toBeVisible();
    await v.highlight(approve, 1400);
    v.poster();
    await v.click(approve, { after: 1400 });

    await v.click(p.getByRole('link', { name: 'Back to the hub' }), {
      after: 900,
    });
    await v.say('Projects', 'health and counts of each');
    await v.click(p.getByRole('tab', { name: 'Projects' }), { after: 2000 });

    await v.say('This phone', 'turn on notifications');
    await v.click(p.getByRole('tab', { name: 'This phone' }), { after: 2200 });
  },
});
