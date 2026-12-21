// Video for site/src/content/docs/guides/memory.mdx: the Memory page. Search
// the entries a run can use, select one to see where it came from and which
// runs used it.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, fixed, studioSnapshot } from './fixtures/studio';

const PROJECT = '.itervox/memory.json';
const PRIVATE = '~/.itervox/memory.json';

function entry(over: Record<string, unknown>) {
  return {
    type: 'fact',
    scope: 'project',
    status: 'active',
    pinned: false,
    created: ago(60 * 24 * 12),
    updated: ago(60 * 24 * 3),
    useCount: 0,
    path: PROJECT,
    runs: [],
    ...over,
  };
}

const MEMORY = {
  enabled: true,
  tokenBudget: 2000,
  promptShareTokens: 8000,
  schemaUrl: 'https://itervox.dev/schema/memory.schema.json',
  files: [
    { scope: 'private', path: PRIVATE, exists: true, writable: true },
    { scope: 'project', path: PROJECT, exists: true, writable: true },
  ],
  entries: [
    entry({
      id: 'm-1',
      text: 'This repo uses pnpm; never commit a package-lock.json.',
      tags: ['tooling'],
      pinned: true,
      useCount: 31,
      lastUsed: ago(4),
    }),
    entry({
      id: 'm-2',
      type: 'decision',
      text: 'Checkout totals round once, at the end, half away from zero. Taxes are computed on the discounted subtotal.',
      tags: ['checkout', 'money'],
      useCount: 6,
      lastUsed: ago(52),
      source: { kind: 'issue', issue: 'DEMO-7', links: ['https://github.com/acme/shop/pull/41'] },
      runs: [
        { runId: 'run-demo-7-1', identifier: 'DEMO-7', status: 'succeeded', finishedAt: ago(52) },
        { runId: 'run-demo-12-1', identifier: 'DEMO-12', status: 'running', finishedAt: ago(3) },
      ],
    }),
    entry({
      id: 'm-3',
      type: 'lesson',
      text: 'The checkout tests need STRIPE_MODE=mock; without it they hang on the network.',
      tags: ['checkout', 'tests'],
      useCount: 4,
      lastUsed: ago(130),
      source: { kind: 'lesson', issue: 'DEMO-4' },
    }),
    entry({
      id: 'm-4',
      type: 'preference',
      text: 'Keep pull requests under 400 changed lines; split them otherwise.',
      tags: ['process'],
      useCount: 18,
      lastUsed: ago(20),
    }),
    entry({
      id: 'm-5',
      type: 'fact',
      text: 'Product images are served from cdn.example.com; never hotlink from the bucket.',
      tags: ['catalog'],
      useCount: 2,
      lastUsed: ago(60 * 26),
    }),
    entry({
      id: 'm-6',
      type: 'decision',
      text: 'Staging deploys are read-only on Fridays.',
      scope: 'private',
      path: PRIVATE,
      tags: ['deploy'],
      useCount: 1,
      lastUsed: ago(60 * 24 * 5),
    }),
  ],
};

const live = new Live({ snapshot: studioSnapshot(), issues: ISSUES, logs: {} });

defineGuideVideo('memory', {
  slug: 'search-memory',
  title: 'Search memory',
  caption:
    'Search the facts, decisions and lessons your agents get in their prompts, and see where one came from and which runs used it.',
  targetGuide: 'site/src/content/docs/guides/memory.mdx',
  targetSection: 'Find and edit an entry',
  scenario: live.scenario,
  route: '/memory',
  mocks: (api) => {
    live.install(api);
    fixed(api, /\/api\/v1\/memory$/, MEMORY);
  },
  ready: (p) => expect(p.getByText('This repo uses pnpm', { exact: false })).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say(
      'Memory: what your agents should know',
      'Facts, decisions and lessons, added to each run’s prompt',
      {
        numbered: false,
        hold: 2600,
      },
    );
    await v.say('Search it', 'By text, id, tag or issue');
    await v.type(p.getByPlaceholder('Text, id, tag or issue'), 'checkout', {
      delay: 90,
      after: 1600,
    });

    await v.say(
      'Select an entry to see where it came from',
      'The issue, the PR, and the runs that used it',
    );
    await v.click(p.getByText('Checkout totals round once', { exact: false }).first(), {
      after: 900,
    });
    const detail = p.getByRole('complementary', { name: 'Memory entry' });
    await expect(detail.getByRole('region', { name: 'Runs that used it' })).toBeVisible();
    await v.zoom(detail, { max: 1.5 });
    v.poster();
    await v.hold(3800);
    await v.unzoom();
    await v.say('Edit, pin, archive or share it with the project', 'Edits apply to the next run', {
      numbered: false,
    });
    await v.hold(4200);
  },
});
