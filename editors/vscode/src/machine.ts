// The registry and the daemons as this machine has them: node's file
// system under the editor's home folder (~/.itervox/daemons), process ids,
// and the daemons' health checks, with short-lived memories so the views
// and the status bar, which all look for the daemon every few seconds, do
// not read the disk or ask a daemon on every look. Every daemon and hub the
// registry names runs as this user: a pid another user's process holds is
// not one of them, and a health answer must come from the record's own
// process (registry.ts sameProcess) before anything is sent there. Nothing
// here imports vscode.

import { lstat, readFile, readdir, realpath, stat } from 'node:fs/promises';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { daemonClient, parseJSON } from './client';
import type { RegistrySource } from './discovery';
import {
  readHub,
  readRegistry,
  readTokenFile,
  sameProcess,
  type DaemonRecord,
  type FileFacts,
  type HubLock,
  type RegistryIO,
  type TokenFileIO,
} from './registry';

/** How long a daemon's health check may take (ms). */
export const PROBE_MS = 1_500;
/** How long the registry, a health check or a resolved path is reused (ms). */
export const REUSE_MS = 2_000;

/** ~/.itervox/daemons under `home`. */
export const registryDir = (home: string = homedir()): string => join(home, '.itervox', 'daemons');

/**
 * Whether a process with this pid runs as this user (signal 0). EPERM, a
 * process another user runs, is not one: every itervox daemon and hub the
 * registry names runs as the user whose home holds it.
 */
export function pidAlive(
  pid: number,
  kill: (pid: number, signal: number) => unknown = (p, sig) => process.kill(p, sig),
): boolean {
  try {
    kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

/** A regular file's text when it is at most `max` bytes, else null. */
export async function readSmall(path: string, max: number): Promise<string | null> {
  try {
    const s = await stat(path);
    if (!s.isFile() || s.size > max) return null;
    const text = await readFile(path, 'utf8');
    return text.length > max ? null : text;
  } catch {
    return null;
  }
}

export async function realPath(path: string): Promise<string | null> {
  try {
    return await realpath(path);
  } catch {
    return null;
  }
}

async function fileFacts(path: string): Promise<FileFacts | null> {
  try {
    const s = await lstat(path);
    return {
      regular: s.isFile(),
      size: s.size,
      ...(process.platform === 'win32' ? {} : { uid: s.uid }),
    };
  } catch {
    return null;
  }
}

/** The registry's file system IO for `dir`. */
export function nodeRegistryIO(dir: string): RegistryIO {
  return {
    dir,
    async list(d) {
      try {
        return await readdir(d);
      } catch {
        return null;
      }
    },
    readSmall,
    alive: pidAlive,
  };
}

/** The token file IO (lstat, real paths, this process's uid). */
export const nodeTokenFileIO: TokenFileIO = {
  lstat: fileFacts,
  realpath: realPath,
  readSmall,
  ...(typeof process.getuid === 'function' ? { uid: process.getuid() } : {}),
};

/**
 * Whether the daemon a record names answers GET /api/v1/health with 200,
 * as itself: an answer that names another pid or start time is another
 * program at the record's address (sameProcess).
 */
export async function daemonHealthy(
  rec: Pick<DaemonRecord, 'base' | 'pid' | 'startedAt'>,
  fetchFn: typeof fetch = fetch,
  timeoutMs = PROBE_MS,
): Promise<boolean> {
  const res = await daemonClient(rec.base, '', fetchFn, timeoutMs).get('/api/v1/health');
  return res?.status === 200 && sameProcess(parseJSON(res.body), rec);
}

export interface MachineDeps {
  /** The registry directory (~/.itervox/daemons). */
  dir: string;
  fetch?: typeof fetch;
  now?: () => number;
  reuseMs?: number;
  /** The hub's route to a member (hub.ts HubWatch.route). */
  viaHub?(rec: DaemonRecord): Promise<{ base: string; token: string } | undefined>;
  io?: RegistryIO;
  tokenIO?: TokenFileIO;
}

/** A memory of one value per key, each for `ms`, sharing the read in flight. */
class Reuse<T> {
  readonly #ms: number;
  readonly #now: () => number;
  readonly #got = new Map<string, { at: number; value: Promise<T> }>();
  constructor(ms: number, now: () => number) {
    this.#ms = ms;
    this.#now = now;
  }
  get(key: string, read: () => Promise<T>): Promise<T> {
    const hit = this.#got.get(key);
    if (hit && this.#now() - hit.at < this.#ms) return hit.value;
    if (this.#got.size > 200) this.#got.clear();
    const value = read();
    this.#got.set(key, { at: this.#now(), value });
    return value;
  }
  clear(): void {
    this.#got.clear();
  }
}

/** The machine's daemons for discovery and the Projects view, read at most every reuseMs. */
export class Machine implements RegistrySource {
  readonly #deps: MachineDeps;
  readonly #io: RegistryIO;
  readonly #tokenIO: TokenFileIO;
  readonly #daemons: Reuse<DaemonRecord[]>;
  readonly #hub: Reuse<HubLock | null>;
  readonly #health: Reuse<boolean>;
  readonly #paths: Reuse<string | null>;

  constructor(deps: MachineDeps) {
    this.#deps = deps;
    this.#io = deps.io ?? nodeRegistryIO(deps.dir);
    this.#tokenIO = deps.tokenIO ?? nodeTokenFileIO;
    const now = deps.now ?? Date.now;
    const ms = deps.reuseMs ?? REUSE_MS;
    this.#daemons = new Reuse(ms, now);
    this.#hub = new Reuse(ms, now);
    this.#health = new Reuse(ms * 2, now);
    this.#paths = new Reuse(ms * 5, now);
  }

  /** Forgets what was read (Refresh, a token stored). */
  forget(): void {
    this.#daemons.clear();
    this.#hub.clear();
    this.#health.clear();
    this.#paths.clear();
  }

  daemons(): Promise<DaemonRecord[]> {
    return this.#daemons.get('', () => readRegistry(this.#io).catch(() => []));
  }

  hubLock(): Promise<HubLock | null> {
    return this.#hub.get('', () => readHub(this.#io).catch(() => null));
  }

  realpath(path: string): Promise<string | null> {
    return this.#paths.get(path, () => realPath(path));
  }

  healthy(rec: DaemonRecord): Promise<boolean> {
    const key = `${rec.base}\n${String(rec.pid)}\n${rec.startedAt}`;
    return this.#health.get(key, () => daemonHealthy(rec, this.#deps.fetch));
  }

  tokenFile(rec: DaemonRecord): Promise<string | undefined> {
    return readTokenFile(this.#tokenIO, rec).catch(() => undefined);
  }

  readFile(path: string): Promise<string | null> {
    return readSmall(path, 64 * 1024);
  }

  viaHub(rec: DaemonRecord): Promise<{ base: string; token: string } | undefined> {
    return (this.#deps.viaHub?.(rec) ?? Promise.resolve(undefined)).catch(() => undefined);
  }
}
