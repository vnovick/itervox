// Hub and phone guides: a hub with three projects (acme-shop, acme-api,
// acme-docs). acme-shop's agent asks a question, acme-api holds a pipeline
// push for approval, acme-docs had a failed run. Each project's own API is
// answered through the hub's proxy paths (/hub/p/<project>/api/v1/...).

import type { Route } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import {
  makeInputRequiredRow,
  makeRunningRow,
  makeSnapshot,
} from '../../../src/test/fixtures/snapshots';
import { fixed, json, quietIssuePanels, runContext } from './common';

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
const VERSION = 'v0.3.4';

export const QUESTION = 'Should an expired code show an error at checkout, or be dropped silently?';
const HELD =
  'Pipeline change: the agent wants to push changes to .github/workflows/ci.yml (git push origin refs/heads/itervox/demo-31)';

const shopIssues = [
  makeRunningIssue({
    identifier: 'DEMO-12',
    title: 'Add a discount code field to checkout',
    state: 'In Progress',
    agentProfile: 'coder',
    agentBackend: 'claude',
  }),
  makeRunningIssue({
    identifier: 'DEMO-15',
    title: 'Paginate the orders list',
    state: 'In Progress',
    agentProfile: 'coder',
    agentBackend: 'codex',
  }),
  makeIssue({
    identifier: 'DEMO-21',
    title: 'Reject expired discount codes',
    state: 'In Progress',
    agentProfile: 'coder',
    agentBackend: 'claude',
  }),
  makeIssue({ identifier: 'DEMO-17', title: 'Email receipt after payment', state: 'Todo' }),
];

const shopInput = makeInputRequiredRow({
  identifier: 'DEMO-21',
  sessionId: 'sess-demo-21',
  context: QUESTION,
  backend: 'claude',
  profile: 'coder',
  queuedAt: ago(4),
});

/** acme-shop: the project a phone opens; also the default /api/v1 answers. */
export const shopScenario: Scenario = {
  snapshot: makeSnapshot({
    projectName: 'acme-shop',
    trackerKind: 'github',
    activeProjectFilter: ['acme/shop'],
    capabilities: ['run_context', 'dispatch_pause'],
    maxConcurrentAgents: 3,
    running: [
      makeRunningRow({
        identifier: 'DEMO-12',
        backend: 'claude',
        sessionId: 'sess-demo-12',
        startedAt: ago(14),
        lastEventAt: ago(0.3),
        elapsedMs: 14 * 60_000,
      }),
      makeRunningRow({
        identifier: 'DEMO-15',
        backend: 'codex',
        sessionId: 'sess-demo-15',
        startedAt: ago(22),
        lastEventAt: ago(0.6),
        elapsedMs: 22 * 60_000,
      }),
    ],
    inputRequired: [shopInput],
  }),
  issues: shopIssues,
  logs: {},
};

const API_ISSUE = makeRunningIssue({
  identifier: 'DEMO-31',
  title: 'Fix the flaky orders test',
  state: 'In Progress',
  agentProfile: 'fixer',
  agentBackend: 'claude',
});

export const apiState = makeSnapshot({
  projectName: 'acme-api',
  capabilities: ['run_context', 'dispatch_pause'],
  running: [makeRunningRow({ identifier: 'DEMO-31', backend: 'claude', sessionId: 'sess-demo-31' })],
  inputRequired: [
    makeInputRequiredRow({
      identifier: 'DEMO-31',
      sessionId: 'sess-demo-31',
      context: HELD,
      backend: 'claude',
      profile: 'fixer',
      queuedAt: ago(9),
      guardrailApproval: true,
      guardrailLanePaths: ['.github/workflows/ci.yml'],
      guardrailLanePathsTotal: 1,
    }),
  ],
});

const docsState = {
  ...makeSnapshot({ projectName: 'acme-docs', capabilities: ['dispatch_pause'] }),
  recentFailures: [
    {
      kind: 'run_failed',
      identifier: 'DEMO-40',
      message: 'Link check failed: 2 broken links in getting-started.md',
      occurredAt: ago(26),
      recordedAt: ago(26),
      count: 1,
    },
  ],
};

function member(name: string, counts: Record<string, number>, over: Record<string, unknown> = {}) {
  return {
    name,
    workflow: `/work/${name}/WORKFLOW.md`,
    projectDir: `/work/${name}`,
    pid: 1,
    url: 'http://127.0.0.1:8090/',
    version: VERSION,
    startedAt: ago(180),
    health: 'ok',
    proxied: true,
    capabilities: ['dispatch_pause'],
    summary: { projectName: name, counts },
    ...over,
  };
}

const PROJECTS = {
  hub: {
    version: VERSION,
    pid: 4182,
    url: 'http://127.0.0.1:8089/hub/',
    startedAt: ago(180),
    headSeq: 1287,
  },
  projects: [
    member('acme-shop', { running: 2, inputRequired: 1 }, { url: 'http://127.0.0.1:8090/' }),
    member('acme-api', { running: 1, inputRequired: 1 }, { url: 'http://127.0.0.1:8091/' }),
    member('acme-docs', { running: 0, recentFailures: 1 }, { url: 'http://127.0.0.1:8092/' }),
  ],
};

const NOTIFICATIONS = {
  settings: {
    version: 1,
    digest_interval_minutes: 15,
    channels: { push: { enabled: true }, slack: { enabled: true }, desktop: { enabled: true } },
    defaults: {
      input_required: ['push', 'slack', 'desktop'],
      guardrail_approval: ['push', 'slack', 'desktop'],
      run_failed: ['slack', 'desktop'],
      review_verdict: [],
      pr_merged: ['desktop'],
      lesson_proposed: [],
      dispatch_paused: ['slack'],
    },
    projects: {
      'acme-docs': { routes: { run_failed: ['desktop'] } },
    },
  },
  kinds: [
    { name: 'input_required', urgent: true },
    { name: 'guardrail_approval', urgent: true },
    { name: 'run_failed', urgent: false },
    { name: 'review_verdict', urgent: false },
    { name: 'pr_merged', urgent: false },
    { name: 'lesson_proposed', urgent: false },
    { name: 'dispatch_paused', urgent: false },
  ],
  channels: [
    { name: 'push', available: true },
    { name: 'slack', available: true },
    { name: 'desktop', available: true },
  ],
  projects: ['acme-shop', 'acme-api', 'acme-docs'],
};

export const PAIRING_CODE = 'DEMO-PAIRING-CODE';

/** Every hub route, and the members' state through the hub proxy. */
export function hubMocks(api: MockApiHandle): void {
  // First match wins: the phrases go before quietIssuePanels' empty list.
  fixed(api, /\/api\/v1\/steering\/phrases$/, {
    phrases: [
      { label: 'Prove it works', message: 'Show me the test that proves it works.' },
      { label: 'Smallest change', message: 'Make the smallest change that does it.' },
    ],
  });
  quietIssuePanels(api);
  fixed(api, /\/hub\/api\/v1\/projects$/, PROJECTS);
  fixed(api, /\/hub\/api\/v1\/whoami$/, { scope: 'admin' });
  fixed(api, /\/hub\/api\/v1\/notifications$/, NOTIFICATIONS);
  fixed(api, /\/hub\/api\/v1\/devices$/, {
    devices: [
      { id: 'tok_demo_phone1', name: 'Pixel (demo)', created: ago(60 * 24 * 9), lastUsed: ago(3), pushDevices: 1 },
      { id: 'tok_demo_phone2', name: 'iPhone (demo)', created: ago(60 * 24 * 30), lastUsed: ago(60 * 5), pushDevices: 1 },
    ],
  });
  fixed(api, /\/hub\/api\/v1\/push\/devices$/, {
    devices: [
      { id: 'push-1', name: 'iPhone (demo)', service: 'apple', tokenId: 'tok_demo_phone2', created: ago(60 * 24 * 30) },
    ],
  });
  fixed(api, /\/hub\/api\/v1\/push\/vapid-public-key$/, { key: 'demo' });
  api.override(/\/hub\/api\/v1\/pairing$/, (route: Route) =>
    route.fulfill(
      json({
        code: PAIRING_CODE,
        expiresAt: new Date(Date.now() + 10 * 60_000).toISOString(),
        path: `/hub/pair#code=${PAIRING_CODE}`,
      }),
    ),
  );
  fixed(api, /\/hub\/p\/acme-api\/api\/v1\/state$/, apiState);
  fixed(api, /\/hub\/p\/acme-docs\/api\/v1\/state$/, docsState);
  fixed(api, /\/hub\/p\/[^/]+\/api\/v1\/projects$/, []);
  fixed(api, /\/hub\/p\/acme-api\/api\/v1\/issues\/DEMO-31$/, API_ISSUE);
  fixed(
    api,
    /\/hub\/p\/acme-api\/api\/v1\/issues\/DEMO-31\/context$/,
    runContext({
      identifier: 'DEMO-31',
      run: {
        live: true,
        profile: 'fixer',
        currentStep: 'Pushing the branch; the push changes the CI workflow.',
        lastToolCall: { name: 'Bash', target: 'git push origin itervox/demo-31', at: ago(9) },
        pendingInput: HELD,
        pendingApproval: true,
        turnCount: 5,
      },
      changedFiles: [
        { path: '.github/workflows/ci.yml', status: 'M', additions: 1, deletions: 0 },
        { path: 'internal/orders/orders_test.go', status: 'M', additions: 6, deletions: 1 },
      ],
    }),
  );
  fixed(
    api,
    /\/api\/v1\/issues\/DEMO-21\/context$/,
    runContext({
      identifier: 'DEMO-21',
      run: {
        live: true,
        profile: 'coder',
        currentStep: 'Paused to ask before changing how expired codes are handled.',
        lastToolCall: { name: 'Read', target: 'src/checkout/discounts.ts', at: ago(5) },
        pendingInput: QUESTION,
        turnCount: 3,
      },
      changedFiles: [{ path: 'src/checkout/discounts.ts', status: 'M', additions: 9, deletions: 2 }],
    }),
  );
  fixed(
    api,
    /\/api\/v1\/issues\/DEMO-12\/context$/,
    runContext({
      identifier: 'DEMO-12',
      run: {
        live: true,
        profile: 'coder',
        currentStep: 'Writing the test for an unknown discount code.',
        lastToolCall: { name: 'Bash', target: 'pnpm test checkout', at: ago(0.5) },
        turnCount: 4,
      },
      changedFiles: [
        { path: 'src/checkout/CheckoutForm.tsx', status: 'M', additions: 24, deletions: 3 },
        { path: 'src/checkout/CheckoutForm.test.tsx', status: 'M', additions: 31, deletions: 0 },
      ],
    }),
  );
}
