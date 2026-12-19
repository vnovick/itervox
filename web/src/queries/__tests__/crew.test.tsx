// Crew activity — fetchRunActivity reads GET /api/v1/run-activity through
// authedFetch and parses it (null runs become []); a daemon without the
// route answers an empty list, and useRunActivity stays idle when disabled.
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import type { ReactNode } from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { authedFetch } from '../../auth/authedFetch';
import { fetchRunActivity, useRunActivity } from '../crew';

vi.mock('../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

beforeEach(() => {
  mockFetch.mockReset();
});

describe('fetchRunActivity', () => {
  it("reads every running run's activity", async () => {
    mockFetch.mockResolvedValue(
      json({
        runs: [
          {
            identifier: 'ENG-1',
            runId: 'r1',
            kind: 'worker',
            lastTool: 'Bash',
            lastToolAt: '2026-12-17T10:00:00Z',
            updatedAt: '2026-12-17T10:00:00Z',
            subagents: 1,
          },
        ],
      }),
    );
    const rows = await fetchRunActivity();
    expect(mockFetch.mock.calls[0][0]).toBe('/api/v1/run-activity');
    expect(rows).toEqual([
      {
        identifier: 'ENG-1',
        runId: 'r1',
        kind: 'worker',
        lastTool: 'Bash',
        lastToolAt: '2026-12-17T10:00:00Z',
        updatedAt: '2026-12-17T10:00:00Z',
        subagents: 1,
      },
    ]);
  });

  it('treats null runs as none', async () => {
    mockFetch.mockResolvedValue(json({ runs: null }));
    expect(await fetchRunActivity()).toEqual([]);
  });

  it('answers an empty list from a daemon without the route', async () => {
    mockFetch.mockResolvedValue(json({ error: { code: 'not_found', message: 'no route' } }, 404));
    expect(await fetchRunActivity()).toEqual([]);
  });
});

describe('useRunActivity', () => {
  it('does not fetch while disabled', () => {
    const { result } = renderHook(() => useRunActivity(false), { wrapper: wrapper() });
    expect(result.current.fetchStatus).toBe('idle');
    expect(mockFetch).not.toHaveBeenCalled();
  });

  it('fetches while enabled', async () => {
    mockFetch.mockResolvedValue(json({ runs: [] }));
    const { result } = renderHook(() => useRunActivity(true), { wrapper: wrapper() });
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(result.current.data).toEqual([]);
  });
});
