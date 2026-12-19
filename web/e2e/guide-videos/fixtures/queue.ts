// The automation queue of the acme/shop project, for the automation-queue
// guide's shots and its video: five triggered automations waiting for a
// worker slot or a dependency, the automations they belong to, and the
// dependency audit row of the blocked one.

import type { AutomationQueueRow, TrackerIssue } from '../../../src/types/schemas';
import { makeIssue } from '../../../src/test/fixtures/issues';
import { makeAutomation } from '../../../src/test/fixtures/snapshots';
import { ISSUES, ago } from './studio';

type QueueOver = Partial<AutomationQueueRow> &
  Pick<AutomationQueueRow, 'automationId' | 'triggerType' | 'identifier' | 'profile' | 'reason'>;

function row(over: QueueOver, minAgo: number): AutomationQueueRow {
  return {
    id: `${over.automationId}:${over.identifier}`,
    status: 'queued',
    queuedAt: ago(minAgo),
    firedAt: ago(minAgo),
    attemptCount: 1,
    backend: 'claude',
    ...over,
  } as AutomationQueueRow;
}

/** The queue, oldest first. */
export function queueRows(): AutomationQueueRow[] {
  return [
    row(
      {
        automationId: 'pr-review',
        triggerType: 'pr_opened',
        identifier: 'DEMO-31',
        title: 'Validate coupon codes on the server',
        issueState: 'In Review',
        profile: 'reviewer',
        backend: 'codex',
        reason: 'no_slots',
        reasonDetail: '3/3 workers busy',
        prUrl: 'https://example.com/acme/shop/pull/131',
      },
      9,
    ),
    row(
      {
        automationId: 'answer-questions',
        triggerType: 'input_required',
        identifier: 'DEMO-40',
        title: 'Add a refunds table',
        issueState: 'In Progress',
        profile: 'input-responder',
        reason: 'no_slots',
        reasonDetail: '3/3 workers busy',
        inputContext: 'Should the refunds table reference orders.id or order_lines.id?',
      },
      7,
    ),
    row(
      {
        automationId: 'ci-fixer',
        triggerType: 'pr_check_completed',
        identifier: 'DEMO-38',
        title: 'Paginate the admin orders export',
        issueState: 'In Progress',
        profile: 'coder',
        reason: 'dependency_blocked',
        status: 'blocked',
        reasonDetail: 'waits for DEMO-15',
      },
      6,
    ),
    row(
      {
        automationId: 'nightly-qa',
        triggerType: 'cron',
        identifier: 'DEMO-9',
        title: 'Show stock levels on the product page',
        issueState: 'Ready for QA',
        profile: 'qa',
        backend: 'codex',
        reason: 'no_slots',
        reasonDetail: '3/3 workers busy',
        cron: '0 * * * *',
        timezone: 'UTC',
        attemptCount: 3,
        lastFiredAt: ago(1),
      },
      4,
    ),
    row(
      {
        automationId: 'unblock-backlog',
        triggerType: 'blockers_resolved',
        identifier: 'DEMO-18',
        title: 'Translate the cart page to Spanish',
        issueState: 'Backlog',
        profile: 'coder',
        reason: 'ready',
        moveToState: 'Todo',
      },
      2,
    ),
  ];
}

export const QUEUE_AUTOMATIONS = [
  makeAutomation({
    id: 'pr-review',
    profile: 'reviewer',
    instructions: 'Review the pull request; comment on bugs and missing tests.',
    trigger: { type: 'pr_opened', cron: '', timezone: '' },
    filter: { matchMode: 'all', states: ['In Review'] },
  }),
  makeAutomation({
    id: 'answer-questions',
    profile: 'input-responder',
    instructions: 'Answer the blocked run’s question once, with provide-input.',
    trigger: { type: 'input_required', cron: '', timezone: '' },
    filter: { matchMode: 'all', states: [] },
  }),
  makeAutomation({
    id: 'ci-fixer',
    profile: 'coder',
    instructions: 'A check failed on the pull request: read the log and fix the code.',
    trigger: { type: 'pr_check_completed', cron: '', timezone: '' },
    filter: { matchMode: 'all', states: ['In Progress'] },
  }),
  makeAutomation({
    id: 'nightly-qa',
    profile: 'qa',
    instructions: 'Validate the change against the issue and comment a pass/fail report.',
    trigger: { type: 'cron', cron: '0 * * * *', timezone: 'UTC' },
    filter: { matchMode: 'all', states: ['Ready for QA'] },
  }),
  makeAutomation({
    id: 'unblock-backlog',
    profile: 'coder',
    instructions: 'The blockers are done; move the issue to Todo if it is still safe to start.',
    trigger: { type: 'blockers_resolved', cron: '', timezone: '' },
    filter: { matchMode: 'all', states: ['Backlog'] },
  }),
];

export const DEPENDENCY_AUDIT = [
  {
    identifier: 'DEMO-38',
    issueState: 'In Progress',
    status: 'blocked' as const,
    sources: ['tracker'],
    blockedBy: [{ identifier: 'DEMO-15', state: 'In Progress' }],
    unresolvedBlockers: [{ identifier: 'DEMO-15', state: 'In Progress' }],
    wasBlocked: true,
    firstBlockedAt: ago(30),
    lastAuditedAt: ago(1),
  },
];

/** The project's issues plus the ones the queue names. */
export const QUEUE_ISSUES: TrackerIssue[] = [
  ...ISSUES,
  makeIssue({
    identifier: 'DEMO-31',
    title: 'Validate coupon codes on the server',
    state: 'In Review',
    url: 'https://example.com/acme/shop/issues/31',
  }),
  makeIssue({
    identifier: 'DEMO-40',
    title: 'Add a refunds table',
    state: 'In Progress',
    url: 'https://example.com/acme/shop/issues/40',
  }),
  makeIssue({
    identifier: 'DEMO-38',
    title: 'Paginate the admin orders export',
    state: 'In Progress',
    url: 'https://example.com/acme/shop/issues/38',
  }),
];
