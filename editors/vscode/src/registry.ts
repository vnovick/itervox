// The daemons running on this machine, as itervox lists them for
// supervisors (docs/api.md, "Supervisor contract"; cmd/itervox
// daemon_registry.go): every daemon writes ~/.itervox/daemons/<pid>.json
// (directory 0700, file 0600) once its socket is bound and removes it when it
// stops. A daemon killed with SIGKILL leaves its record behind, so a record
// counts only while its pid runs and the project's .itervox/daemon.pid still
// names it (what `itervox status` checks, less the pid lock, which a reader
// outside Go cannot probe); the caller still asks the daemon's health before
// trusting it. The same directory holds hub.lock: the address of the
// machine's hub while one serves (internal/hub LockInfo), never a token.
//
// Everything read here is treated as untrusted input: each field is checked
// for its type, paths must be absolute, addresses must be http(s), and a
// daemon listening on every interface is reached through loopback. A record
// never holds a token; a daemon that generated its own writes it to
// <logs_dir>/api-token, which readTokenFile reads only when it is a small
// regular file of this user's, directly in that logs folder, holding one
// token. A record or lock left by a process killed before it cleaned up
// still names its address, where another local user's program may answer
// now: before a token goes to that address, its health answer must name the
// record's pid and start time (sameProcess). Nothing here imports vscode.

import { basename, dirname, isAbsolute, join } from 'node:path';

/** The record version this extension reads (schema_version). */
export const RECORD_SCHEMA = 1;
/** The largest record or lock file read (bytes). */
export const RECORD_MAX_BYTES = 64 * 1024;
/** The largest token file read (bytes). */
export const TOKEN_FILE_MAX_BYTES = 1024;
/** The file a daemon writes its generated token to, in its logs folder. */
export const TOKEN_FILE_NAME = 'api-token';
/** hub.lock, in the registry directory. */
export const HUB_LOCK = 'hub.lock';

/**
 * The base URL in `raw` (one address), or null when it is not an http(s)
 * address: the query, the fragment and trailing slashes dropped, and a
 * daemon listening on every interface (0.0.0.0 or [::]) reached through
 * loopback.
 */
export function httpBase(raw: string): string | null {
  let url: URL;
  try {
    url = new URL(raw.trim());
  } catch {
    return null;
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
  if (url.username !== '' || url.password !== '') return null;
  if (url.hostname === '0.0.0.0') url.hostname = '127.0.0.1';
  else if (url.hostname === '[::]') url.hostname = '[::1]';
  url.search = '';
  url.hash = '';
  return url.toString().replace(/\/+$/, '');
}

/** Where a daemon's token comes from (token_source). */
export type DaemonTokenSource = 'supervisor' | 'env' | 'generated' | 'none' | 'unknown';

const TOKEN_SOURCES: ReadonlySet<string> = new Set([
  'supervisor',
  'env',
  'generated',
  'none',
  'unknown',
]);

/** One running daemon, as its registry record says. */
export interface DaemonRecord {
  pid: number;
  /** Its WORKFLOW.md (absolute). */
  workflow: string;
  /** The folder holding WORKFLOW.md and .itervox/ (absolute). */
  projectDir: string;
  /** Its API and dashboard address, without the trailing slash. */
  base: string;
  version: string;
  /** Whether /api/v1/* needs a token. */
  tokenRequired: boolean;
  tokenSource: DaemonTokenSource;
  /** <logs_dir>/api-token for a generated token, else "". */
  tokenFile: string;
  logsDir: string;
  /** The daemon's binary (absolute), or "". */
  executable: string;
  /** Whether it takes part in the hub. */
  hubMember: boolean;
  /** workspace.root (absolute): where the issues' worktrees are; "" from an older daemon. */
  workspaceRoot: string;
  /** When the daemon started (started_at, RFC 3339): its health answer repeats it. */
  startedAt: string;
  /**
   * Whether its health answer must name its pid and start time: true for a
   * record with the workspace_root key, which daemons write since they
   * answer both (the two came together), so an answer without them is not
   * that daemon's.
   */
  echoes: boolean;
}

/** The machine's hub, as hub.lock says while one serves. */
export interface HubLock {
  pid: number;
  /** The hub's origin, e.g. http://127.0.0.1:8089 (the API is under /hub/api/v1). */
  origin: string;
  version: string;
  /** The WORKFLOW.md of the daemon that serves it. */
  workflow: string;
  /** When the hub started (started_at): its health answer repeats it. */
  startedAt: string;
  /** Whether its health answer must name its pid and start time (its daemon's record `echoes`). */
  echoes: boolean;
}

type Obj = Record<string, unknown>;

const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;

// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f]/;

/** `v` when it is an absolute path without control characters, else undefined. */
export function absPath(v: unknown): string | undefined {
  if (typeof v !== 'string' || v === '' || v.length > 4096 || CONTROL.test(v)) return undefined;
  return isAbsolute(v) ? v : undefined;
}

/** `v` as an absolute path, "" when empty, undefined when it is something else. */
const optionalPath = (v: unknown): string | undefined =>
  v === undefined || v === '' ? '' : absPath(v);

const shortText = (v: unknown, max = 64): string =>
  typeof v === 'string' && !CONTROL.test(v) ? v.slice(0, max) : '';

const posInt = (v: unknown): number | undefined =>
  typeof v === 'number' && Number.isInteger(v) && v > 0 ? v : undefined;

/** The record in `raw` (a parsed <pid>.json), or null when it is not one this extension reads. */
export function readRecord(raw: unknown): DaemonRecord | null {
  const o = obj(raw);
  if (!o || o.schema_version !== RECORD_SCHEMA) return null;
  const pid = posInt(o.pid);
  const workflow = absPath(o.workflow);
  const projectDir = absPath(o.project_dir);
  const base = typeof o.url === 'string' ? httpBase(o.url) : null;
  const tokenFile = optionalPath(o.token_file);
  const logsDir = optionalPath(o.logs_dir);
  const executable = optionalPath(o.executable);
  const workspaceRoot = optionalPath(o.workspace_root);
  if (!pid || !workflow || !projectDir || !base) return null;
  if (tokenFile === undefined || logsDir === undefined || executable === undefined) return null;
  if (workspaceRoot === undefined) return null;
  const source = typeof o.token_source === 'string' ? o.token_source : '';
  return {
    pid,
    workflow,
    projectDir,
    base,
    version: shortText(o.version),
    // A record that does not say is taken as needing one (the default since v0.2.1).
    tokenRequired: o.token_required !== false,
    tokenSource: (TOKEN_SOURCES.has(source) ? source : 'unknown') as DaemonTokenSource,
    tokenFile,
    logsDir,
    executable,
    hubMember: o.hub_member === true,
    workspaceRoot,
    startedAt: shortText(o.started_at),
    // Daemons that answer their pid and start time always write workspace_root.
    echoes: typeof o.workspace_root === 'string',
  };
}

/**
 * The hub in `raw` (a parsed hub.lock), or null when it names none. The
 * origin is the lock's url without its path; a hub bound to every
 * interface is reached through loopback.
 */
export function readHubLock(raw: unknown): HubLock | null {
  const o = obj(raw);
  const pid = posInt(o?.pid);
  if (!o || o.schema_version !== RECORD_SCHEMA || !pid || typeof o.url !== 'string') return null;
  const base = httpBase(o.url);
  if (!base) return null;
  return {
    pid,
    origin: new URL(base).origin,
    version: shortText(o.version),
    workflow: absPath(o.workflow) ?? '',
    startedAt: shortText(o.started_at),
    // readHub sets it from the hub daemon's own record.
    echoes: false,
  };
}

/**
 * Whether a health answer (GET /api/v1/health, or the hub's) comes from the
 * process a record or hub.lock names. An itervox that knows its start time
 * answers its pid and startedAt: both must be the record's. One that
 * answers neither is older than that, and is taken on the caller's pid
 * check (the record's pid runs, as this user), unless the record says its
 * daemon answers both (`echoes`): then a silent answer is another program's.
 * Any other answer is not that process.
 */
export function sameProcess(
  body: unknown,
  want: { pid: number; startedAt: string; echoes?: boolean },
): boolean {
  const o = obj(body);
  if (!o) return false;
  if (o.pid === undefined && o.startedAt === undefined) return want.echoes !== true;
  return (
    o.pid === want.pid &&
    typeof o.startedAt === 'string' &&
    want.startedAt !== '' &&
    o.startedAt === want.startedAt
  );
}

/** The pid a daemon.pid file names ("<pid>\t<workflow>[\t<marker>]"), or undefined. */
export function pidFilePid(text: string): number | undefined {
  const first = text.trim().split('\t')[0] ?? '';
  return /^\d{1,10}$/.test(first) ? Number(first) : undefined;
}

/** What readRegistry needs from the machine; the extension passes node's, the tests their own. */
export interface RegistryIO {
  /** The registry directory: ~/.itervox/daemons. */
  dir: string;
  /** The names in a directory, or null when it cannot be read. */
  list(dir: string): Promise<string[] | null>;
  /** A regular file's text when it is at most `max` bytes, else null (missing, a directory, too big). */
  readSmall(path: string, max: number): Promise<string | null>;
  /** Whether a process with this pid runs as this user. */
  alive(pid: number): boolean;
}

function parse(text: string | null): unknown {
  if (text === null) return null;
  try {
    return JSON.parse(text) as unknown;
  } catch {
    return null;
  }
}

/**
 * The live daemons in the registry, sorted by workflow then pid: each
 * <pid>.json that reads as a record of this version, names the pid in its
 * file name, whose pid runs, and whose project's .itervox/daemon.pid names
 * that pid. A stale record is skipped, never removed (that is itervox's).
 */
export async function readRegistry(io: RegistryIO): Promise<DaemonRecord[]> {
  const names = (await io.list(io.dir)) ?? [];
  const out: DaemonRecord[] = [];
  for (const name of names) {
    const m = /^(\d{1,10})\.json$/.exec(name);
    if (!m) continue;
    const rec = readRecord(parse(await io.readSmall(join(io.dir, name), RECORD_MAX_BYTES)));
    if (!rec || rec.pid !== Number(m[1]) || !io.alive(rec.pid)) continue;
    const pidFile = await io.readSmall(join(rec.projectDir, '.itervox', 'daemon.pid'), 4096);
    if (pidFile === null || pidFilePid(pidFile) !== rec.pid) continue;
    out.push(rec);
  }
  return out.sort((a, b) =>
    a.workflow < b.workflow ? -1 : a.workflow > b.workflow ? 1 : a.pid - b.pid,
  );
}

/** The hub hub.lock names while its pid runs, or null (no hub, or one that stopped). */
export async function readHub(io: RegistryIO): Promise<HubLock | null> {
  const lock = readHubLock(parse(await io.readSmall(join(io.dir, HUB_LOCK), RECORD_MAX_BYTES)));
  if (!lock || !io.alive(lock.pid)) return null;
  // The hub runs in a daemon: its own record says whether it answers its
  // pid and start time.
  const own = readRecord(
    parse(await io.readSmall(join(io.dir, `${String(lock.pid)}.json`), RECORD_MAX_BYTES)),
  );
  return { ...lock, echoes: own?.pid === lock.pid && own.echoes };
}

/** A file's facts as lstat gives them (a symlink is not regular). */
export interface FileFacts {
  regular: boolean;
  size: number;
  /** The owner's uid, where the platform has one. */
  uid?: number;
}

export interface TokenFileIO {
  lstat(path: string): Promise<FileFacts | null>;
  realpath(path: string): Promise<string | null>;
  readSmall(path: string, max: number): Promise<string | null>;
  /** This process's uid, where the platform has one. */
  uid?: number;
}

/** A token as itervox makes and takes them: 16 to 512 printable characters, no spaces. */
export const TOKEN_SHAPE = /^[\x21-\x7e]{16,512}$/;

/**
 * The token a daemon that generated its own wrote to its token_file, or
 * undefined. Read only for token_source "generated", when the file is
 * <logs_dir>/api-token itself (the folder's real path is the logs folder's),
 * a regular file (not a link) of this user's of at most 1 KiB, holding one
 * line that is a token. Never logged or shown.
 */
export async function readTokenFile(
  io: TokenFileIO,
  rec: DaemonRecord,
): Promise<string | undefined> {
  if (rec.tokenSource !== 'generated' || rec.tokenFile === '' || rec.logsDir === '') return;
  if (basename(rec.tokenFile) !== TOKEN_FILE_NAME) return;
  const [dir, logs] = await Promise.all([
    io.realpath(dirname(rec.tokenFile)),
    io.realpath(rec.logsDir),
  ]);
  if (!dir || !logs || !samePath(dir, logs)) return;
  const facts = await io.lstat(rec.tokenFile);
  if (!facts?.regular || facts.size > TOKEN_FILE_MAX_BYTES) return;
  if (io.uid !== undefined && facts.uid !== undefined && facts.uid !== io.uid) return;
  const text = await io.readSmall(rec.tokenFile, TOKEN_FILE_MAX_BYTES);
  if (text === null) return;
  const lines = text.split(/\r?\n/).filter((l) => l.trim() !== '');
  if (lines.length !== 1) return;
  const token = lines[0].trim();
  return TOKEN_SHAPE.test(token) ? token : undefined;
}

// --- Paths -------------------------------------------------------------------

/** Paths compare without case on Windows and macOS, whose disks usually ignore it. */
const FOLD = process.platform === 'win32' || process.platform === 'darwin';

/** A path as compared: forward slashes on Windows, no trailing slash, case folded where disks ignore it. */
function norm(p: string): string {
  let s = process.platform === 'win32' ? p.replace(/\\/g, '/') : p;
  if (s.length > 1) s = s.replace(/\/+$/, '');
  return FOLD ? s.toLowerCase() : s;
}

/** Whether two real paths are the same folder. */
export function samePath(a: string, b: string): boolean {
  return norm(a) === norm(b);
}

/** Whether `child` is `parent` or inside it (both real paths). */
export function within(parent: string, child: string): boolean {
  const p = norm(parent);
  const c = norm(child);
  return c === p || c.startsWith(p.endsWith('/') ? p : `${p}/`);
}

/** Whether `child` is strictly inside `parent`. */
export function inside(parent: string, child: string): boolean {
  return within(parent, child) && !samePath(parent, child);
}

/** The folder names from `parent` down to `child` (which must be inside it). */
export function segmentsBelow(parent: string, child: string): string[] {
  if (!inside(parent, child)) return [];
  const p = parent.replace(/[\\/]+$/, '');
  return child
    .slice(p.length)
    .split(/[\\/]+/)
    .filter((s) => s !== '');
}
