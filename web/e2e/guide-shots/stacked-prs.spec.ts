// Shots for site/src/content/docs/guides/stacked-prs.mdx: Settings → All
// settings, the dependencies section's Stacked PRs switch (Dependency
// gating). The stack itself has no dashboard view: a stacked run shows as
// the dependent's branch and pull request.

import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, type Page } from '@playwright/test';
import type { MockApiHandle } from '../fixtures/mockApi';
import { defineGuideShots } from './shoot';
import { depsMocks, depsScenario } from './fixtures/deps';
import { fixed } from './fixtures/common';

const SCHEMA: unknown = JSON.parse(
  readFileSync(
    resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../../site/public/schema/settings.schema.json',
    ),
    'utf8',
  ),
);

function layer(name: string, path: string, values: Record<string, unknown>) {
  return {
    name,
    path,
    writable: true,
    exists: true,
    raw: '{}',
    version: 'v1',
    values,
    unknown: [],
  };
}

function mocks(api: MockApiHandle): void {
  depsMocks(api);
  fixed(api, /\/api\/v1\/settings\/schema$/, SCHEMA);
  fixed(api, /\/api\/v1\/settings\/layers$/, {
    schemaUrl: 'https://itervox.dev/schema/settings.schema.json',
    layers: [
      layer('user', '~/.itervox/settings.jsonc', {}),
      layer('project', '.itervox/settings.jsonc', { 'dependencies.stacked_prs': true }),
      layer('local', '.itervox/settings.local.jsonc', {}),
    ],
    effective: [{ key: 'dependencies.stacked_prs', value: true, layer: 'project' }],
  });
}

const all = (p: Page) => p.locator('section[aria-labelledby="section-all-settings"]');

defineGuideShots('stacked-prs', [
  {
    slug: '01-stacked-prs-setting',
    scenario: depsScenario(),
    mocks,
    route: '/settings',
    viewport: { width: 1200, height: 1400 },
    ready: async (p) => {
      await p.addStyleTag({ content: '.sticky{position:static!important}' });
      await all(p)
        .getByRole('searchbox', { name: 'Filter settings' })
        .or(all(p).getByLabel('Filter settings'))
        .first()
        .fill('stacked');
      await expect(all(p).getByText('Stacked PRs').first()).toBeVisible();
    },
    crop: all,
  },
]);
