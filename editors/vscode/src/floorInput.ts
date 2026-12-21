// The Floor's input from a state snapshot: who sits at which desk, who waits
// at the help desk or in the lobby. A port of the dashboard's mapping
// (web/src/components/itervox/pixel/floorInput.ts) for a client that reads
// only GET /api/v1/state: without the issue list there are no queued or
// plan-held issues in the lobby, and without the run activity a working
// agent shows as working (not reading, editing, ...) with no sub-agents.
// Unlike the dashboard, the issues ready for your review (the review list,
// readiness.ts) stand at the help desk too, holding their page.

import type { CrewState, FloorAgent, FloorInput } from './floor';
import type { PastRun, RunRow, Snapshot } from './snapshot';

/** Remote rooms shown; the Floor draws at most three. */
export const MAX_HOSTS = 3;

/**
 * The person on the Floor for an issue's run of `kind` ("worker",
 * "reviewer", "automation"): a worker and the reviewer after it are two
 * people, so the worker can carry the page over (the baton) and leave.
 */
export function floorKey(identifier: string, kind = 'worker'): string {
  return `${identifier}:${kind || 'worker'}`;
}

/** Each issue's latest finished run. */
function latestRuns(history: readonly PastRun[]): Map<string, PastRun> {
  const out = new Map<string, PastRun>();
  for (const run of history) {
    const seen = out.get(run.identifier);
    if (!seen || run.finishedAt >= seen.finishedAt) out.set(run.identifier, run);
  }
  return out;
}

/** An issue ready for your review: it stands at the help desk holding its page. */
export interface ReadyPerson {
  identifier: string;
  title: string;
}

export function toFloorInput(snap: Snapshot, ready: readonly ReadyPerson[] = []): FloorInput {
  const fallbackBackend = snap.defaultBackend ?? 'claude';
  const last = latestRuns(snap.history);
  const runs = new Map(snap.running.map((r) => [r.identifier, r]));

  const atDesk = (r: RunRow): FloorAgent => ({
    identifier: r.identifier,
    key: floorKey(r.identifier, r.kind),
    title: r.title ?? r.identifier,
    profile: r.profile ?? 'default',
    backend: r.backend ?? fallbackBackend,
    state: r.kind === 'reviewer' ? 'reviewing' : 'running',
  });

  // Someone not at a desk is who their live run, else their last run, was:
  // the same person (key and face) walks between the desk, the help desk
  // and the lobby.
  const waiting = (
    identifier: string,
    state: CrewState,
    own: { profile?: string; backend?: string } = {},
  ): FloorAgent => {
    const run = runs.get(identifier);
    const prev = last.get(identifier);
    return {
      identifier,
      key: floorKey(identifier, run?.kind ?? prev?.kind),
      title: run?.title ?? prev?.title ?? identifier,
      profile: own.profile ?? run?.profile ?? prev?.profile ?? 'default',
      backend: own.backend ?? run?.backend ?? prev?.backend ?? fallbackBackend,
      state,
    };
  };

  const placed = new Set<string>();
  const place = (identifier: string): boolean => {
    if (placed.has(identifier)) return false;
    placed.add(identifier);
    return true;
  };

  // The help desk first: a held guardrail approval belongs to a run that is
  // still running, and its agent waits at the help desk holding a ticket.
  const help: FloorAgent[] = [];
  for (const e of snap.inputRequired) {
    if (!place(e.identifier)) continue;
    help.push(
      e.guardrailApproval
        ? { ...waiting(e.identifier, 'approval', e), carry: 'ticket' }
        : waiting(e.identifier, 'input', e),
    );
  }
  // Beside them, whoever finished work that waits for your review, holding
  // its page (the review in the editor: reviews.ts). The ready list is read
  // apart from this snapshot: a run or a retry in the snapshot wins.
  const retrying = new Set(snap.retrying.map((r) => r.identifier));
  for (const r of ready) {
    if (runs.has(r.identifier) || retrying.has(r.identifier) || !place(r.identifier)) continue;
    const agent = waiting(r.identifier, 'done');
    const title = agent.title === r.identifier && r.title ? r.title : agent.title;
    help.push({ ...agent, title, carry: 'page' });
  }

  const working = snap.running.filter((r) => place(r.identifier));
  // A room per configured host and per host a run is on (a run waiting at
  // the help desk keeps its room).
  const hosts = [
    ...new Set([
      ...snap.sshHosts,
      ...snap.running.flatMap((r) => (r.workerHost ? [r.workerHost] : [])),
    ]),
  ].slice(0, MAX_HOSTS);

  // The lobby: issues waiting to retry (holding the striped page their
  // failed run left part done) and paused ones.
  const lobby: FloorAgent[] = [];
  for (const r of snap.retrying) {
    if (!place(r.identifier)) continue;
    const agent = waiting(r.identifier, 'retrying');
    lobby.push(r.error ? { ...agent, carry: 'partial' } : agent);
  }
  for (const id of snap.paused) if (place(id)) lobby.push(waiting(id, 'paused'));

  const capacity = snap.maxConcurrentAgents ?? 3;
  return {
    slots: capacity,
    capacity,
    local: working.filter((r) => !r.workerHost).map(atDesk),
    remote: hosts.map((host) => ({
      host,
      agents: working.filter((r) => r.workerHost === host).map(atDesk),
    })),
    help,
    lobby,
  };
}

/**
 * How many people `input` puts at desks, at the help desk waiting on you
 * (help), at the help desk with work to review (review) and in the lobby.
 */
export function headcount(input: FloorInput): {
  working: number;
  help: number;
  review: number;
  lobby: number;
} {
  const review = input.help.filter((a) => a.state === 'done').length;
  return {
    working: input.local.length + input.remote.reduce((n, room) => n + room.agents.length, 0),
    help: input.help.length - review,
    review,
    lobby: input.lobby.length,
  };
}
