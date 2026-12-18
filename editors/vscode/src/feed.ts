// The event feed read by cursor, like the dashboard's feed reader
// (web/src/hooks/useFeedReader.ts): the snapshot carries the feed's newest
// seq (feedSeq); when it moves past the cursor, the new events are read with
// GET /api/v1/feed?since=<cursor>&limit=200. It starts at the head, so
// opening the panel replays nothing.

import type { FeedEvent } from './cues';

/** Events asked for per page. */
export const FEED_LIMIT = 200;
/** Pages read per poll at most; the rest wait for the next poll. */
export const MAX_PAGES = 5;

export interface FeedPage {
  events: FeedEvent[];
  nextSeq: number;
  headSeq: number;
  /** The cursor is older than anything the feed still holds. */
  truncated: boolean;
  hasMore: boolean;
}

type Obj = Record<string, unknown>;
const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;
const num = (v: unknown): number | undefined =>
  typeof v === 'number' && Number.isFinite(v) ? v : undefined;

/** The page in `raw` (a parsed /api/v1/feed body), or null if it is not one. */
export function readFeedPage(raw: unknown): FeedPage | null {
  const o = obj(raw);
  const nextSeq = num(o?.nextSeq);
  const headSeq = num(o?.headSeq);
  if (!o || nextSeq === undefined || headSeq === undefined) return null;
  const events: FeedEvent[] = [];
  for (const item of Array.isArray(o.events) ? o.events : []) {
    const e = obj(item);
    const seq = num(e?.seq);
    if (!e || seq === undefined || typeof e.kind !== 'string' || typeof e.ts !== 'string') continue;
    events.push({
      seq,
      ts: e.ts,
      kind: e.kind,
      identifier: typeof e.identifier === 'string' ? e.identifier : '',
      payload: obj(e.payload) ?? {},
    });
  }
  return { events, nextSeq, headSeq, truncated: o.truncated === true, hasMore: o.hasMore === true };
}

export class FeedReader {
  #cursor: number | null = null;
  #head = 0;

  /** Starts again at the head on the next read (the panel was hidden). */
  reset(): void {
    this.#cursor = null;
    this.#head = 0;
  }

  /**
   * The events after the cursor, given the snapshot's feedSeq. The first
   * call only sets the cursor. A failed page ends the read; the next call
   * reads again from where it stopped.
   */
  async read(
    feedSeq: number | undefined,
    fetchPage: (since: number) => Promise<FeedPage>,
  ): Promise<FeedEvent[]> {
    if (feedSeq === undefined) return [];
    // First read, or a feed that started over (the daemon lost its file).
    if (this.#cursor === null || feedSeq < this.#cursor) {
      this.#cursor = feedSeq;
      this.#head = feedSeq;
      return [];
    }
    this.#head = Math.max(this.#head, feedSeq);
    const out: FeedEvent[] = [];
    try {
      for (let pages = 0; this.#cursor < this.#head && pages < MAX_PAGES; pages++) {
        const page = await fetchPage(this.#cursor);
        if (page.truncated) {
          // Events were lost: skip to the head.
          this.#cursor = page.headSeq;
          this.#head = page.headSeq;
          break;
        }
        this.#cursor = Math.max(this.#cursor, page.nextSeq);
        this.#head = Math.max(this.#head, page.headSeq);
        out.push(...page.events);
        if (page.events.length === 0 && !page.hasMore) break;
      }
    } catch {
      // The next read starts from the same cursor.
    }
    return out;
  }
}
