import { beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';

vi.mock('../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));

import { authedFetch } from '../../auth/authedFetch';
import { UnauthorizedError } from '../../auth/UnauthorizedError';
import { useItervoxStore } from '../../store/itervoxStore';
import { useToastStore } from '../../store/toastStore';
import { useHalt, useSetDispatchPause } from '../dispatch';

// #375 — POST /api/v1/halt: all dispatch pauses and every running agent is
// cancelled at once; the dashboard then reads the state back.

const mockAuthedFetch = vi.mocked(authedFetch);

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
}

const haltedResponse = () =>
  new Response(
    JSON.stringify({
      dispatchPaused: { pausedAt: '2026-12-21T10:00:00Z', halt: true, stopped: ['ENG-1'] },
    }),
    { status: 200 },
  );

let refresh: Mock<() => Promise<void>>;
beforeEach(() => {
  mockAuthedFetch.mockReset();
  useToastStore.setState({ toasts: [] });
  refresh = vi.fn<() => Promise<void>>().mockResolvedValue(undefined);
  useItervoxStore.setState({ refreshSnapshot: refresh });
});

function toasts(): string[] {
  return useToastStore.getState().toasts.map((t) => t.message);
}

describe('useHalt', () => {
  it('posts the trimmed reason, then refreshes the snapshot', async () => {
    mockAuthedFetch.mockResolvedValueOnce(haltedResponse());
    const { result } = renderHook(() => useHalt(), { wrapper });
    result.current.mutate({ reason: '  agents push broken builds  ' });
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(mockAuthedFetch).toHaveBeenCalledTimes(1);
    const [url, init] = mockAuthedFetch.mock.calls[0];
    expect(url).toBe('/api/v1/halt');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe(JSON.stringify({ reason: 'agents push broken builds' }));
    expect(new Headers(init?.headers).get('Content-Type')).toBe('application/json');
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(toasts()).toEqual([]);
  });

  it.each([
    ['no reason', {}],
    ['a blank reason', { reason: '   ' }],
  ])('sends an empty object with %s', async (_name, vars) => {
    mockAuthedFetch.mockResolvedValueOnce(haltedResponse());
    const { result } = renderHook(() => useHalt(), { wrapper });
    result.current.mutate(vars);
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(mockAuthedFetch.mock.calls[0][1]?.body).toBe('{}');
  });

  it('toasts the daemon message when the halt is refused, sends it once, reads nothing back', async () => {
    mockAuthedFetch.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          error: { code: 'busy', message: 'the orchestrator did not answer; try again' },
        }),
        { status: 503, headers: { 'Retry-After': '1' } },
      ),
    );
    const { result } = renderHook(() => useHalt(), { wrapper });
    result.current.mutate({ reason: 'stop' });
    await waitFor(() => {
      expect(result.current.isError).toBe(true);
    });
    // "busy" may mean the loop got it: never resent on its own.
    expect(mockAuthedFetch).toHaveBeenCalledTimes(1);
    expect(toasts()).toEqual(['Halting failed: the orchestrator did not answer; try again']);
    expect(refresh).not.toHaveBeenCalled();
  });

  it('says why a too-long reason was refused', async () => {
    mockAuthedFetch.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          error: {
            code: 'bad_request',
            message: 'reason is longer than 500 bytes',
            field: 'reason',
          },
        }),
        { status: 400 },
      ),
    );
    const { result } = renderHook(() => useHalt(), { wrapper });
    result.current.mutate({ reason: 'x' });
    await waitFor(() => {
      expect(result.current.isError).toBe(true);
    });
    expect(toasts()).toEqual(['Halting failed: reason is longer than 500 bytes']);
  });

  it('stays quiet on a 401: the sign-in screen takes over', async () => {
    mockAuthedFetch.mockRejectedValueOnce(new UnauthorizedError());
    const { result } = renderHook(() => useHalt(), { wrapper });
    result.current.mutate({});
    await waitFor(() => {
      expect(result.current.isError).toBe(true);
    });
    expect(toasts()).toEqual([]);
    expect(refresh).not.toHaveBeenCalled();
  });
});

// #375 — ending a halt does not resume the issues it stopped; the daemon
// lists them (haltedIssues) and the dashboard says so.
describe('useSetDispatchPause after a halt', () => {
  it('says which issues stay paused when a resume ends a halt', async () => {
    mockAuthedFetch.mockResolvedValueOnce(
      new Response(JSON.stringify({ dispatchPaused: null, haltedIssues: ['ENG-1', 'ENG-2'] }), {
        status: 200,
      }),
    );
    const { result } = renderHook(() => useSetDispatchPause(), { wrapper });
    result.current.mutate({ paused: false });
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(mockAuthedFetch.mock.calls[0][0]).toBe('/api/v1/dispatch/resume');
    expect(toasts()).toEqual([
      'Dispatch resumed. The 2 issues the halt stopped stay paused until you resume each one.',
    ]);
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it.each([
    ['a plain resume', { paused: false }, { dispatchPaused: null }],
    ['an answer it cannot read', { paused: false }, { haltedIssues: 'ENG-1' }],
    ['a pause', { paused: true }, { dispatchPaused: { pausedAt: '2026-12-21T10:00:00Z' } }],
  ])('adds nothing after %s', async (_name, vars, body) => {
    mockAuthedFetch.mockResolvedValueOnce(new Response(JSON.stringify(body), { status: 200 }));
    const { result } = renderHook(() => useSetDispatchPause(), { wrapper });
    result.current.mutate(vars);
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(toasts()).toEqual([]);
    expect(refresh).toHaveBeenCalledTimes(1);
  });
});
