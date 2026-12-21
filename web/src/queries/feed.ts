// #213 — the event feed, read by cursor. Not a TanStack query: the Floor's
// feed reader (hooks/useFeedReader.ts) pulls each new page once, when the
// snapshot's feedSeq moves past its cursor, and hands the events on.

import { authedFetch } from '../auth/authedFetch';
import { FeedPageSchema, type FeedPage } from '../types/schemas';

/** The feed's events after `since` (at most `limit`). Throws on a failed request. */
export async function fetchFeed(since: number, limit = 200): Promise<FeedPage> {
  const res = await authedFetch(
    `/api/v1/feed?since=${String(Math.max(0, Math.floor(since)))}&limit=${String(limit)}`,
  );
  if (!res.ok) throw new Error(`feed: ${String(res.status)}`);
  return FeedPageSchema.parse(await res.json());
}
