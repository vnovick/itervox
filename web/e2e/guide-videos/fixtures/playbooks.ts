// The playbooks guide's data, for its shots and its video: the six playbooks
// `itervox init` writes, the default steering phrases, and the decision log
// of a bug fix on DEMO-21.

import type { MockApiHandle } from '../../fixtures/mockApi';
import { fixed } from './studio';

export const PLAYBOOK_ID = 'DEMO-21';
export const PLAYBOOK_TITLE = 'Checkout crashes when the cart is empty';

export const PLAYBOOKS = {
  enabled: true,
  playbooks: [
    {
      name: 'bug-fix',
      description: 'Reproduce first, fix the root cause, prove the fix with a test.',
      keywords: ['bug', 'crash', 'error', 'broken', 'regression', 'fails'],
      requireEvidence: ['test'],
    },
    {
      name: 'docs',
      description: 'Write for the reader; run every command you document.',
      keywords: ['docs', 'readme'],
      requireEvidence: [],
    },
    {
      name: 'feature',
      description:
        'Restate the behaviour, build in small steps, one test per acceptance criterion.',
      keywords: ['add', 'support', 'new'],
      requireEvidence: [],
    },
    {
      name: 'investigation',
      description: 'Answer the question with evidence; no production code changes.',
      keywords: ['why', 'investigate'],
      requireEvidence: [],
    },
    {
      name: 'perf',
      description: 'Measure a baseline, change one thing at a time, explain the number.',
      keywords: ['slow', 'latency'],
      requireEvidence: [],
    },
    {
      name: 'refactor',
      description: 'Tests green before and after every step; no behaviour change.',
      keywords: ['refactor', 'cleanup'],
      requireEvidence: [],
    },
  ],
};

export const STEERING_PHRASES = {
  phrases: [
    {
      label: 'Prove it works',
      message:
        'Prove it works: run the tests or the command that exercises this change and show me the output before you call it done.',
    },
    {
      label: 'Fix the root cause',
      message:
        'Fix the root cause, not the symptom: explain why it fails, then change the code that causes it.',
    },
    {
      label: 'Smallest change',
      message:
        'Make the smallest change that solves the problem. Drop anything the issue does not need.',
    },
    {
      label: 'Reproduce first',
      message:
        'Reproduce the problem first: write a failing test or a command that shows it, then fix it.',
    },
    {
      label: 'Explain the number',
      message:
        'Explain the number: say where each figure you report comes from and how you measured it.',
    },
    {
      label: 'Subtract before you add',
      message:
        'Subtract before you add: look for code, config or steps you can remove before adding new ones.',
    },
  ],
};

const RUN = '2026-11-14T09-40-00Z';

const ALL_DECISIONS = [
  {
    time: '2026-11-14T09:43:00Z',
    decision: 'Reproduce with an empty-cart test first',
    why: 'the bug-fix playbook asks for a failing test before the fix',
    alternative: 'patch the null check straight away',
  },
  {
    time: '2026-11-14T09:51:00Z',
    decision: 'Return a zero total for an empty cart',
    why: 'the crash is a division by the item count in tax.ts',
    alternative: 'hide the checkout button for an empty cart',
  },
  {
    time: '2026-11-14T09:58:00Z',
    decision: 'Keep the fix in tax.ts only',
    why: 'the cart page already handles a zero total',
    alternative: 'also change the cart page',
  },
];

/** The decisions log with the first `n` rows (all by default). */
export function decisions(n = ALL_DECISIONS.length) {
  return {
    identifier: PLAYBOOK_ID,
    runs:
      n === 0
        ? []
        : [
            {
              path: `.itervox/handoff/${RUN}_coder.decisions.tsv`,
              runTimestamp: '2026-11-14T09:40:00Z',
              role: 'coder',
              decisions: ALL_DECISIONS.slice(0, n),
            },
          ],
  };
}

/** Playbooks and steering phrases; register before the issue data mocks. */
export function installPlaybookData(
  api: MockApiHandle,
  decisionCount: () => number = () => 3,
): void {
  fixed(api, /\/api\/v1\/playbooks$/, PLAYBOOKS);
  fixed(api, /\/api\/v1\/steering\/phrases$/, STEERING_PHRASES);
  fixed(api, new RegExp(`/api/v1/issues/${PLAYBOOK_ID}/decisions$`), () =>
    decisions(decisionCount()),
  );
}
