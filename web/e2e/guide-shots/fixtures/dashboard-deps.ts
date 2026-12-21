// Dashboard Deps guide (site/src/content/docs/guides/dashboard-deps.mdx):
// the shared order-search graph (fixtures/deps.ts) with the analyzer's
// inferred blocker on DEMO-35 holding it back, and a variant where the
// analyzer also inferred a loop between DEMO-34 and DEMO-35.

import type { Scenario } from '../../fixtures/scenarios';
import type { DependencyGraphEdge } from '../../../src/types/schemas';
import { ago } from '../../guide-videos/fixtures/studio';
import { depsScenario } from './deps';

export const INFERRED_TARGET = 'DEMO-35';

function withEdges(
  base: Scenario,
  edit: (edges: DependencyGraphEdge[]) => DependencyGraphEdge[],
  over: Partial<Scenario['snapshot']> = {},
): Scenario {
  const edges = edit(base.snapshot.dependencyGraphEdges ?? []);
  return { ...base, snapshot: { ...base.snapshot, dependencyGraphEdges: edges, ...over } };
}

/** DEMO-32's inferred edge to DEMO-35 is gating (it holds DEMO-35 back). */
export function gatingScenario(): Scenario {
  return withEdges(depsScenario(), (edges) =>
    edges.map((e) => (e.origin === 'inferred' ? { ...e, gating: true } : e)),
  );
}

/** The analyzer inferred DEMO-34 and DEMO-35 each wait for the other. */
export function inferredCycleScenario(): Scenario {
  const loop = (from: string, to: string, evidence: string): DependencyGraphEdge => ({
    id: `${from}->${to}`,
    sourceIdentifier: from,
    targetIdentifier: to,
    sourceState: from === 'DEMO-34' ? 'Backlog' : 'Todo',
    targetState: to === 'DEMO-34' ? 'Backlog' : 'Todo',
    resolved: false,
    sourceKnown: true,
    origin: 'inferred',
    evidence,
    confidence: 0.74,
    gating: true,
  });
  return withEdges(
    gatingScenario(),
    (edges) => [
      ...edges,
      loop('DEMO-34', 'DEMO-35', 'The mobile screen offers the CSV export.'),
      loop('DEMO-35', 'DEMO-34', 'The export reuses the mobile search filters.'),
    ],
    {
      dependencyCycles: [{ members: ['DEMO-34', 'DEMO-35'], kind: 'inferred', detectedAt: ago(5) }],
    },
  );
}
