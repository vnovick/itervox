// Crew mode's animations: what happened, read from the event feed
// (GET /api/v1/feed) and played on the Floor — the question at the help
// desk, the baton from a worker to its reviewer, sparks for a failed run,
// fireworks for a merged PR, a stamp for a review, a barrier for a guardrail
// block, a bulb for a lesson — and what the snapshot puts on the floor (a
// steering message on a desk, the striped page of a run that failed, an
// approval ticket). Each shot appends events and moves the snapshot, then
// captures the floor mid-animation. Generic sample data.

import { expect, type Page } from '@playwright/test';
import { defineGuideShotsCrewOff } from './shoot';
import { dashboardMocks, dashboardScenario, RUNNING } from '../guide-videos/fixtures/dashboard';
import { feedRead, mockFeed, type FeedMock, type Happening } from '../guide-videos/fixtures/feed';
import type { MockApiHandle } from '../fixtures/mockApi';
import {
  makeInputRequiredRow,
  makeRetryRow,
  makeRunningRow,
} from '../../src/test/fixtures/snapshots';
import type { StateSnapshot } from '../../src/types/schemas';

const HEAD = 100;
const REMOTE = 'DEMO-RUN-2';
const base: StateSnapshot = {
  ...dashboardScenario.snapshot,
  feedSeq: HEAD,
  maxConcurrentAgents: 4,
  running: [
    ...dashboardScenario.snapshot.running,
    makeRunningRow({ identifier: 'DEMO-RUN-3', backend: 'codex', sessionId: 'sess-run-3' }),
  ],
  inputRequired: [makeInputRequiredRow({ context: 'Run the migration on staging first?' })],
};
const scenario = { ...dashboardScenario, snapshot: base };

// Per test (each runs in its own page; a worker runs one test at a time).
let api: MockApiHandle | null = null;
let feed: FeedMock | null = null;
let mail: 'queued' | 'delivered' = 'queued';

const mocks = (a: MockApiHandle) => {
  api = a;
  mail = 'queued';
  // Registered before the dashboard's mocks: the first override wins.
  feed = mockFeed(a, HEAD);
  a.override(/\/api\/v1\/sessions$/, (route) =>
    route.fulfill({
      json: {
        generatedAt: new Date().toISOString(),
        sessions: [
          {
            id: 'sess-run-3',
            owner: 'itervox',
            identifier: 'DEMO-RUN-3',
            status: 'running',
            messages: [
              {
                id: 'm1',
                text: 'Keep the old retry count.',
                status: mail,
                queuedAt: '2026-12-17T10:00:00Z',
              },
            ],
          },
        ],
      },
    }),
  );
  dashboardMocks(a);
};

/**
 * Events that just happened, and the snapshot they leave behind; returns
 * once the floor has read them (its cues start then).
 */
async function happen(page: Page, list: Happening[], snap: Partial<StateSnapshot> = {}) {
  if (!api || !feed) throw new Error('mocks not installed');
  const feedSeq = await feed.push(page, list);
  // The live stream re-reads the state every 700 ms; the reader then pulls the feed.
  const read = feedRead(page);
  api.setScenario({ ...scenario, snapshot: { ...base, ...snap, feedSeq } });
  await read;
}

async function openFloor(page: Page) {
  await expect(page.getByRole('region', { name: 'Issues' })).toBeVisible();
  await page.getByRole('button', { name: 'Crew' }).click();
  await page
    .getByRole('group', { name: 'Show running sessions as' })
    .getByRole('button', { name: 'Floor', exact: true })
    .click();
  await expect(page.getByTestId('floor-view')).toBeVisible();
  // On screen: a floor out of view skips its animations.
  await page.getByTestId('floor-view').evaluate((el) => {
    el.scrollIntoView({ block: 'center' });
  });
  await page.waitForTimeout(1200);
}

const floor = (p: Page) => p.getByTestId('floor-view');
const shot = (slug: string, act: (p: Page) => Promise<void>) => ({
  slug,
  scenario,
  mocks,
  live: true,
  motion: true,
  ready: async (p: Page) => {
    await openFloor(p);
    await act(p);
  },
  crop: floor,
});

defineGuideShotsCrewOff('crew-cues', [
  shot('c01-question', async (p) => {
    await happen(p, [
      { kind: 'input_required', identifier: 'DEMO-INPUT-1', payload: { runKind: 'worker' } },
    ]);
    await p.waitForTimeout(600);
  }),
  shot('c02-baton', async (p) => {
    await happen(
      p,
      [
        {
          kind: 'run_finished',
          identifier: RUNNING,
          payload: { runKind: 'worker', outcome: 'succeeded' },
        },
        { kind: 'run_started', identifier: RUNNING, payload: { runKind: 'reviewer' } },
      ],
      {
        running: base.running.map((r) =>
          r.identifier === RUNNING ? { ...r, kind: 'reviewer', profile: 'reviewer' } : r,
        ),
      },
    );
    await p.waitForTimeout(1300);
  }),
  shot('c03-failed', async (p) => {
    await happen(
      p,
      [
        {
          kind: 'run_failed',
          identifier: RUNNING,
          payload: { runKind: 'worker', outcome: 'failed' },
        },
      ],
      {
        running: base.running.filter((r) => r.identifier !== RUNNING),
        retrying: [makeRetryRow({ identifier: RUNNING, error: 'agent exited 1' })],
      },
    );
    await p.waitForTimeout(350);
  }),
  shot('c04-merged', async (p) => {
    await happen(p, [
      { kind: 'pr_merged', identifier: RUNNING, payload: { prUrl: 'https://example.com/pull/1' } },
    ]);
    await p.waitForTimeout(1000);
  }),
  shot('c05-review', async (p) => {
    await happen(p, [
      {
        kind: 'review_verdict',
        identifier: REMOTE,
        payload: { verdict: 'approve', outcome: 'passed' },
      },
    ]);
    await p.waitForTimeout(350);
  }),
  shot('c06-blocked', async (p) => {
    await happen(p, [
      { kind: 'guardrail_blocked', identifier: RUNNING, payload: { kind: 'push' } },
    ]);
    await p.waitForTimeout(300);
  }),
  shot('c07-lesson', async (p) => {
    await happen(p, [
      { kind: 'lesson_proposed', identifier: 'DEMO-RUN-3', payload: { outcome: 'proposed' } },
    ]);
    await p.waitForTimeout(500);
  }),
  shot('c08-props', async (p) => {
    // A steering message waits on DEMO-RUN-3's desk; a run that failed
    // holds its striped page in the lobby; an approval holds its ticket.
    api?.setScenario({
      ...scenario,
      snapshot: {
        ...base,
        retrying: [makeRetryRow({ identifier: 'DEMO-RETRY-1', error: 'agent exited 1' })],
        inputRequired: [
          ...(base.inputRequired ?? []),
          makeInputRequiredRow({
            identifier: 'DEMO-APPROVE-1',
            guardrailApproval: true,
            context: 'git push --force',
          }),
        ],
      },
    });
    await p.waitForTimeout(3500);
  }),
]);
