// The issues the "Ready for review" view lists, and each one's changes. The
// list is the issues ready for review (readiness.ts), then any you opened a
// review of by hand (a link, the Floor) or have a draft for, whatever state
// they are in now. An issue's changes are loaded from your checkout
// (changes.ts) when they are first wanted, and again once it had another
// run; in a window on an issue's worktree, that issue's are read in the
// worktree itself (worktree.ts). Each load also notes the worktree the
// daemon names for the issue (Open worktree); a diff the daemon did not
// answer changes nothing known. In a worktree window whose issue the daemon
// has not said yet, nothing is read from the project folder in its place.
// Nothing here imports vscode.

import type { DaemonClient } from './client';
import {
  daemonDiff,
  loadChanges,
  openCheckout,
  type Changes,
  type Checkout,
  type LoadFailure,
  type Loaded,
} from './changes';
import type { Found } from './discovery';
import type { Git } from './git';
import { openWorktreeCheckout, worktreeChanges, type WorktreeIdentity } from './worktree';
import {
  branchFor,
  lastFinished,
  latestPR,
  readiness,
  type IssueRow,
  type NotReady,
  type PRInfo,
  type ReadyWhy,
} from './readiness';
import type { ReviewDraft } from './review';
import type { ReviewState } from './reviewWatcher';

export type FoundDaemon = Extract<Found, { kind: 'found' }>;

/** How many issues' changes are fetched at once. */
export const LOADS_AT_ONCE = 2;

/** A worktree window whose issue the daemon did not say (it did not answer): the loads wait. */
export const UNKNOWN_WORKTREE =
  'the daemon did not say which issue this worktree is (it did not answer). Refresh to ask again.';

/** One issue in the list. */
export interface ReviewEntry {
  identifier: string;
  title: string;
  /** The tracker state ("" when the daemon no longer lists the issue). */
  state: string;
  branch: string;
  pr?: PRInfo;
  /** Why it is ready; absent for an issue listed only because you opened it or have a draft. */
  ready?: ReadyWhy;
  /** Why such an issue is not ready (absent when the daemon no longer lists it). */
  notReady?: NotReady;
  /** When its newest run finished (0: unknown). */
  finishedAt: number;
}

export type LoadState =
  | { kind: 'loading' }
  | { kind: 'loaded'; changes: Changes }
  | { kind: 'failed'; failure: LoadFailure };

export interface ReviewListDeps {
  /** What the review watcher knows. */
  state(): ReviewState;
  /** Finds the daemon when the watcher has not yet. */
  discover(): Promise<Found>;
  drafts(): readonly ReviewDraft[];
  /** The daemon's workspace folder on disk. */
  dir(found: FoundDaemon): string | undefined;
  gitAt(dir: string): Git;
  client(found: FoundDaemon): DaemonClient;
  /** An issue's load started or finished. */
  onLoad(identifier: string): void;
  /**
   * The issue whose worktree this window is on, and that worktree's folder;
   * rejects when this window is a worktree whose issue the daemon did not say.
   */
  worktreeOf?(found: FoundDaemon): Promise<WorktreeIdentity | undefined>;
}

interface Slot {
  key: string;
  state: LoadState;
  done: Promise<LoadState>;
}

/** What makes a loaded review out of date: another branch, run or pull request. */
const loadKey = (e: ReviewEntry): string =>
  [e.branch, String(e.finishedAt), e.pr?.url ?? ''].join('\n');

export class ReviewList {
  readonly #deps: ReviewListDeps;
  /** Issues opened by hand: their rows as read then. */
  readonly #opened = new Map<string, IssueRow>();
  readonly #loads = new Map<string, Slot>();
  /** The worktree the daemon named for each issue at its last load. */
  readonly #worktrees = new Map<string, string>();
  #checkout: { dir: string; co: Promise<Loaded<Checkout>> } | undefined;
  #worktreeCo: { dir: string; co: Promise<Loaded<Checkout>> } | undefined;
  /** Loads fetch from the remote: at most LOADS_AT_ONCE run at a time. */
  #busy = 0;
  readonly #waiting: (() => void)[] = [];

  constructor(deps: ReviewListDeps) {
    this.#deps = deps;
  }

  async #slot<T>(fn: () => Promise<T>): Promise<T> {
    if (this.#busy >= LOADS_AT_ONCE) await new Promise<void>((r) => this.#waiting.push(r));
    this.#busy++;
    try {
      return await fn();
    } finally {
      this.#busy--;
      this.#waiting.shift()?.();
    }
  }

  #entryOf(row: IssueRow): ReviewEntry {
    const snap = this.#deps.state().snapshot;
    const pr = snap ? latestPR(snap, row.identifier) : undefined;
    const r = snap ? readiness(row, snap) : undefined;
    return {
      identifier: row.identifier,
      title: row.title,
      state: row.state,
      branch: branchFor(row.branchName, row.identifier),
      ...(pr ? { pr } : {}),
      ...(r?.ready ? { ready: r.why } : r ? { notReady: r.reason } : {}),
      finishedAt: snap ? lastFinished(snap, row.identifier) : 0,
    };
  }

  /** The list: the ready issues (newest first), then the ones opened by hand or with a draft. */
  entries(): ReviewEntry[] {
    const st = this.#deps.state();
    const out: ReviewEntry[] = st.ready.map((r) => ({
      identifier: r.identifier,
      title: r.title,
      state: r.state,
      branch: r.branch,
      ...(r.pr ? { pr: r.pr } : {}),
      ready: r.why,
      finishedAt: r.finishedAt,
    }));
    const listed = new Set(out.map((e) => e.identifier));
    const rowFor = (id: string): IssueRow | undefined =>
      st.issues?.find((r) => r.identifier === id) ?? this.#opened.get(id);
    const add = (id: string, fallback: () => ReviewEntry | undefined) => {
      if (listed.has(id)) return;
      const row = rowFor(id);
      const e = row ? this.#entryOf(row) : fallback();
      if (!e) return;
      listed.add(id);
      out.push(e);
    };
    for (const id of this.#opened.keys()) add(id, () => undefined);
    for (const d of this.#deps.drafts()) {
      add(d.identifier, () => ({
        identifier: d.identifier,
        title: d.title ?? '',
        state: '',
        branch: d.branch ?? branchFor(undefined, d.identifier),
        finishedAt: 0,
      }));
    }
    return out;
  }

  entry(identifier: string): ReviewEntry | undefined {
    return this.entries().find((e) => e.identifier === identifier);
  }

  /** Lists `row`'s issue (opened by hand) even when it is not ready. */
  open(row: IssueRow): void {
    this.#opened.set(row.identifier, row);
  }

  /** The issue's load, when it is for the issue as listed now. */
  loadState(identifier: string): LoadState | undefined {
    const e = this.entry(identifier);
    const slot = this.#loads.get(identifier);
    return e && slot?.key === loadKey(e) ? slot.state : undefined;
  }

  /** Forgets every load (Refresh): the next look fetches again. */
  invalidate(): void {
    this.#loads.clear();
    this.#checkout = undefined;
    this.#worktreeCo = undefined;
  }

  /** The worktree the daemon named for the issue at its last load (unchecked: worktree.ts checks it). */
  worktreePath(identifier: string): string | undefined {
    return this.#worktrees.get(identifier);
  }

  /** Notes the worktree the daemon named for an issue (none: undefined). */
  noteWorktree(identifier: string, path: string | undefined): void {
    if (path) this.#worktrees.set(identifier, path);
    else this.#worktrees.delete(identifier);
  }

  /** The issue's changes: loaded once per run of it, again when `force`. */
  async load(identifier: string, force = false): Promise<LoadState> {
    const e = this.entry(identifier);
    if (!e)
      return { kind: 'failed', failure: { why: 'git', detail: `${identifier} is not listed.` } };
    const key = loadKey(e);
    const slot = this.#loads.get(identifier);
    if (slot && slot.key === key && !force && slot.state.kind !== 'failed') return slot.done;
    const next: Slot = {
      key,
      state: { kind: 'loading' },
      done: this.#slot(() => this.#load(e)).catch(
        (err: unknown): LoadState => ({
          kind: 'failed',
          failure: { why: 'git', detail: String(err) },
        }),
      ),
    };
    this.#loads.set(identifier, next);
    this.#deps.onLoad(identifier);
    const done = await next.done;
    if (this.#loads.get(identifier) === next) {
      next.state = done;
      this.#deps.onLoad(identifier);
    }
    return done;
  }

  /** This window's worktree identity; null when the daemon did not say (the loads wait). */
  async #here(found: FoundDaemon): Promise<WorktreeIdentity | undefined | null> {
    try {
      return await this.#deps.worktreeOf?.(found);
    } catch {
      return null;
    }
  }

  async #load(e: ReviewEntry): Promise<LoadState> {
    const found = await this.#found();
    if (!found)
      return { kind: 'failed', failure: { why: 'git', detail: 'no Itervox daemon found.' } };
    const here = await this.#here(found);
    if (here === null) return { kind: 'failed', failure: { why: 'git', detail: UNKNOWN_WORKTREE } };
    const diff = await daemonDiff(this.#deps.client(found), e.identifier);
    // A diff the daemon did not answer says nothing about the worktree: what was known stays.
    if (diff.ok) this.noteWorktree(e.identifier, diff.worktreePath);
    const base = diff.ok ? diff.base : undefined;
    if (here?.identifier === e.identifier) {
      const co = await this.#openWorktree(here.dir);
      if (!co.ok) return { kind: 'failed', failure: co.failure };
      const res = await worktreeChanges(co.value, e.identifier, base);
      return res.ok
        ? { kind: 'loaded', changes: res.value }
        : { kind: 'failed', failure: res.failure };
    }
    const co = await this.checkout();
    if (!co.ok) return { kind: 'failed', failure: co.failure };
    const res = await loadChanges(co.value, e.identifier, e.branch, base);
    return res.ok
      ? { kind: 'loaded', changes: res.value }
      : { kind: 'failed', failure: res.failure };
  }

  async #openWorktree(dir: string): Promise<Loaded<Checkout>> {
    if (this.#worktreeCo?.dir !== dir)
      this.#worktreeCo = { dir, co: openWorktreeCheckout(this.#deps.gitAt, dir) };
    const co = await this.#worktreeCo.co;
    if (!co.ok && this.#worktreeCo?.dir === dir) this.#worktreeCo = undefined;
    return co;
  }

  /** The checkout an issue's review is read from: its worktree, in a window on it; else yours. */
  async checkoutFor(identifier: string): Promise<Loaded<Checkout>> {
    const found = await this.#found();
    const here = found ? await this.#here(found) : undefined;
    if (here === null) return { ok: false, failure: { why: 'git', detail: UNKNOWN_WORKTREE } };
    return here?.identifier === identifier ? this.#openWorktree(here.dir) : this.checkout();
  }

  async #found(): Promise<FoundDaemon | undefined> {
    const known = this.#deps.state().found;
    if (known.kind === 'found') return known;
    const found = await this.#deps.discover();
    return found.kind === 'found' ? found : undefined;
  }

  /** Your checkout (the daemon's workspace folder's), its remote, and git there. */
  async checkout(): Promise<Loaded<Checkout>> {
    const found = await this.#found();
    const dir = found ? this.#deps.dir(found) : undefined;
    if (!dir) return { ok: false, failure: { why: 'no-repo' } };
    if (this.#checkout?.dir !== dir) {
      this.#checkout = { dir, co: openCheckout(this.#deps.gitAt, dir) };
    }
    const co = await this.#checkout.co;
    if (!co.ok && this.#checkout?.dir === dir) this.#checkout = undefined; // try again next time
    return co;
  }
}
