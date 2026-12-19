// Shots for site/src/content/docs/guides/backend-health.mdx: the live
// status strip's backend chips while Claude is limited and Codex probes, and
// Settings → Rate limits & failover with the same breakers.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { agentsMocks, agentsSnapshot } from './fixtures/agents';
import { ISSUES } from '../guide-videos/fixtures/studio';
import { installTourData } from '../fixtures/tourData';
import type { MockApiHandle as Api } from '../fixtures/mockApi';

// A reset later today, so the chip reads "limited until HH:MM".
const reset = new Date();
reset.setHours(Math.min(reset.getHours() + 2, 23), 30, 0, 0);

const scenario = {
  snapshot: agentsSnapshot({
    backendHealth: [
      {
        backend: 'claude',
        status: 'limited',
        kind: 'quota',
        limitType: 'five_hour',
        limitedUntil: reset.toISOString(),
        heldIssues: 1,
        reroutedIssues: 2,
      },
      { backend: 'codex', host: 'build-1', status: 'probing', probeIssue: 'DEMO-15' },
    ],
    autoSwitches: [
      {
        identifier: 'DEMO-12',
        source: 'backend_fallback',
        fromBackend: 'claude',
        fromProfile: 'coder',
        toBackend: 'codex',
        toProfile: 'coder-codex',
        reason: 'claude limited',
      },
      {
        identifier: 'DEMO-17',
        source: 'backend_fallback',
        fromBackend: 'claude',
        fromProfile: 'coder',
        toBackend: 'codex',
        toProfile: 'coder-codex',
        reason: 'claude limited',
      },
    ],
  }),
  issues: ISSUES,
  logs: {},
};

function settingsMocks(api: Api) {
  agentsMocks(api);
  installTourData(api);
}

defineGuideShots('backend-health', [
  {
    slug: '01-status-strip',
    scenario,
    mocks: agentsMocks,
    route: '/',
    ready: (p) => expect(p.getByText(/Claude limited until/)).toBeVisible(),
    crop: (p) => p.getByTestId('live-ops-strip'),
    viewport: { width: 1280, height: 900 },
  },
  {
    slug: '02-settings-rate-limits',
    scenario,
    mocks: settingsMocks,
    route: '/settings',
    ready: (p) =>
      expect(
        p.getByRole('list', { name: 'Agent backends' }).getByText(/Claude limited until/),
      ).toBeVisible(),
    crop: (p) => p.locator('section[aria-labelledby="section-rate-limits"]'),
  },
]);
