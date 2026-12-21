// Which issues are ready for review in the editor, from what the daemon
// already serves: GET /api/v1/issues (each issue's tracker state, Itervox
// state and branch) and GET /api/v1/state (the tracker's completion state,
// the live runs, and the pull request each finished run left). The rule:
//
//   An issue is ready for review when no agent is on it and none is about to
//   be (no live run; not waiting to retry, waiting on you or resuming; a
//   paused issue counts as resting), its newest pull request, when the
//   daemon knows one, is not merged, closed or reverted, and either
//     - it is in the tracker's completion state (tracker.completion_state,
//       compared as the dashboard's "Ready for review" does, ignoring case),
//     - or its newest pull request is open and the issue is not in another
//       terminal state.
//
// The branch to review is the one the daemon's worker uses
// (workspace.ResolveWorktreeBranch): the tracker's branch name, unless it
// is empty or a default branch, else itervox/<identifier as a slug>. Read
// defensively like the snapshot: a malformed row is dropped. Nothing here
// imports vscode.

type Obj = Record<string, unknown>;

const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;
const str = (v: unknown): string | undefined =>
  typeof v === 'string' && v.trim() !== '' ? v : undefined;
const strs = (v: unknown): string[] => (Array.isArray(v) ? v.flatMap((s) => str(s) ?? []) : []);
const ids = (v: unknown): string[] =>
  Array.isArray(v) ? v.flatMap((r) => str(obj(r)?.identifier) ?? []) : [];

/** One row of GET /api/v1/issues (the parts review reads). */
export interface IssueRow {
  identifier: string;
  title: string;
  /** The tracker state ("In Review"). */
  state: string;
  /** Itervox's state: idle, running, retrying, paused, input_required, pending_input_resume. */
  orchestratorState: string;
  /** The tracker's branch name, when it has one ("" is kept: it means none). */
  branchName?: string;
}

/** The parts of GET /api/v1/state review reads. */
export interface ReviewSnapshot {
  completionState?: string;
  /** The tracker states the daemon picks issues up in (the first is where a review moves one). */
  activeStates: string[];
  terminalStates: string[];
  /** Live runs: the issue and the run's kind (worker, reviewer, automation). */
  running: { identifier: string; kind: string }[];
  retrying: string[];
  paused: string[];
  inputRequired: string[];
  /** Finished runs, newest first as the daemon lists them. */
  history: PastRun[];
  /** Paused issues with a known open pull request. */
  pausedWithPR: Record<string, string>;
  /** What the daemon serves (review_continue: the review can be sent); absent from an older daemon. */
  capabilities?: string[];
}

export interface PastRun {
  identifier: string;
  finishedAt: number;
  prUrl?: string;
  /** open, merged, closed or reverted. */
  prOutcome?: string;
}

/** The rows of a parsed GET /api/v1/issues body, or null when it is not a list. */
export function readIssues(raw: unknown): IssueRow[] | null {
  if (!Array.isArray(raw)) return null;
  const out: IssueRow[] = [];
  for (const item of raw) {
    const o = obj(item);
    const identifier = str(o?.identifier);
    if (!o || !identifier) continue;
    out.push({
      identifier,
      title: typeof o.title === 'string' ? o.title : '',
      state: typeof o.state === 'string' ? o.state : '',
      orchestratorState: typeof o.orchestratorState === 'string' ? o.orchestratorState : '',
      ...(typeof o.branchName === 'string' ? { branchName: o.branchName } : {}),
    });
  }
  return out;
}

/** What review reads of a parsed GET /api/v1/state body, or null when it is not a snapshot. */
export function readReviewSnapshot(raw: unknown): ReviewSnapshot | null {
  const o = obj(raw);
  if (!o || !Array.isArray(o.running)) return null;
  const pausedWithPR: Record<string, string> = {};
  for (const [id, url] of Object.entries(obj(o.pausedWithPR) ?? {})) {
    const u = str(url);
    if (u) pausedWithPR[id] = u;
  }
  return {
    completionState: str(o.completionState),
    activeStates: strs(o.activeStates),
    terminalStates: strs(o.terminalStates),
    running: o.running.flatMap((r) => {
      const row = obj(r);
      const identifier = str(row?.identifier);
      return identifier ? [{ identifier, kind: str(row?.kind) ?? 'worker' }] : [];
    }),
    retrying: ids(o.retrying),
    paused: strs(o.paused),
    inputRequired: ids(o.inputRequired),
    history: Array.isArray(o.history)
      ? o.history.flatMap((h) => {
          const row = obj(h);
          const identifier = str(row?.identifier);
          if (!row || !identifier) return [];
          return [
            {
              identifier,
              finishedAt: Date.parse(str(row.finishedAt) ?? '') || 0,
              prUrl: str(row.prUrl),
              prOutcome: str(row.prOutcome),
            },
          ];
        })
      : [],
    pausedWithPR,
    ...(Array.isArray(o.capabilities) ? { capabilities: strs(o.capabilities) } : {}),
  };
}

/** A pull request the daemon knows for an issue, and what became of it (when it knows). */
export interface PRInfo {
  url: string;
  /** open, merged, closed or reverted; absent when the daemon no longer knows. */
  outcome?: string;
}

/**
 * The issue's newest pull request: the PR of its newest finished run that
 * carried one; for a paused issue with none there, the open PR it was
 * paused with.
 */
export function latestPR(snap: ReviewSnapshot, identifier: string): PRInfo | undefined {
  let best: PastRun | undefined;
  for (const h of snap.history) {
    if (h.identifier !== identifier || !h.prUrl) continue;
    if (!best || h.finishedAt > best.finishedAt) best = h;
  }
  const paused = snap.pausedWithPR[identifier];
  if (best?.prUrl) {
    const outcome = best.prOutcome ?? (paused === best.prUrl ? 'open' : undefined);
    return { url: best.prUrl, ...(outcome ? { outcome } : {}) };
  }
  return paused ? { url: paused, outcome: 'open' } : undefined;
}

/** When the issue's newest run finished (0: none in the daemon's history). */
export function lastFinished(snap: ReviewSnapshot, identifier: string): number {
  let at = 0;
  for (const h of snap.history) if (h.identifier === identifier) at = Math.max(at, h.finishedAt);
  return at;
}

/** Why an issue is ready. */
export type ReadyWhy = 'completion-state' | 'open-pr';

/** Why an issue is not ready. */
export type NotReady =
  /** A run is live. */
  | 'working'
  /** It waits to run again after a failed run. */
  | 'retrying'
  /** Its agent waits on you. */
  | 'waiting'
  /** Its agent is resuming with an answer. */
  | 'resuming'
  /** Itervox is on it in a way this extension does not know (a newer daemon's state). */
  | 'busy'
  /** Its newest pull request is merged, closed or reverted. */
  | 'pr-done'
  /** Not in the completion state, and no open pull request. */
  | 'not-done';

export type Readiness = { ready: true; why: ReadyWhy } | { ready: false; reason: NotReady };

const RESTING = new Set(['', 'idle', 'paused']);
const BUSY: Record<string, NotReady> = {
  running: 'working',
  retrying: 'retrying',
  input_required: 'waiting',
  pending_input_resume: 'resuming',
};

/** Whether `issue` is ready for review (the rule at the top of this file). */
export function readiness(issue: IssueRow, snap: ReviewSnapshot): Readiness {
  if (!RESTING.has(issue.orchestratorState))
    return { ready: false, reason: BUSY[issue.orchestratorState] ?? 'busy' };
  if (snap.running.some((r) => r.identifier === issue.identifier))
    return { ready: false, reason: 'working' };
  if (snap.retrying.includes(issue.identifier)) return { ready: false, reason: 'retrying' };
  if (snap.inputRequired.includes(issue.identifier)) return { ready: false, reason: 'waiting' };
  const pr = latestPR(snap, issue.identifier);
  if (pr?.outcome !== undefined && pr.outcome !== 'open')
    return { ready: false, reason: 'pr-done' };
  const state = issue.state.toLowerCase();
  if (snap.completionState && state === snap.completionState.toLowerCase())
    return { ready: true, why: 'completion-state' };
  const terminal = snap.terminalStates.some((t) => t.toLowerCase() === state);
  if (pr?.outcome === 'open' && !terminal) return { ready: true, why: 'open-pr' };
  return { ready: false, reason: 'not-done' };
}

/** An issue ready for review. */
export interface ReadyIssue {
  identifier: string;
  title: string;
  /** The tracker state. */
  state: string;
  /** The branch its agent pushed (branchFor). */
  branch: string;
  pr?: PRInfo;
  why: ReadyWhy;
  /** When its newest run finished (0: unknown). */
  finishedAt: number;
}

/** The issues ready for review, the most recently finished first. */
export function readyForReview(issues: readonly IssueRow[], snap: ReviewSnapshot): ReadyIssue[] {
  const out: ReadyIssue[] = [];
  for (const issue of issues) {
    const r = readiness(issue, snap);
    if (!r.ready) continue;
    const pr = latestPR(snap, issue.identifier);
    out.push({
      identifier: issue.identifier,
      title: issue.title,
      state: issue.state,
      branch: branchFor(issue.branchName, issue.identifier),
      ...(pr ? { pr } : {}),
      why: r.why,
      finishedAt: lastFinished(snap, issue.identifier),
    });
  }
  return out.sort(
    (a, b) =>
      b.finishedAt - a.finishedAt ||
      (a.identifier < b.identifier ? -1 : a.identifier > b.identifier ? 1 : 0),
  );
}

// Branch names the daemon never uses as an issue's branch
// (workspace.IsDefaultBranch).
const DEFAULT_BRANCHES = new Set(['', 'main', 'master', 'develop', 'HEAD']);

/**
 * The identifier as the daemon slugs it for a branch
 * (workspace.SlugifyIdentifier): lower case, every character that is not
 * a letter or a digit a hyphen, no hyphen at either end and none doubled.
 */
export function slugify(identifier: string): string {
  let s = '';
  for (const ch of identifier.toLowerCase().trim()) s += /[\p{L}\p{Nd}]/u.test(ch) ? ch : '-';
  return s.replace(/^-+|-+$/g, '').replace(/-{2,}/g, '-');
}

/** The branch the daemon's worker uses for an issue (workspace.ResolveWorktreeBranch). */
export function branchFor(branchName: string | undefined, identifier: string): string {
  if (branchName !== undefined && !DEFAULT_BRANCHES.has(branchName)) return branchName;
  return `itervox/${slugify(identifier)}`;
}

/**
 * Remembers the issues ready at the last read and reports the newly ready
 * ones. The first read is a baseline (`first`): what was ready before the
 * editor opened is listed, not announced. An issue that stops being ready
 * is forgotten, so it is new again when it is ready again (after its agent
 * continued with a review, say).
 */
export class ReadyTracker {
  #seen: Set<string> | null = null;

  update<T extends { identifier: string }>(rows: readonly T[]): { first: boolean; fresh: T[] } {
    const first = this.#seen === null;
    const seen = this.#seen ?? new Set<string>();
    const fresh = rows.filter((r) => !seen.has(r.identifier));
    this.#seen = new Set(rows.map((r) => r.identifier));
    return { first, fresh };
  }
}

/** What a not-ready reason says ("its agent is working"). */
export const NOT_READY_TEXT: Record<NotReady, string> = {
  working: 'its agent is working on it',
  retrying: 'it waits to run again',
  waiting: 'its agent waits on you',
  resuming: 'its agent is resuming',
  busy: 'Itervox is on it',
  'pr-done': 'its pull request is merged or closed',
  'not-done': 'it is not done yet',
};
