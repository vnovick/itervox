// Stacked pull requests guide (site/src/content/docs/guides/stacked-prs.mdx):
// the shared order-search graph (fixtures/deps.ts) with stacked PRs on.
// DEMO-32 is in review, so DEMO-33 (whose only live blocker it is) already
// runs on DEMO-32's branch; the graph still shows DEMO-32 as its blocker,
// because it has not landed.

import type { Scenario } from '../../fixtures/scenarios';
import { ago, runningRows } from '../../guide-videos/fixtures/studio';
import { BLOCKED, depsScenario } from './deps';

export function stackedScenario(): Scenario {
  const base = depsScenario('In Review');
  const snap = base.snapshot;
  return {
    ...base,
    snapshot: {
      ...snap,
      dependencyGraphNodes: (snap.dependencyGraphNodes ?? []).map((n) =>
        n.identifier === BLOCKED ? { ...n, state: 'In Progress', running: true } : n,
      ),
      dependencyGraphEdges: (snap.dependencyGraphEdges ?? []).map((e) =>
        e.targetIdentifier === BLOCKED ? { ...e, targetState: 'In Progress' } : e,
      ),
      running: [
        ...snap.running,
        {
          ...runningRows()[0],
          identifier: BLOCKED,
          state: 'In Progress',
          sessionId: 'sess-demo-33',
          startedAt: ago(6),
          elapsedMs: 6 * 60_000,
          turnCount: 3,
          tokens: 14_200,
        },
      ],
    },
    issues: base.issues.map((i) => {
      if (i.identifier !== BLOCKED) return i;
      return {
        ...i,
        // Admitted: its only live blocker is in review (undefined drops out
        // of the served JSON).
        ineligibleReason: undefined,
        state: 'In Progress',
        orchestratorState: 'running',
        branchName: 'itervox/demo-33',
        agentProfile: 'coder',
        agentBackend: 'claude',
        lastMessage: 'Wiring the search box to GET /admin/orders?q=.',
      };
    }),
  };
}
