// Crew mode's Floor: the fleet as a night-shift office. Each step says what
// just happened in the event feed and moves the snapshot (the live event
// stream sends it), so people walk and the Floor plays the moment: a reply
// slides across the help desk, a run asks a question, a worker hands its
// page to the reviewer coming in, the review is stamped and the PR merges
// (fireworks), a remote run fails (sparks) and waits in the lobby, and a new
// run arrives by the elevator. Generic data only.

import { expect, type Page } from '@playwright/test';
import { defineGuideVideo, type Director } from './record';
import { dashboardMocks, dashboardScenario, RUNNING } from './fixtures/dashboard';
import { feedRead, mockFeed, type FeedMock, type Happening } from './fixtures/feed';
import {
  makeInputRequiredRow,
  makeRetryRow,
  makeRunningRow,
} from '../../src/test/fixtures/snapshots';
import type { StateSnapshot } from '../../src/types/schemas';

const HEAD = 200;
const base: StateSnapshot = { ...dashboardScenario.snapshot, feedSeq: HEAD };
const remote = base.running.find((r) => r.workerHost);
const ANSWERED = 'DEMO-INPUT-1';

const answered = makeRunningRow({
  identifier: ANSWERED,
  backend: 'claude',
  lastEvent: 'tool_use:Edit',
  sessionId: 'sess-input-1',
});
const reviewing = makeRunningRow({
  identifier: ANSWERED,
  backend: 'codex',
  kind: 'reviewer',
  profile: 'reviewer',
  lastEvent: 'tool_use:Read',
});
const arrived = makeRunningRow({ identifier: 'DEMO-12', backend: 'claude', lastEvent: 'thinking' });

// 1. The question at the help desk is answered: back to a desk.
const answer: StateSnapshot = { ...base, inputRequired: [], running: [...base.running, answered] };
// 2. DEMO-RUN-1 asks something: off to the help desk.
const ask: StateSnapshot = {
  ...answer,
  running: answer.running.filter((r) => r.identifier !== RUNNING),
  inputRequired: [
    makeInputRequiredRow({ identifier: RUNNING, context: 'Keep the v1 export format as well?' }),
  ],
};
// 3. DEMO-INPUT-1's worker is done; its reviewer starts.
const baton: StateSnapshot = {
  ...ask,
  running: [...ask.running.filter((r) => r.identifier !== ANSWERED), reviewing],
};
// 4. The review passes and the PR merges: the reviewer is done.
const merged: StateSnapshot = {
  ...baton,
  running: baton.running.filter((r) => r.identifier !== ANSWERED),
};
// 5. The remote run fails: into the lobby to retry.
const failed: StateSnapshot = {
  ...merged,
  running: merged.running.filter((r) => r !== remote),
  retrying: [
    makeRetryRow({ identifier: remote?.identifier ?? 'DEMO-RUN-2', error: 'agent exited 1' }),
  ],
};
// 6. A new run arrives by the elevator.
const fresh: StateSnapshot = { ...failed, running: [...failed.running, arrived] };

let feed: FeedMock | null = null;

/** Says what just happened and shows the snapshot it leaves; returns once the floor read it. */
async function happen(v: Director, list: Happening[], snap: StateSnapshot) {
  if (!feed) throw new Error('feed not mocked');
  const p: Page = v.page;
  const feedSeq = await feed.push(p, list);
  const read = feedRead(p);
  v.api.setScenario({ ...dashboardScenario, snapshot: { ...snap, feedSeq } });
  await read;
}

/**
 * The panels above the floor grow and shrink with the state: keep the
 * floor's bottom edge at the bottom of the window, scrolled in the same
 * frame as the change (a resize observer runs before the paint), so the
 * floor never jumps.
 */
async function pinFloor(p: Page) {
  await p.getByTestId('floor-view').evaluate((el) => {
    const pin = () => {
      el.scrollIntoView({ block: 'end' });
    };
    pin();
    new ResizeObserver(pin).observe(document.body);
  });
}

defineGuideVideo('crew-mode', {
  slug: 'crew-floor',
  title: 'The crew Floor',
  caption:
    'Each animation on the Floor is something that happened: a reply, a question, a handoff to the reviewer, a merge, a failed run.',
  targetGuide: 'site/src/content/docs/guides/crew-mode.mdx',
  targetSection: 'Read the Floor',
  readme: false,
  scenario: { ...dashboardScenario, snapshot: base },
  mocks: (api) => {
    feed = mockFeed(api, HEAD);
    // No steering messages: the Floor polls the sessions for them.
    api.override(/\/api\/v1\/sessions$/, (route) =>
      route.fulfill({ json: { generatedAt: new Date().toISOString(), sessions: [] } }),
    );
    dashboardMocks(api);
  },
  ready: async (p) => {
    await expect(p.getByRole('region', { name: 'Issues' })).toBeVisible();
    await p.getByRole('button', { name: 'Crew' }).click();
    await p
      .getByRole('group', { name: 'Show running sessions as' })
      .getByRole('button', { name: 'Floor', exact: true })
      .click();
    await expect(p.getByTestId('floor-view')).toBeVisible();
    await pinFloor(p);
  },
  play: async (v) => {
    expect(remote).toBeDefined();
    await v.hold(2500);
    await v.say('A question answered', 'the reply slides across the help desk', { top: true });
    await happen(v, [{ kind: 'input_answered', identifier: ANSWERED, payload: {} }], answer);
    await v.hold(4000);
    await v.say('A run asks a question', 'its bubble shows the first words', { top: true });
    await happen(
      v,
      [{ kind: 'input_required', identifier: RUNNING, payload: { runKind: 'worker' } }],
      ask,
    );
    await v.hold(4500);
    await v.say('The baton', 'the worker hands its page to the reviewer coming in', {
      top: true,
    });
    await happen(
      v,
      [
        {
          kind: 'run_finished',
          identifier: ANSWERED,
          payload: { runKind: 'worker', outcome: 'succeeded' },
        },
        { kind: 'run_started', identifier: ANSWERED, payload: { runKind: 'reviewer' } },
      ],
      baton,
    );
    await v.hold(6500);
    await v.say('Review passed, PR merged', 'a stamp on the page, fireworks over the city', {
      top: true,
    });
    await happen(
      v,
      [
        {
          kind: 'review_verdict',
          identifier: ANSWERED,
          payload: { verdict: 'approve', outcome: 'passed', runKind: 'reviewer' },
        },
      ],
      baton,
    );
    await v.hold(1200);
    await happen(
      v,
      [
        {
          kind: 'pr_merged',
          identifier: ANSWERED,
          payload: { prUrl: 'https://example.com/pull/7' },
        },
      ],
      merged,
    );
    await v.hold(900);
    v.poster();
    await v.hold(3500);
    await v.say('A run fails', 'sparks, then the lobby to retry', { top: true });
    await happen(
      v,
      [
        {
          kind: 'run_failed',
          identifier: remote?.identifier ?? 'DEMO-RUN-2',
          payload: { runKind: 'reviewer', outcome: 'failed' },
        },
      ],
      failed,
    );
    await v.hold(5000);
    await v.say('A new run', 'it arrives by the elevator', { top: true });
    await happen(
      v,
      [{ kind: 'run_started', identifier: 'DEMO-12', payload: { runKind: 'worker' } }],
      fresh,
    );
    await v.hold(6000);
  },
});
