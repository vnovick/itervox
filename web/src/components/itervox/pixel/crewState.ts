// Which crew state an issue shows, from data the dashboard already has: the
// snapshot's running rows, input-required entries, paused and retrying
// lists, the issue's own orchestrator state and ineligible reason, and
// what each running run is doing (crewActivity.ts).

import type { StateSnapshot, TrackerIssue } from '../../../types/schemas';
import type { CrewState } from '@itervox/pixel-crew';
import { activityFor, type ActivityMap } from './crewActivity';

type IssueLike = Pick<
  TrackerIssue,
  'identifier' | 'orchestratorState' | 'ineligibleReason' | 'agentProfile' | 'agentBackend'
>;
type SnapLike = Pick<StateSnapshot, 'running' | 'retrying' | 'paused'> &
  Partial<Pick<StateSnapshot, 'inputRequired'>>;

/**
 * An issue's crew state. A running worker shows its activity when `activity`
 * has its run, else `running` (working, activity not known yet).
 */
export function crewStateFor(
  issue: IssueLike,
  snap: SnapLike | null,
  activity?: ActivityMap,
): CrewState {
  const id = issue.identifier;
  const input = snap?.inputRequired?.find((e) => e.identifier === id);
  if (input) return input.guardrailApproval ? 'approval' : 'input';
  const run = snap?.running.find((r) => r.identifier === id);
  if (run) {
    if (run.kind === 'reviewer') return 'reviewing';
    return activityFor(activity?.get(id)) ?? 'running';
  }
  if (snap?.paused.includes(id)) return 'paused';
  if (snap?.retrying.some((r) => r.identifier === id)) return 'retrying';
  switch (issue.orchestratorState) {
    case 'running':
      return 'running';
    case 'retrying':
      return 'retrying';
    case 'paused':
      return 'paused';
    case 'input_required':
    case 'pending_input_resume':
      return 'input';
  }
  if (issue.ineligibleReason === 'plan_required') return 'plan';
  if (issue.ineligibleReason) return 'queued';
  return 'idle';
}

/** The backend a person's visor shows: the live run's, else the issue's. */
export function crewBackendFor(
  issue: IssueLike,
  snap: SnapLike | null,
  fallback = 'claude',
): string {
  const run = snap?.running.find((r) => r.identifier === issue.identifier);
  const input = snap?.inputRequired?.find((e) => e.identifier === issue.identifier);
  return run?.backend ?? input?.backend ?? issue.agentBackend ?? fallback;
}

/** The snapshot fields crew mode reads, for one shallow selector. */
export function selectCrewSnap(s: {
  snapshot: Pick<
    StateSnapshot,
    'running' | 'retrying' | 'paused' | 'inputRequired' | 'maxConcurrentAgents' | 'sshHosts'
  > | null;
}) {
  const snap = s.snapshot;
  return {
    running: snap?.running ?? EMPTY,
    retrying: snap?.retrying ?? EMPTY,
    paused: snap?.paused ?? EMPTY,
    inputRequired: snap?.inputRequired ?? EMPTY,
    maxConcurrentAgents: snap?.maxConcurrentAgents ?? 0,
    sshHosts: snap?.sshHosts ?? EMPTY,
    loaded: snap !== null,
  };
}
const EMPTY: never[] = [];
