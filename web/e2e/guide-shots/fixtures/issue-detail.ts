// The issue detail for the agent guides (agent-handoff, cross-review,
// claude-vs-codex-debate, agent-permissions): one issue of the acme/shop
// project, opened with `/?issue=<id>`, and its run context.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES, runningRows } from '../../guide-videos/fixtures/studio';
import type { TrackerIssue } from '../../../src/types/schemas';
import type { MakeSnapshotOverrides } from '../../../src/test/fixtures/snapshots';
import { agentsMocks, agentsSnapshot } from './agents';
import { fixed, runContext } from './common';

/** A scenario whose issue list starts with `issue`. */
export function issueScenario(issue: TrackerIssue, over: MakeSnapshotOverrides = {}): Scenario {
  return {
    snapshot: agentsSnapshot({ running: runningRows(), ...over }),
    issues: [issue, ...ISSUES.filter((i) => i.identifier !== issue.identifier)],
    logs: {},
  };
}

/** Agents mocks plus the issue's `/context` body (null: no run). */
export function issueMocks(
  identifier: string,
  run: Record<string, unknown> | null,
  extra: Record<string, unknown> = {},
) {
  return (api: MockApiHandle) => {
    fixed(api, new RegExp(`/api/v1/issues/${identifier}/context$`), {
      ...runContext({ identifier, run }),
      ...extra,
    });
    agentsMocks(api);
  };
}
