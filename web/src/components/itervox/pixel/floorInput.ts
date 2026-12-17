// The Floor's input from itervox data: who sits at which desk, who waits at
// the help desk or in the lobby. The package draws; this decides who is
// where, from the snapshot fields crew mode reads and the issues.

import type { FloorAgent, FloorInput } from '@itervox/pixel-crew';
import type { TrackerIssue } from '../../../types/schemas';
import { helpersFor, type ActivityMap } from './crewActivity';
import { crewBackendFor, crewStateFor, type selectCrewSnap } from './crewState';

export type CrewSnap = ReturnType<typeof selectCrewSnap>;

const MAX_HOSTS = 3;

export function toFloorInput(
  issues: readonly TrackerIssue[],
  snap: CrewSnap | null,
  activity?: ActivityMap,
): FloorInput {
  const byId = new Map(issues.map((i) => [i.identifier, i]));
  const running = snap?.running ?? [];
  const inputs = snap?.inputRequired ?? [];
  const agent = (identifier: string, state?: FloorAgent['state']): FloorAgent => {
    const issue = byId.get(identifier);
    const run = running.find((r) => r.identifier === identifier);
    const input = inputs.find((e) => e.identifier === identifier);
    return {
      identifier,
      title: issue?.title ?? identifier,
      profile: run?.profile ?? issue?.agentProfile ?? input?.profile ?? 'default',
      backend: issue ? crewBackendFor(issue, snap) : (run?.backend ?? input?.backend ?? 'claude'),
      state:
        state ??
        crewStateFor(issue ?? { identifier, orchestratorState: 'running' }, snap, activity),
      // Sub-agents are shown at a desk only: a waiting agent has none running.
      helpers: state ? 0 : helpersFor(activity?.get(identifier)),
    };
  };

  const local = running.filter((r) => !r.workerHost);
  const hosts = [
    ...new Set([
      ...(snap?.sshHosts ?? []).map((h) => h.host),
      ...running.flatMap((r) => (r.workerHost ? [r.workerHost] : [])),
    ]),
  ].slice(0, MAX_HOSTS);
  const capacity = snap?.maxConcurrentAgents ?? 3;

  const waiting: FloorAgent[] = [];
  const seen = new Set<string>();
  const wait = (a: FloorAgent) => {
    if (seen.has(a.identifier)) return;
    seen.add(a.identifier);
    waiting.push(a);
  };
  for (const r of snap?.retrying ?? []) wait(agent(r.identifier, 'retrying'));
  for (const id of snap?.paused ?? []) wait(agent(id, 'paused'));
  for (const issue of issues) {
    const id = issue.identifier;
    if (seen.has(id) || inputs.some((e) => e.identifier === id)) continue;
    if (running.some((r) => r.identifier === id)) continue;
    const st = crewStateFor(issue, snap);
    if (st === 'plan' || st === 'queued') wait(agent(id, st));
  }

  return {
    slots: capacity,
    capacity,
    local: local.map((r) => agent(r.identifier)),
    remote: hosts.map((host) => ({
      host,
      agents: running.filter((r) => r.workerHost === host).map((r) => agent(r.identifier)),
    })),
    help: inputs.map((e) => agent(e.identifier, e.guardrailApproval ? 'approval' : 'input')),
    lobby: waiting,
  };
}
