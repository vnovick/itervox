// Crew mode's Floor: the fleet as a night-shift office. The snapshot changes
// mid-scene (pushed down the held event stream), so people walk: an answered
// question goes back to a desk, a finished run leaves by the elevator, a
// paused issue resumes, a remote review fails into the lobby, and a new run
// arrives by the elevator. Generic data only.

import { expect, type Page } from '@playwright/test';
import { defineGuideVideo } from './record';
import { dashboardMocks, dashboardScenario, RUNNING } from './fixtures/dashboard';
import { makeRetryRow, makeRunningRow } from '../../src/test/fixtures/snapshots';
import type { StateSnapshot } from '../../src/types/schemas';

declare global {
  interface Window {
    __ssePush?: (snap: StateSnapshot) => void;
  }
}

const base = dashboardScenario.snapshot;
// The panels above the floor grow and shrink with the state: keep the
// floor's bottom edge pinned to the bottom of the window.
const push = async (p: Page, snap: StateSnapshot) => {
  await p.evaluate((s) => {
    window.__ssePush?.(s);
  }, snap);
  await p.waitForTimeout(150);
  await p.getByTestId('floor-view').evaluate((el) => {
    el.scrollIntoView({ block: 'end' });
  });
};

const remote = base.running.find((r) => r.workerHost);
const local = base.running.filter((r) => !r.workerHost);
const answered = makeRunningRow({
  identifier: 'DEMO-INPUT-1',
  backend: 'claude',
  lastEvent: 'tool_use:Edit',
});
const resumed = makeRunningRow({
  identifier: 'DEMO-PAUSED-1',
  backend: 'codex',
  lastEvent: 'tool_use:Bash',
});
const arrived = makeRunningRow({ identifier: 'DEMO-12', backend: 'claude', lastEvent: 'thinking' });

const step1: StateSnapshot = { ...base, inputRequired: [], running: [...base.running, answered] };
const step2: StateSnapshot = {
  ...step1,
  paused: [],
  running: [...step1.running.filter((r) => r.identifier !== RUNNING), resumed],
};
const step3: StateSnapshot = {
  ...step2,
  running: step2.running.filter((r) => r !== remote),
  retrying: [makeRetryRow({ identifier: remote?.identifier ?? 'DEMO-RUN-2' })],
};
const step4: StateSnapshot = {
  ...step3,
  maxConcurrentAgents: 4,
  running: [...step3.running, arrived],
};

defineGuideVideo({
  slug: 'crew-floor',
  scenario: dashboardScenario,
  mocks: dashboardMocks,
  ready: async (p) => {
    await expect(p.getByRole('region', { name: 'Issues' })).toBeVisible();
    await p.getByRole('button', { name: 'Crew' }).click();
    await p
      .getByRole('group', { name: 'Show running sessions as' })
      .getByRole('button', { name: 'Floor', exact: true })
      .click();
    await expect(p.getByTestId('floor-view')).toBeVisible();
    await p.getByTestId('floor-view').evaluate((el) => {
      el.scrollIntoView({ block: 'end' });
    });
  },
  script: async (p, d) => {
    expect(local.length).toBeGreaterThan(0);
    await d.pause(3500);
    d.poster();
    await push(p, step1); // the question is answered: back to a desk
    await d.pause(4500);
    await push(p, step2); // a run finishes and leaves; the paused issue resumes
    await d.pause(6000);
    await push(p, step3); // the remote review fails: into the lobby to retry
    await d.pause(5000);
    await push(p, step4); // a new run arrives by the elevator
    await d.pause(11000);
  },
});
