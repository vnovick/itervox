// An issue's changes in your own checkout (the workspace folder that holds
// .itervox/dashboard_url): its branch is fetched from the remote and
// compared with where it left its base branch (the merge base). The base is
// the one the daemon diffs the issue against (GET
// /api/v1/issues/{identifier}/diff: the pull request's base, a stacked
// issue's blocker branch, or the configured base branch), else the remote's
// default branch, else main or master; it is fetched too, so the comparison
// never shows what landed on the base since. Nothing here imports vscode.

import { errorCode, parseJSON, type DaemonClient } from './client';
import {
  COMMIT_ID,
  GitError,
  changedFiles,
  checkBranchName,
  checkoutTracking,
  commitOf,
  fetchBranch,
  knownRemoteHead,
  mergeBase,
  pickRemote,
  remoteDefaultBranch,
  remotes,
  repoRoot,
  trackingRef,
  type ChangedFile,
  type CheckoutResult,
  type Git,
} from './git';
import { plainText } from './needsYou';

/** Your checkout: its top folder, git there, and the remote the agents push to. */
export interface Checkout {
  root: string;
  git: Git;
  remote: string;
}

/** An issue's branch compared with its base. */
export interface Changes {
  identifier: string;
  branch: string;
  remote: string;
  /** The base branch compared with (its name on the remote). */
  base: string;
  mergeBase: string;
  head: string;
  files: ChangedFile[];
  /**
   * The worktree's folder when this is the issue's worktree read in place
   * (worktree.ts): the head side is then its working tree, not `head`.
   */
  worktree?: string;
  /** Untracked files in the worktree past the listed ones (worktree.ts UNTRACKED_MAX_FILES). */
  notListed?: number;
}

export type LoadFailure =
  /** The folder is not in a git work tree. */
  | { why: 'no-repo' }
  /** The checkout has no remote to fetch from. */
  | { why: 'no-remote' }
  /** The daemon's branch name is not one git takes as written. */
  | { why: 'bad-branch'; branch: string }
  /** The remote has no such branch: not pushed (yet). */
  | { why: 'not-pushed'; branch: string; remote: string }
  /** The fetch failed (detail: what git said). */
  | { why: 'fetch-failed'; branch: string; remote: string; detail: string }
  /** No base branch shares history with it. */
  | { why: 'no-base'; branch: string; tried: string[] }
  /** git is missing, too slow, or failed (detail: what went wrong). */
  | { why: 'git'; detail: string };

export type Loaded<T> = { ok: true; value: T } | { ok: false; failure: LoadFailure };

function gitFailure(err: unknown): { ok: false; failure: LoadFailure } {
  if (err instanceof GitError) return { ok: false, failure: { why: 'git', detail: err.message } };
  throw err;
}

/** The checkout `dir` is in, with the remote to fetch from. */
export async function openCheckout(
  gitAt: (dir: string) => Git,
  dir: string,
): Promise<Loaded<Checkout>> {
  try {
    const root = await repoRoot(gitAt(dir));
    if (!root) return { ok: false, failure: { why: 'no-repo' } };
    const git = gitAt(root);
    const remote = pickRemote(await remotes(git));
    if (!remote) return { ok: false, failure: { why: 'no-remote' } };
    return { ok: true, value: { root, git, remote } };
  } catch (err) {
    return gitFailure(err);
  }
}

/** What the daemon's diff of an issue tells the editor, when it answered. */
export interface DaemonDiff {
  ok: true;
  /** The base branch it diffs against, without "origin/". */
  base?: string;
  /**
   * The issue's worktree on the daemon's host, as the daemon wrote it
   * (check it before use: worktree.ts); undefined: it has none (any more).
   */
  worktreePath?: string;
  /** The pull request's head commit, when the diff is the pull request's (as GitHub has it now). */
  headSha?: string;
}

/** The daemon did not say: no answer, or an error (a timeout, no base branch, no token). */
export interface DaemonDiffFailed {
  ok: false;
  /** The HTTP status; undefined when there was no answer. */
  status?: number;
  /** The error's code, when the daemon gave one ("diff_timeout"). */
  code?: string;
}

/**
 * GET /api/v1/issues/{identifier}/diff: the base branch the daemon diffs
 * the issue against (its `base`, without "origin/"), its worktree's folder
 * (`worktreePath`) and the pull request's head (`headSha`), each undefined
 * when it does not say (no worktree any more, no pull request, an older
 * daemon); 404 no_worktree says the issue has none. Anything else is a
 * failure, which says nothing about the worktree: the caller keeps what it
 * knew. `source` asks for the worktree's own diff rather than the pull
 * request's.
 */
export async function daemonDiff(
  client: DaemonClient,
  identifier: string,
  source?: 'worktree',
): Promise<DaemonDiff | DaemonDiffFailed> {
  const q = source ? `?source=${source}` : '';
  const res = await client.get(`/api/v1/issues/${encodeURIComponent(identifier)}/diff${q}`);
  if (!res) return { ok: false };
  if (res.status === 404 && errorCode(res.body) === 'no_worktree') return { ok: true };
  if (res.status !== 200) {
    const code = errorCode(res.body);
    return { ok: false, status: res.status, ...(code ? { code: plainText(code, 40) } : {}) };
  }
  const o = parseJSON(res.body) as {
    base?: unknown;
    worktreePath?: unknown;
    headSha?: unknown;
  } | null;
  const out: DaemonDiff = { ok: true };
  if (typeof o?.base === 'string' && o.base.trim() !== '')
    out.base = o.base.trim().replace(/^origin\//, '');
  if (typeof o?.worktreePath === 'string' && o.worktreePath !== '')
    out.worktreePath = o.worktreePath;
  if (typeof o?.headSha === 'string' && COMMIT_ID.test(o.headSha)) out.headSha = o.headSha;
  return out;
}

/** What a failed diff says, after "it " (plain text): "did not answer", "answered 504 (diff_timeout)". */
export function diffFailedText(f: DaemonDiffFailed): string {
  if (f.status === undefined) return 'did not answer';
  return `answered ${String(f.status)}${f.code ? ` (${f.code})` : ''}`;
}

/**
 * The base branch the daemon diffs `identifier` against (its diff's
 * `base`, without "origin/"), or undefined when it does not say (no
 * worktree any more, no pull request, an older daemon, no answer).
 */
export async function daemonBase(
  client: DaemonClient,
  identifier: string,
): Promise<string | undefined> {
  const d = await daemonDiff(client, identifier);
  return d.ok ? d.base : undefined;
}

/** The base branches to try, best first, each a name git takes. */
export async function baseCandidates(
  co: Checkout,
  branch: string,
  hint?: string,
): Promise<string[]> {
  const names = [hint, await remoteDefaultBranch(co.git, co.remote), 'main', 'master'];
  const out: string[] = [];
  for (const n of names) {
    if (!n || n === branch || out.includes(n)) continue;
    if (await checkBranchName(co.git, n)) out.push(n);
  }
  return out;
}

/**
 * The base branches to try in a worktree, best first, without asking the
 * remote anything: the hint, the remote's default branch as the checkout
 * last saw it, main, master.
 */
export async function baseCandidatesLocal(
  co: Checkout,
  branch: string,
  hint?: string,
): Promise<string[]> {
  const known = co.remote ? await knownRemoteHead(co.git, co.remote) : null;
  const names = [hint, known, 'main', 'master'];
  const out: string[] = [];
  for (const n of names) {
    if (!n || n === branch || out.includes(n)) continue;
    if (await checkBranchName(co.git, n)) out.push(n);
  }
  return out;
}

/** Fetches `branch` and compares it with its base. */
export async function loadChanges(
  co: Checkout,
  identifier: string,
  branch: string,
  baseHint?: string,
): Promise<Loaded<Changes>> {
  try {
    if (!(await checkBranchName(co.git, branch)))
      return { ok: false, failure: { why: 'bad-branch', branch } };
    const fetched = await fetchBranch(co.git, co.remote, branch);
    if (!fetched.ok) {
      return {
        ok: false,
        failure: fetched.missing
          ? { why: 'not-pushed', branch, remote: co.remote }
          : { why: 'fetch-failed', branch, remote: co.remote, detail: fetched.detail },
      };
    }
    const head = await commitOf(co.git, trackingRef(co.remote, branch));
    if (!head) {
      return {
        ok: false,
        failure: { why: 'fetch-failed', branch, remote: co.remote, detail: 'no commit fetched' },
      };
    }
    const tried = await baseCandidates(co, branch, baseHint);
    for (const base of tried) {
      if (!(await fetchBranch(co.git, co.remote, base)).ok) continue;
      const tip = await commitOf(co.git, trackingRef(co.remote, base));
      const mb = tip ? await mergeBase(co.git, tip, head) : null;
      if (!mb) continue;
      const files = await changedFiles(co.git, mb, head);
      return {
        ok: true,
        value: { identifier, branch, remote: co.remote, base, mergeBase: mb, head, files },
      };
    }
    return { ok: false, failure: { why: 'no-base', branch, tried } };
  } catch (err) {
    return gitFailure(err);
  }
}

/** Fetches `branch` again and checks it out as a local branch tracking the remote's. */
export async function checkoutBranch(
  co: Checkout,
  branch: string,
): Promise<Loaded<CheckoutResult>> {
  try {
    if (!(await checkBranchName(co.git, branch)))
      return { ok: false, failure: { why: 'bad-branch', branch } };
    const fetched = await fetchBranch(co.git, co.remote, branch);
    if (!fetched.ok) {
      return {
        ok: false,
        failure: fetched.missing
          ? { why: 'not-pushed', branch, remote: co.remote }
          : { why: 'fetch-failed', branch, remote: co.remote, detail: fetched.detail },
      };
    }
    return { ok: true, value: await checkoutTracking(co.git, co.remote, branch) };
  } catch (err) {
    return gitFailure(err);
  }
}

/** A load failure in a few words (a quick pick's placeholder). */
export function failureShort(f: LoadFailure): string {
  switch (f.why) {
    case 'no-repo':
      return 'no git checkout here';
    case 'no-remote':
      return 'your checkout has no remote';
    case 'bad-branch':
      return 'its branch name is not usable';
    case 'not-pushed':
      return plainText(`the branch is not on ${f.remote} yet`, 120);
    case 'fetch-failed':
      return 'fetching the branch failed';
    case 'no-base':
      return 'no base branch to compare with';
    case 'git':
      return 'git failed';
  }
}

/** What a load failure says, after "<ID>: " (plain text: it can hold the daemon's branch name). */
export function failureText(f: LoadFailure, worktree = false): string {
  return plainText(failureWords(f, worktree), 300);
}

/** `worktree`: the issue's worktree is on this machine (Open worktree reviews it there). */
function failureWords(f: LoadFailure, worktree: boolean): string {
  switch (f.why) {
    case 'no-repo':
      return 'the project folder is not in a git checkout.';
    case 'no-remote':
      return 'your checkout has no remote to fetch the branch from.';
    case 'bad-branch':
      return `its branch name "${f.branch}" is not one git takes, so it was not used.`;
    case 'not-pushed':
      return worktree
        ? `its branch is not on ${f.remote} yet: open its worktree to review it where its agent worked.`
        : `its branch ${f.branch} is not on ${f.remote} yet. Review it in the app's or the dashboard's review window.`;
    case 'fetch-failed':
      return `fetching ${f.branch} from ${f.remote} failed${f.detail ? `: ${f.detail}` : '.'}`;
    case 'no-base':
      return `no base branch (${f.tried.join(', ') || 'none found'}) shares history with ${f.branch}.`;
    case 'git':
      return f.detail;
  }
}
