// The panel's data, read in the extension host (never in the page): every
// POLL_MS while the panel is visible, GET /api/v1/state becomes the Floor's
// input, and when the snapshot's feedSeq moves, the new feed events become
// cues. Nothing here imports vscode, so it runs under the tests as is.

import { newChoreographer, type Choreographer } from './cues';
import type { Found } from './discovery';
import { FEED_LIMIT, FeedReader, readFeedPage, type FeedPage } from './feed';
import type { FloorInput } from './floor';
import { toFloorInput, type ReadyPerson } from './floorInput';
import type { HostMessage } from './messages';
import { readSnapshot, type Snapshot } from './snapshot';
import {
  LOOKING,
  apiError,
  statusConnected,
  statusForDiscovery,
  statusForHttp,
  statusNotASnapshot,
  statusUnreachable,
  type Status,
} from './status';

/** How often the panel asks the daemon while it is visible (ms). */
export const POLL_MS = 2_000;
/** How long one request may take (ms). */
export const REQUEST_MS = 5_000;

export interface PollerDeps {
  /** Finds the daemon and the token, again on every poll (a restarted daemon may move). */
  discover(): Promise<Found>;
  /** Hands a message to the page. */
  post(msg: HostMessage): void;
  fetch?: typeof fetch;
  /** Now, in ms since the epoch. */
  now?: () => number;
  intervalMs?: number;
  /** A line for the output channel (never a token). */
  log?: (line: string) => void;
  /** The issues ready for your review: at the help desk, holding their page. */
  ready?: () => readonly ReadyPerson[];
}

export class CrewPoller {
  readonly #deps: PollerDeps;
  readonly #feed = new FeedReader();
  readonly #choreo: Choreographer = newChoreographer();
  #timer: ReturnType<typeof setTimeout> | undefined;
  #abort: AbortController | undefined;
  /** Bumped by stop(): a poll from before it changes nothing. */
  #gen = 0;
  #running = false;
  #floorJson = '';
  /** The last snapshot read, and from which daemon: redraw() draws it again. */
  #last: { base: string; snap: Snapshot } | undefined;
  /** What the page shows: sent again when it reloads (hidden, then shown). */
  floor: FloorInput | undefined;
  status: Status = LOOKING;
  /** The daemon's address, when the last poll found one. */
  base: string | undefined;

  constructor(deps: PollerDeps) {
    this.#deps = deps;
  }

  /** Polls now and then every POLL_MS until stop(). */
  start(): void {
    if (this.#running) return;
    this.#running = true;
    this.#schedule(0);
  }

  /** Stops polling; the feed starts again at its head next time (no replay). */
  stop(): void {
    this.#running = false;
    this.#gen++;
    clearTimeout(this.#timer);
    this.#timer = undefined;
    this.#abort?.abort();
    this.#abort = undefined;
    this.#feed.reset();
  }

  /** Polls again soon (a token was just stored). */
  refresh(): void {
    if (!this.#running) return;
    this.stop();
    this.start();
  }

  /** One poll; resolves when it is done. Exposed for the tests. */
  async poll(): Promise<void> {
    const gen = this.#gen;
    const live = () => gen === this.#gen;
    const found = await this.#deps.discover();
    if (!live()) return;
    this.base = found.kind === 'found' ? found.base : undefined;
    if (found.kind !== 'found') {
      this.#setStatus(statusForDiscovery(found));
      return;
    }
    const { base, token, tokenFrom } = found;
    const res = await this.#get(`${base}/api/v1/state`, token);
    if (!live()) return;
    if (!res) {
      this.#setStatus(statusUnreachable(base));
      return;
    }
    if (res.status < 200 || res.status > 299) {
      this.#setStatus(
        statusForHttp(base, res.status, apiError(res.body), tokenFrom, found.unreadable),
      );
      return;
    }
    const snap = readSnapshot(parseJSON(res.body));
    if (!snap) {
      this.#setStatus(statusNotASnapshot(base));
      return;
    }
    this.#last = { base, snap };
    this.#draw(base, snap);

    const events = await this.#feed.read(snap.feedSeq, (since) => this.#page(base, token, since));
    if (!live() || events.length === 0) return;
    const cues = this.#choreo.fromFeed(events, snap, this.#now());
    if (cues.length > 0) this.#deps.post({ type: 'cues', cues });
  }

  /** Hands the page the Floor for `snap` (and the ready list as it is now), if it changed. */
  #draw(base: string, snap: Snapshot): void {
    const input = toFloorInput(snap, this.#deps.ready?.() ?? []);
    const json = JSON.stringify(input);
    if (json !== this.#floorJson) {
      this.#floorJson = json;
      this.floor = input;
      this.#deps.post({ type: 'floor', input });
    }
    this.#setStatus(statusConnected(base, input));
  }

  /** Draws the last snapshot again, now: the ready list changed. */
  redraw(): void {
    if (this.#running && this.#last && this.base === this.#last.base)
      this.#draw(this.#last.base, this.#last.snap);
  }

  #now(): number {
    return this.#deps.now?.() ?? Date.now();
  }

  #schedule(ms: number): void {
    const gen = this.#gen;
    this.#timer = setTimeout(() => {
      void this.poll()
        .catch((err: unknown) => this.#deps.log?.(`poll failed: ${String(err)}`))
        .finally(() => {
          if (this.#running && gen === this.#gen) this.#schedule(this.#deps.intervalMs ?? POLL_MS);
        });
    }, ms);
  }

  #setStatus(status: Status): void {
    // A read that failed: redraw() must not bring back the last good one.
    if (status.level !== 'ok') this.#last = undefined;
    const changed = JSON.stringify(status) !== JSON.stringify(this.status);
    this.status = status;
    if (!changed) return;
    if (status.level !== 'ok') this.#deps.log?.(`${status.text} ${status.hint ?? ''}`.trim());
    this.#deps.post({ type: 'status', status });
  }

  /**
   * GET `url` and its body, within REQUEST_MS; null when the daemon did not
   * answer (or the poll was stopped).
   */
  async #get(url: string, token: string): Promise<{ status: number; body: string } | null> {
    const abort = new AbortController();
    this.#abort = abort;
    const timer = setTimeout(() => abort.abort(), REQUEST_MS);
    try {
      const headers: Record<string, string> = { Accept: 'application/json' };
      if (token) headers.Authorization = `Bearer ${token}`;
      const res = await (this.#deps.fetch ?? fetch)(url, { headers, signal: abort.signal });
      return { status: res.status, body: await res.text() };
    } catch {
      return null;
    } finally {
      clearTimeout(timer);
    }
  }

  async #page(base: string, token: string, since: number): Promise<FeedPage> {
    const url = `${base}/api/v1/feed?since=${String(Math.max(0, Math.floor(since)))}&limit=${String(FEED_LIMIT)}`;
    const res = await this.#get(url, token);
    if (!res || res.status !== 200)
      throw new Error(`feed: ${res ? String(res.status) : 'no answer'}`);
    const page = readFeedPage(parseJSON(res.body));
    if (!page) throw new Error('feed: not a feed page');
    return page;
  }
}

function parseJSON(body: string): unknown {
  try {
    return JSON.parse(body);
  } catch {
    return null;
  }
}
