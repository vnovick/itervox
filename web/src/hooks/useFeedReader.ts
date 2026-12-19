import { useEffect, useRef } from 'react';
import { fetchFeed } from '../queries/feed';
import { useItervoxStore } from '../store/itervoxStore';
import type { FeedEvent } from '../types/schemas';

/**
 * #213 — new event-feed entries, for the Floor's choreographer. The snapshot
 * carries the feed's newest seq (`feedSeq`; the SSE `feed` frame announces
 * the same number). When it moves past the cursor, the new entries are read
 * with `GET /api/v1/feed?since=<cursor>` and handed to `onEvents` in order.
 * It starts at the head (history is never replayed), reads only while
 * `enabled` (enabling again starts at the head again), and skips ahead when
 * the feed says events were lost (`truncated`). A failed read is retried on
 * the next move of `feedSeq`.
 */
export function useFeedReader(enabled: boolean, onEvents: (events: FeedEvent[]) => void): void {
  const feedSeq = useItervoxStore((s) => s.snapshot?.feedSeq);
  const cursor = useRef<number | null>(null);
  const head = useRef(0);
  const reading = useRef(false);
  const handler = useRef(onEvents);
  useEffect(() => {
    handler.current = onEvents;
  });

  useEffect(() => {
    if (!enabled) {
      cursor.current = null;
      return;
    }
    if (feedSeq === undefined) return;
    head.current = Math.max(head.current, feedSeq);
    if (cursor.current === null) {
      cursor.current = feedSeq;
      return;
    }
    if (reading.current || cursor.current >= head.current) return;
    reading.current = true;
    // Read through a call: the cursor can be reset while a page is loading.
    const disabled = () => cursor.current === null;
    const pump = async () => {
      try {
        while (cursor.current !== null && cursor.current < head.current) {
          const page = await fetchFeed(cursor.current);
          if (disabled()) return; // disabled meanwhile
          if (page.truncated) {
            cursor.current = page.headSeq;
            return;
          }
          cursor.current = Math.max(cursor.current, page.nextSeq);
          head.current = Math.max(head.current, page.headSeq);
          if (page.events.length > 0) handler.current(page.events);
          else if (!page.hasMore) return;
        }
      } catch {
        // The next feedSeq move reads again from the same cursor.
      } finally {
        reading.current = false;
      }
    };
    void pump();
  }, [enabled, feedSeq]);
}
