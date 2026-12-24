// Plan & review companion — the issue's plan: read it, draft (or redraft)
// it, approve it (the plan becomes the next worker run's first handoff and
// the issue is dispatched) or discard it. Every request goes through
// apiRequest → authedFetch. There is no SSE event for plans in v1, so a
// plan that is drafting is re-read every PLAN_POLL_MS, and one whose
// failure hotspots are still pending every PLAN_HOTSPOTS_POLL_MS.
//
// GET    /api/v1/issues/{identifier}/plan           viewer
// POST   /api/v1/issues/{identifier}/plan           operator (draft)
// POST   /api/v1/issues/{identifier}/plan/continue  operator (the next round)
// POST   /api/v1/issues/{identifier}/plan/approve   operator
// DELETE /api/v1/issues/{identifier}/plan          operator

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ApiError, apiRequest } from '../auth/apiRequest';
import { UnauthorizedError } from '../auth/UnauthorizedError';
import { useItervoxStore } from '../store/itervoxStore';
import { useToastStore } from '../store/toastStore';
import { ISSUE_KEY, ISSUES_KEY } from './issues';
import {
  PlanApproveResultSchema,
  PlanSplitResultSchema,
  PlanSchema,
  type Plan,
  type PlanApproveResult,
} from '../types/schemas';

/** StateSnapshot.capabilities entry of a daemon that serves the plan routes. */
export const PLAN_CAPABILITY = 'issue_plan';

/** How often a drafting plan is re-read. */
export const PLAN_POLL_MS = 2_000;
/**
 * How often a plan with steps is re-read while the daemon's failure
 * hotspots are still pending (their first result is computed in the
 * background), so the step markers appear once it lands.
 */
export const PLAN_HOTSPOTS_POLL_MS = 10_000;
const PLAN_STALE_MS = 10_000;

export const PLAN_KEY = (identifier: string) => ['issuePlan', identifier] as const;

const enc = encodeURIComponent;
const planPath = (identifier: string) => `/api/v1/issues/${enc(identifier)}/plan`;

/** Readable text for the daemon's plan error codes. */
const PLAN_ERROR_TEXT: Record<string, string> = {
  no_plan: 'This issue has no plan.',
  plan_drafting: 'A plan is already being drafted for this issue.',
  run_live: 'The issue has a live run; wait for it to finish.',
  draining: 'The daemon is draining; try again once it has restarted.',
  backend_limited: "The planner's backend is limited right now; try again later.",
  issue_not_found: 'The tracker has no such issue.',
  no_planner: 'No planner is configured for this project.',
  plan_not_draft: 'Only a draft plan can be approved.',
  input_required: 'The issue is waiting for an answer; reply to it first.',
  issue_closed: 'The issue is closed.',
  plan_split: 'The plan was already split into sub-issues.',
  plan_splitting: 'The plan is being split right now.',
  plan_too_small: 'A plan needs at least two steps to split.',
  no_state: 'No tracker state is configured to create the sub-issues in.',
  parent_active:
    'The issue is in an active state and no backlog state is configured to move it to; move it out of the active states first.',
  split_incomplete: 'The split stopped part way; split again to continue.',
  plan_rounds: 'The planning conversation is at its limit: approve the plan or start over.',
  plan_not_failed: 'Only a planning round that failed can be tried again.',
  attachment_unknown: 'An attached file expired or was removed: attach it again.',
  attachments_full: 'This issue holds as many attached files as it can.',
  attachment_too_large: 'A file can be at most 10 MB.',
  attachment_type: 'Only images, PDFs and text can be attached.',
};

/**
 * The error code of a failed plan request: the usual `{error:{code}}`
 * envelope, or a flat `{error: "code"}` body.
 */
export function planErrorCode(err: unknown): string | undefined {
  if (!(err instanceof ApiError)) return undefined;
  if (err.code) return err.code;
  const body = err.body as { error?: unknown } | undefined;
  return typeof body?.error === 'string' ? body.error : undefined;
}

/** A readable message for a failed plan request. */
export function planErrorMessage(err: unknown): string {
  const code = planErrorCode(err);
  if (code && PLAN_ERROR_TEXT[code]) return PLAN_ERROR_TEXT[code];
  return err instanceof Error ? err.message : 'unknown error';
}

function toastPlanError(prefix: string, err: unknown) {
  if (err instanceof UnauthorizedError) return; // AuthGate handles the UI
  useToastStore.getState().addToast(`${prefix}: ${planErrorMessage(err)}`, 'error');
}

/** How soon to re-read a plan: while it drafts, or while its hotspots are pending. */
export function planRefetchMs(plan: Plan | null | undefined): number | false {
  if (plan?.status === 'drafting') return PLAN_POLL_MS;
  if (plan?.hotspots?.status === 'pending' && plan.steps.length > 0) return PLAN_HOTSPOTS_POLL_MS;
  return false;
}

/**
 * The issue's plan; null when it has none (404 no_plan). Re-read every
 * PLAN_POLL_MS while the plan is drafting, and every PLAN_HOTSPOTS_POLL_MS
 * while its failure hotspots are pending.
 */
export function usePlan(identifier: string, enabled = true) {
  return useQuery({
    queryKey: PLAN_KEY(identifier),
    enabled: enabled && identifier !== '',
    queryFn: async (): Promise<Plan | null> => {
      try {
        const { data } = await apiRequest(planPath(identifier), { op: 'plan fetch' });
        return PlanSchema.parse(data);
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return null;
        throw err;
      }
    },
    refetchInterval: (query) => planRefetchMs(query.state.data),
    staleTime: PLAN_STALE_MS,
  });
}

/**
 * POST /api/v1/issues/{identifier}/plan: starts drafting the plan afresh (a
 * new conversation), with optional guidance and the ids of files uploaded
 * for it.
 */
export async function requestPlanDraft(
  identifier: string,
  note?: string,
  attachments?: string[],
): Promise<Plan> {
  const n = note?.trim();
  const json: { note?: string; attachments?: string[] } = {};
  if (n) json.note = n;
  if (attachments && attachments.length > 0) json.attachments = attachments;
  const { data } = await apiRequest(planPath(identifier), {
    op: 'plan draft',
    method: 'POST',
    json,
  });
  return PlanSchema.parse(data);
}

/** Starts drafting the plan afresh, with optional guidance and files. */
export function useDraftPlan(identifier: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (vars: { note?: string; attachments?: string[] } = {}): Promise<Plan> =>
      requestPlanDraft(identifier, vars.note, vars.attachments),
    onSuccess: (plan) => {
      queryClient.setQueryData(PLAN_KEY(identifier), plan);
      void queryClient.invalidateQueries({ queryKey: PLAN_KEY(identifier) });
    },
    onError: (err: unknown) => {
      toastPlanError('Plan not drafted', err);
    },
  });
}

/** The operator's next round of the planning conversation. */
export interface PlanContinueVars {
  /** Per question: an option, or the operator's own words. */
  answers?: Record<string, string>;
  message?: string;
  attachments?: string[];
  /** Draft a round that failed again, with nothing new. */
  retry?: boolean;
}

/**
 * Continues the conversation: the answers, message and files become a
 * round, and the planner drafts the next version (re-read while it drafts).
 */
export function useContinuePlan(identifier: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (vars: PlanContinueVars): Promise<Plan> => {
      const json: PlanContinueVars = {};
      if (vars.retry) json.retry = true;
      if (vars.answers && Object.keys(vars.answers).length > 0) json.answers = vars.answers;
      const message = vars.message?.trim();
      if (message) json.message = message;
      if (vars.attachments && vars.attachments.length > 0) json.attachments = vars.attachments;
      const { data } = await apiRequest(`${planPath(identifier)}/continue`, {
        op: 'plan continue',
        method: 'POST',
        json,
      });
      return PlanSchema.parse(data);
    },
    onSuccess: (plan) => {
      queryClient.setQueryData(PLAN_KEY(identifier), plan);
      void queryClient.invalidateQueries({ queryKey: PLAN_KEY(identifier) });
    },
    onError: (err: unknown) => {
      toastPlanError('Planning not continued', err);
    },
  });
}

/** Approves the draft with the chosen answers and dispatches the issue. */
export function useApprovePlan(identifier: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (vars: {
      answers: Record<string, string>;
      moveToActive?: boolean;
    }): Promise<PlanApproveResult> => {
      const { data } = await apiRequest(`${planPath(identifier)}/approve`, {
        op: 'plan approve',
        method: 'POST',
        json: { answers: vars.answers, moveToActive: vars.moveToActive ?? true },
      });
      return PlanApproveResultSchema.parse(data);
    },
    onSuccess: (res) => {
      queryClient.setQueryData(PLAN_KEY(identifier), res.plan);
      void queryClient.invalidateQueries({ queryKey: PLAN_KEY(identifier) });
      // Approving can move the issue to an active state: re-read it so the
      // companion header does not keep showing the old state.
      void queryClient.invalidateQueries({ queryKey: ISSUE_KEY(identifier) });
      void queryClient.invalidateQueries({ queryKey: ISSUES_KEY });
      void useItervoxStore.getState().refreshSnapshot();
      useToastStore
        .getState()
        .addToast(
          res.movedTo
            ? `Plan approved; ${identifier} moved to ${res.movedTo} and its run starts when admitted`
            : `Plan approved; a run starts on ${identifier} when admitted`,
          'success',
        );
    },
    onError: (err: unknown) => {
      toastPlanError('Plan not approved', err);
    },
  });
}

/**
 * Splits a draft plan into one tracker sub-issue per step (or continues a
 * split that stopped part way). A partial split answers 502 with the plan;
 * the plan query is refetched either way so the sub-issues made so far show.
 */
export function useSplitPlan(identifier: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (vars: {
      answers: Record<string, string>;
      dispatch?: boolean;
    }): Promise<Plan> => {
      const { data } = await apiRequest(`${planPath(identifier)}/split`, {
        op: 'plan split',
        method: 'POST',
        json: { answers: vars.answers, dispatch: vars.dispatch ?? true },
      });
      return PlanSplitResultSchema.parse(data).plan;
    },
    onSuccess: (plan) => {
      queryClient.setQueryData(PLAN_KEY(identifier), plan);
      // A split may move the parent to the backlog and creates sub-issues.
      void queryClient.invalidateQueries({ queryKey: ISSUE_KEY(identifier) });
      void queryClient.invalidateQueries({ queryKey: ISSUES_KEY });
      void useItervoxStore.getState().refreshSnapshot();
      useToastStore
        .getState()
        .addToast(
          `${identifier} split into ${String(plan.children.length)} sub-issues: ${plan.children
            .map((c) => c.identifier)
            .join(', ')}`,
          'success',
        );
    },
    onError: (err: unknown) => {
      toastPlanError('Plan not split', err);
    },
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: PLAN_KEY(identifier) });
    },
  });
}

/** Discards the plan (cancels a draft in progress). */
export function useDiscardPlan(identifier: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (): Promise<void> => {
      await apiRequest(planPath(identifier), { op: 'plan discard', method: 'DELETE' });
    },
    onSuccess: () => {
      queryClient.setQueryData(PLAN_KEY(identifier), null);
      void queryClient.invalidateQueries({ queryKey: PLAN_KEY(identifier) });
    },
    onError: (err: unknown) => {
      toastPlanError('Plan not discarded', err);
    },
  });
}
