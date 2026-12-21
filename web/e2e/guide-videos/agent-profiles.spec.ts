// Video for site/src/content/docs/guides/agent-profiles.mdx: create an agent
// profile on the Agents page (name, backend, model, daemon actions, the
// SOUL.md and INSTRUCTIONS.md text) and save it.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, PROFILES, json, studioSnapshot } from './fixtures/studio';
import { makeProfileDef } from '../../src/test/fixtures/snapshots';
import type { ProfileDef } from '../../src/types/schemas';

const live = new Live({ snapshot: studioSnapshot(), issues: ISSUES, logs: {} });

defineGuideVideo('agent-profiles', {
  slug: 'create-an-agent-profile',
  title: 'Create an agent profile',
  caption:
    'Add a profile on the Agents page: backend, model, the daemon actions it may use, and its SOUL.md and INSTRUCTIONS.md.',
  targetGuide: 'site/src/content/docs/guides/agent-profiles.mdx',
  targetSection: 'Create a profile',
  scenario: live.scenario,
  route: '/agents',
  mocks: (api) => {
    live.install(api);
    api.override(/\/api\/v1\/settings\/profiles\/[^/]+$/, async (route: Route) => {
      const name = decodeURIComponent(
        new URL(route.request().url()).pathname.split('/').pop() ?? '',
      );
      const body = route.request().postDataJSON() as Record<string, unknown>;
      live.snapshot({
        availableProfiles: [...PROFILES.availableProfiles, name].sort(),
        profileDefs: {
          ...PROFILES.profileDefs,
          [name]: makeProfileDef({
            command: String(body.command ?? 'claude'),
            backend: String(body.backend ?? 'claude'),
            prompt: String(body.instructions ?? ''),
            instructions: String(body.instructions ?? ''),
            soul: String(body.soul ?? ''),
            soulFile: `.itervox/agents/${name}/SOUL.md`,
            instructionsFile: `.itervox/agents/${name}/INSTRUCTIONS.md`,
            allowedActions: (body.allowedActions as ProfileDef['allowedActions']) ?? [],
          }),
        },
      });
      await route.fulfill(json({ ok: true }));
    });
  },
  ready: (p) => expect(p.getByRole('heading', { name: 'Agents', level: 1 })).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say(
      'A profile is a reusable agent',
      'Backend, model, prompt and what it may ask the daemon to do',
      {
        numbered: false,
        hold: 1800,
      },
    );

    await v.say('Add a profile');
    await v.click(p.getByRole('button', { name: 'Add Agent Profile' }).first(), { after: 900 });
    const dialog = p.getByRole('dialog');
    await v.type(dialog.locator('#profile-name-input'), 'docs-writer', { click: false });

    await v.say('Choose the backend and the model');
    await v.select(dialog.locator('#profile-backend-select'), 'Claude');
    await v.select(
      dialog.locator('#profile-model-input'),
      'claude-sonnet-4-6 — Sonnet 4.6 - Balanced',
    );

    await v.say(
      'Allow only the daemon actions it needs',
      'Here: comment on the issue and move its state',
    );
    const actions = dialog.getByRole('group', { name: 'Daemon Actions' });
    await v.reveal(actions);
    for (const label of [
      'Comment on current issue',
      'Move current issue state',
      'Provide input to blocked run',
    ]) {
      const box = actions.getByRole('checkbox', { name: new RegExp(label) });
      const want = label !== 'Provide input to blocked run';
      if ((await box.isChecked()) !== want) await v.click(box, { after: 450 });
    }
    await v.hold(600);

    await v.say(
      'Give it a role and its rules',
      'SOUL.md is who it is; INSTRUCTIONS.md is how it works',
    );
    const editors = dialog.locator('.cm-content');
    await v.type(editors.nth(0), 'You keep the docs of acme/shop accurate and short.', {
      delay: 32,
    });
    await v.type(
      editors.nth(1),
      '- Update the docs page the issue names.\n- Run the docs build before you finish.',
      { delay: 32, after: 900 },
    );

    await v.say('Save it', 'Written to WORKFLOW.md and .itervox/agents/docs-writer/', {
      top: true,
    });
    await v.click(dialog.getByRole('button', { name: 'Create Profile' }), { after: 500 });
    await expect(dialog).toBeHidden();
    const row = p.locator('#profile-docs-writer');
    await v.reveal(row);
    await v.say('Ready for tasks and automations', 'Pick it in New task or an automation', {
      numbered: false,
      top: true,
    });
    v.poster();
    await v.zoom(row, { max: 1.7 });
    await v.hold(2800);
    await v.unzoom();
  },
});
