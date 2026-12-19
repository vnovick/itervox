// Dependency guides (dashboard-deps, dependency-management, stacked-prs,
// status-history): acme/shop's order search, split into issues that block
// each other. DEMO-31 is done, DEMO-32 is in review, DEMO-33 waits for
// DEMO-32, DEMO-34 waits for DEMO-33, and the analyzer inferred that
// DEMO-35 needs DEMO-32's search box.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import type {
  DependencyGraphEdge,
  DependencyGraphNode,
  StateSnapshot,
  TrackerIssue,
} from '../../../src/types/schemas';
import { makeIssue } from '../../../src/test/fixtures/issues';
import { ISSUES, ago, runningRows, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { installIssueData } from '../../guide-videos/fixtures/issue';

export const BLOCKER = 'DEMO-32';
export const BLOCKED = 'DEMO-33';

const URL = 'https://example.com/acme/shop/issues';

interface Node {
  id: string;
  title: string;
  state: string;
  description?: string;
}

const NODES: Node[] = [
  { id: 'DEMO-31', title: 'Index orders by number and email', state: 'Done' },
  { id: BLOCKER, title: 'Add the search box to the orders page', state: 'In Review' },
  {
    id: BLOCKED,
    title: 'Serve GET /admin/orders?q= and wire the box to it',
    state: 'Todo',
    description: 'Blocked by DEMO-31, DEMO-32\n\nSearch orders by number or customer email.',
  },
  { id: 'DEMO-34', title: 'Export search results as CSV', state: 'Backlog' },
  { id: 'DEMO-35', title: 'Show order search in the mobile app', state: 'Todo' },
];

const TERMINAL = ['Done', 'Cancelled'];

/** The board, the graph and the audit with DEMO-32 in `blockerState`. */
export function depsScenario(blockerState = 'In Review'): Scenario {
  const state = (id: string) =>
    id === BLOCKER ? blockerState : (NODES.find((n) => n.id === id)?.state ?? 'Todo');
  const done = (id: string) => TERMINAL.includes(state(id));
  const unblocked = done(BLOCKER);

  const tracker: [string, string][] = [
    ['DEMO-31', BLOCKED],
    [BLOCKER, BLOCKED],
    [BLOCKED, 'DEMO-34'],
  ];
  const edges: DependencyGraphEdge[] = [
    ...tracker.map(([from, to]) => ({
      id: `${from}->${to}`,
      sourceIdentifier: from,
      targetIdentifier: to,
      sourceState: state(from),
      targetState: state(to),
      resolved: done(from),
      sourceKnown: true,
      origin: 'tracker' as const,
    })),
    {
      id: `${BLOCKER}->DEMO-35`,
      sourceIdentifier: BLOCKER,
      targetIdentifier: 'DEMO-35',
      sourceState: state(BLOCKER),
      targetState: 'Todo',
      resolved: done(BLOCKER),
      sourceKnown: true,
      origin: 'inferred' as const,
      evidence: 'The mobile search screen reuses the SearchBox component DEMO-32 adds.',
      confidence: 0.82,
    },
  ];
  const blockersOf = (id: string) =>
    edges.filter((e) => e.targetIdentifier === id && e.origin === 'tracker');
  const isBlocked = (id: string) => blockersOf(id).some((e) => !e.resolved);
  // Inferred blockers hold dispatch too (until they go stale).
  const held = (id: string) => edges.some((e) => e.targetIdentifier === id && !e.resolved);

  const nodes: DependencyGraphNode[] = NODES.map((n) => ({
    id: n.id,
    identifier: n.id,
    title: n.title,
    state: n.id === BLOCKED && unblocked ? 'In Progress' : state(n.id),
    status: held(n.id) ? 'blocked' : 'unblocked',
    running: n.id === BLOCKED && unblocked,
    queued: false,
    terminal: done(n.id),
    url: `${URL}/${n.id.slice(5)}`,
  }));

  const issues: TrackerIssue[] = NODES.map((n) => {
    const blockers = blockersOf(n.id);
    const open = blockers.filter((e) => !e.resolved);
    const running = n.id === BLOCKED && unblocked;
    return makeIssue({
      identifier: n.id,
      title: n.title,
      state: running ? 'In Progress' : state(n.id),
      orchestratorState: running ? 'running' : 'idle',
      labels: ['admin'],
      description: n.description ?? 'Part of order search in the admin.',
      url: `${URL}/${n.id.slice(5)}`,
      ...(n.id === BLOCKER ? { branchName: 'itervox/demo-32' } : {}),
      blockedBy: blockers.map((e) => e.sourceIdentifier),
      // As the daemon serves it: every blocker, resolved ones included.
      blockedByDetails: blockers.map((e) => ({
        identifier: e.sourceIdentifier,
        state: e.sourceState,
        url: `${URL}/${e.sourceIdentifier.slice(5)}`,
      })),
      ...(open.length > 0 && n.state !== 'Backlog'
        ? { ineligibleReason: `blocked_by:${open[0].sourceIdentifier}` }
        : {}),
      ...(n.id === 'DEMO-35' && !unblocked
        ? { ineligibleReason: `inferred_blocked_by:${BLOCKER}` }
        : {}),
      statusChanges: statusChanges(n.id, unblocked),
      ...(running
        ? { agentProfile: 'coder', agentBackend: 'claude', lastMessage: 'Reading the orders API.' }
        : {}),
    });
  });

  const audit = NODES.filter((n) => blockersOf(n.id).length > 0).map((n) => {
    const b = blockersOf(n.id);
    const ref = (e: DependencyGraphEdge) => ({
      identifier: e.sourceIdentifier,
      state: e.sourceState,
    });
    return {
      identifier: n.id,
      issueState: state(n.id),
      status: isBlocked(n.id) ? 'blocked' : 'unblocked',
      sources: ['tracker_relation'],
      blockedBy: b.map(ref),
      unresolvedBlockers: b.filter((e) => !e.resolved).map(ref),
      resolvedBlockers: b.filter((e) => e.resolved).map(ref),
      wasBlocked: true,
      firstBlockedAt: ago(180),
      lastAuditedAt: ago(0),
      ...(isBlocked(n.id)
        ? {}
        : { unblockedAt: ago(0), lastTransitionReason: 'all_blockers_terminal' }),
    };
  }) as StateSnapshot['dependencyAudit'];

  const snapshot = studioSnapshot({
    capabilities: ['run_context'],
    maxConcurrentAgents: 4,
    dependencyGraphNodes: nodes,
    dependencyGraphEdges: edges,
    dependencyAudit: audit,
    depsAnalyzerProfile: 'reviewer',
    depsLastAnalyzedAt: ago(25),
    running: [
      ...runningRows(),
      ...(unblocked
        ? [
            {
              ...runningRows()[0],
              identifier: BLOCKED,
              state: 'In Progress',
              sessionId: 'sess-demo-33',
              startedAt: ago(0),
              elapsedMs: 4_000,
              turnCount: 1,
              tokens: 2_900,
            },
          ]
        : []),
    ],
  });
  return {
    snapshot,
    issues: [
      ...ISSUES.filter((i) => ['DEMO-12', 'DEMO-15', 'DEMO-9'].includes(i.identifier)),
      ...issues,
    ],
    logs: {},
  };
}

/** The status changes this session: DEMO-32's run, and DEMO-33 once unblocked. */
function statusChanges(id: string, unblocked: boolean) {
  const worker = {
    source: 'worker_lifecycle',
    profileName: 'coder',
    backend: 'claude',
    workerHost: 'local',
  };
  const rows: TrackerIssue['statusChanges'] = [];
  if (id === BLOCKER) {
    rows.push(
      {
        fromState: 'Backlog',
        toState: 'Todo',
        source: 'automation',
        automationId: 'unblock-backlog-to-todo',
        triggerType: 'blockers_resolved',
        profileName: 'pm',
        backend: 'claude',
        at: ago(150),
      },
      { fromState: 'Todo', toState: 'In Progress', ...worker, at: ago(148) },
      { fromState: 'In Progress', toState: 'In Review', ...worker, at: ago(96) },
    );
    if (unblocked)
      rows.push({
        fromState: 'In Review',
        toState: 'Done',
        source: 'tracker_observed',
        at: ago(0.5),
      });
  }
  if (id === BLOCKED) {
    rows.push({ fromState: 'Backlog', toState: 'Todo', source: 'dashboard', at: ago(140) });
    if (unblocked) rows.push({ fromState: 'Todo', toState: 'In Progress', ...worker, at: ago(0) });
  }
  return rows.reverse();
}

export function depsMocks(api: MockApiHandle): void {
  installIssueData(api, {});
}
