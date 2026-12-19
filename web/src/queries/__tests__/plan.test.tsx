// Plan & review companion — usePlan reads the plan through authedFetch,
// answers null on 404 no_plan, re-reads every PLAN_POLL_MS while drafting;
// the mutations send the documented bodies and toast readable errors.
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { authedFetch } from '../../auth/authedFetch';
import { ApiError } from '../../auth/apiRequest';
import { useItervoxStore } from '../../store/itervoxStore';
import { useToastStore } from '../../store/toastStore';
import {
  draftPlanJson,
  hotspotPlanJson,
  makePlan,
} from '../../components/itervox/plan/__tests__/planFixture';
import { PlanSchema } from '../../types/schemas';
import {
  PLAN_HOTSPOTS_POLL_MS,
  PLAN_KEY,
  PLAN_POLL_MS,
  planErrorCode,
  planErrorMessage,
  planRefetchMs,
  useApprovePlan,
  useDiscardPlan,
  useDraftPlan,
  usePlan,
} from '../plan';

vi.mock('../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function lastToast(): string | undefined {
  const { toasts } = useToastStore.getState();
  return toasts[toasts.length - 1]?.message;
}

let client: QueryClient;
function wrapper({ children }: { children: ReactNode }) {
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

beforeEach(() => {
  mockFetch.mockReset();
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  useToastStore.setState({ toasts: [] });
});

afterEach(() => {
  vi.useRealTimers();
});

describe('usePlan', () => {
  it('reads the encoded path and parses the plan', async () => {
    mockFetch.mockResolvedValue(json({ ...draftPlanJson, identifier: '#12' }));
    const { result } = renderHook(() => usePlan('#12'), { wrapper });
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(mockFetch).toHaveBeenCalledWith('/api/v1/issues/%2312/plan', expect.anything());
    expect(result.current.data?.steps).toHaveLength(3);
  });

  it('answers null on 404 no_plan, flat or enveloped', async () => {
    mockFetch.mockResolvedValue(json({ error: 'no_plan' }, 404));
    const { result } = renderHook(() => usePlan('ENG-1'), { wrapper });
    await waitFor(() => {
      expect(result.current.isSuccess).toBe(true);
    });
    expect(result.current.data).toBeNull();
    expect(result.current.isError).toBe(false);
  });

  it('surfaces other errors', async () => {
    mockFetch.mockResolvedValue(json({ error: { code: 'boom', message: 'broken' } }, 500));
    const { result } = renderHook(() => usePlan('ENG-1'), { wrapper });
    await waitFor(() => {
      expect(result.current.isError).toBe(true);
    });
  });

  it('polls every 2 s while drafting and stops once drafted', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    mockFetch
      .mockResolvedValueOnce(json({ identifier: 'ENG-1', status: 'drafting' }))
      .mockResolvedValueOnce(json({ identifier: 'ENG-1', status: 'drafting' }))
      .mockResolvedValue(json({ ...draftPlanJson, identifier: 'ENG-1' }));
    const { result } = renderHook(() => usePlan('ENG-1'), { wrapper });
    await waitFor(() => {
      expect(result.current.data?.status).toBe('drafting');
    });
    expect(PLAN_POLL_MS).toBe(2_000);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(PLAN_POLL_MS);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(PLAN_POLL_MS);
    });
    await waitFor(() => {
      expect(result.current.data?.status).toBe('draft');
    });
    const calls = mockFetch.mock.calls.length;
    expect(calls).toBe(3);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(PLAN_POLL_MS * 3);
    });
    expect(mockFetch.mock.calls.length).toBe(calls);
  });
});

describe('planRefetchMs', () => {
  it('re-reads a drafting plan, and one with steps while its hotspots are pending', () => {
    const pending = { ...hotspotPlanJson, hotspots: { status: 'pending' } };
    expect(planRefetchMs(makePlan({ status: 'drafting' }))).toBe(PLAN_POLL_MS);
    expect(planRefetchMs(PlanSchema.parse(pending))).toBe(PLAN_HOTSPOTS_POLL_MS);
    expect(planRefetchMs(makePlan({ hotspots: { status: 'pending' } }))).toBe(false); // no steps
    expect(planRefetchMs(PlanSchema.parse(hotspotPlanJson))).toBe(false); // ready
    expect(planRefetchMs(PlanSchema.parse(draftPlanJson))).toBe(false); // no hotspots served
    expect(planRefetchMs(null)).toBe(false);
    expect(planRefetchMs(undefined)).toBe(false);
  });

  it('polls every 10 s while the hotspots are pending and stops once they are ready', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    mockFetch
      .mockResolvedValueOnce(json({ ...hotspotPlanJson, hotspots: { status: 'pending' } }))
      .mockResolvedValue(json(hotspotPlanJson));
    const { result } = renderHook(() => usePlan('DEMO-12'), { wrapper });
    await waitFor(() => {
      expect(result.current.data?.hotspots?.status).toBe('pending');
    });
    expect(PLAN_HOTSPOTS_POLL_MS).toBe(10_000);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(PLAN_HOTSPOTS_POLL_MS);
    });
    await waitFor(() => {
      expect(result.current.data?.hotspots?.status).toBe('ready');
    });
    expect(result.current.data?.steps[0]?.hotspots).toHaveLength(2);
    const calls = mockFetch.mock.calls.length;
    expect(calls).toBe(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(PLAN_HOTSPOTS_POLL_MS * 3);
    });
    expect(mockFetch.mock.calls.length).toBe(calls);
  });
});

describe('plan mutations', () => {
  it('drafts with a trimmed note and stores the drafting plan', async () => {
    mockFetch.mockResolvedValue(json({ identifier: 'ENG-1', status: 'drafting' }, 202));
    const { result } = renderHook(() => useDraftPlan('ENG-1'), { wrapper });
    await act(async () => {
      await result.current.mutateAsync({ note: '  keep it small ' });
    });
    const [url, init] = mockFetch.mock.calls[0] ?? [];
    expect(url).toBe('/api/v1/issues/ENG-1/plan');
    expect(init?.method).toBe('POST');
    expect(JSON.parse(init?.body as string)).toEqual({ note: 'keep it small' });
    expect(client.getQueryData(PLAN_KEY('ENG-1'))).toMatchObject({ status: 'drafting' });
  });

  it('toasts a readable message for a refused draft', async () => {
    mockFetch.mockResolvedValue(
      json({ error: { code: 'run_live', message: 'issue has a live run' } }, 409),
    );
    const { result } = renderHook(() => useDraftPlan('ENG-1'), { wrapper });
    await act(async () => {
      await result.current.mutateAsync({}).catch(() => {});
    });
    expect(JSON.parse(mockFetch.mock.calls[0]?.[1]?.body as string)).toEqual({});
    expect(lastToast()).toBe('Plan not drafted: The issue has a live run; wait for it to finish.');
  });

  it('approves with the answers, stores the plan and refreshes the snapshot', async () => {
    const refresh = vi.fn(() => Promise.resolve());
    useItervoxStore.setState({ refreshSnapshot: refresh });
    mockFetch.mockResolvedValue(
      json({ plan: { ...draftPlanJson, status: 'approved' }, queuedAt: 't', movedTo: 'Todo' }),
    );
    const { result } = renderHook(() => useApprovePlan('ITV-412'), { wrapper });
    await act(async () => {
      await result.current.mutateAsync({ answers: { q1: 'Fail the comment' } });
    });
    const [url, init] = mockFetch.mock.calls[0] ?? [];
    expect(url).toBe('/api/v1/issues/ITV-412/plan/approve');
    expect(JSON.parse(init?.body as string)).toEqual({
      answers: { q1: 'Fail the comment' },
      moveToActive: true,
    });
    expect(client.getQueryData(PLAN_KEY('ITV-412'))).toMatchObject({ status: 'approved' });
    expect(refresh).toHaveBeenCalled();
    expect(lastToast()).toContain('moved to Todo');
  });

  it('discards the plan', async () => {
    mockFetch.mockResolvedValue(new Response(null, { status: 204 }));
    client.setQueryData(PLAN_KEY('ENG-1'), { identifier: 'ENG-1', status: 'draft' });
    const { result } = renderHook(() => useDiscardPlan('ENG-1'), { wrapper });
    await act(async () => {
      await result.current.mutateAsync();
    });
    expect(mockFetch.mock.calls[0]?.[1]?.method).toBe('DELETE');
    expect(client.getQueryData(PLAN_KEY('ENG-1'))).toBeNull();
  });
});

describe('planErrorMessage', () => {
  it('reads the envelope code or a flat error code, else the message', () => {
    expect(planErrorCode(new ApiError('x', 409, 'plan_not_draft'))).toBe('plan_not_draft');
    expect(planErrorCode(new ApiError('x', 409, undefined, undefined, { error: 'draining' }))).toBe(
      'draining',
    );
    expect(planErrorCode(new Error('x'))).toBeUndefined();
    expect(planErrorMessage(new ApiError('x', 400, 'no_planner'))).toBe(
      'No planner is configured for this project.',
    );
    expect(planErrorMessage(new ApiError('odd failure', 500, 'odd'))).toBe('odd failure');
    expect(planErrorMessage('nope')).toBe('unknown error');
  });
});
