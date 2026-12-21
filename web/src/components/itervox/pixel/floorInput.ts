// The Floor's input from itervox data: who sits at which desk, who waits at
// the help desk or in the lobby. The package draws; this decides who is
// where, from the snapshot fields crew mode reads and the issues.

import type { FloorAgent, FloorInput } from '@itervox/pixel-crew';
import type { TrackerIssue } from '../../../types/schemas';
import { helpersFor, type ActivityMap } from './crewActivity';
import { crewBackendFor, crewStateFor, type selectCrewSnap } from './crewState';

export type CrewSnap = ReturnType<typeof selectCrewSnap>;

const MAX_HOSTS = 3;

/**
 * The person on the Floor for an issue's run of `kind` ("worker", "reviewer",
 * "automation"): a worker and the reviewer after it are two people, so the
 * worker can carry the page over (the baton) and leave.
 */
export function floorKey(identifier: string, kind = 'worker'): string {
  return `${identifier}:${kind || 'worker'}`;
}

/** A steering message on an agent's desk: waiting for it, or dropped. */
export type DeskMail = 'queued' | 'dropped';

export function toFloorInput(
  issues: readonly TrackerIssue[],
  snap: CrewSnap | null,
  activity?: ActivityMap,
  mail?: ReadonlyMap<string, DeskMail>,
): FloorInput {
  const byId = new Map(issues.map((i) => [i.identifier, i]));
  const running = snap?.running ?? [];
  const inputs = snap?.inputRequired ?? [];
  const agent = (identifier: string, state?: FloorAgent['state']): FloorAgent => {
    const issue = byId.get(identifier);
    const run = running.find((r) => r.identifier === identifier);
    const input = inputs.find((e) => e.identifier === identifier);
    const desk = mail?.get(identifier);
    return {
      identifier,
      key: floorKey(identifier, state ? 'worker' : run?.kind),
      title: issue?.title ?? identifier,
      profile: run?.profile ?? issue?.agentProfile ?? input?.profile ?? 'default',
      backend: issue ? crewBackendFor(issue, snap) : (run?.backend ?? input?.backend ?? 'claude'),
      state:
        state ??
        crewStateFor(issue ?? { identifier, orchestratorState: 'running' }, snap, activity),
      // Sub-agents are shown at a desk only: a waiting agent has none running.
      helpers: state ? 0 : helpersFor(activity?.get(identifier)),
      // A steering message waits on (or was dropped at) a working agent's desk.
      ...(!state && desk ? { mail: desk } : {}),
    };
  };

  // A run held for an approval is still running, and stands at the help
  // desk with its ticket: one person per run, so it is not at a desk too.
  const atHelpDesk = new Set(inputs.map((e) => e.identifier));
  const seated = running.filter((r) => !atHelpDesk.has(r.identifier));
  const local = seated.filter((r) => !r.workerHost);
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
  // A run that failed left its work part-done: a striped page, held while
  // the issue waits to retry.
  for (const r of snap?.retrying ?? [])
    wait({ ...agent(r.identifier, 'retrying'), ...(r.error ? { carry: 'partial' as const } : {}) });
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
      agents: seated.filter((r) => r.workerHost === host).map((r) => agent(r.identifier)),
    })),
    // A held approval is a ticket in the agent's hand at the help desk.
    help: inputs.map((e) =>
      e.guardrailApproval
        ? { ...agent(e.identifier, 'approval'), carry: 'ticket' as const }
        : agent(e.identifier, 'input'),
    ),
    lobby: waiting,
  };
}
