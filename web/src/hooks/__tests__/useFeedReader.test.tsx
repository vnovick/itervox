import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import { useItervoxStore } from '../../store/itervoxStore';
import { makeSnapshot } from '../../test/fixtures/snapshots';
import type { FeedEvent, FeedPage } from '../../types/schemas';

const fetchFeed = vi.fn<(since: number) => Promise<FeedPage>>();
vi.mock('../../queries/feed', () => ({ fetchFeed: (since: number) => fetchFeed(since) }));

const { useFeedReader } = await import('../useFeedReader');

const event = (seq: number, kind = 'pr_merged'): FeedEvent => ({
  seq,
  ts: '2026-12-17T12:00:00Z',
  kind,
  identifier: 'DEMO-1',
  payload: {},
});
const page = (events: FeedEvent[], over: Partial<FeedPage> = {}): FeedPage => ({
  events,
  nextSeq: events.length ? events[events.length - 1].seq : 0,
  headSeq: events.length ? events[events.length - 1].seq : 0,
  truncated: false,
  hasMore: false,
  ...over,
});
const setFeedSeq = (feedSeq: number) => {
  act(() => {
    useItervoxStore.getState().setSnapshot(makeSnapshot({ feedSeq }));
  });
};

describe('useFeedReader', () => {
  beforeEach(() => {
    fetchFeed.mockReset();
    act(() => {
      useItervoxStore.getState().setSnapshot(null as never);
    });
  });

  it('starts at the head, then reads the new events in order', async () => {
    setFeedSeq(5);
    const onEvents = vi.fn();
    renderHook(() => {
      useFeedReader(true, onEvents);
    });
    expect(fetchFeed).not.toHaveBeenCalled();

    fetchFeed.mockResolvedValueOnce(page([event(6), event(7)]));
    setFeedSeq(7);
    await waitFor(() => {
      expect(onEvents).toHaveBeenCalledTimes(1);
    });
    expect(fetchFeed).toHaveBeenCalledWith(5);
    expect(onEvents.mock.calls[0][0].map((e: FeedEvent) => e.seq)).toEqual([6, 7]);

    fetchFeed.mockResolvedValueOnce(page([event(8)]));
    setFeedSeq(8);
    await waitFor(() => {
      expect(onEvents).toHaveBeenCalledTimes(2);
    });
    expect(fetchFeed).toHaveBeenLastCalledWith(7);
  });

  it('skips ahead when the feed lost events, without replaying them', async () => {
    setFeedSeq(5);
    const onEvents = vi.fn();
    renderHook(() => {
      useFeedReader(true, onEvents);
    });
    fetchFeed.mockResolvedValueOnce(page([], { truncated: true, nextSeq: 5, headSeq: 900 }));
    setFeedSeq(900);
    await waitFor(() => {
      expect(fetchFeed).toHaveBeenCalledTimes(1);
    });
    fetchFeed.mockResolvedValueOnce(page([event(901)]));
    setFeedSeq(901);
    await waitFor(() => {
      expect(onEvents).toHaveBeenCalledTimes(1);
    });
    expect(fetchFeed).toHaveBeenLastCalledWith(900);
  });

  it('reads nothing while disabled', () => {
    setFeedSeq(5);
    const onEvents = vi.fn();
    renderHook(() => {
      useFeedReader(false, onEvents);
    });
    setFeedSeq(9);
    expect(fetchFeed).not.toHaveBeenCalled();
  });

  it('reads again from the same cursor after a failed read', async () => {
    setFeedSeq(5);
    const onEvents = vi.fn();
    renderHook(() => {
      useFeedReader(true, onEvents);
    });
    fetchFeed.mockRejectedValueOnce(new Error('feed: 503'));
    setFeedSeq(6);
    await waitFor(() => {
      expect(fetchFeed).toHaveBeenCalledTimes(1);
    });
    fetchFeed.mockResolvedValueOnce(page([event(6), event(7)]));
    setFeedSeq(7);
    await waitFor(() => {
      expect(onEvents).toHaveBeenCalledTimes(1);
    });
    expect(fetchFeed).toHaveBeenLastCalledWith(5);
  });
});
