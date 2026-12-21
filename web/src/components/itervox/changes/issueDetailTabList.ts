import type { IssueDetailTab } from './IssueDetailTabs';

/**
 * The issue detail's tabs after Details that the daemon serves: Plan with
 * the issue_plan capability (the plan & review companion), Changes with
 * run_context (#215), Evidence with issue_evidence.
 */
export function issueDetailTabList(
  runContext: boolean,
  evidence: boolean,
  plan = false,
): IssueDetailTab[] {
  const tabs: IssueDetailTab[] = [];
  if (plan) tabs.push('plan');
  if (runContext) tabs.push('changes');
  if (evidence) tabs.push('evidence');
  return tabs;
}
