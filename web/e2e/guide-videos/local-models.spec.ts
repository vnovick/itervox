// Video for site/src/content/docs/guides/local-models.mdx (and backends.mdx):
// create a Codex profile on the Agents page, choose a model the local server
// serves, point the profile at the model server, and save it.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, PROFILES, json, studioSnapshot } from './fixtures/studio';
import { makeProfileDef } from '../../src/test/fixtures/snapshots';
import type { ProfileDef } from '../../src/types/schemas';

const MODELS = {
  claude: [
    { id: 'claude-opus-4-6', label: 'Opus 4.6 - Most capable' },
    { id: 'claude-sonnet-4-6', label: 'Sonnet 4.6 - Balanced' },
  ],
  codex: [
    { id: 'gpt-5.3-codex', label: 'GPT-5.3 Codex' },
    { id: 'gpt-5.4', label: 'GPT-5.4' },
  ],
};

const live = new Live({
  snapshot: studioSnapshot({ availableModels: MODELS }),
  issues: ISSUES,
  logs: {},
});

defineGuideVideo('local-models', {
  slug: 'profile-on-a-local-model-server',
  title: 'A profile on a local model server',
  caption:
    'Create a Codex profile on the Agents page, give it a model your server serves, and point it at the model server on this machine.',
  targetGuide: 'site/src/content/docs/guides/local-models.mdx',
  targetSection: '2. Point a profile at it',
  readme: false,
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
            command: String(body.command ?? 'codex'),
            backend: String(body.backend ?? 'codex'),
            prompt: String(body.instructions ?? ''),
            instructions: String(body.instructions ?? ''),
            soulFile: `.itervox/agents/${name}/SOUL.md`,
            instructionsFile: `.itervox/agents/${name}/INSTRUCTIONS.md`,
            allowedActions: (body.allowedActions as ProfileDef['allowedActions']) ?? [],
            modelServer: String(body.modelServer ?? ''),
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
      'Run a profile on a model on your own machine',
      'No per-token cost; prompts and code stay local',
      { numbered: false, hold: 1000 },
    );

    await v.say('Add a profile');
    await v.click(p.getByRole('button', { name: 'Add Agent Profile' }).first(), { after: 800 });
    const dialog = p.getByRole('dialog');
    await v.type(dialog.locator('#profile-name-input'), 'deps-local', { click: false });

    await v.say('Pick the backend', 'Claude and Codex profiles can use a model server');
    await v.select(dialog.locator('#profile-backend-select'), 'Codex');

    await v.say('Give it a small job', 'Local models are slow: triage, dependency maps, summaries');
    const editors = dialog.locator('.cm-content');
    await v.reveal(editors.nth(1));
    await v.type(editors.nth(1), '- Comment the order to work in.', {
      delay: 30,
      after: 700,
    });

    await v.say('Name a model the server serves', 'In the runner command: --model');
    await v.click(dialog.getByText('Advanced runner command'), { after: 600 });
    const command = dialog.locator('details input');
    await v.click(command, { after: 200 });
    await command.press('End');
    await v.type(command, ' --model qwen3-coder-30b', { click: false, after: 800 });

    await v.say('Point it at the model server', 'An http:// URL with its port; Codex wants /v1');
    const server = dialog.locator('#profile-model-server-input');
    await v.reveal(server);
    await v.type(server, 'http://127.0.0.1', { after: 600 });
    await v.highlight(dialog.getByRole('alert').first(), 1400);
    await v.type(server, ':8080/v1', { click: false, after: 600 });
    await v.zoom(server.locator('..'), { max: 1.6 });
    v.poster();
    await v.hold(1800);
    await v.unzoom();

    await v.say('Save it', 'Its runs get their own quota pool and longer timeouts', { top: true });
    await v.click(dialog.getByRole('button', { name: 'Create Profile' }), { after: 500 });
    await expect(dialog).toBeHidden();
    const row = p.locator('#profile-deps-local');
    await v.reveal(row);
    await v.say('Check it answers with itervox doctor', 'Or let the desktop app watch it', {
      numbered: false,
      top: true,
    });
    await v.zoom(row, { max: 1.7 });
    await v.hold(1800);
    await v.unzoom();
  },
});
