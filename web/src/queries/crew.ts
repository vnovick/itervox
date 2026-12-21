// Crew mode's view of what each running run is doing: GET /api/v1/run-activity
// (tool names, counts and times, read from the daemon's memory: no git, so
// it can be polled). Read-only; through apiRequest → authedFetch.

import { useQuery } from '@tanstack/react-query';
import { ApiError, apiRequest } from '../auth/apiRequest';
import { RunActivityResponseSchema, type RunActivityRow } from '../types/schemas';

export const RUN_ACTIVITY_KEY = ['runActivity'] as const;
/** How often crew mode re-reads the running runs' activity. */
export const RUN_ACTIVITY_POLL_MS = 3_000;

const NO_ACTIVITY: readonly RunActivityRow[] = [];

/**
 * Every running run's latest activity. A daemon without the route (or any
 * other API error) answers an empty list: the activity is decoration, and
 * the crew then shows its agents as working.
 */
export async function fetchRunActivity(): Promise<readonly RunActivityRow[]> {
  try {
    const { data } = await apiRequest('/api/v1/run-activity', { op: 'run activity fetch' });
    return RunActivityResponseSchema.parse(data).runs;
  } catch (err) {
    if (err instanceof ApiError) return NO_ACTIVITY;
    throw err;
  }
}

/** The running runs' activity, polled while `enabled` (paused in a hidden tab). */
export function useRunActivity(enabled: boolean) {
  return useQuery({
    queryKey: RUN_ACTIVITY_KEY,
    queryFn: fetchRunActivity,
    enabled,
    refetchInterval: enabled ? RUN_ACTIVITY_POLL_MS : false,
    staleTime: RUN_ACTIVITY_POLL_MS,
    retry: false,
  });
}
