import { lazy, Suspense } from 'react';
import type { IssueDetailTab } from './IssueDetailTabs';

// #215 — the diff viewer is only loaded when the Changes tab opens.
const IssueChangesTab = lazy(() => import('./IssueChangesTab'));
// The evidence report: loaded only when the Evidence tab opens.
const IssueEvidenceTab = lazy(() => import('../evidence/IssueEvidenceTab'));
// The plan & review companion's Plan mode: loaded only when the Plan tab opens.
const PlanView = lazy(() => import('../plan/PlanView').then((m) => ({ default: m.PlanView })));

/**
 * The issue detail's panel for a tab other than Details (Plan, Changes,
 * Evidence), each loaded on demand. Extracted from IssueDetailSlide (size
 * budget).
 */
export function IssueDetailTabPanel({
  tab,
  identifier,
  live,
  issueState,
}: {
  tab: Exclude<IssueDetailTab, 'details'>;
  identifier: string;
  live: boolean;
  issueState: string;
}) {
  return (
    <div
      className="flex-1 overflow-y-auto px-6 py-4"
      role="tabpanel"
      aria-labelledby={`issue-tab-${tab}`}
    >
      <Suspense fallback={<p className="text-theme-muted text-sm">Loading {tab}…</p>}>
        {tab === 'plan' ? (
          <PlanView identifier={identifier} />
        ) : tab === 'changes' ? (
          <IssueChangesTab identifier={identifier} live={live} issueState={issueState} />
        ) : (
          <IssueEvidenceTab identifier={identifier} live={live} />
        )}
      </Suspense>
    </div>
  );
}
