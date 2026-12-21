/**
 * #213 — pause and resume ALL dispatch (POST /api/v1/dispatch/pause and
 * /api/v1/dispatch/resume). The daemon applies the change on its event loop
 * and answers with the pause it applied; the dashboard then reads the
 * authoritative state with refreshSnapshot(), never patchSnapshot.
 *
 * #375 — the halt (POST /api/v1/halt) is that pause plus every running agent
 * cancelled at once; only a resume ends it.
 */
import { useMutation } from '@tanstack/react-query';
import { apiRequest } from '../auth/apiRequest';
import { UnauthorizedError } from '../auth/UnauthorizedError';
import { haltedIssuesLine } from '../lib/haltModel';
import { useItervoxStore } from '../store/itervoxStore';
import { useToastStore } from '../store/toastStore';
import { DispatchPauseResultSchema } from '../types/schemas';

export interface SetDispatchPauseVars {
  /** true pauses all dispatch, false resumes it. */
  paused: boolean;
  /** Optional operator reason, shown on the dashboard and in the feed. */
  reason?: string;
}

/** #375 — a resume that ended a halt: the issues it stopped, still paused. */
export interface SetDispatchPauseResult {
  haltedIssues: string[];
}

export function useSetDispatchPause() {
  return useMutation<SetDispatchPauseResult, Error, SetDispatchPauseVars>({
    mutationFn: async (vars) => {
      if (vars.paused) {
        const reason = vars.reason?.trim();
        await apiRequest('/api/v1/dispatch/pause', {
          op: 'pauseDispatch',
          method: 'POST',
          json: reason ? { reason } : {},
        });
        return { haltedIssues: [] };
      }
      const { data } = await apiRequest('/api/v1/dispatch/resume', {
        op: 'resumeDispatch',
        method: 'POST',
      });
      // The resume happened; an answer this bundle cannot read only loses
      // the list.
      const parsed = DispatchPauseResultSchema.safeParse(data);
      return { haltedIssues: parsed.success ? (parsed.data.haltedIssues ?? []) : [] };
    },
    onSuccess: ({ haltedIssues }) => {
      void useItervoxStore.getState().refreshSnapshot();
      // #375 — ending a halt does not resume the issues it stopped.
      if (haltedIssues.length > 0) {
        useToastStore
          .getState()
          .addToast(`Dispatch resumed. ${haltedIssuesLine(haltedIssues.length)}`, 'info');
      }
    },
    onError: (err, { paused }) => {
      if (err instanceof UnauthorizedError) return; // AuthGate handles the UI
      useToastStore
        .getState()
        .addToast(`${paused ? 'Pausing' : 'Resuming'} dispatch failed: ${err.message}`, 'error');
    },
  });
}

export interface HaltVars {
  /** Optional reason, shown on the dashboard, in the feed and on each stopped issue. */
  reason?: string;
}

/**
 * #375 — halts the daemon: all dispatch pauses and every running agent is
 * cancelled now (workspaces and branches are kept). Only
 * `useSetDispatchPause({ paused: false })` ends it; the issues it stopped stay
 * paused until each is resumed. A refused halt is not resent on its own: a
 * 503 here may mean the loop got it (the daemon's "busy"), and a second halt
 * only stops what still runs, so the person sends it again.
 */
export function useHalt() {
  return useMutation<HaltVars, Error, HaltVars>({
    mutationFn: async (vars) => {
      const reason = vars.reason?.trim();
      await apiRequest('/api/v1/halt', {
        op: 'halt',
        method: 'POST',
        json: reason ? { reason } : {},
      });
      return vars;
    },
    onSuccess: () => {
      void useItervoxStore.getState().refreshSnapshot();
    },
    onError: (err) => {
      if (err instanceof UnauthorizedError) return; // AuthGate handles the UI
      useToastStore.getState().addToast(`Halting failed: ${err.message}`, 'error');
    },
  });
}
