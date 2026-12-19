// Requests to the daemon from the extension host, for the status bar, the
// alerts and the answers: the token goes only in the Authorization header,
// each request has a time limit, and the answer comes back as its status,
// body and ETag, or null when the daemon did not answer.

/** How long one request may take (ms). */
export const REQUEST_MS = 5_000;

export interface HttpResult {
  status: number;
  body: string;
  /** The ETag header as sent, quotes included. */
  etag?: string;
}

export interface DaemonClient {
  readonly base: string;
  get(path: string, ifNoneMatch?: string): Promise<HttpResult | null>;
  post(path: string, body: unknown): Promise<HttpResult | null>;
  /** Abandons the requests in flight (they answer null). */
  abort(): void;
}

export function daemonClient(
  base: string,
  token: string,
  fetchFn: typeof fetch = fetch,
  timeoutMs = REQUEST_MS,
): DaemonClient {
  const live = new Set<AbortController>();
  async function send(
    method: 'GET' | 'POST',
    path: string,
    headers: Record<string, string>,
    body?: string,
  ): Promise<HttpResult | null> {
    const abort = new AbortController();
    live.add(abort);
    const timer = setTimeout(() => abort.abort(), timeoutMs);
    try {
      const h: Record<string, string> = { Accept: 'application/json', ...headers };
      if (token) h.Authorization = `Bearer ${token}`;
      const res = await fetchFn(`${base}${path}`, {
        method,
        headers: h,
        body,
        signal: abort.signal,
      });
      return {
        status: res.status,
        body: await res.text(),
        etag: res.headers.get('etag') ?? undefined,
      };
    } catch {
      return null;
    } finally {
      clearTimeout(timer);
      live.delete(abort);
    }
  }
  return {
    base,
    get: (path, ifNoneMatch) =>
      send('GET', path, ifNoneMatch ? { 'If-None-Match': ifNoneMatch } : {}),
    post: (path, body) =>
      send('POST', path, { 'Content-Type': 'application/json' }, JSON.stringify(body)),
    abort() {
      for (const a of live) a.abort();
    },
  };
}

export function parseJSON(body: string): unknown {
  try {
    return JSON.parse(body);
  } catch {
    return null;
  }
}

/** The code of an API error body ({"error":{"code","message"}}), or "". */
export function errorCode(body: string): string {
  const err = (parseJSON(body) as { error?: { code?: unknown } } | null)?.error;
  return typeof err?.code === 'string' ? err.code : '';
}
