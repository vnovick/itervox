// The acme/shop studio with the dispatch pause (#213): the daemon offers
// dispatch_pause, a pause or resume POST changes the live scenario as the
// daemon would (dispatchPaused set or cleared, idle Todo issues show
// "Dispatch paused" as the reason they are not running), and the palette's
// other sources (rules, memory, settings, sessions) answer with generic data.
// Used by the command-palette and pause-and-feed videos and shots.

import type { Route } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import { installTourData } from '../../fixtures/tourData';
import { installIssueData } from './issue';
import { ISSUES, Live, json, studioSnapshot } from './studio';

export function pauseLive(): Live {
  return new Live({
    snapshot: studioSnapshot({
      capabilities: ['run_context', 'dispatch_pause'],
    }),
    issues: ISSUES,
    logs: {},
  });
}

export function setPaused(live: Live, paused: boolean): void {
  live.update((s) => ({
    ...s,
    issues: s.issues.map((i) =>
      i.state === 'Todo' ? { ...i, ineligibleReason: paused ? 'dispatch_paused' : undefined } : i,
    ),
  }));
  live.snapshot({
    dispatchPaused: paused ? { pausedAt: new Date().toISOString() } : null,
  });
}

/** Every route the palette and the pause read or write. */
export function installPause(api: MockApiHandle, live: Live): void {
  live.install(api);
  installIssueData(api, {});
  installTourData(api);
  api.override(/\/api\/v1\/dispatch\/pause$/, async (route: Route) => {
    setPaused(live, true);
    await route.fulfill(json({ ok: true }));
  });
  api.override(/\/api\/v1\/dispatch\/resume$/, async (route: Route) => {
    setPaused(live, false);
    await route.fulfill(json({ ok: true }));
  });
  api.override(/\/api\/v1\/sessions$/, (route: Route) =>
    route.fulfill(
      json({
        generatedAt: new Date().toISOString(),
        sessions: [
          {
            id: 'sess-demo-12',
            owner: 'itervox',
            identifier: 'DEMO-12',
            title: 'Add a discount code field to checkout',
            backend: 'claude',
            status: 'running',
          },
          {
            id: 'sess-demo-15',
            owner: 'itervox',
            identifier: 'DEMO-15',
            title: 'Paginate the orders list',
            backend: 'codex',
            status: 'running',
          },
        ],
      }),
    ),
  );
}
