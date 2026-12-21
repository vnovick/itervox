// The ready-for-review list, read in the background while something shows
// it (the status bar, the notifications, the Ready for review view, the
// Floor): GET /api/v1/state when poked (the summary changed) and once a
// minute, and GET /api/v1/issues, which asks the tracker, only when the
// state's runs, retries, pauses, waits or pull requests changed, or every
// five minutes. Nothing here imports vscode.

import { daemonClient, parseJSON, type DaemonClient } from './client';
import type { Found } from './discovery';
import {
  readIssues,
  readReviewSnapshot,
  readyForReview,
  type IssueRow,
  type ReadyIssue,
  type ReviewSnapshot,
} from './readiness';
import {
  apiError,
  statusForDiscovery,
  statusForHttp,
  statusNotASnapshot,
  statusUnreachable,
  type Status,
} from './status';

/** How often the state is read while the list is wanted (ms). */
export const REVIEW_MS = 60_000;
/** How long an issue list is used before it is read again (ms). */
export const ISSUES_MAX_AGE_MS = 5 * 60_000;
/** How soon after a poke the state is read (ms). */
export const POKE_MS = 500;
/**
 * After runs start or stop, how long the issue list is read again on every
 * state read (ms): the daemon moves an issue in the tracker a few seconds
 * after its run ends (its tracker writes are batched), so the first list
 * can still show it where it was.
 */
export const SETTLE_MS = 30_000;
/** How often the state is read during that time (ms). */
export const SETTLE_STEP_MS = 5_000;

export interface ReviewState {
  /** The daemon and token found (holds the token: never log it). */
  found: Found;
  snapshot?: ReviewSnapshot;
  issues?: IssueRow[];
  /** The issues ready for review; the last known list while the daemon cannot be read. */
  ready: ReadyIssue[];
  /** Why the list may be out of date (no daemon, a refused token, a failed read). */
  problem?: Status;
}

export interface ReviewWatcherDeps {
  /** Finds the daemon and the token, again on every read. */
  discover(): Promise<Found>;
  /** A new state (only when what it shows changed). */
  onChange(state: ReviewState): void;
  fetch?: typeof fetch;
  intervalMs?: number;
  issuesMaxAgeMs?: number;
  pokeMs?: number;
  settleMs?: number;
  settleStepMs?: number;
  now?: () => number;
  /** A line for the output channel (never a token). */
  log?: (line: string) => void;
}

const sorted = (a: readonly string[]): string[] => [...a].sort();

/** What, in the state, can change which issues are ready (so the issue list is read again). */
export function activityKey(s: ReviewSnapshot): string {
  return JSON.stringify({
    running: sorted(s.running.map((r) => `${r.identifier}:${r.kind}`)),
    retrying: sorted(s.retrying),
    paused: sorted(s.paused),
    input: sorted(s.inputRequired),
    runs: sorted(
      s.history.map((h) => `${h.identifier}|${String(h.finishedAt)}|${h.prOutcome ?? ''}`),
    ),
    pausedWithPR: Object.entries(s.pausedWithPR).sort(),
    completion: s.completionState ?? '',
    terminal: s.terminalStates,
  });
}

function issuesProblem(status: number, body: string): Status {
  const err = apiError(body);
  return {
    level: 'warn',
    text: `The daemon could not list the issues (${String(status)}${err.message ? `: ${err.message}` : ''}).`,
    hint: 'The list is read again when runs start or stop, and every few minutes.',
  };
}

export class ReviewWatcher {
  readonly #deps: ReviewWatcherDeps;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #running = false;
  #inflight: Promise<void> | undefined;
  /** Poked or refreshed while a read was in flight: read again soon after. */
  #again = false;
  /** The next read reads the issue list whatever the state says. */
  #force = false;
  /** Bumped by stop() and refresh(): a read from before changes nothing. */
  #gen = 0;
  #who = '';
  #client: DaemonClient | undefined;
  #issues: IssueRow[] | undefined;
  #issuesAt = 0;
  #key = '';
  /** Until when the issue list is read on every state read (after a change). */
  #settleUntil = 0;
  #fingerprint = '';
  state: ReviewState = { found: { kind: 'no-folder' }, ready: [] };

  constructor(deps: ReviewWatcherDeps) {
    this.#deps = deps;
  }

  get running(): boolean {
    return this.#running;
  }

  /** Reads now and then on a timer until stop(). */
  start(): void {
    if (this.#running) return;
    this.#running = true;
    this.#schedule(0);
  }

  stop(): void {
    this.#running = false;
    this.#gen++;
    clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#client?.abort();
  }

  /** Something changed (the summary): reads the state soon. */
  poke(): void {
    if (!this.#running) return;
    if (this.#inflight) this.#again = true;
    else this.#schedule(this.#deps.pokeMs ?? POKE_MS);
  }

  /** Reads everything again now: a token was stored or removed, or Refresh. */
  refresh(): void {
    this.#who = '';
    this.#force = true;
    if (!this.#running) return;
    if (this.#inflight) this.#again = true;
    else this.#schedule(0);
  }

  /** One read now, the issue list included, after any read in flight; for a command that needs the list. */
  async readNow(): Promise<ReviewState> {
    await this.#inflight;
    await this.poll(true);
    return this.state;
  }

  /** One read. Exposed for the tests. */
  async poll(force = false): Promise<void> {
    const gen = this.#gen;
    const live = () => gen === this.#gen;
    const found = await this.#deps.discover();
    if (!live()) return;
    if (found.kind !== 'found') {
      this.#forget();
      this.#set({ found, ready: [], problem: statusForDiscovery(found) });
      return;
    }
    const who = `${found.base}\n${found.token}`;
    if (who !== this.#who || !this.#client) {
      this.#forget();
      this.#who = who;
      this.#client = daemonClient(found.base, found.token, this.#deps.fetch);
    }
    const client = this.#client;
    const keep = {
      found,
      ready: this.state.ready,
      ...(this.state.snapshot ? { snapshot: this.state.snapshot } : {}),
      ...(this.#issues ? { issues: this.#issues } : {}),
    };
    const res = await client.get('/api/v1/state');
    if (!live()) return;
    if (!res || res.status !== 200) {
      this.#set({
        ...keep,
        problem: res
          ? statusForHttp(
              found.base,
              res.status,
              apiError(res.body),
              found.tokenFrom,
              found.unreadable,
            )
          : statusUnreachable(found.base),
      });
      return;
    }
    const snapshot = readReviewSnapshot(parseJSON(res.body));
    if (!snapshot) {
      this.#set({ ...keep, problem: statusNotASnapshot(found.base) });
      return;
    }
    const key = activityKey(snapshot);
    const now = this.#deps.now?.() ?? Date.now();
    const old =
      !this.#issues || now - this.#issuesAt > (this.#deps.issuesMaxAgeMs ?? ISSUES_MAX_AGE_MS);
    const changed = key !== this.#key;
    // A change after the first read: keep reading the list for a while, so
    // a tracker move that lags the run (the daemon batches its writes) is
    // seen in seconds, not at the next five-minute read.
    if (changed && this.#key !== '') this.#settleUntil = now + (this.#deps.settleMs ?? SETTLE_MS);
    let problem: Status | undefined;
    if (force || old || changed || now < this.#settleUntil) {
      const list = await client.get('/api/v1/issues');
      if (!live()) return;
      const rows = list?.status === 200 ? readIssues(parseJSON(list.body)) : null;
      if (rows) {
        this.#issues = rows;
        this.#issuesAt = now;
        this.#key = key;
      } else if (!list) problem = statusUnreachable(found.base);
      else if (list.status === 401 || list.status === 403)
        problem = statusForHttp(
          found.base,
          list.status,
          apiError(list.body),
          found.tokenFrom,
          found.unreadable,
        );
      else problem = issuesProblem(list.status, list.status === 200 ? '' : list.body);
    }
    const issues = this.#issues;
    this.#set({
      found,
      snapshot,
      ...(issues ? { issues } : {}),
      ready: issues ? readyForReview(issues, snapshot) : this.state.ready,
      ...(problem ? { problem } : {}),
    });
  }

  #forget(): void {
    this.#client?.abort();
    this.#client = undefined;
    this.#issues = undefined;
    this.#issuesAt = 0;
    this.#key = '';
    this.#settleUntil = 0;
    this.#who = '';
  }

  #set(state: ReviewState): void {
    this.state = state;
    // Compared only, never logged: `found` holds the token.
    const fingerprint = JSON.stringify({
      found: state.found,
      ready: state.ready,
      problem: state.problem,
      active: state.snapshot?.activeStates,
      running: state.snapshot?.running,
    });
    if (fingerprint === this.#fingerprint) return;
    this.#fingerprint = fingerprint;
    if (state.problem)
      this.#deps.log?.(`review list: ${state.problem.text} ${state.problem.hint ?? ''}`.trim());
    this.#deps.onChange(state);
  }

  #schedule(ms: number): void {
    clearTimeout(this.#timer);
    const gen = this.#gen;
    this.#timer = setTimeout(() => {
      if (!this.#running || gen !== this.#gen) return;
      const force = this.#force;
      this.#force = false;
      const read = this.poll(force).catch((err: unknown) => {
        this.#deps.log?.(`review list read failed: ${String(err)}`);
      });
      this.#inflight = read;
      void read.finally(() => {
        if (this.#inflight === read) this.#inflight = undefined;
        if (!this.#running || gen !== this.#gen) return;
        const again = this.#again;
        this.#again = false;
        const settling = (this.#deps.now?.() ?? Date.now()) < this.#settleUntil;
        this.#schedule(
          again
            ? (this.#deps.pokeMs ?? POKE_MS)
            : settling
              ? (this.#deps.settleStepMs ?? SETTLE_STEP_MS)
              : (this.#deps.intervalMs ?? REVIEW_MS),
        );
      });
    }, ms);
  }
}
