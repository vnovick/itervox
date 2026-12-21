// Video for site/src/content/docs/guides/automation-queue.mdx: five
// triggered automations wait for a worker slot or a dependency; as runs
// finish, the queue drains into the Running section, oldest first, and the
// blocked entry starts once its blocker is done.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { Live, ago, runningRows, studioSnapshot } from './fixtures/studio';
import { DEPENDENCY_AUDIT, QUEUE_AUTOMATIONS, QUEUE_ISSUES, queueRows } from './fixtures/queue';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';
import type { AutomationQueueRow, RunningRow } from '../../src/types/schemas';

const [demo12, demo15] = runningRows();
const review7 = makeRunningRow({
  identifier: 'DEMO-7',
  state: 'In Review',
  backend: 'codex',
  kind: 'reviewer',
  sessionId: 'sess-demo-7',
  lastEvent: 'tool_use:Read',
  lastEventAt: ago(0.3),
  startedAt: ago(3),
});

function automationRun(q: AutomationQueueRow): RunningRow {
  return makeRunningRow({
    identifier: q.identifier,
    state: q.issueState ?? 'In Progress',
    backend: q.backend ?? 'claude',
    kind: 'automation',
    automationId: q.automationId,
    triggerType: q.triggerType,
    sessionId: `sess-${q.automationId}`,
    lastEvent: 'tool_use:Read',
    lastEventAt: new Date().toISOString(),
    startedAt: new Date().toISOString(),
    elapsedMs: 2_000,
  });
}

const QUEUE = queueRows();
const byId = (id: string) => QUEUE.find((q) => q.automationId === id)!;

const live = new Live({
  snapshot: studioSnapshot({
    running: [demo12, demo15, review7],
    automations: QUEUE_AUTOMATIONS,
    automationQueue: QUEUE,
    dependencyAudit: DEPENDENCY_AUDIT,
    automationQueueBackpressure: {
      length: 5,
      maxLength: 100,
      saturated: false,
      pausedProducers: false,
      rejectedSinceBoot: 0,
    },
  }),
  issues: QUEUE_ISSUES,
  logs: {},
});

let queue = [...QUEUE];
let running: RunningRow[] = [demo12, demo15, review7];

function push() {
  live.snapshot({
    running,
    automationQueue: queue,
    automationQueueBackpressure: {
      length: queue.length,
      maxLength: 100,
      saturated: false,
      pausedProducers: false,
      rejectedSinceBoot: 0,
    },
  });
}

/** `done` finishes; the queue entry `next` is dispatched into its slot. */
function handOver(done: string, next: string) {
  running = running.filter((r) => r.identifier !== done);
  queue = queue.map((q) => (q.automationId === next ? { ...q, status: 'dispatching' } : q));
  push();
}
function started(next: string) {
  const q = byId(next);
  queue = queue.filter((r) => r.automationId !== next);
  running = [automationRun(q), ...running];
  push();
}

defineGuideVideo('automation-queue', {
  slug: 'watch-the-queue-drain',
  title: 'Watch the automation queue drain',
  caption:
    'Triggered automations wait for a free worker or a finished blocker; as runs end, the queue drains into Running, and the blocked entry starts once its blocker is done.',
  targetGuide: 'site/src/content/docs/guides/automation-queue.mdx',
  targetSection: 'Find out why an automation waits',
  readme: false,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => live.install(api),
  ready: (p) => expect(p.getByTestId('automation-queue-card-DEMO-38')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const panel = p.locator('section[aria-labelledby="automation-queue-heading"]');
    // Bring the queue's heading just under the sticky top bar.
    await panel.evaluate((el) => {
      window.scrollBy({ top: el.getBoundingClientRect().top - 84, behavior: 'smooth' });
    });
    await v.hold(700);
    await v.say(
      'Five automations fired; every worker is busy',
      'They wait in the Automation Queue',
      {
        numbered: false,
        hold: 1400,
      },
    );

    await v.say('One waits for a dependency', 'ci-fixer starts after DEMO-15 is done');
    await v.highlight(panel.getByTestId('automation-queue-card-DEMO-38'), 1800);

    await v.say('A run finishes; the next entry takes its slot');
    handOver('DEMO-7', 'unblock-backlog');
    await v.hold(1600);
    started('unblock-backlog');
    await v.hold(1400);
    handOver('DEMO-12', 'pr-review');
    await v.hold(1400);
    started('pr-review');
    await v.hold(1600);

    await v.say('The blocker is done: the blocked entry starts');
    running = running.filter((r) => r.identifier !== 'DEMO-15');
    queue = queue.map((q) =>
      q.automationId === 'ci-fixer'
        ? { ...q, status: 'dispatching', reason: 'ready', reasonDetail: undefined }
        : q,
    );
    live.snapshot({
      dependencyAudit: [
        {
          ...DEPENDENCY_AUDIT[0],
          status: 'unblocked',
          unresolvedBlockers: [],
          resolvedBlockers: [{ identifier: 'DEMO-15', state: 'Done' }],
          unblockedAt: new Date().toISOString(),
        },
      ],
    });
    push();
    await v.hold(1600);
    started('ci-fixer');
    v.poster();
    await v.hold(1800);

    await v.say(
      'The rest wait for the next free slot',
      'A cron entry keeps one row and counts its attempts',
      {
        numbered: false,
      },
    );
    await v.highlight(panel.getByTestId('automation-queue-card-DEMO-9'), 2200);
    await v.hold(800);
  },
});
