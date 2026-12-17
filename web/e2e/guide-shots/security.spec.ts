// Shots for site/src/content/docs/guides/security.mdx (and remote-access.mdx):
// Settings → Access with the stored tokens, a new token's form, the secret
// shown once (an obviously fake, partly masked value), a revoke confirm, and
// the sign-in screen a browser without a token gets.

import { expect, type Page, type Route } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { installTourData } from '../fixtures/tourData';
import type { MockApiHandle } from '../fixtures/mockApi';
import { settingsMatrixScenario } from '../fixtures/scenarios';
import { json } from './fixtures/common';

const ago = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
const ahead = (days: number) => new Date(Date.now() + days * 86_400_000).toISOString();

const TOKENS = [
  { id: 'tok_demo0a1b2c', name: 'teammate laptop', scope: 'viewer', created: ago(20), lastUsed: ago(1), expires: ahead(70) },
  { id: 'tok_demo3d4e5f', name: 'ci', scope: 'operator', created: ago(45), lastUsed: ago(0) },
  { id: 'tok_demo6a7b8c', name: 'mcp', scope: 'viewer', created: ago(9), lastUsed: ago(0) },
];
// Not a real secret: an example value, masked in the middle.
const SECRET = 'itx_EXAMPLE••••••••••••••••not-a-real-token';

function mocks(api: MockApiHandle): void {
  api.override(/\/api\/v1\/tokens$/, (route: Route) =>
    route.request().method() === 'GET'
      ? route.fulfill(json({ tokens: TOKENS }))
      : route.fulfill(
          json({
            token: { id: 'tok_demo9d0e1f', name: 'phone', scope: 'operator', created: new Date().toISOString(), expires: ahead(30) },
            secret: SECRET,
          }),
        ),
  );
  installTourData(api);
}

const access = (p: Page) => p.locator('section[aria-labelledby="section-access"]');
const common = {
  scenario: settingsMatrixScenario,
  mocks,
  route: '/settings',
  viewport: { width: 1280, height: 900 },
};

async function fillForm(p: Page) {
  const card = access(p);
  await card.scrollIntoViewIfNeeded();
  await card.getByLabel('Name').fill('phone');
  await card.getByLabel('Scope').selectOption('operator');
  await card.getByLabel('Expires').fill('30d');
}

defineGuideShots('security', [
  {
    ...common,
    slug: '01-access-tokens',
    ready: (p) => expect(access(p).getByTestId('access-token-row').first()).toBeVisible(),
    crop: access,
  },
  {
    ...common,
    slug: '02-new-token-shown-once',
    ready: async (p) => {
      await expect(access(p).getByTestId('access-token-row').first()).toBeVisible();
      await fillForm(p);
      await access(p).getByRole('button', { name: 'Create token' }).click();
      await expect(access(p).getByTestId('access-new-secret')).toBeVisible();
    },
    crop: (p) => access(p).getByTestId('access-new-secret'),
    pad: 4,
  },
  {
    ...common,
    slug: '03-revoke',
    ready: async (p) => {
      await access(p).getByRole('button', { name: 'Revoke teammate laptop' }).click();
      await expect(access(p).getByRole('button', { name: /Yes, revoke/ })).toBeVisible();
    },
    crop: (p) => access(p).getByRole('list', { name: 'API tokens' }),
    pad: 16,
  },
  {
    // A browser without a token (no ?token=, nothing stored) is asked for one.
    scenario: settingsMatrixScenario,
    slug: '04-sign-in',
    viewport: { width: 1280, height: 800 },
    mocks: async (api) => {
      api.override(/\/api\/v1\/state$/, (route) =>
        route.fulfill({ status: 401, contentType: 'application/json', body: '{}' }),
      );
    },
    ready: async (p) => {
      // shoot.ts boots with a token in the URL; reload without it.
      await p.evaluate(() => {
        sessionStorage.clear();
        localStorage.removeItem('itervox.token');
      });
      await p.goto('/');
      await expect(p.getByText(/Sign in to Itervox/)).toBeVisible();
      await p.addStyleTag({ content: '.tsqd-parent-container{display:none!important}' });
    },
    crop: (p) => p.getByRole('heading', { name: /Sign in to Itervox/ }).locator('xpath=ancestor::form[1] | ancestor::div[contains(@class,"glass")][1]').first(),
    pad: 24,
  },
]);

