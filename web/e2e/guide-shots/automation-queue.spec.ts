// Shots for site/src/content/docs/guides/automation-queue.mdx: the
// dashboard's Automation Queue panel, one entry's details, and the queue-full
// alert while new automation triggers are paused.

import { expect, type Page } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { agentsMocks } from './fixtures/agents';
import { ago, runningRows, studioSnapshot } from '../guide-videos/fixtures/studio';
import {
  DEPENDENCY_AUDIT,
  QUEUE_AUTOMATIONS,
  QUEUE_ISSUES,
  queueRows,
} from '../guide-videos/fixtures/queue';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';

const running = [
  ...runningRows(),
  makeRunningRow({
    identifier: 'DEMO-7',
    state: 'In Review',
    backend: 'codex',
    kind: 'reviewer',
    sessionId: 'sess-demo-7',
    lastEvent: 'tool_use:Read',
    lastEventAt: ago(0.3),
    startedAt: ago(3),
  }),
];

function scenario(saturated = false) {
  const rows = queueRows();
  return {
    snapshot: studioSnapshot({
      running,
      automations: QUEUE_AUTOMATIONS,
      automationQueue: rows,
      dependencyAudit: DEPENDENCY_AUDIT,
      automationQueueBackpressure: saturated
        ? {
            length: 100,
            maxLength: 100,
            saturated: true,
            pausedProducers: true,
            rejectedSinceBoot: 4,
            lastRejectedAt: ago(1),
            lastRejectedReason: 'queue full',
          }
        : {
            length: rows.length,
            maxLength: 100,
            saturated: false,
            pausedProducers: false,
            rejectedSinceBoot: 0,
          },
    }),
    issues: QUEUE_ISSUES,
    logs: {},
  };
}

const panel = (p: Page) => p.locator('section[aria-labelledby="automation-queue-heading"]');

defineGuideShots('automation-queue', [
  {
    slug: '01-queue',
    scenario: scenario(),
    mocks: agentsMocks,
    route: '/',
    ready: (p) => expect(panel(p).getByTestId('automation-queue-card-DEMO-38')).toBeVisible(),
    crop: panel,
    viewport: { width: 1280, height: 1100 },
  },
  {
    slug: '02-entry-details',
    scenario: scenario(),
    mocks: agentsMocks,
    route: '/',
    ready: async (p) => {
      await p.getByRole('button', { name: 'Open DEMO-38 details' }).click();
      await expect(p.getByTestId('automation-queue-detail-body')).toBeVisible();
    },
    crop: (p) => p.getByRole('dialog'),
    viewport: { width: 1280, height: 1100 },
  },
  {
    slug: '03-queue-full',
    scenario: scenario(true),
    mocks: agentsMocks,
    route: '/',
    ready: (p) => expect(p.getByRole('status', { name: 'Automation queue full' })).toBeVisible(),
    crop: (p) => p.getByTestId('live-ops-strip'),
    viewport: { width: 1280, height: 900 },
  },
]);
