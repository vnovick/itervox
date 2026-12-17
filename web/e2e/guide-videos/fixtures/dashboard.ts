// The dashboard with work in every state, for the site's dashboard video:
// two agents running (one a reviewer on an SSH worker), one waiting for an
// answer, one paused, an issue held for a plan, a queued automation behind
// a blocker, and a board with something in every column. Generic data only.

import type { Scenario } from '../../fixtures/scenarios';
import type { MockApiHandle } from '../../fixtures/mockApi';
import { installChangesData, installRunContextData } from '../../fixtures/tourData';
import {
  makeInputRequiredIssue,
  makeIssue,
  makePausedIssue,
  makeRunningIssue,
} from '../../../src/test/fixtures/issues';
import {
  makeAutomation,
  makeInputRequiredRow,
  makeProfileDef,
  makeRunningRow,
  makeSSHHostInfo,
  makeSnapshot,
} from '../../../src/test/fixtures/snapshots';

const now = new Date().toISOString();
export const RUNNING = 'DEMO-RUN-1';
export const RUNNING_TITLE = 'Move the greeting into its own module';

export const dashboardScenario: Scenario = {
  snapshot: makeSnapshot({
    capabilities: ['run_context', 'dispatch_pause', 'issue_plan', 'issue_evidence'],
    maxConcurrentAgents: 3,
    activeStates: ['Todo', 'In Progress'],
    completionState: 'In Review',
    terminalStates: ['Done'],
    running: [
      makeRunningRow({ identifier: RUNNING, backend: 'claude', lastEvent: 'tool_use:Edit' }),
      makeRunningRow({
        identifier: 'DEMO-RUN-2',
        backend: 'codex',
        workerHost: 'ssh-a.example.com',
        kind: 'reviewer',
        lastEvent: 'tool_use:Read',
      }),
    ],
    paused: ['DEMO-PAUSED-1'],
    inputRequired: [makeInputRequiredRow()],
    sshHosts: [makeSSHHostInfo({ host: 'ssh-a.example.com', description: 'Build worker' })],
    availableProfiles: ['default', 'reviewer'],
    profileDefs: {
      default: makeProfileDef({ command: 'claude' }),
      reviewer: makeProfileDef({ command: 'codex', backend: 'codex', allowedActions: ['comment'] }),
    },
    automations: [
      makeAutomation({ id: 'qa-validation', profile: 'reviewer', trigger: { type: 'pr_opened' } }),
    ],
    automationQueue: [
      {
        id: 'queue-qa',
        automationId: 'qa-validation',
        triggerType: 'pr_opened',
        identifier: 'DEMO-Q1',
        title: 'Check the signup flow on the preview',
        issueState: 'Todo',
        profile: 'reviewer',
        backend: 'codex',
        status: 'queued',
        reason: 'no_slots',
        queuedAt: now,
        firedAt: now,
        attemptCount: 1,
      },
    ],
  }),
  issues: [
    {
      ...makeRunningIssue({ identifier: RUNNING, agentBackend: 'claude' }),
      title: RUNNING_TITLE,
      branchName: 'itervox/demo-run-1',
      priority: 2,
      labels: ['backend'],
      statusChanges: [
        { fromState: 'Todo', toState: 'In Progress', source: 'itervox', at: now },
        { fromState: 'Backlog', toState: 'Todo', source: 'tracker', at: now },
      ],
    },
    makeRunningIssue({
      identifier: 'DEMO-RUN-2',
      title: 'Add pagination to the orders list',
      agentBackend: 'codex',
      agentProfile: 'reviewer',
      state: 'In Review',
    }),
    makePausedIssue({ identifier: 'DEMO-PAUSED-1', title: 'Upgrade the date library' }),
    makeInputRequiredIssue({ title: 'Rename the billing events' }),
    makeIssue({
      identifier: 'DEMO-7',
      title: 'Retry tracker comments without posting duplicates',
      state: 'Todo',
      labels: ['needs-plan'],
      ineligibleReason: 'plan_required',
    }),
    makeIssue({
      identifier: 'DEMO-Q1',
      title: 'Check the signup flow on the preview',
      state: 'Todo',
    }),
    makeIssue({ identifier: 'DEMO-12', title: 'Document the export API', state: 'Backlog' }),
    makeIssue({ identifier: 'DEMO-4', title: 'Cache the pricing lookups', state: 'Done' }),
  ],
  logs: {},
};

export function dashboardMocks(api: MockApiHandle): void {
  installRunContextData(api);
  installChangesData(api);
  // The steering message is queued for the run.
  api.override(/\/api\/v1\/sessions\/[^/]+\/message$/, (route) =>
    route.fulfill({ status: 202, contentType: 'application/json', body: '{"status":"queued"}' }),
  );
  // Crew mode: what each run is doing (the worker edits, the reviewer reads).
  const at = '2026-12-17T10:00:00Z';
  api.override(/\/api\/v1\/run-activity$/, (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        runs: [
          {
            identifier: RUNNING,
            runId: 'run-1',
            kind: 'worker',
            lastTool: 'Edit',
            lastToolAt: at,
            updatedAt: at,
          },
          {
            identifier: 'DEMO-RUN-2',
            runId: 'run-2',
            kind: 'reviewer',
            lastTool: 'Read',
            lastToolAt: at,
            updatedAt: at,
          },
        ],
      }),
    }),
  );
}
