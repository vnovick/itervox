// The git CLI in your own checkout, for review in the editor. Every command
// runs with execFile and an args array, never a shell; with the variables
// that make git pick another repository removed (the daemon's gitexec does
// the same); with no terminal prompt; and with a time limit. A name that
// comes from the daemon (a branch, a base branch) reaches git only after
// `git check-ref-format --branch` accepted it and printed it back unchanged,
// and never when it starts with "-". Paths come from git's own -z output and
// reach git as literal pathspecs (--literal-pathspecs) or after a revision
// (`<sha>:<path>`), never as an option.

import { execFile } from 'node:child_process';

/** How long one git command may take (ms). */
export const GIT_MS = 20_000;
/** How long a command that talks to the remote may take (ms). */
export const FETCH_MS = 90_000;
/** The most one command may print (bytes). */
export const GIT_MAX_BYTES = 32 * 1024 * 1024;

export interface GitResult {
  /** The exit code (0: success). */
  code: number;
  stdout: Buffer;
  stderr: string;
}

export interface GitOptions {
  timeoutMs?: number;
  maxBytes?: number;
}

/** Runs git with `args` in one directory. */
export type Git = (args: readonly string[], opts?: GitOptions) => Promise<GitResult>;

/** git could not be run, or did not finish (not a non-zero exit, which is a GitResult). */
export class GitError extends Error {
  constructor(
    readonly why: 'missing' | 'timeout' | 'too-big' | 'failed',
    message: string,
  ) {
    super(message);
    this.name = 'GitError';
  }
}

// The variables that make git operate on another repository than the one
// found from the working directory (internal/gitexec's list).
const REPO_VARS = new Set([
  'GIT_ALTERNATE_OBJECT_DIRECTORIES',
  'GIT_CONFIG',
  'GIT_CONFIG_PARAMETERS',
  'GIT_CONFIG_COUNT',
  'GIT_OBJECT_DIRECTORY',
  'GIT_DIR',
  'GIT_WORK_TREE',
  'GIT_IMPLICIT_WORK_TREE',
  'GIT_GRAFT_FILE',
  'GIT_INDEX_FILE',
  'GIT_NO_REPLACE_OBJECTS',
  'GIT_REPLACE_REF_BASE',
  'GIT_PREFIX',
  'GIT_SHALLOW_FILE',
  'GIT_COMMON_DIR',
  'GIT_CEILING_DIRECTORIES',
  'GIT_DISCOVERY_ACROSS_FILESYSTEM',
  'GIT_NAMESPACE',
  'GIT_INDEX_VERSION',
  'GIT_ATTR_SOURCE',
  'GIT_QUARANTINE_PATH',
]);
const REPO_VAR_PREFIXES = ['GIT_CONFIG_KEY_', 'GIT_CONFIG_VALUE_'];

/** `env` for git: the repository-selecting variables removed, no terminal prompt. */
export function gitEnv(env: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const out: NodeJS.ProcessEnv = {};
  for (const [k, v] of Object.entries(env)) {
    const key = k.toUpperCase();
    if (REPO_VARS.has(key) || REPO_VAR_PREFIXES.some((p) => key.startsWith(p))) continue;
    out[k] = v;
  }
  out.GIT_TERMINAL_PROMPT = '0';
  out.GIT_OPTIONAL_LOCKS = '0';
  return out;
}

/** git in `cwd`. */
export function gitIn(cwd: string, opts: { bin?: string; env?: NodeJS.ProcessEnv } = {}): Git {
  const env = gitEnv(opts.env ?? process.env);
  const bin = opts.bin ?? 'git';
  return (args, o = {}) =>
    new Promise((resolve, reject) => {
      const child = execFile(
        bin,
        [...args],
        {
          cwd,
          env,
          encoding: 'buffer',
          maxBuffer: o.maxBytes ?? GIT_MAX_BYTES,
          timeout: o.timeoutMs ?? GIT_MS,
          windowsHide: true,
        },
        (err, stdout, stderr) => {
          if (err && typeof err.code !== 'number') {
            if (err.code === 'ENOENT') reject(new GitError('missing', 'git is not installed'));
            else if (err.code === 'ERR_CHILD_PROCESS_STDIO_MAXBUFFER')
              reject(new GitError('too-big', `git ${args[0] ?? ''} printed too much`));
            else if (err.killed)
              reject(new GitError('timeout', `git ${args[0] ?? ''} did not finish in time`));
            else reject(new GitError('failed', `git ${args[0] ?? ''} failed`));
            return;
          }
          resolve({
            code: err ? Number(err.code) : 0,
            stdout,
            stderr: stderr.toString('utf8'),
          });
        },
      );
      child.stdin?.end();
    });
}

const out = (r: GitResult): string => r.stdout.toString('utf8').trim();

/**
 * The first line git wrote to stderr, without its "fatal: " or "error: "
 * prefix, any user name or password in a URL, and anything past 200
 * characters.
 */
export function gitSaid(r: GitResult): string {
  const line =
    r.stderr
      .split(/\r?\n/)
      .map((l) => l.trim())
      .find((l) => l !== '') ?? '';
  return line
    .replace(/^(fatal|error):\s*/i, '')
    .replace(/([a-z][a-z0-9+.-]*:\/\/)[^/@\s]*@/gi, '$1')
    .slice(0, 200);
}

/** A commit id as git prints it (SHA-1 or SHA-256). */
export const COMMIT_ID = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;

/** What a ref name from the daemon must at least look like before git is asked about it. */
export function plausibleRefName(name: string): boolean {
  return (
    name !== '' &&
    name.length <= 255 &&
    !name.startsWith('-') &&
    // eslint-disable-next-line no-control-regex
    !/[\u0000-\u001f\u007f]/.test(name)
  );
}

/**
 * Whether `name` is a branch name git takes as written: not starting with
 * "-", and `git check-ref-format --branch` accepts it and prints it back
 * unchanged (it would turn "@{-1}" into another branch's name).
 */
export async function checkBranchName(git: Git, name: string): Promise<boolean> {
  if (!plausibleRefName(name)) return false;
  const r = await git(['check-ref-format', '--branch', name]);
  return r.code === 0 && r.stdout.toString('utf8').replace(/\r?\n$/, '') === name;
}

/** A remote's name as `git remote` prints it, safe as an argument. */
export function plausibleRemoteName(name: string): boolean {
  return /^[A-Za-z0-9_][A-Za-z0-9._/-]{0,99}$/.test(name) && !name.includes('..');
}

/** The top of the work tree `git` runs in, or null when it is not in one. */
export async function repoRoot(git: Git): Promise<string | null> {
  const r = await git(['rev-parse', '--show-toplevel']);
  return r.code === 0 && out(r) !== '' ? out(r) : null;
}

/** The checkout's remotes, as `git remote` lists them. */
export async function remotes(git: Git): Promise<string[]> {
  const r = await git(['remote']);
  if (r.code !== 0) return [];
  return out(r)
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(plausibleRemoteName);
}

/** The remote the agents push to: "origin", else the only (or first) one. */
export function pickRemote(names: readonly string[]): string | undefined {
  return names.includes('origin') ? 'origin' : names[0];
}

/** The remote-tracking ref of `branch` on `remote`. */
export const trackingRef = (remote: string, branch: string): string =>
  `refs/remotes/${remote}/${branch}`;

export type FetchResult = { ok: true } | { ok: false; missing: boolean; detail: string };

/**
 * Fetches `branch` from `remote` into its remote-tracking ref. When that
 * fails, `missing` says whether the remote has no such branch (ls-remote
 * finds none) or the fetch failed for another reason (detail: what git said).
 * `branch` must have passed checkBranchName.
 */
export async function fetchBranch(git: Git, remote: string, branch: string): Promise<FetchResult> {
  const r = await git(
    [
      'fetch',
      '--no-tags',
      '--quiet',
      remote,
      `+refs/heads/${branch}:${trackingRef(remote, branch)}`,
    ],
    { timeoutMs: FETCH_MS },
  );
  if (r.code === 0) return { ok: true };
  const ls = await git(['ls-remote', '--exit-code', '--heads', remote, `refs/heads/${branch}`], {
    timeoutMs: FETCH_MS,
  });
  return { ok: false, missing: ls.code === 2, detail: gitSaid(r) };
}

/** The commit `ref` names, or null when it names none. */
export async function commitOf(git: Git, ref: string): Promise<string | null> {
  const r = await git(['rev-parse', '--verify', '--quiet', `${ref}^{commit}`]);
  const sha = out(r);
  return r.code === 0 && COMMIT_ID.test(sha) ? sha : null;
}

/** The remote's default branch as this checkout last saw it (refs/remotes/<remote>/HEAD), or null; asks nothing of the remote. */
export async function knownRemoteHead(git: Git, remote: string): Promise<string | null> {
  const prefix = `refs/remotes/${remote}/`;
  const sym = await git(['symbolic-ref', '--quiet', `${prefix}HEAD`]);
  return sym.code === 0 && out(sym).startsWith(prefix) ? out(sym).slice(prefix.length) : null;
}

/**
 * The remote's default branch: its HEAD as this checkout last saw it
 * (refs/remotes/<remote>/HEAD), else as the remote says now; null when
 * neither knows.
 */
export async function remoteDefaultBranch(git: Git, remote: string): Promise<string | null> {
  const known = await knownRemoteHead(git, remote);
  if (known !== null) return known;
  const ls = await git(['ls-remote', '--symref', remote, 'HEAD'], { timeoutMs: FETCH_MS });
  if (ls.code !== 0) return null;
  const m = /^ref: refs\/heads\/(\S+)\tHEAD$/m.exec(ls.stdout.toString('utf8'));
  return m ? m[1] : null;
}

/** The best common ancestor of `a` and `b`, or null when they have none. */
export async function mergeBase(git: Git, a: string, b: string): Promise<string | null> {
  const r = await git(['merge-base', a, b]);
  const sha = out(r);
  return r.code === 0 && COMMIT_ID.test(sha) ? sha : null;
}

/** A change's kind: added, modified, deleted or renamed. */
export type ChangeStatus = 'A' | 'M' | 'D' | 'R';

export interface NameStatus {
  status: ChangeStatus;
  /** The path at the head (for a deleted file, its path at the base). */
  path: string;
  /** A renamed file's path at the base. */
  oldPath?: string;
}

/**
 * `git diff --name-status -z --find-renames` output: "<status>\0<path>\0",
 * and "R<score>\0<old>\0<new>\0" for a rename. A copy (C, only with
 * --find-copies) is an added file; a type change (T) a modified one.
 */
export function parseNameStatusZ(text: string): NameStatus[] {
  const f = text.split('\0');
  const res: NameStatus[] = [];
  for (let i = 0; i < f.length; ) {
    const code = f[i++];
    if (code === '') continue;
    const letter = code[0];
    if (letter === 'R' || letter === 'C') {
      const from = f[i++];
      const to = f[i++];
      if (!from || !to) break;
      res.push(
        letter === 'R' ? { status: 'R', path: to, oldPath: from } : { status: 'A', path: to },
      );
      continue;
    }
    const path = f[i++];
    if (!path) break;
    res.push({ status: letter === 'A' ? 'A' : letter === 'D' ? 'D' : 'M', path });
  }
  return res;
}

export interface Numstat {
  path: string;
  oldPath?: string;
  additions: number;
  deletions: number;
  binary: boolean;
}

/**
 * `git diff --numstat -z --find-renames` output: "<added>\t<deleted>\t<path>\0",
 * "<added>\t<deleted>\t\0<old>\0<new>\0" for a rename, and "-\t-" for a
 * binary file.
 */
export function parseNumstatZ(text: string): Numstat[] {
  const f = text.split('\0');
  const res: Numstat[] = [];
  for (let i = 0; i < f.length; i++) {
    const m = /^(-|\d+)\t(-|\d+)\t(.*)$/s.exec(f[i]);
    if (!m) continue;
    const binary = m[1] === '-' && m[2] === '-';
    let path = m[3];
    let oldPath: string | undefined;
    if (path === '') {
      oldPath = f[++i];
      path = f[++i];
      if (!oldPath || !path) break;
    }
    res.push({
      path,
      ...(oldPath ? { oldPath } : {}),
      additions: binary ? 0 : Number(m[1]),
      deletions: binary ? 0 : Number(m[2]),
      binary,
    });
  }
  return res;
}

/** One changed file of a review. */
export interface ChangedFile extends NameStatus {
  additions: number;
  deletions: number;
  binary: boolean;
  /** A new file git does not track yet (in a worktree's review). */
  untracked?: boolean;
  /** An untracked path that is not a regular file (a link, a FIFO): never read or opened. */
  special?: boolean;
}

/** The name-status list with each file's line counts. */
export function joinChanges(
  names: readonly NameStatus[],
  counts: readonly Numstat[],
): ChangedFile[] {
  const byPath = new Map(counts.map((c) => [c.path, c]));
  return names.map((n) => {
    const c = byPath.get(n.path);
    return {
      ...n,
      additions: c?.additions ?? 0,
      deletions: c?.deletions ?? 0,
      binary: c?.binary ?? false,
    };
  });
}

/** The files `head` changes against `base` (two commit ids). */
export async function changedFiles(git: Git, base: string, head: string): Promise<ChangedFile[]> {
  if (!COMMIT_ID.test(base) || !COMMIT_ID.test(head)) throw new Error('git: not a commit id');
  const range = `${base}..${head}`;
  const common = ['diff', '--no-color', '--no-ext-diff', '-z', '--find-renames'];
  const names = await git([...common, '--name-status', range, '--']);
  const counts = await git([...common, '--numstat', range, '--']);
  if (names.code !== 0) throw new Error(`git diff --name-status: ${gitSaid(names)}`);
  if (counts.code !== 0) throw new Error(`git diff --numstat: ${gitSaid(counts)}`);
  return joinChanges(
    parseNameStatusZ(names.stdout.toString('utf8')),
    parseNumstatZ(counts.stdout.toString('utf8')),
  );
}

/**
 * A file's bytes at commit `rev` (`git show <rev>:<path>`, as stored: no
 * text conversion). The "--" after it makes git read it as a revision only:
 * without it, a path that is not in `rev` and holds a glob character ("[")
 * is taken as a pathspec, and git prints nothing and succeeds.
 */
export async function fileAt(git: Git, rev: string, path: string): Promise<Buffer> {
  if (!COMMIT_ID.test(rev)) throw new Error('git: not a commit id');
  const r = await git(['show', '--no-textconv', `${rev}:${path}`, '--']);
  if (r.code !== 0) throw new Error(`git show: ${gitSaid(r)}`);
  return r.stdout;
}

/** Which lines of a file the diff shows, on each side (line numbers from 1). */
export interface Hunks {
  /** Each hunk's lines in the base file: [first, last]. */
  base: [number, number][];
  /** Each hunk's lines in the head file: [first, last]. */
  head: [number, number][];
  /** Lines the head adds. */
  added: Set<number>;
  /** Lines of the base the head deletes. */
  deleted: Set<number>;
}

const HUNK = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/;

/** The hunks of a one-file unified diff. */
export function parseHunks(patch: string): Hunks {
  const h: Hunks = { base: [], head: [], added: new Set(), deleted: new Set() };
  let o = 0;
  let n = 0;
  let oldLeft = 0;
  let newLeft = 0;
  for (const line of patch.split('\n')) {
    if (oldLeft === 0 && newLeft === 0) {
      const m = HUNK.exec(line);
      if (!m) continue;
      o = Number(m[1]);
      n = Number(m[3]);
      oldLeft = m[2] === undefined ? 1 : Number(m[2]);
      newLeft = m[4] === undefined ? 1 : Number(m[4]);
      if (oldLeft > 0) h.base.push([o, o + oldLeft - 1]);
      if (newLeft > 0) h.head.push([n, n + newLeft - 1]);
      continue;
    }
    if (line.startsWith('\\')) continue; // "\ No newline at end of file"
    if (line.startsWith('+')) {
      h.added.add(n++);
      newLeft--;
    } else if (line.startsWith('-')) {
      h.deleted.add(o++);
      oldLeft--;
    } else {
      o++;
      n++;
      oldLeft--;
      newLeft--;
    }
    oldLeft = Math.max(0, oldLeft);
    newLeft = Math.max(0, newLeft);
  }
  return h;
}

/** One file's hunks between two commits, three lines of context as on GitHub. */
export async function fileHunks(
  git: Git,
  base: string,
  head: string,
  path: string,
  oldPath?: string,
): Promise<Hunks> {
  if (!COMMIT_ID.test(base) || !COMMIT_ID.test(head)) throw new Error('git: not a commit id');
  const paths = oldPath && oldPath !== path ? [oldPath, path] : [path];
  const r = await git([
    '--literal-pathspecs',
    'diff',
    '--no-color',
    '--no-ext-diff',
    '--no-textconv',
    '-U3',
    '--find-renames',
    `${base}..${head}`,
    '--',
    ...paths,
  ]);
  if (r.code !== 0) throw new Error(`git diff: ${gitSaid(r)}`);
  return parseHunks(r.stdout.toString('utf8'));
}

/** Whether the work tree has no uncommitted change to a tracked file. */
export async function isClean(git: Git): Promise<boolean> {
  const r = await git(['status', '--porcelain', '-z', '--untracked-files=no']);
  if (r.code !== 0) throw new Error(`git status: ${gitSaid(r)}`);
  return r.stdout.length === 0;
}

/**
 * How the working tree's `path` stands against commit `rev`: "clean" (the
 * commit's file, unchanged), "changed" (edited since, or not in the
 * commit), "untracked" (git does not track it).
 */
export async function workingFileState(
  git: Git,
  rev: string,
  path: string,
): Promise<'clean' | 'changed' | 'untracked'> {
  if (!COMMIT_ID.test(rev)) throw new Error('git: not a commit id');
  const tracked = await git(['--literal-pathspecs', 'ls-files', '--error-unmatch', '--', path]);
  if (tracked.code !== 0) return 'untracked';
  const inRev = await git(['cat-file', '-e', `${rev}:${path}`]);
  if (inRev.code !== 0) return 'changed';
  const d = await git(['--literal-pathspecs', 'diff', '--no-ext-diff', '--quiet', rev, '--', path]);
  return d.code === 0 ? 'clean' : 'changed';
}

/** The checked-out branch, or null when HEAD is detached. */
export async function currentBranch(git: Git): Promise<string | null> {
  const r = await git(['symbolic-ref', '--quiet', '--short', 'HEAD']);
  return r.code === 0 && out(r) !== '' ? out(r) : null;
}

export type CheckoutResult =
  /** A new local branch tracking the remote one. */
  | { ok: true; how: 'created' }
  /** Switched to the local branch, already at the remote's commit (or ahead of it). */
  | { ok: true; how: 'switched' }
  /** Switched to the local branch and fast-forwarded it to the remote's commit. */
  | { ok: true; how: 'fast-forwarded' }
  /** Switched to the local branch, which has commits the remote's does not: left as it is. */
  | { ok: true; how: 'diverged' }
  /** Uncommitted changes: nothing was done. */
  | { ok: false; why: 'dirty' }
  /** git refused (detail: what it said). */
  | { ok: false; why: 'failed'; detail: string };

/**
 * Checks out `branch` as a local branch tracking `<remote>/<branch>` (which
 * must have been fetched): creates it, or switches to it and fast-forwards
 * it when it is behind. Refuses while tracked files have uncommitted
 * changes. `branch` must have passed checkBranchName.
 */
export async function checkoutTracking(
  git: Git,
  remote: string,
  branch: string,
): Promise<CheckoutResult> {
  if (!(await isClean(git))) return { ok: false, why: 'dirty' };
  const remoteRef = trackingRef(remote, branch);
  const local = await commitOf(git, `refs/heads/${branch}`);
  if (!local) {
    // The full ref: a short "<remote>/<branch>" could also name a local branch.
    const r = await git(['switch', '--create', branch, '--track', remoteRef]);
    return r.code === 0
      ? { ok: true, how: 'created' }
      : { ok: false, why: 'failed', detail: gitSaid(r) };
  }
  if ((await currentBranch(git)) !== branch) {
    const r = await git(['switch', branch]);
    if (r.code !== 0) return { ok: false, why: 'failed', detail: gitSaid(r) };
  }
  const theirs = await commitOf(git, remoteRef);
  if (!theirs || theirs === local) return { ok: true, how: 'switched' };
  const behind = await git(['merge-base', '--is-ancestor', local, theirs]);
  if (behind.code !== 0) {
    const ahead = await git(['merge-base', '--is-ancestor', theirs, local]);
    return ahead.code === 0 ? { ok: true, how: 'switched' } : { ok: true, how: 'diverged' };
  }
  const ff = await git(['merge', '--ff-only', '--quiet', theirs]);
  return ff.code === 0
    ? { ok: true, how: 'fast-forwarded' }
    : { ok: false, why: 'failed', detail: gitSaid(ff) };
}
