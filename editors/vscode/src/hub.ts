// The machine's hub (internal/hub, docs/api.md "Hub"): one daemon serves,
// on loopback (127.0.0.1:8089 by default), every project on the machine at
// one address. hub.lock in the registry directory names it while it serves
// (registry.ts). Everything but GET /hub/api/v1/health needs a hub token,
// which only the hub's own store holds: `itervox token create --hub` makes
// one and prints it alone on stdout. GET /hub/api/v1/projects lists the
// members, each with its own GET /api/v1/summary; /hub/p/{name}/api/v1/...
// reaches a member's API through the hub with the hub token's scope.
//
// The editor makes its hub token only when you ask it to (after a dialog
// that says what runs): the itervox binary of the daemon that serves the
// hub, else the itervox.crew.itervoxPath setting, else `itervox` on PATH,
// run with execFile, an argument list (no shell) and a time limit. The
// token is kept in the editor's secret storage and goes to the hub's
// address only, and only while the hub there answers its health check as
// the process hub.lock names (its pid and start time): a hub killed before
// it emptied its lock leaves an address another local user may answer at.
// Nothing here imports vscode.

import { execFile } from 'node:child_process';
import { isAbsolute } from 'node:path';
import { daemonClient, parseJSON, REQUEST_MS, type DaemonClient } from './client';
import {
  absPath,
  httpBase,
  sameProcess,
  TOKEN_SHAPE,
  type DaemonRecord,
  type HubLock,
} from './registry';
import { readSummary, type Summary } from './summary';

/** The name and scope of the token the editor makes for itself. */
export const HUB_TOKEN_NAME = 'itervox-vscode';
export const HUB_TOKEN_SCOPE = 'operator';
/** How long making the token may take (ms). */
export const MINT_MS = 20_000;
/** How long a hub health check may take (ms). */
export const HUB_PROBE_MS = 2_000;

/** The arguments that make the editor's hub token. */
export function mintArgs(): string[] {
  return ['token', 'create', '--hub', '--name', HUB_TOKEN_NAME, '--scope', HUB_TOKEN_SCOPE];
}

/** The hub's API root on `origin`. */
export const hubApi = (origin: string): string => `${origin}/hub/api/v1`;

/** The hub's route to a member's API (append /api/v1/...): its project name escaped. */
export const hubRoute = (origin: string, name: string): string =>
  `${origin}/hub/p/${encodeURIComponent(name)}`;

/** How a member is: as the hub last read it. */
export type MemberHealth = 'ok' | 'unreachable' | 'unauthorized' | 'error';
const HEALTH: ReadonlySet<string> = new Set(['ok', 'unreachable', 'unauthorized', 'error']);

/** One project the hub serves (GET /hub/api/v1/projects). */
export interface HubProject {
  /** Unique on the hub: the {name} of /hub/p/{name}. */
  name: string;
  workflow: string;
  projectDir: string;
  pid: number;
  /** The member's own address (its dashboard). */
  base: string;
  version: string;
  health: MemberHealth;
  /** Why it is not ok (plain text, at most 200 characters). */
  error: string;
  /** Whether /hub/p/{name}/api/v1/... reaches it. */
  proxied: boolean;
  summary?: Summary;
}

type Obj = Record<string, unknown>;
const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;
// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f]/g;
const text = (v: unknown, max = 200): string =>
  typeof v === 'string' ? v.replace(CONTROL, ' ').trim().slice(0, max) : '';

/** A project name the hub could have made: no slash, no control character, at most 200 characters. */
export function plausibleProjectName(v: unknown): v is string {
  return (
    typeof v === 'string' &&
    v !== '' &&
    v !== '.' &&
    v !== '..' &&
    v.length <= 200 &&
    !/[/\\]/.test(v) &&
    !new RegExp(CONTROL.source).test(v)
  );
}

/** The members in a parsed GET /hub/api/v1/projects body, or null when it is not one. A malformed row is dropped. */
export function readHubProjects(raw: unknown): HubProject[] | null {
  const o = obj(raw);
  if (!o || !Array.isArray(o.projects)) return null;
  const out: HubProject[] = [];
  const names = new Set<string>();
  for (const item of o.projects) {
    const p = obj(item);
    if (!p || !plausibleProjectName(p.name) || names.has(p.name)) continue;
    const workflow = absPath(p.workflow);
    const projectDir = absPath(p.projectDir);
    const base = typeof p.url === 'string' ? httpBase(p.url) : null;
    const pid = typeof p.pid === 'number' && Number.isInteger(p.pid) && p.pid > 0 ? p.pid : 0;
    if (!workflow || !projectDir || !base) continue;
    const summary = p.summary === undefined ? null : readSummary(p.summary);
    names.add(p.name);
    out.push({
      name: p.name,
      workflow,
      projectDir,
      pid,
      base,
      version: text(p.version, 64),
      health: (typeof p.health === 'string' && HEALTH.has(p.health)
        ? p.health
        : 'error') as MemberHealth,
      error: text(p.error),
      proxied: p.proxied === true,
      ...(summary ? { summary } : {}),
    });
  }
  return out;
}

/**
 * Whether the hub hub.lock names answers its health check
 * ({"status":"ok","hub":true}) as itself: with the lock's pid and start
 * time, or with neither (an older hub, taken on the lock's pid check).
 */
export async function hubHealthy(
  lock: Pick<HubLock, 'origin' | 'pid' | 'startedAt'>,
  fetchFn: typeof fetch = fetch,
  timeoutMs = HUB_PROBE_MS,
): Promise<boolean> {
  const res = await daemonClient(`${lock.origin}/hub`, '', fetchFn, timeoutMs).get(
    '/api/v1/health',
  );
  if (res?.status !== 200) return false;
  const body = parseJSON(res.body);
  return (body as { hub?: unknown } | null)?.hub === true && sameProcess(body, lock);
}

export type HubCheck =
  | { ok: true; scope: string }
  /** 401: the hub does not take the token (revoked, or another machine's). */
  | { ok: false; why: 'refused' }
  /** No answer, or one that is not the hub's. */
  | { ok: false; why: 'unreachable' | 'error'; status?: number };

/** Whether the hub takes `token` (GET /hub/api/v1/whoami), and its scope. */
export async function hubWhoami(client: DaemonClient): Promise<HubCheck> {
  const res = await client.get('/api/v1/whoami');
  if (!res) return { ok: false, why: 'unreachable' };
  if (res.status === 401) return { ok: false, why: 'refused' };
  const body = parseJSON(res.body) as { principal?: { scope?: unknown }; hub?: unknown } | null;
  if (res.status !== 200 || body?.hub !== true)
    return { ok: false, why: 'error', status: res.status };
  const scope = body.principal?.scope;
  return { ok: true, scope: typeof scope === 'string' ? scope : '' };
}

/** A client for the hub's own API (/hub/api/v1/...). */
export const hubClient = (
  origin: string,
  token: string,
  fetchFn?: typeof fetch,
  timeoutMs = REQUEST_MS,
): DaemonClient => daemonClient(`${origin}/hub`, token, fetchFn, timeoutMs);

// --- Making the editor's hub token ---------------------------------------------

/** What running a program gave: its exit code and output. Rejects when it could not run (err.code ENOENT) or ran too long. */
export type Exec = (
  file: string,
  args: readonly string[],
  opts: { timeoutMs: number; cwd?: string },
) => Promise<{ code: number; stdout: string; stderr: string }>;

/** execFile: no shell, an argument list, a time limit, a small output cap. */
export const nodeExec: Exec = (file, args, opts) =>
  new Promise((resolve, reject) => {
    const child = execFile(
      file,
      [...args],
      {
        timeout: opts.timeoutMs,
        cwd: opts.cwd,
        maxBuffer: 64 * 1024,
        windowsHide: true,
        encoding: 'utf8',
        shell: false,
      },
      (err, stdout, stderr) => {
        if (err && typeof err.code !== 'number') {
          reject(err);
          return;
        }
        resolve({ code: err ? Number(err.code) : 0, stdout, stderr });
      },
    );
    child.stdin?.end();
  });

/** The secret `itervox token create` printed: its one non-empty stdout line, a token, or null. */
export function parseCreatedToken(stdout: string): string | null {
  const lines = stdout
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== '');
  return lines.length === 1 && TOKEN_SHAPE.test(lines[0]) ? lines[0] : null;
}

/** Which itervox binary makes the token, and why that one. */
export interface Binary {
  bin: string;
  from: 'hub-daemon' | 'setting' | 'path';
}

/**
 * The itervox binary to run: the one the daemon serving the hub runs (its
 * record's executable, when that file is there), else the
 * itervox.crew.itervoxPath setting, else `itervox` on PATH.
 */
export function itervoxBinary(
  hubDaemon: DaemonRecord | undefined,
  setting: string | undefined,
  isFile: (path: string) => boolean,
): Binary {
  const exe = hubDaemon?.executable;
  if (exe && isAbsolute(exe) && isFile(exe)) return { bin: exe, from: 'hub-daemon' };
  const s = setting?.trim();
  if (s && !new RegExp(CONTROL.source).test(s)) return { bin: s, from: 'setting' };
  return { bin: process.platform === 'win32' ? 'itervox.exe' : 'itervox', from: 'path' };
}

export type MintResult =
  | { ok: true; token: string }
  | { ok: false; why: 'missing' | 'timeout' | 'failed' | 'output'; detail: string };

/** The first line a program wrote to stderr, cut to 200 characters (it never holds the secret: that goes to stdout). */
function firstLine(s: string): string {
  return (
    s
      .split(/\r?\n/)
      .map((l) => l.trim())
      .find((l) => l !== '') ?? ''
  )
    .replace(CONTROL, ' ')
    .slice(0, 200);
}

/** Runs `<bin> token create --hub --name itervox-vscode --scope operator` and reads the secret it prints. */
export async function mintHubToken(
  exec: Exec,
  bin: string,
  opts: { timeoutMs?: number; cwd?: string } = {},
): Promise<MintResult> {
  let r: { code: number; stdout: string; stderr: string };
  try {
    r = await exec(bin, mintArgs(), { timeoutMs: opts.timeoutMs ?? MINT_MS, cwd: opts.cwd });
  } catch (err) {
    const e = err as { code?: unknown; killed?: unknown; signal?: unknown };
    if (e.code === 'ENOENT' || e.code === 'EACCES')
      return { ok: false, why: 'missing', detail: String(e.code) };
    if (e.killed === true || e.signal === 'SIGTERM' || e.code === 'ETIMEDOUT')
      return { ok: false, why: 'timeout', detail: '' };
    return { ok: false, why: 'failed', detail: typeof e.code === 'string' ? e.code : '' };
  }
  if (r.code !== 0) return { ok: false, why: 'failed', detail: firstLine(r.stderr) };
  const token = parseCreatedToken(r.stdout);
  return token ? { ok: true, token } : { ok: false, why: 'output', detail: '' };
}

// --- The hub as the editor sees it --------------------------------------------

export type HubState =
  /** No hub serves on this machine. */
  | { kind: 'absent' }
  /** hub.lock names one, but it does not answer. */
  | { kind: 'down'; lock: HubLock }
  /** It serves; the editor holds no token for it. */
  | { kind: 'available'; lock: HubLock }
  /** It serves, and refuses the token the editor holds. */
  | { kind: 'refused'; lock: HubLock }
  /** Connected: its members, read with the editor's token. */
  | { kind: 'connected'; lock: HubLock; scope: string; projects: HubProject[] };

export interface HubWatchDeps {
  /** hub.lock, read again each time (registry.ts readHub). */
  lock(): Promise<HubLock | null>;
  /** The editor's hub token, if it holds one. */
  token(): Promise<string | undefined>;
  fetch?: typeof fetch;
  /** How long a read is reused (ms). */
  ttlMs?: number;
  now?: () => number;
}

/**
 * Reads the hub: its lock, its health, and with the editor's token its
 * members. A read is reused for ttlMs, and reads asked for at once share
 * one; refresh() forgets it.
 */
export class HubWatch {
  readonly #deps: HubWatchDeps;
  #last: { at: number; state: HubState; token?: string } | undefined;
  #inflight: Promise<{ state: HubState; token?: string }> | undefined;
  #gen = 0;

  constructor(deps: HubWatchDeps) {
    this.#deps = deps;
  }

  #now(): number {
    return this.#deps.now?.() ?? Date.now();
  }

  /** Forgets the last read (a token was made or removed). */
  refresh(): void {
    this.#last = undefined;
    this.#inflight = undefined;
    this.#gen++;
  }

  /** The hub's state now (or as read less than ttlMs ago). */
  async state(): Promise<HubState> {
    return (await this.#read()).state;
  }

  /** The hub's route to the member running `rec`, with the token, while connected and it is proxied. */
  async route(rec: DaemonRecord): Promise<{ base: string; token: string } | undefined> {
    const { state, token } = await this.#read();
    if (state.kind !== 'connected' || !token) return undefined;
    const p = state.projects.find((x) => x.workflow === rec.workflow && x.proxied);
    return p ? { base: hubRoute(state.lock.origin, p.name), token } : undefined;
  }

  async #read(): Promise<{ state: HubState; token?: string }> {
    const ttl = this.#deps.ttlMs ?? 3_000;
    if (this.#last && this.#now() - this.#last.at < ttl) return this.#last;
    if (this.#inflight) return this.#inflight;
    const gen = this.#gen;
    // A read that failed (secret storage refused, say) is not kept: the next one reads again.
    const p: Promise<{ state: HubState; token?: string }> = this.#readNow().then(
      (r) => {
        if (gen === this.#gen) {
          this.#last = { at: this.#now(), ...r };
          this.#inflight = undefined;
        }
        return r;
      },
      (err: unknown) => {
        if (gen === this.#gen && this.#inflight === p) this.#inflight = undefined;
        throw err;
      },
    );
    this.#inflight = p;
    return p;
  }

  async #readNow(): Promise<{ state: HubState; token?: string }> {
    const lock = await this.#deps.lock();
    if (!lock) return { state: { kind: 'absent' } };
    // Not the hub the lock names (or no answer): nothing is sent there.
    if (!(await hubHealthy(lock, this.#deps.fetch))) return { state: { kind: 'down', lock } };
    const token = (await this.#deps.token())?.trim();
    if (!token) return { state: { kind: 'available', lock } };
    const client = hubClient(lock.origin, token, this.#deps.fetch);
    const who = await hubWhoami(client);
    if (!who.ok)
      return { state: who.why === 'refused' ? { kind: 'refused', lock } : { kind: 'down', lock } };
    const res = await client.get('/api/v1/projects');
    const projects = res?.status === 200 ? readHubProjects(parseJSON(res.body)) : null;
    if (!projects) return { state: { kind: 'down', lock } };
    return { state: { kind: 'connected', lock, scope: who.scope, projects }, token };
  }
}
