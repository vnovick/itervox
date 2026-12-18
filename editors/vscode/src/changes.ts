// An issue's changes in your own checkout (the workspace folder that holds
// .itervox/dashboard_url): its branch is fetched from the remote and
// compared with where it left its base branch (the merge base). The base is
// the one the daemon diffs the issue against (GET
// /api/v1/issues/{identifier}/diff: the pull request's base, a stacked
// issue's blocker branch, or the configured base branch), else the remote's
// default branch, else main or master; it is fetched too, so the comparison
// never shows what landed on the base since. Nothing here imports vscode.

import { parseJSON, type DaemonClient } from './client';
import {
  GitError,
  changedFiles,
  checkBranchName,
  checkoutTracking,
  commitOf,
  fetchBranch,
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

/**
 * The base branch the daemon diffs `identifier` against (its diff's
 * `base`, without "origin/"), or undefined when it does not say (no
 * worktree any more, no pull request, an older daemon).
 */
export async function daemonBase(
  client: DaemonClient,
  identifier: string,
): Promise<string | undefined> {
  const res = await client.get(`/api/v1/issues/${encodeURIComponent(identifier)}/diff`);
  if (res?.status !== 200) return undefined;
  const base = (parseJSON(res.body) as { base?: unknown } | null)?.base;
  if (typeof base !== 'string' || base.trim() === '') return undefined;
  return base.trim().replace(/^origin\//, '');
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
export function failureText(f: LoadFailure): string {
  return plainText(failureWords(f), 300);
}

function failureWords(f: LoadFailure): string {
  switch (f.why) {
    case 'no-repo':
      return 'the project folder is not in a git checkout.';
    case 'no-remote':
      return 'your checkout has no remote to fetch the branch from.';
    case 'bad-branch':
      return `its branch name "${f.branch}" is not one git takes, so it was not used.`;
    case 'not-pushed':
      return `its branch ${f.branch} is not on ${f.remote} yet. Review it in the app's or the dashboard's review window.`;
    case 'fetch-failed':
      return `fetching ${f.branch} from ${f.remote} failed${f.detail ? `: ${f.detail}` : '.'}`;
    case 'no-base':
      return `no base branch (${f.tried.join(', ') || 'none found'}) shares history with ${f.branch}.`;
    case 'git':
      return f.detail;
  }
}
