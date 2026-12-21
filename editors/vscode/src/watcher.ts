// The daemon in the background, for the status bar and the alerts: GET
// /api/v1/summary every WATCH_MS while either is on (the panel reads the
// whole state on its own, only while it is visible). It sends the last
// ETag, so an idle daemon answers 304 and nothing is read. The token's
// scope (GET /api/v1/whoami) is read once per daemon and token: a viewer
// token gets alerts without answer buttons. Nothing here imports vscode.

import { daemonClient, parseJSON, type DaemonClient } from './client';
import type { Found } from './discovery';
import {
  apiError,
  statusForDiscovery,
  statusForHttp,
  statusNotASummary,
  statusUnreachable,
  type Status,
} from './status';
import { readSummary, type Summary } from './summary';

/** How often the summary is read while a daemon is found (ms). */
export const WATCH_MS = 5_000;
/** How often to look for a daemon while there is none (ms). */
export const IDLE_MS = 15_000;

export interface WatchState {
  /** The daemon and token found (answers make their own requests with them). */
  found: Found;
  /** The latest summary; absent while the daemon cannot be read. */
  summary?: Summary;
  /** The token's scope (viewer, operator, admin); absent when unknown. */
  scope?: string;
  /** Why there is no summary. */
  problem?: Status;
}

export interface WatcherDeps {
  /** Finds the daemon and the token, again on every read (a restarted daemon may move). */
  discover(): Promise<Found>;
  /** A new state (only when it differs from the last one). */
  onChange(state: WatchState): void;
  fetch?: typeof fetch;
  intervalMs?: number;
  idleMs?: number;
  /** A line for the output channel (never a token). */
  log?: (line: string) => void;
}

export class SummaryWatcher {
  readonly #deps: WatcherDeps;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #running = false;
  /** Bumped by stop() and refresh(): a read from before changes nothing. */
  #gen = 0;
  /** The daemon and token the client, ETag and scope belong to. */
  #who = '';
  #client: DaemonClient | undefined;
  #etag: string | undefined;
  /** null: asked, and the daemon does not say. */
  #scope: string | null | undefined;
  #fingerprint = '';
  state: WatchState = { found: { kind: 'no-folder' } };

  constructor(deps: WatcherDeps) {
    this.#deps = deps;
  }

  get running(): boolean {
    return this.#running;
  }

  /** Reads now and then on a timer until stop(). */
  start(): void {
    if (this.#running) return;
    this.#running = true;
    this.#schedule(0);
  }

  stop(): void {
    this.#running = false;
    this.#gen++;
    clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#client?.abort();
  }

  /** Forgets the ETag and the scope and reads again now (a token was stored or removed). */
  refresh(): void {
    this.#who = '';
    if (!this.#running) return;
    this.stop();
    this.start();
  }

  /** One read; resolves with the delay to the next. Exposed for the tests. */
  async poll(): Promise<number> {
    const gen = this.#gen;
    const live = () => gen === this.#gen;
    const every = this.#deps.intervalMs ?? WATCH_MS;
    const found = await this.#deps.discover();
    if (!live()) return every;
    if (found.kind !== 'found') {
      this.#forget();
      this.#set({ found, problem: statusForDiscovery(found) });
      return this.#deps.idleMs ?? IDLE_MS;
    }
    const who = `${found.base}\n${found.token}`;
    if (who !== this.#who || !this.#client) {
      this.#forget();
      this.#who = who;
      this.#client = daemonClient(found.base, found.token, this.#deps.fetch);
    }
    const client = this.#client;
    const res = await client.get('/api/v1/summary', this.#etag);
    if (!live()) return every;
    if (res?.status === 304 && this.state.summary) return every;
    if (!res || res.status !== 200) {
      this.#etag = undefined;
      this.#set({
        found,
        problem: res
          ? statusForHttp(
              found.base,
              res.status,
              apiError(res.body),
              found.tokenFrom,
              found.unreadable,
            )
          : statusUnreachable(found.base),
      });
      return every;
    }
    const summary = readSummary(parseJSON(res.body));
    if (!summary) {
      this.#etag = undefined;
      this.#set({ found, problem: statusNotASummary(found.base) });
      return every;
    }
    this.#etag = res.etag;
    if (this.#scope === undefined) {
      const who = await client.get('/api/v1/whoami');
      if (!live()) return every;
      const scope = (parseJSON(who?.status === 200 ? who.body : '') as { scope?: unknown } | null)
        ?.scope;
      this.#scope = typeof scope === 'string' && scope !== '' ? scope : null;
    }
    this.#set({ found, summary, scope: this.#scope ?? undefined });
    return every;
  }

  #forget(): void {
    this.#client?.abort();
    this.#client = undefined;
    this.#etag = undefined;
    this.#scope = undefined;
    this.#who = '';
  }

  #set(state: WatchState): void {
    this.state = state;
    // Compared only, never logged: `found` holds the token.
    const fingerprint = JSON.stringify(state);
    if (fingerprint === this.#fingerprint) return;
    this.#fingerprint = fingerprint;
    if (state.problem) this.#deps.log?.(`${state.problem.text} ${state.problem.hint ?? ''}`.trim());
    this.#deps.onChange(state);
  }

  #schedule(ms: number): void {
    const gen = this.#gen;
    this.#timer = setTimeout(() => {
      void this.poll()
        .catch((err: unknown) => {
          this.#deps.log?.(`summary read failed: ${String(err)}`);
          return this.#deps.intervalMs ?? WATCH_MS;
        })
        .then((next) => {
          if (this.#running && gen === this.#gen) this.#schedule(next);
        });
    }, ms);
  }
}
