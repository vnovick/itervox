// An issue's worktree on this machine: the folder its agent worked in,
// which the daemon names in GET /api/v1/issues/{identifier}/diff
// (worktreePath: set only while that folder exists on the daemon's host).
// Before the editor opens it, the path must be absolute and real, a folder
// with a .git entry, and not the project folder, the home folder or the
// root of the disk.
//
// In a window on a worktree, the issue's review is read there and nothing
// is fetched: the working tree (committed, uncommitted and untracked files)
// against its merge base with the base branch the daemon names, as the
// daemon's own worktree diff compares it (workspace.DiffAgainstBase). An
// untracked file is read as the daemon reads one (untrackedFile): only a
// regular file (never through a link, never a FIFO or a device), only its
// first bytes when it is big, and at most UNTRACKED_MAX_FILES of them.
// Which issue a worktree window is is asked of the daemon, never taken from
// the folder's name alone: a candidate (the one handed over, then the names
// the folder's path suggests) counts once the daemon's worktreePath for it
// is that folder. Nothing here imports vscode.

import { constants } from 'node:fs';
import { lstat, open } from 'node:fs/promises';
import { isAbsolute, join, parse } from 'node:path';
import { baseCandidatesLocal, type Changes, type Checkout, type Loaded } from './changes';
import {
  COMMIT_ID,
  GitError,
  commitOf,
  currentBranch,
  gitSaid,
  joinChanges,
  mergeBase,
  parseHunks,
  parseNameStatusZ,
  parseNumstatZ,
  pickRemote,
  remotes,
  repoRoot,
  trackingRef,
  type ChangedFile,
  type Git,
  type Hunks,
} from './git';
import { isIssueId } from './messages';
import { samePath, segmentsBelow, within } from './registry';

export type WorktreeProblem =
  | 'not-absolute'
  | 'missing'
  | 'not-a-folder'
  | 'not-git'
  | 'project'
  | 'home'
  | 'root';

/** Why a path is not opened as a worktree, after "but ". */
export const WORKTREE_PROBLEM_TEXT: Record<WorktreeProblem, string> = {
  'not-absolute': 'it is not an absolute path',
  missing: 'it is not on this machine',
  'not-a-folder': 'it is not a folder',
  'not-git': 'it is not a git checkout',
  project: 'it is the project folder itself',
  home: 'it is your home folder',
  root: 'it is the root of the disk',
};

export interface WorktreeFS {
  realpath(path: string): Promise<string | null>;
  isDir(path: string): Promise<boolean>;
  /** Whether anything (a file, a folder) is at the path. */
  exists(path: string): Promise<boolean>;
  /** Whether a regular file is at the path itself (lstat: a link is not one). */
  regularFile?(path: string): Promise<boolean>;
}

export type WorktreeCheck = { ok: true; path: string } | { ok: false; why: WorktreeProblem };

// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f]/;

/** Whether `raw` (a worktreePath from the daemon) may be opened as a worktree; its real path if so. */
export async function checkWorktree(
  fs: WorktreeFS,
  raw: unknown,
  opts: { projectDir?: string; home: string },
): Promise<WorktreeCheck> {
  if (typeof raw !== 'string' || raw === '' || CONTROL.test(raw) || !isAbsolute(raw))
    return { ok: false, why: 'not-absolute' };
  const real = await fs.realpath(raw);
  if (!real) return { ok: false, why: 'missing' };
  if (!(await fs.isDir(real))) return { ok: false, why: 'not-a-folder' };
  if (samePath(parse(real).root, real)) return { ok: false, why: 'root' };
  const home = await fs.realpath(opts.home);
  if (home && samePath(home, real)) return { ok: false, why: 'home' };
  const project = opts.projectDir ? await fs.realpath(opts.projectDir) : null;
  if (project && samePath(project, real)) return { ok: false, why: 'project' };
  if (!(await fs.exists(join(real, '.git')))) return { ok: false, why: 'not-git' };
  return { ok: true, path: real };
}

// --- Which issue a worktree window is -------------------------------------------

const SAFE_NAME = /^[A-Za-z0-9._-]*$/;

/**
 * A daemon's workspace folder name for an identifier (workspace.DirName,
 * #400): the identifier itself when it is made of [A-Za-z0-9._-] and does
 * not start with "_"; "#12" → "_12"; else "__", the name with each other
 * character as "_", ".", and those characters' codes.
 */
export function dirName(identifier: string): string {
  if (
    identifier !== '' &&
    identifier !== '.' &&
    identifier !== '..' &&
    !identifier.startsWith('_') &&
    SAFE_NAME.test(identifier)
  )
    return identifier;
  const rest = identifier.startsWith('#') ? identifier.slice(1) : undefined;
  if (rest !== undefined && !rest.startsWith('_') && SAFE_NAME.test(rest)) return `_${rest}`;
  let name = '';
  let codes = '';
  for (const ch of identifier) {
    const cp = ch.codePointAt(0) ?? 0;
    if (ch !== '_' && cp < 0x80 && SAFE_NAME.test(ch)) {
      name += ch;
      continue;
    }
    name += '_';
    codes +=
      cp < 0x80
        ? cp.toString(16).toUpperCase().padStart(2, '0')
        : `U${cp.toString(16).toUpperCase().padStart(6, '0')}`;
  }
  return `__${name}.${codes}`;
}

export interface WorktreeIdentity {
  identifier: string;
  /** The worktree's folder (real path): the window's folder or one holding it. */
  dir: string;
}

export interface IdentifyDeps {
  /** The window's folder (real path). */
  folder: string;
  /** The daemon's workspace root (real path). */
  root: string;
  /** The issue the window that opened this one named. */
  handedOver?: string;
  /** The daemon's worktreePath for an issue (undefined: none); rejects when the daemon did not say. */
  worktreePath(identifier: string): Promise<string | undefined>;
  /** The identifiers the daemon lists (asked only when the folder's name does not say). */
  identifiers(): Promise<readonly string[]>;
  realpath(path: string): Promise<string | null>;
}

/** The most issues asked about before giving up. */
export const IDENTIFY_MAX = 6;

/** The daemon did not say for a candidate, and no other was the folder: not known yet (not "none"). */
export class WorktreeUnknown extends Error {
  constructor() {
    super('worktree: the daemon did not say which issue this worktree is');
  }
}

/**
 * Which issue's worktree the window's folder is: the first candidate whose
 * worktreePath, as the daemon says, is the folder or holds it. Candidates:
 * the issue handed over; for <root>/worktrees/<name>/…, the listed issues
 * whose folder name is <name> (when it is not an identifier's own name),
 * then the names after "worktrees"; for <root>/<key>/…, the listed issues
 * whose folder name is <key>, and <key> itself. Undefined when the daemon said
 * for each and none is; rejects (WorktreeUnknown) when it did not say for
 * one and none was.
 */
export async function identifyWorktree(deps: IdentifyDeps): Promise<WorktreeIdentity | undefined> {
  const segs = segmentsBelow(deps.root, deps.folder);
  const names: string[] = [];
  if (deps.handedOver) names.push(deps.handedOver);
  if (segs[0] === 'worktrees') {
    const key = segs[1];
    if (key !== undefined && dirName(key) !== key) {
      const listed = await deps.identifiers().catch(() => [] as string[]);
      names.push(...listed.filter((id) => dirName(id) === key));
    }
    // An earlier daemon's folder is the identifier as is ("#12", "owner/repo#12").
    for (let n = 2; n <= Math.min(segs.length, 4); n++) names.push(segs.slice(1, n).join('/'));
  } else if (segs.length > 0) {
    const key = segs[0];
    const listed = await deps.identifiers().catch(() => [] as string[]);
    names.push(...listed.filter((id) => dirName(id) === key), key);
  }
  const tried = new Set<string>();
  let unsaid = false;
  for (const id of names) {
    if (tried.size >= IDENTIFY_MAX) break;
    if (tried.has(id) || !isIssueId(id)) continue;
    tried.add(id);
    let raw: string | undefined;
    try {
      raw = await deps.worktreePath(id);
    } catch {
      unsaid = true;
      continue;
    }
    if (!raw || !isAbsolute(raw)) continue;
    const dir = await deps.realpath(raw);
    if (dir && within(dir, deps.folder)) return { identifier: id, dir };
  }
  if (unsaid) throw new WorktreeUnknown();
  return undefined;
}

// --- The review read in the worktree ---------------------------------------------

/** The worktree's checkout: its top folder and git there; its remote when it has one ("" when not: nothing is fetched here). */
export async function openWorktreeCheckout(
  gitAt: (dir: string) => Git,
  dir: string,
): Promise<Loaded<Checkout>> {
  try {
    const root = await repoRoot(gitAt(dir));
    if (!root) return { ok: false, failure: { why: 'no-repo' } };
    const git = gitAt(root);
    return { ok: true, value: { root, git, remote: pickRemote(await remotes(git)) ?? '' } };
  } catch (err) {
    if (err instanceof GitError) return { ok: false, failure: { why: 'git', detail: err.message } };
    throw err;
  }
}

/** The longest untracked file whose lines are counted (bytes; the daemon's untrackedCountMaxBytes). */
export const UNTRACKED_MAX_BYTES = 1024 * 1024;
/** How much of an untracked file tells text from binary (git's: a NUL in the first 8000 bytes). */
export const UNTRACKED_SNIFF_BYTES = 8000;
/** The most untracked files a worktree's review lists. */
export const UNTRACKED_MAX_FILES = 200;

/** What an untracked path is, as far as the review goes. */
export interface UntrackedStats {
  lines: number;
  binary: boolean;
  /** Not a regular file (a link, a FIFO, a device, a folder): listed, never read or opened. */
  special?: boolean;
}

/**
 * An untracked file's line count and whether it is binary, as the daemon
 * counts them: a path that is not a regular file is not read (lstat; the
 * open refuses a link and never waits on a FIFO put there since); a file
 * over UNTRACKED_MAX_BYTES is only sniffed (its first
 * UNTRACKED_SNIFF_BYTES), and no more than that is ever read.
 */
export async function untrackedStats(root: string, path: string): Promise<UntrackedStats> {
  const full = join(root, path);
  try {
    if (!(await lstat(full)).isFile()) return { lines: 0, binary: false, special: true };
  } catch {
    return { lines: 0, binary: false };
  }
  // O_NOFOLLOW and O_NONBLOCK where the platform has them (not on Windows).
  const flags = constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0);
  let fh: Awaited<ReturnType<typeof open>> | undefined;
  try {
    fh = await open(full, flags);
    const st = await fh.stat();
    if (!st.isFile()) return { lines: 0, binary: false, special: true };
    const big = st.size > UNTRACKED_MAX_BYTES;
    const want = big ? UNTRACKED_SNIFF_BYTES : Math.min(st.size, UNTRACKED_MAX_BYTES);
    const buf = Buffer.alloc(want);
    let got = 0;
    while (got < want) {
      const { bytesRead } = await fh.read(buf, got, want - got, got);
      if (bytesRead === 0) break;
      got += bytesRead;
    }
    const data = buf.subarray(0, got);
    if (data.subarray(0, UNTRACKED_SNIFF_BYTES).includes(0)) return { lines: 0, binary: true };
    if (big || data.length === 0) return { lines: 0, binary: false };
    let n = 0;
    for (const b of data) if (b === 0x0a) n++;
    return { lines: data[data.length - 1] === 0x0a ? n : n + 1, binary: false };
  } catch (err) {
    // A link put there since the lstat (ELOOP), or a file that went away.
    const code = (err as { code?: unknown }).code;
    return code === 'ELOOP'
      ? { lines: 0, binary: false, special: true }
      : { lines: 0, binary: false };
  } finally {
    await fh?.close().catch(() => undefined);
  }
}

/** The note under a worktree's files when it has more new files than are read. */
export function notListedText(n: number): string {
  return `${String(n)} more new ${n === 1 ? 'file is' : 'files are'} not listed: only the first ${String(UNTRACKED_MAX_FILES)} new files are read.`;
}

/** The changes in a working tree: the files, and how many untracked files were not listed. */
export interface WorktreeFiles {
  files: ChangedFile[];
  /** Untracked files past UNTRACKED_MAX_FILES: neither listed nor read. */
  notListed: number;
}

/**
 * The files the working tree at `root` changes against commit `base`:
 * tracked ones, then untracked ones (added; the first UNTRACKED_MAX_FILES).
 */
export async function worktreeFiles(git: Git, root: string, base: string): Promise<WorktreeFiles> {
  if (!COMMIT_ID.test(base)) throw new Error('git: not a commit id');
  const common = ['diff', '--no-color', '--no-ext-diff', '-z', '--find-renames'];
  const names = await git([...common, '--name-status', base, '--']);
  const counts = await git([...common, '--numstat', base, '--']);
  if (names.code !== 0) throw new Error(`git diff --name-status: ${gitSaid(names)}`);
  if (counts.code !== 0) throw new Error(`git diff --numstat: ${gitSaid(counts)}`);
  const files = joinChanges(
    parseNameStatusZ(names.stdout.toString('utf8')),
    parseNumstatZ(counts.stdout.toString('utf8')),
  );
  const others = await git(['ls-files', '--others', '--exclude-standard', '-z']);
  if (others.code !== 0) throw new Error(`git ls-files: ${gitSaid(others)}`);
  const known = new Set(files.map((f) => f.path));
  const untracked = others.stdout
    .toString('utf8')
    .split('\0')
    .filter((p) => p !== '' && !known.has(p));
  for (const path of untracked.slice(0, UNTRACKED_MAX_FILES)) {
    const s = await untrackedStats(root, path);
    files.push({
      status: 'A',
      path,
      additions: s.lines,
      deletions: 0,
      binary: s.binary,
      untracked: true,
      ...(s.special ? { special: true } : {}),
    });
  }
  return { files, notListed: Math.max(0, untracked.length - UNTRACKED_MAX_FILES) };
}

/**
 * The issue's changes in its worktree (`co`, opened on the worktree's
 * folder): the working tree against its merge base with the base the
 * daemon names (`baseHint`), else the remote's default branch, main or
 * master, as this worktree already has them; nothing is fetched.
 */
export async function worktreeChanges(
  co: Checkout,
  identifier: string,
  baseHint?: string,
): Promise<Loaded<Changes>> {
  try {
    const head = await commitOf(co.git, 'HEAD');
    if (!head) return { ok: false, failure: { why: 'git', detail: 'the worktree has no commit.' } };
    const branch = (await currentBranch(co.git)) ?? 'HEAD';
    const tried = await baseCandidatesLocal(co, branch, baseHint);
    for (const base of tried) {
      const tip =
        (co.remote ? await commitOf(co.git, trackingRef(co.remote, base)) : null) ??
        (await commitOf(co.git, `refs/heads/${base}`));
      const mb = tip ? await mergeBase(co.git, tip, head) : null;
      if (!mb) continue;
      const { files, notListed } = await worktreeFiles(co.git, co.root, mb);
      return {
        ok: true,
        value: {
          identifier,
          branch,
          remote: co.remote,
          base,
          mergeBase: mb,
          head,
          files,
          worktree: co.root,
          ...(notListed > 0 ? { notListed } : {}),
        },
      };
    }
    return { ok: false, failure: { why: 'no-base', branch, tried } };
  } catch (err) {
    if (err instanceof GitError) return { ok: false, failure: { why: 'git', detail: err.message } };
    if (err instanceof Error) return { ok: false, failure: { why: 'git', detail: err.message } };
    throw err;
  }
}

/** One file's hunks between commit `base` and the working tree (an untracked file: every line added). */
export async function worktreeHunks(
  git: Git,
  root: string,
  base: string,
  f: Pick<ChangedFile, 'path' | 'oldPath' | 'untracked'>,
): Promise<Hunks> {
  if (!COMMIT_ID.test(base)) throw new Error('git: not a commit id');
  if (f.untracked) {
    const s = await untrackedStats(root, f.path);
    const added = new Set<number>();
    for (let n = 1; n <= s.lines; n++) added.add(n);
    return { base: [], head: s.lines > 0 ? [[1, s.lines]] : [], added, deleted: new Set() };
  }
  const paths = f.oldPath && f.oldPath !== f.path ? [f.oldPath, f.path] : [f.path];
  const r = await git([
    '--literal-pathspecs',
    'diff',
    '--no-color',
    '--no-ext-diff',
    '--no-textconv',
    '-U3',
    '--find-renames',
    base,
    '--',
    ...paths,
  ]);
  if (r.code !== 0) throw new Error(`git diff: ${gitSaid(r)}`);
  return parseHunks(r.stdout.toString('utf8'));
}
