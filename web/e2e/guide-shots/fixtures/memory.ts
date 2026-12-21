// The memory guide: the acme/shop project's memory files as GET
// /api/v1/memory returns them — facts, a decision with its provenance and
// the runs that used it, a proposed lesson waiting for review, and an
// approved lesson with its analytics and an enforcement suggestion. Generic
// data only.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { fixed } from './common';

const PROJECT = '.itervox/memory.json';
const PRIVATE = '~/.itervox/memory.json';

function entry(over: Record<string, unknown>) {
  return {
    type: 'fact',
    scope: 'project',
    status: 'active',
    pinned: false,
    tags: [],
    profiles: [],
    created: '2026-11-02T09:12:00Z',
    updated: '2026-11-11T16:40:00Z',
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
  lessons: {
    enabled: true,
    drafter: 'profile:reviewer',
    scope: 'private',
    autoApprovePrivate: false,
    autoApproveProject: false,
    maxPerIssue: 3,
    rateWindowHours: 24,
    staleAfterRuns: 20,
    rejected: 2,
    enforceThreshold: 3,
  },
  entries: [
    entry({
      id: 'm-1',
      text: 'This repo uses pnpm; never commit a package-lock.json.',
      tags: ['tooling'],
      pinned: true,
      useCount: 31,
      lastUsed: '2026-11-14T09:56:00Z',
    }),
    entry({
      id: 'm-2',
      type: 'decision',
      text: 'Checkout totals round once, at the end, half away from zero. Taxes are computed on the discounted subtotal.',
      tags: ['checkout', 'money'],
      useCount: 6,
      lastUsed: '2026-11-14T09:08:00Z',
      source: {
        kind: 'issue',
        issue: 'DEMO-7',
        links: ['https://example.com/acme/shop/pull/41'],
      },
      runs: [
        {
          runId: 'run-demo-7-1',
          identifier: 'DEMO-7',
          status: 'succeeded',
          finishedAt: '2026-11-13T15:20:00Z',
        },
        {
          runId: 'run-demo-12-1',
          identifier: 'DEMO-12',
          status: 'running',
          finishedAt: '2026-11-14T09:08:00Z',
        },
      ],
    }),
    entry({
      id: 'm-4',
      type: 'preference',
      text: 'Keep pull requests under 400 changed lines; split them otherwise.',
      tags: ['process'],
      useCount: 18,
      lastUsed: '2026-11-14T08:30:00Z',
    }),
    entry({
      id: 'm-6',
      type: 'decision',
      text: 'Staging deploys are read-only on Fridays.',
      scope: 'private',
      path: PRIVATE,
      tags: ['deploy'],
      useCount: 1,
      lastUsed: '2026-11-09T11:00:00Z',
    }),
    entry({
      id: 'm-9',
      type: 'lesson',
      text: 'Run pnpm install --frozen-lockfile; never regenerate pnpm-lock.yaml to make an install pass.',
      tags: ['tooling'],
      useCount: 14,
      lastUsed: '2026-11-14T07:45:00Z',
      source: { kind: 'lesson', issue: 'DEMO-4', runIds: ['run-demo-4-2'] },
      lesson: {
        trigger: 'reviewer_ask',
        situation: 'An install fails after a dependency bump',
        wentWrong: 'The agent deleted pnpm-lock.yaml and reinstalled',
        worked: 'pnpm install --frozen-lockfile, then fixing package.json',
        confidence: 0.9,
        evidence: 3,
        draftedBy: 'profile:reviewer',
        approvedAt: '2026-11-08T10:00:00Z',
        enforcement: {
          kind: 'lint',
          status: 'suggested',
          title: 'Fail CI when pnpm-lock.yaml changes without package.json',
          draft:
            'Add a CI step that fails when pnpm-lock.yaml changes in a pull request that does not change any package.json.',
          draftedBy: 'profile:reviewer',
          suggestedAt: '2026-11-13T18:00:00Z',
        },
      },
      analytics: { applied: 14, runs: 11, succeeded: 10, failed: 1 },
    }),
    entry({
      id: 'l-12',
      type: 'lesson',
      status: 'proposed',
      scope: 'private',
      path: PRIVATE,
      text: 'When the checkout tests hang, set STRIPE_MODE=mock before you run them. Instead of: rerunning the suite until it times out.',
      tags: ['checkout', 'tests'],
      created: '2026-11-14T09:40:00Z',
      updated: '2026-11-14T09:40:00Z',
      source: { kind: 'lesson', issue: 'DEMO-12', runIds: ['run-demo-12-2', 'run-demo-12-3'] },
      lesson: {
        trigger: 'failed_then_succeeded',
        situation: 'The checkout test suite hangs on the payments API',
        wentWrong: 'The first run waited on the network until the stall timeout',
        worked: 'STRIPE_MODE=mock; the suite finished in 40 seconds',
        confidence: 0.8,
        evidence: 1,
        draftedBy: 'profile:reviewer',
      },
    }),
  ],
};

export const memoryScenario: Scenario = { snapshot: studioSnapshot(), issues: ISSUES, logs: {} };

export function memoryMocks(api: MockApiHandle): void {
  fixed(api, /\/api\/v1\/memory$/, MEMORY);
}
