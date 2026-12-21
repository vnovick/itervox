import { useItervoxStore } from '../../../store/itervoxStore';
import { RUN_CONTEXT_CAPABILITY } from '../../../queries/changes';
import { EVIDENCE_CAPABILITY } from '../../../queries/evidence';
import { PLAN_CAPABILITY } from '../../../queries/plan';
import { issueDetailTabList } from './issueDetailTabList';

/**
 * The issue detail's tabs after Details, from the capabilities the daemon
 * publishes, and whether it serves the run context (#215) the Details tab
 * also reads.
 */
export function useIssueDetailTabs() {
  const runContextSupported = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(RUN_CONTEXT_CAPABILITY) ?? false,
  );
  const evidenceSupported = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(EVIDENCE_CAPABILITY) ?? false,
  );
  const planSupported = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(PLAN_CAPABILITY) ?? false,
  );
  return {
    tabs: issueDetailTabList(runContextSupported, evidenceSupported, planSupported),
    runContextSupported,
  };
}
