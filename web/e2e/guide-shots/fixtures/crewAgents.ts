// The Agents page in crew mode: profiles whose SOUL.md names them and gives
// them a first paragraph, one with a generic heading (named by its key),
// live work for some of them, and a week of outcomes. Generic data only.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeProfileDef } from '../../../src/test/fixtures/snapshots';
import { dashboardMocks, dashboardScenario } from '../../guide-videos/fixtures/dashboard';

const base = dashboardScenario.snapshot;

export const crewAgentsScenario: Scenario = {
  ...dashboardScenario,
  snapshot: {
    ...base,
    running: base.running.map((r) => (r.workerHost ? { ...r, profile: 'reviewer' } : r)),
    inputRequired: base.inputRequired.map((e) => ({ ...e, profile: 'planner' })),
    availableProfiles: ['default', 'reviewer', 'planner', 'docs', 'migrations'],
    profileDefs: {
      default: makeProfileDef({ command: 'claude' }),
      reviewer: makeProfileDef({
        command: 'codex',
        backend: 'codex',
        allowedActions: ['comment'],
        soul: '# Ada — reviewer\n\nYou read every diff twice: once for what it changes and once for what it forgets. You say plainly what breaks and why, you never approve your own guesses, and a test you cannot run is a question, not a pass.\n\n- Comment, never push.',
      }),
      planner: makeProfileDef({
        command: 'claude',
        allowedActions: ['comment', 'create_issue'],
        soul: '# Orin\n\nYou turn a vague issue into a plan someone else can follow: the files to touch, the order, the checks that prove it worked. When the issue is unclear you ask one good question instead of guessing.',
      }),
      docs: makeProfileDef({
        command: 'opencode run',
        backend: 'opencode',
        soul: '# Who you are\n\nYou keep the docs true to the code. Short sentences, real examples, and nothing a reader cannot try themselves.',
      }),
      migrations: makeProfileDef({
        command: 'claude',
        enabled: false,
        soul: '# Juno\n\nYou write database migrations that can be rolled back, and you refuse the ones that cannot.',
      }),
    },
  },
};

const row = (name: string, o: Record<string, number>) => ({
  name,
  runs: 0,
  finished: 0,
  succeeded: 0,
  successRate: 0,
  retries: 0,
  retryRate: 0,
  prs: 0,
  prsMerged: 0,
  prsClosed: 0,
  prsReverted: 0,
  prsOpen: 0,
  medianElapsedMs: 0,
  medianTokens: 0,
  totalTokens: 0,
  cacheReadTokens: 0,
  ...o,
});

export function crewAgentsMocks(api: MockApiHandle): void {
  dashboardMocks(api);
  const now = new Date().toISOString();
  api.override(/\/api\/v1\/outcomes/, (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        window: '7d',
        windowStart: now,
        generatedAt: now,
        historyRuns: 41,
        total: row('', { runs: 41 }),
        profiles: [
          row('reviewer', {
            runs: 14,
            finished: 14,
            succeeded: 13,
            successRate: 0.93,
            medianElapsedMs: 9 * 60000,
          }),
          row('planner', {
            runs: 6,
            finished: 6,
            succeeded: 6,
            successRate: 1,
            medianElapsedMs: 4 * 60000,
          }),
          row('docs', {
            runs: 3,
            finished: 3,
            succeeded: 2,
            successRate: 0.67,
            prs: 2,
            prsMerged: 2,
            medianElapsedMs: 12 * 60000,
          }),
          row('', {
            runs: 18,
            finished: 17,
            succeeded: 15,
            successRate: 0.88,
            prs: 11,
            prsMerged: 9,
            prsReverted: 1,
            medianElapsedMs: 23 * 60000,
          }),
        ],
        playbooks: [],
      }),
    }),
  );
}
