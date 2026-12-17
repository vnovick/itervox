// The event feed (GET /api/v1/feed) for crew mode's animations: the script
// says what just happened, moves the snapshot's feedSeq, and the dashboard's
// feed reader pulls the new events and plays them on the Floor. Each event
// is stamped with the page's clock, so it is never stale there. Generic
// data only.

import type { Page } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import type { FeedEvent } from '../../../src/types/schemas';

/** An event as the script states it; the mock adds seq and ts. */
export type Happening = Pick<FeedEvent, 'kind' | 'identifier' | 'payload'>;

export interface FeedMock {
  /** The newest seq (the snapshot's feedSeq): `start` until something happens. */
  readonly head: number;
  /** Appends `list`, stamped with the page's time now; returns the new head. */
  push(page: Page, list: readonly Happening[]): Promise<number>;
}

const FEED = /\/api\/v1\/feed(\?|$)/;

/** Serves the feed from `start` on. Install before the dashboard's own mocks: the first override wins. */
export function mockFeed(api: MockApiHandle, start: number): FeedMock {
  const events: FeedEvent[] = [];
  const head = () => (events.length > 0 ? events[events.length - 1].seq : start);
  api.override(FEED, (route) => {
    const since = Number(new URL(route.request().url()).searchParams.get('since') ?? '0');
    const out = events.filter((e) => e.seq > since);
    return route.fulfill({
      json: {
        events: out,
        nextSeq: out.length > 0 ? out[out.length - 1].seq : since,
        headSeq: head(),
        oldestSeq: 1,
        truncated: false,
        hasMore: false,
      },
    });
  });
  return {
    get head() {
      return head();
    },
    async push(page, list) {
      const ts = await page.evaluate(() => new Date().toISOString());
      for (const e of list) events.push({ seq: head() + 1, ts, ...e });
      return head();
    },
  };
}

/** Resolves when the dashboard next reads the feed (its cues start then). */
export function feedRead(page: Page): Promise<unknown> {
  return page.waitForResponse(FEED);
}
