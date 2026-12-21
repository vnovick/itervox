// Shots for site/src/content/docs/getting-started.mdx: the dashboard that
// `itervox demo` opens (Demo mode badge, scripted agents running, one
// waiting for an answer).

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { demoScenario } from './fixtures/getting-started';

defineGuideShots('getting-started', [
  {
    slug: '01-demo-dashboard',
    scenario: demoScenario,
    route: '/',
    viewport: { width: 1440, height: 900 },
    live: true,
    ready: async (p) => {
      await expect(p.getByTestId('header-demo-mode')).toBeVisible();
      await expect(p.getByText(/round per line or once at the end/).first()).toBeVisible();
    },
  },
]);
