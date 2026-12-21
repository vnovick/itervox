// The getting-started page: the dashboard as `itervox demo` shows it about a
// minute in — the Demo mode badge, the demo's own DEMO-n issues and titles
// (internal/tracker/demo.go), two scripted agents running, DEMO-2 asking the
// demo agent's question, DEMO-4 retrying after its scripted failure, DEMO-1
// in review.

import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import {
  makeInputRequiredRow,
  makeRetryRow,
  makeRunningRow,
  makeSnapshot,
} from '../../../src/test/fixtures/snapshots';

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();

/** The demo agent's question (internal/agent/demoagent/demo.go). */
const QUESTION =
  'Should the invoice total round per line or once at the end? The issue does not say.';

const TITLES = [
  'Fix authentication race condition in login flow',
  'Add dark mode toggle to settings panel',
  'Migrate user service to gRPC',
  'Implement rate limiting for public API',
  'Refactor button component to use CVA',
  'Add Redis caching to auth token flow',
  'Set up Terraform modules for staging environment',
  'Implement responsive sidebar navigation',
];

const id = (n: number) => `DEMO-${String(n)}`;
const title = (n: number) => TITLES[n - 1] ?? `Demo issue ${String(n)}`;

const issues = [
  makeIssue({ identifier: id(1), title: title(1), state: 'In Review', labels: ['demo'] }),
  makeIssue({
    identifier: id(2),
    title: title(2),
    state: 'In Progress',
    orchestratorState: 'input_required',
    agentProfile: 'default',
    agentBackend: 'claude',
    labels: ['demo'],
  }),
  makeRunningIssue({
    identifier: id(3),
    title: title(3),
    agentProfile: 'default',
    agentBackend: 'claude',
    labels: ['demo'],
    lastMessage: 'Tests pass. Opening a pull request.',
  }),
  makeIssue({
    identifier: id(4),
    title: title(4),
    state: 'In Progress',
    orchestratorState: 'retrying',
    labels: ['demo'],
  }),
  makeRunningIssue({
    identifier: id(5),
    title: title(5),
    agentProfile: 'default',
    agentBackend: 'claude',
    labels: ['demo'],
    lastMessage: 'Reading DEMO-5 and the code it touches.',
  }),
  ...[6, 7, 8].map((n) =>
    makeIssue({ identifier: id(n), title: title(n), state: 'Todo', labels: ['demo'] }),
  ),
];

export const demoScenario: Scenario = {
  snapshot: makeSnapshot({
    projectName: 'itervox-demo-2741',
    trackerKind: 'memory',
    demoMode: true,
    capabilities: ['run_context', 'dispatch_pause'],
    maxConcurrentAgents: 3,
    backlogStates: [],
    activeStates: ['Todo', 'In Progress'],
    terminalStates: ['Done', 'Cancelled'],
    completionState: 'In Review',
    running: [
      makeRunningRow({
        identifier: id(3),
        backend: 'claude',
        sessionId: 'demo-demo-3-1',
        lastEvent: 'tool_use:Bash',
        lastEventAt: ago(0.1),
        startedAt: ago(0.4),
        elapsedMs: 24_000,
        turnCount: 1,
        tokens: 6_100,
      }),
      makeRunningRow({
        identifier: id(5),
        backend: 'claude',
        sessionId: 'demo-demo-5-1',
        lastEvent: 'tool_use:Edit',
        lastEventAt: ago(0.05),
        startedAt: ago(0.2),
        elapsedMs: 12_000,
        turnCount: 1,
        tokens: 3_400,
      }),
    ],
    retrying: [
      makeRetryRow({
        identifier: id(4),
        attempt: 1,
        dueAt: new Date(Date.now() + 3_000).toISOString(),
        error: 'make test: 2 tests failed in internal/billing (demo failure; the retry passes)',
      }),
    ],
    inputRequired: [
      makeInputRequiredRow({
        identifier: id(2),
        sessionId: 'demo-demo-2-1',
        context: QUESTION,
        backend: 'claude',
        profile: 'default',
        queuedAt: ago(0.5),
      }),
    ],
  }),
  issues,
  logs: {},
};
