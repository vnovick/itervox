// Related work (docs/design/manager.md §3) — the issues a run of an issue
// gets in its `## Related work` block. Read-only; every request goes through
// apiRequest → authedFetch.

import { useQuery } from '@tanstack/react-query';
import { apiRequest } from '../auth/apiRequest';
import { RelatedResponseSchema, type RelatedResponse } from '../types/schemas';

export const RELATED_KEY = (identifier: string) => ['related', identifier] as const;

// The daemon rebuilds its index at most every 30 s; reading it more often
// shows nothing new.
const RELATED_STALE_MS = 30_000;

/** An issue's related work, as a run dispatched now would get it. */
export function useIssueRelated(identifier: string) {
  return useQuery({
    queryKey: RELATED_KEY(identifier),
    enabled: identifier !== '',
    queryFn: async (): Promise<RelatedResponse> => {
      const { data } = await apiRequest(
        `/api/v1/issues/${encodeURIComponent(identifier)}/related`,
        { op: 'related work fetch' },
      );
      return RelatedResponseSchema.parse(data);
    },
    staleTime: RELATED_STALE_MS,
  });
}
