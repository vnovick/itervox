// Project brief — the per-project briefs, their stale sections and the
// proposals waiting for approval. Every request goes through apiRequest →
// authedFetch. Approve/reject change files on the daemon, so they refetch
// the list rather than patching it.

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiRequest } from '../auth/apiRequest';
import { UnauthorizedError } from '../auth/UnauthorizedError';
import { useToastStore } from '../store/toastStore';
import { KnowledgeResponseSchema, type KnowledgeResponse } from '../types/schemas';

export const KNOWLEDGE_KEY = ['knowledge'] as const;

// The files change only on a refresh or a decision.
const KNOWLEDGE_STALE_MS = 30_000;

function reportError(prefix: string, err: unknown) {
  if (err instanceof UnauthorizedError) return;
  const message = err instanceof Error ? err.message : 'Unexpected error';
  useToastStore.getState().addToast(`${prefix}: ${message}`, 'error');
}

export function useKnowledge() {
  return useQuery({
    queryKey: KNOWLEDGE_KEY,
    queryFn: async (): Promise<KnowledgeResponse> => {
      const { data } = await apiRequest('/api/v1/knowledge', { op: 'knowledge fetch' });
      return KnowledgeResponseSchema.parse(data);
    },
    staleTime: KNOWLEDGE_STALE_MS,
  });
}

/** Approve or reject a project's pending proposal. */
export function useDecideKnowledge() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ slug, decision }: { slug: string; decision: 'approve' | 'reject' }) => {
      await apiRequest(`/api/v1/knowledge/${encodeURIComponent(slug)}/${decision}`, {
        op: `knowledge ${decision}`,
        method: 'POST',
      });
      return decision;
    },
    onSuccess: (decision) => {
      useToastStore
        .getState()
        .addToast(
          decision === 'approve'
            ? 'Brief approved: runs get it from now on. Review and commit the file.'
            : 'Proposal rejected: the same sources will not be proposed again.',
          'success',
        );
    },
    onError: (err) => {
      reportError('Brief not updated', err);
    },
    onSettled: () => qc.invalidateQueries({ queryKey: KNOWLEDGE_KEY }),
  });
}

/** Ask the daemon to re-read the tracker for one project ("" for all). */
export function useRefreshKnowledge() {
  return useMutation({
    mutationFn: async (slug: string) => {
      await apiRequest('/api/v1/knowledge/refresh', {
        op: 'knowledge refresh',
        method: 'POST',
        json: { slug },
      });
    },
    onSuccess: () => {
      useToastStore
        .getState()
        .addToast('Refresh requested: the daemon re-reads the tracker at its next tick.', 'info');
    },
    onError: (err) => {
      reportError('Refresh not requested', err);
    },
  });
}
