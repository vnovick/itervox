import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { FeedEvent } from '../cues';
import { FeedReader, MAX_PAGES, readFeedPage, type FeedPage } from '../feed';

const event = (seq: number): FeedEvent => ({
  seq,
  ts: '2026-12-18T12:00:00Z',
  kind: 'pr_merged',
  identifier: `DEMO-${String(seq)}`,
  payload: {},
});

/** A daemon's feed holding events 1..head, served `per` at a time. */
function feed(head: number, per = 200) {
  const asked: number[] = [];
  const fetchPage = async (since: number): Promise<FeedPage> => {
    asked.push(since);
    const events: FeedEvent[] = [];
    for (let s = since + 1; s <= head && events.length < per; s++) events.push(event(s));
    return {
      events,
      nextSeq: events.length > 0 ? events[events.length - 1].seq : Math.min(since, head),
      headSeq: head,
      truncated: since > head,
      hasMore: events.length > 0 && events[events.length - 1].seq < head,
    };
  };
  return { asked, fetchPage };
}

const seqs = (events: FeedEvent[]) => events.map((e) => e.seq);

describe('FeedReader', () => {
  it('starts at the head: opening the panel replays nothing', async () => {
    const r = new FeedReader();
    const f = feed(40);
    assert.deepEqual(await r.read(40, f.fetchPage), []);
    assert.deepEqual(f.asked, []);
    assert.deepEqual(await r.read(40, f.fetchPage), []);
    assert.deepEqual(f.asked, []);
  });

  it('reads what came after the cursor once feedSeq moves', async () => {
    const r = new FeedReader();
    await r.read(40, feed(40).fetchPage);
    const f = feed(43);
    assert.deepEqual(seqs(await r.read(43, f.fetchPage)), [41, 42, 43]);
    assert.deepEqual(f.asked, [40]);
    assert.deepEqual(await r.read(43, f.fetchPage), []);
  });

  it('reads page after page, at most MAX_PAGES a time', async () => {
    const r = new FeedReader();
    await r.read(0, feed(0).fetchPage);
    const f = feed(10, 2);
    assert.deepEqual(seqs(await r.read(10, f.fetchPage)), [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
    assert.deepEqual(f.asked, [0, 2, 4, 6, 8]);
    assert.equal(f.asked.length, MAX_PAGES);
    const g = feed(20, 2);
    assert.equal((await r.read(20, g.fetchPage)).length, 2 * MAX_PAGES);
  });

  it('skips to the head when events were lost, and starts over when the feed did', async () => {
    const r = new FeedReader();
    await r.read(10, feed(10).fetchPage);
    const lost = async (): Promise<FeedPage> => ({
      events: [],
      nextSeq: 10,
      headSeq: 90,
      truncated: true,
      hasMore: false,
    });
    assert.deepEqual(await r.read(90, lost), []);
    const f = feed(91);
    assert.deepEqual(seqs(await r.read(91, f.fetchPage)), [91]);
    // A smaller feedSeq: the daemon's feed started over. Its head is the new start.
    assert.deepEqual(await r.read(3, feed(3).fetchPage), []);
    assert.deepEqual(seqs(await r.read(4, feed(4).fetchPage)), [4]);
  });

  it('keeps its cursor when a read fails, and after reset() starts at the head again', async () => {
    const r = new FeedReader();
    await r.read(5, feed(5).fetchPage);
    const broken = async (): Promise<FeedPage> => {
      throw new Error('feed: 503');
    };
    assert.deepEqual(await r.read(7, broken), []);
    assert.deepEqual(seqs(await r.read(7, feed(7).fetchPage)), [6, 7]);
    r.reset();
    const f = feed(9);
    assert.deepEqual(await r.read(9, f.fetchPage), []);
    assert.deepEqual(f.asked, []);
  });

  it('reads nothing without a feedSeq (a daemon without the feed)', async () => {
    const f = feed(5);
    assert.deepEqual(await new FeedReader().read(undefined, f.fetchPage), []);
    assert.deepEqual(f.asked, []);
  });
});

describe('readFeedPage', () => {
  it('reads a page and drops malformed events', () => {
    const page = readFeedPage({
      events: [
        {
          seq: 3,
          ts: '2026-12-18T12:00:00Z',
          kind: 'run_failed',
          identifier: 'DEMO-1',
          payload: { runKind: 'worker' },
        },
        { seq: 4, ts: '2026-12-18T12:00:01Z', kind: 'pr_merged' },
        { seq: 'x', ts: 't', kind: 'k' },
        { seq: 5, kind: 'no time' },
        null,
      ],
      nextSeq: 4,
      headSeq: 9,
      oldestSeq: 1,
      truncated: false,
      hasMore: true,
    });
    assert.deepEqual(page, {
      events: [
        {
          seq: 3,
          ts: '2026-12-18T12:00:00Z',
          kind: 'run_failed',
          identifier: 'DEMO-1',
          payload: { runKind: 'worker' },
        },
        { seq: 4, ts: '2026-12-18T12:00:01Z', kind: 'pr_merged', identifier: '', payload: {} },
      ],
      nextSeq: 4,
      headSeq: 9,
      truncated: false,
      hasMore: true,
    });
    assert.equal(readFeedPage({ events: [] }), null);
    assert.equal(readFeedPage('x'), null);
  });
});
