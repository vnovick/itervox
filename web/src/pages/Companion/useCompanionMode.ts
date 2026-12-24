import { useCallback, useState } from 'react';
import { useIssueDiff } from '../../queries/changes';
import { PLAN_CAPABILITY, usePlan } from '../../queries/plan';
import { useItervoxStore } from '../../store/itervoxStore';
import { companionModeParam, type CompanionMode } from './companionPath';

/** Plan statuses that wait on the operator: being drafted, to approve, or failed. */
const PENDING_PLAN = new Set(['drafting', 'draft', 'failed']);

/** Whether a plan with `status` waits on the operator. */
export function planPending(status: string | undefined): boolean {
  return status !== undefined && PENDING_PLAN.has(status);
}

/**
 * The mode the companion follows when nobody picked one: Run while the
 * issue has a live run, Plan while its plan waits on the operator (being
 * drafted, to approve, or failed), Review once it has changes or a pull
 * request, else Plan. A pending plan beats Review, so closing the window
 * while planning and opening it again shows the plan, not an older diff.
 */
export function defaultCompanionMode(issue: {
  live: boolean;
  hasChanges: boolean;
  hasPR: boolean;
  planPending?: boolean;
}): CompanionMode {
  if (issue.live) return 'run';
  if (issue.planPending) return 'plan';
  if (issue.hasChanges || issue.hasPR) return 'review';
  return 'plan';
}

/**
 * The companion's mode: `?mode=` or the operator's pick, else the default
 * that follows the issue (live run → Run; pending plan → Plan; diff or PR
 * → Review; else Plan).
 * A pick is written back to `?mode=` (replaceState) so a reload keeps it.
 */
export function useCompanionMode(identifier: string) {
  const [chosen, setChosen] = useState<CompanionMode | null>(() => companionModeParam());
  const live = useItervoxStore(
    (s) => s.snapshot?.running.some((r) => r.identifier === identifier) ?? false,
  );
  const snapshotPR = useItervoxStore(
    (s) =>
      Boolean(s.snapshot?.pausedWithPR?.[identifier]) ||
      (s.snapshot?.history?.some((h) => h.identifier === identifier && Boolean(h.prUrl)) ?? false),
  );
  const { data: diff } = useIssueDiff(identifier, true);
  const plans = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(PLAN_CAPABILITY) ?? false,
  );
  const { data: plan } = usePlan(identifier, plans);
  const hasPR = snapshotPR || Boolean(diff?.prUrl) || diff?.source === 'pr';
  const hasChanges = (diff?.files.length ?? 0) > 0;
  const mode =
    chosen ??
    defaultCompanionMode({ live, hasChanges, hasPR, planPending: planPending(plan?.status) });

  const setMode = useCallback((next: CompanionMode) => {
    setChosen(next);
    const url = new URL(window.location.href);
    url.searchParams.set('mode', next);
    window.history.replaceState(window.history.state, '', url);
  }, []);

  return { mode, setMode, live, following: chosen === null };
}
