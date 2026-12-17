// Sessions guide: the Sessions panel of the acme/shop daemon. One run waits
// for input, two run (one steered live, one on resume), one tmux session
// itervox started with New session, and two sessions started by hand in a
// terminal (one still running, one exited).

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import { makeLogEntry } from '../../../src/test/fixtures/logs';
import {
  makeInputRequiredRow,
  makeRunningRow,
  makeSnapshot,
} from '../../../src/test/fixtures/snapshots';
import { fixed, quietIssuePanels } from './common';

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
const ROOT = '/work/acme-shop';

const issues = [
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
];

export const scenario: Scenario = {
  snapshot: makeSnapshot({
    projectName: 'acme/shop',
    capabilities: ['run_context'],
    maxConcurrentAgents: 3,
    running: [
      makeRunningRow({ identifier: 'DEMO-12', backend: 'claude', sessionId: 'sess-demo-12' }),
      makeRunningRow({ identifier: 'DEMO-15', backend: 'codex', sessionId: 'sess-demo-15' }),
    ],
    inputRequired: [
      makeInputRequiredRow({
        identifier: 'DEMO-21',
        sessionId: 'sess-demo-21',
        context: 'Should an expired code show an error at checkout, or be dropped silently?',
        backend: 'claude',
        profile: 'coder',
        queuedAt: ago(3),
      }),
    ],
  }),
  issues,
  logs: {
    'DEMO-21': [
      makeLogEntry('turn', { message: 'Turn 3 starting.', sessionId: 'sess-demo-21' }),
      makeLogEntry('action', {
        message: 'Read the discount service.',
        tool: 'Read',
        detail: 'src/checkout/discounts.ts',
      }),
      makeLogEntry('text', {
        message:
          'The issue does not say what checkout should do with an expired code. Asking before I change the form.',
      }),
      makeLogEntry('info', { message: 'Waiting for input.' }),
    ],
    'DEMO-12': [
      makeLogEntry('turn', { message: 'Turn 4 starting.', sessionId: 'sess-demo-12' }),
      makeLogEntry('action', {
        message: 'Read the checkout form.',
        tool: 'Read',
        detail: 'src/checkout/CheckoutForm.tsx',
      }),
      makeLogEntry('text', {
        message: 'Adding the discount code input under the order summary, with its validation.',
      }),
      makeLogEntry('action', {
        message: 'Edited the checkout form.',
        tool: 'Edit',
        detail: 'src/checkout/CheckoutForm.tsx',
      }),
      makeLogEntry('action', {
        message: 'Ran the checkout tests.',
        tool: 'Bash',
        detail: 'pnpm test checkout',
      }),
      makeLogEntry('text', { message: '14 tests pass. Writing the test for an unknown code next.' }),
    ],
  },
};

const SESSIONS = () => ({
  generatedAt: new Date().toISOString(),
  tmux: {
    available: true,
    version: '3.4',
    installHint: 'brew install tmux',
    control: true,
    terminal: false,
  },
  newSession: {
    projectRoot: ROOT,
    folders: [ROOT, '/work/itervox-workspaces/DEMO-12', '/work/itervox-workspaces/DEMO-15'],
    profiles: ['coder', 'reviewer'],
    max: 8,
  },
  sessions: [
    {
      id: 'sess-demo-21',
      owner: 'itervox',
      identifier: 'DEMO-21',
      title: 'Reject expired discount codes',
      profile: 'coder',
      backend: 'claude',
      status: 'input_required',
      queuedAt: ago(3),
      startedAt: ago(9),
      turnCount: 3,
      inputContext: 'Should an expired code show an error at checkout, or be dropped silently?',
    },
    {
      id: 'sess-demo-12',
      owner: 'itervox',
      identifier: 'DEMO-12',
      title: 'Add a discount code field to checkout',
      profile: 'coder',
      backend: 'claude',
      status: 'running',
      startedAt: ago(14),
      turnCount: 4,
      lastEvent: 'tool_use:Bash',
      steering: 'live',
      messages: [
        {
          id: 'm-1',
          text: 'Also update the checkout section of the docs.',
          status: 'delivered',
          delivery: 'live',
          queuedAt: ago(5),
          deliveredAt: ago(5),
        },
      ],
    },
    {
      id: 'sess-demo-15',
      owner: 'itervox',
      identifier: 'DEMO-15',
      title: 'Paginate the orders list',
      profile: 'coder',
      backend: 'codex',
      status: 'running',
      startedAt: ago(22),
      turnCount: 7,
      lastEvent: 'tool_use:Bash',
      steering: 'resume',
      messages: [
        {
          id: 'm-2',
          text: 'Keep the page size at 25.',
          status: 'queued',
          queuedAt: ago(1),
        },
      ],
    },
    {
      id: 'tmux-demo-1',
      owner: 'itervox',
      identifier: '',
      title: 'Tidy the test fixtures',
      kind: 'tmux',
      backend: 'claude',
      status: 'running',
      startedAt: ago(30),
      cwd: ROOT,
      tmuxPane: { id: '%3', label: '%3' },
      controllable: true,
      attachCommand: 'tmux attach -t itervox-demo-1',
    },
    {
      id: '7c1e9a40-demo-hand',
      owner: 'external',
      identifier: '',
      title: 'Explain how the tax total is rounded',
      backend: 'claude',
      status: 'running',
      cwd: ROOT,
      updatedAt: ago(2),
      inUseReason: 'a claude process is running in this directory',
    },
    {
      id: '0193d2f1-demo-codex',
      owner: 'external',
      identifier: '',
      title: 'List the slow tests',
      backend: 'codex',
      status: 'exited',
      cwd: ROOT,
      updatedAt: ago(95),
    },
  ],
});

const TRANSCRIPT = {
  id: '7c1e9a40-demo-hand',
  backend: 'claude',
  hasMore: false,
  size: 4096,
  entries: [
    { role: 'user', kind: 'text', text: 'How is the tax total rounded in checkout?', at: ago(6) },
    { role: 'assistant', kind: 'tool', text: 'Grep: roundTax', at: ago(6) },
    {
      role: 'assistant',
      kind: 'tool_result',
      text: 'src/checkout/tax.ts:18: export function roundTax(cents: number) {',
      at: ago(6),
    },
    { role: 'assistant', kind: 'tool', text: 'Read: src/checkout/tax.ts', at: ago(5) },
    {
      role: 'assistant',
      kind: 'text',
      text: 'Each line item is rounded to the cent, then summed. That is why a cart of many cheap items can be a cent off the total of its unrounded lines.',
      at: ago(4),
    },
  ],
};

const SCREEN = () => ({
  id: 'tmux-demo-1',
  pane: '%3',
  label: '%3',
  text: '> Tidy the test fixtures\n● Reading src/test/fixtures/orders.ts\n✓ Edited src/test/fixtures/orders.ts\n? Keep the old ids or renumber them?\n  1. Keep the old ids\n  2. Renumber them',
  lines: 6,
  capturedAt: new Date().toISOString(),
});

export function mocks(api: MockApiHandle): void {
  // First match wins: the phrases go before quietIssuePanels' empty list.
  fixed(api, /\/api\/v1\/steering\/phrases$/, {
    phrases: [
      { label: 'Prove it works', message: 'Show me the test that proves it works.' },
      { label: 'Fix the root cause', message: 'Fix the root cause, not the symptom.' },
      { label: 'Smallest change', message: 'Make the smallest change that does it.' },
      { label: 'Reproduce first', message: 'Reproduce the bug before you fix it.' },
    ],
  });
  quietIssuePanels(api);
  api.override(/\/api\/v1\/sessions$/, (route) =>
    route.request().method() === 'GET'
      ? route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify(SESSIONS()),
        })
      : route.fulfill({ status: 200, contentType: 'application/json', body: '{}' }),
  );
  fixed(api, /\/api\/v1\/sessions\/[^/]+\/transcript(\?|$)/, TRANSCRIPT);
  api.override(/\/api\/v1\/sessions\/[^/?]+\/screen(\?|$)/, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(SCREEN()) }),
  );
}
