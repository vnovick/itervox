// Finding the daemon for the open workspace. First the machine's daemon
// registry (registry.ts): the daemon whose project folder is the workspace
// folder or holds it (the deepest one), else the one whose workspace root
// holds it (the folder is an issue's worktree), else the one running the
// project (its WORKFLOW.md) the window that opened this one handed over,
// at whatever address it has now; a record counts once its daemon answers
// its health check as itself. Then, as itervox's terminal commands do
// (cmd/itervox/daemon_client.go, client()), the address in
// <folder>/.itervox/dashboard_url (any ?query and trailing / dropped).
//
// The token, for a daemon found in the registry: the one stored for the
// folder with "Itervox: Set access token" (or for the folder of the window
// that handed this one over, with a daemon of the project that window was
// on only), then by where the daemon's own token comes from (its record's
// token_source): one it generated is read from its token_file; one from its
// environment is ITERVOX_API_TOKEN in the editor's environment, else in the
// project's .itervox/.env; one the Itervox app gave it (supervisor) cannot
// be read. Then the hub's route to the project, when the editor holds a hub
// token (hub.ts), else none: a daemon that needs no token (token_required
// false) gets none. For dashboard_url: stored, ITERVOX_API_TOKEN in the
// editor's environment, ITERVOX_API_TOKEN= in <folder>/.itervox/.env, as
// before. A token goes only to the daemon of the record (or file) it was
// found for; a handover is matched by project, never by address (another
// project can listen at an address since).

import { basename, join } from 'node:path';
import { httpBase, inside, within, type DaemonRecord } from './registry';

/** Where the token came from (never the token itself). */
export type TokenSource = 'stored' | 'env' | 'env-file' | 'token-file' | 'hub' | 'none';

/** The project a daemon found in the registry runs. */
export interface ProjectInfo {
  /** Its folder's name. */
  name: string;
  dir: string;
  /** The daemon's own address (the token may have gone through the hub instead). */
  base: string;
  workflow: string;
  pid: number;
  version: string;
  hubMember: boolean;
  /** workspace.root ("" from an older daemon). */
  workspaceRoot: string;
}

/** The window's folder is inside the daemon's workspace root: an issue's worktree. */
export interface WorktreeInfo {
  /** The daemon's workspace root (real path). */
  root: string;
  /** The window's folder (real path). */
  folder: string;
}

export type Found =
  | { kind: 'no-folder' }
  | { kind: 'no-daemon'; folders: string[] }
  | { kind: 'bad-url'; folder: Folder }
  | {
      kind: 'found';
      folder: Folder;
      base: string;
      token: string;
      tokenFrom: TokenSource;
      /** How the daemon was found: its registry record, or the folder's dashboard_url. */
      via?: 'registry' | 'dashboard-url';
      /** The project, for a daemon found in the registry. */
      project?: ProjectInfo;
      worktree?: WorktreeInfo;
      /** The daemon needs a token this editor cannot read: one the Itervox app keeps, or one from its environment. */
      unreadable?: 'supervisor' | 'env';
      /** The folder (its id) whose stored token is in use: this window's, or the one handed over. */
      storedFor?: string;
      /** Found as the daemon the opening window handed over (not by this window's own folder). */
      handedOver?: boolean;
    };

export type FoundDaemon = Extract<Found, { kind: 'found' }>;

/** A workspace folder: an id (its URI), the name people see, and its path for a folder on disk. */
export interface Folder {
  id: string;
  name: string;
  path?: string;
}

/** What the window that opened this one handed over (handoff.ts): never a token. */
export interface Connection {
  /** The daemon it was connected to (its own address then). */
  base: string;
  /**
   * That daemon's WORKFLOW.md, when it was found in the registry: the
   * registry daemon running it is the one handed over, at any address.
   * Without it, no registry daemon is (an address alone may be another
   * project's since).
   */
  workflow?: string;
  /** Its folder (URI): the token stored for it may go to a daemon of that project. */
  source: string;
}

/** The machine's daemons, and what reading them needs (the extension's is in machine.ts). */
export interface RegistrySource {
  daemons(): Promise<readonly DaemonRecord[]>;
  /** A path with its links resolved, or null when it does not exist. */
  realpath(path: string): Promise<string | null>;
  /** Whether the record's daemon answers GET /api/v1/health, as itself (registry.ts sameProcess). */
  healthy(rec: DaemonRecord): Promise<boolean>;
  /** The token a daemon that generated its own wrote (readTokenFile). */
  tokenFile(rec: DaemonRecord): Promise<string | undefined>;
  /** A small file's text (a project's .itervox/.env), or null. */
  readFile(path: string): Promise<string | null>;
  /** The hub's route to the project, with the hub token, when the editor holds one the hub takes. */
  viaHub?(rec: DaemonRecord): Promise<{ base: string; token: string } | undefined>;
}

export interface DiscoveryIO {
  folders: readonly Folder[];
  /** A file under the folder, or null when it cannot be read. */
  read(folder: Folder, path: readonly string[]): Promise<string | null>;
  /** The token stored for a folder (by its id), if any. */
  stored(folder: Pick<Folder, 'id'>): Promise<string | undefined>;
  /** ITERVOX_API_TOKEN in the editor's environment. */
  env: string | undefined;
  registry?: RegistrySource;
  connection?: Connection;
}

export const DASHBOARD_URL_FILE = ['.itervox', 'dashboard_url'] as const;
export const ENV_FILE = ['.itervox', '.env'] as const;
export const TOKEN_ENV = 'ITERVOX_API_TOKEN';

/**
 * The daemon's base URL from the dashboard_url file's text, or null when it
 * holds no http(s) address. A daemon listening on every interface
 * (0.0.0.0 or [::]) is reached through loopback.
 */
export function dashboardBase(raw: string): string | null {
  const line = raw.split(/\r?\n/).find((l) => l.trim() !== '');
  return line ? httpBase(line) : null;
}

/**
 * The value of `key` in a .env file's text, like itervox's envFileValue:
 * the last assignment wins, comments and blank lines are skipped, matching
 * quotes are removed; an `export ` prefix is accepted too.
 */
export function envFileValue(raw: string, key: string): string | undefined {
  let value: string | undefined;
  for (const l of raw.split(/\r?\n/)) {
    const line = l.trim();
    if (line === '' || line.startsWith('#') || line.startsWith(';')) continue;
    const eq = line.indexOf('=');
    if (eq < 0) continue;
    const k = line
      .slice(0, eq)
      .trim()
      .replace(/^export\s+/, '');
    if (k !== key) continue;
    let v = line.slice(eq + 1).trim();
    if (v.length >= 2 && (v[0] === '"' || v[0] === "'") && v[v.length - 1] === v[0]) {
      v = v.slice(1, -1);
    }
    value = v;
  }
  return value;
}

/** The first token there is: stored, then the environment, then the .env file. */
export function pickToken(
  stored: string | undefined,
  env: string | undefined,
  envFile: string | undefined,
): { token: string; tokenFrom: TokenSource } {
  const candidates: [string | undefined, TokenSource][] = [
    [stored, 'stored'],
    [env, 'env'],
    [envFile, 'env-file'],
  ];
  for (const [value, from] of candidates) {
    const token = value?.trim();
    if (token) return { token, tokenFrom: from };
  }
  return { token: '', tokenFrom: 'none' };
}

const present = (s: string | undefined): string | undefined => s?.trim() || undefined;

/** The project a registry record names. */
export function projectOf(rec: DaemonRecord): ProjectInfo {
  return {
    name: basename(rec.projectDir) || rec.projectDir,
    dir: rec.projectDir,
    base: rec.base,
    workflow: rec.workflow,
    pid: rec.pid,
    version: rec.version,
    hubMember: rec.hubMember,
    workspaceRoot: rec.workspaceRoot,
  };
}

interface Candidate {
  rec: DaemonRecord;
  /** Its project folder and workspace root, links resolved ("" when it has none). */
  dir: string;
  root: string;
}

/** Whether `rec` runs the project a handover names (by its WORKFLOW.md; never by address). */
export const handedOverDaemon = (rec: DaemonRecord, connection?: Connection): boolean =>
  connection?.workflow !== undefined && rec.workflow === connection.workflow;

/**
 * The daemons that could be `real`'s, best first: those whose project
 * folder holds it (the deepest first), those whose workspace root holds it
 * (an issue's worktree), then the one running the project the opening
 * window handed over.
 */
export async function candidates(
  reg: RegistrySource,
  daemons: readonly DaemonRecord[],
  real: string,
  connection?: Connection,
): Promise<Candidate[]> {
  const all: Candidate[] = [];
  for (const rec of daemons) {
    const dir = (await reg.realpath(rec.projectDir)) ?? rec.projectDir;
    const root = rec.workspaceRoot ? ((await reg.realpath(rec.workspaceRoot)) ?? '') : '';
    all.push({ rec, dir, root });
  }
  const deepest = (k: 'dir' | 'root') => (a: Candidate, b: Candidate) => b[k].length - a[k].length;
  return [
    ...all.filter((c) => within(c.dir, real)).sort(deepest('dir')),
    ...all.filter((c) => c.root !== '' && inside(c.root, real)).sort(deepest('root')),
    ...all.filter((c) => handedOverDaemon(c.rec, connection)),
  ];
}

/** The token for a daemon found in the registry (the order at the top of this file). */
async function registryToken(
  io: DiscoveryIO,
  reg: RegistrySource,
  folder: Folder,
  rec: DaemonRecord,
): Promise<{
  base: string;
  token: string;
  tokenFrom: TokenSource;
  unreadable?: 'supervisor' | 'env';
  storedFor?: string;
}> {
  const base = rec.base;
  if (!rec.tokenRequired) return { base, token: '', tokenFrom: 'none' };
  const own = present(await io.stored(folder));
  if (own) return { base, token: own, tokenFrom: 'stored', storedFor: folder.id };
  // The handing-over window's token, for a daemon of the project it was on only.
  const source = io.connection?.source;
  if (source && source !== folder.id && handedOverDaemon(rec, io.connection)) {
    const t = present(await io.stored({ id: source }));
    if (t) return { base, token: t, tokenFrom: 'stored', storedFor: source };
  }
  if (rec.tokenSource === 'generated') {
    const t = present(await reg.tokenFile(rec));
    if (t) return { base, token: t, tokenFrom: 'token-file' };
  } else if (rec.tokenSource === 'env' || rec.tokenSource === 'unknown') {
    const env = present(io.env);
    if (env) return { base, token: env, tokenFrom: 'env' };
    const file = await reg.readFile(join(rec.projectDir, ...ENV_FILE));
    const t = present(file === null ? undefined : envFileValue(file, TOKEN_ENV));
    if (t) return { base, token: t, tokenFrom: 'env-file' };
  }
  const hub = rec.hubMember ? await reg.viaHub?.(rec) : undefined;
  if (hub) return { base: hub.base, token: hub.token, tokenFrom: 'hub' };
  const unreadable =
    rec.tokenSource === 'supervisor' ? 'supervisor' : rec.tokenSource === 'env' ? 'env' : undefined;
  return { base, token: '', tokenFrom: 'none', ...(unreadable ? { unreadable } : {}) };
}

async function fromRegistry(
  io: DiscoveryIO,
  reg: RegistrySource,
  daemons: readonly DaemonRecord[],
  folder: Folder,
): Promise<FoundDaemon | null> {
  if (!folder.path) return null;
  const real = (await reg.realpath(folder.path)) ?? folder.path;
  for (const c of await candidates(reg, daemons, real, io.connection)) {
    if (!(await reg.healthy(c.rec))) continue;
    const t = await registryToken(io, reg, folder, c.rec);
    const worktree = c.root !== '' && inside(c.root, real) ? { root: c.root, folder: real } : null;
    const own = within(c.dir, real) || worktree !== null;
    return {
      kind: 'found',
      folder,
      ...t,
      via: 'registry',
      project: projectOf(c.rec),
      ...(worktree ? { worktree } : {}),
      ...(own ? {} : { handedOver: true }),
    };
  }
  return null;
}

/** The daemon for the workspace: the first folder (in order) with one in the registry or a dashboard_url. */
export async function discover(io: DiscoveryIO): Promise<Found> {
  if (io.folders.length === 0) return { kind: 'no-folder' };
  const daemons = io.registry ? await io.registry.daemons().catch(() => []) : [];
  for (const folder of io.folders) {
    if (io.registry && daemons.length > 0) {
      const found = await fromRegistry(io, io.registry, daemons, folder);
      if (found) return found;
    }
    const raw = await io.read(folder, DASHBOARD_URL_FILE);
    if (raw === null) continue;
    const base = dashboardBase(raw);
    if (!base) return { kind: 'bad-url', folder };
    let envFile: string | undefined;
    const stored = await io.stored(folder);
    if (!stored?.trim() && !io.env?.trim()) {
      const env = await io.read(folder, ENV_FILE);
      envFile = env === null ? undefined : envFileValue(env, TOKEN_ENV);
    }
    const t = pickToken(stored, io.env, envFile);
    return {
      kind: 'found',
      folder,
      base,
      ...t,
      via: 'dashboard-url',
      ...(t.tokenFrom === 'stored' ? { storedFor: folder.id } : {}),
    };
  }
  return { kind: 'no-daemon', folders: io.folders.map((f) => f.name) };
}
