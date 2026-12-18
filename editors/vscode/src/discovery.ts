// Finding the daemon for the open workspace, the way itervox's terminal
// commands do (cmd/itervox/daemon_client.go, client()): the address from
// <folder>/.itervox/dashboard_url (any ?query and trailing / dropped), the
// token from the one stored with "Itervox: Set access token", else
// ITERVOX_API_TOKEN in the editor's environment, else ITERVOX_API_TOKEN= in
// <folder>/.itervox/.env. A token is not required: a daemon started with
// server.allow_unauthenticated answers without one.

/** Where the token came from (never the token itself). */
export type TokenSource = 'stored' | 'env' | 'env-file' | 'none';

export type Found =
  | { kind: 'no-folder' }
  | { kind: 'no-daemon'; folders: string[] }
  | { kind: 'bad-url'; folder: Folder }
  | { kind: 'found'; folder: Folder; base: string; token: string; tokenFrom: TokenSource };

/** A workspace folder: an id (its URI) and the name people see. */
export interface Folder {
  id: string;
  name: string;
}

export interface DiscoveryIO {
  folders: readonly Folder[];
  /** A file under the folder, or null when it cannot be read. */
  read(folder: Folder, path: readonly string[]): Promise<string | null>;
  /** The token stored for the folder, if any. */
  stored(folder: Folder): Promise<string | undefined>;
  /** ITERVOX_API_TOKEN in the editor's environment. */
  env: string | undefined;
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
  if (!line) return null;
  let url: URL;
  try {
    url = new URL(line.trim());
  } catch {
    return null;
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
  if (url.hostname === '0.0.0.0') url.hostname = '127.0.0.1';
  else if (url.hostname === '[::]') url.hostname = '[::1]';
  url.search = '';
  url.hash = '';
  return url.toString().replace(/\/+$/, '');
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

/** The folder whose daemon the panel shows: the first with a dashboard_url file. */
export async function discover(io: DiscoveryIO): Promise<Found> {
  if (io.folders.length === 0) return { kind: 'no-folder' };
  for (const folder of io.folders) {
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
    return { kind: 'found', folder, base, ...pickToken(stored, io.env, envFile) };
  }
  return { kind: 'no-daemon', folders: io.folders.map((f) => f.name) };
}
