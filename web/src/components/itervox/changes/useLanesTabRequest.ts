import { useEffect } from 'react';
import { useUIStore } from '../../../store/uiStore';
import type { IssueDetailTab } from './IssueDetailTabs';

/**
 * guardrails.lanes — when an approval's "Why" link asks for this issue's
 * Lanes view (uiStore.issueLanesFor), switch the issue detail to its
 * Changes tab; the tab then opens on Lanes and clears the request.
 */
export function useLanesTabRequest(
  selectedIdentifier: string | null,
  setTab: (tab: IssueDetailTab) => void,
): void {
  const lanesFor = useUIStore((s) => s.issueLanesFor);
  useEffect(() => {
    if (lanesFor !== null && lanesFor === selectedIdentifier) setTab('changes');
  }, [lanesFor, selectedIdentifier, setTab]);
}

/**
 * "Create and plan" — when a new task asks for its Plan tab
 * (uiStore.issuePlanFor), switch the issue detail to it once it shows that
 * issue, and clear the request.
 */
export function usePlanTabRequest(
  selectedIdentifier: string | null,
  setTab: (tab: IssueDetailTab) => void,
): void {
  const planFor = useUIStore((s) => s.issuePlanFor);
  const clear = useUIStore((s) => s.setIssuePlanFor);
  useEffect(() => {
    if (planFor === null || planFor !== selectedIdentifier) return;
    setTab('plan');
    clear(null);
  }, [planFor, selectedIdentifier, setTab, clear]);
}
