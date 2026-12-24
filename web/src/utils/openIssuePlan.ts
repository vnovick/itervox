import { useItervoxStore } from '../store/itervoxStore';
import { useUIStore } from '../store/uiStore';

/**
 * Opens an issue's detail on its Plan tab: asks the detail for the tab and
 * selects the issue (the URL follows through useIssueUrlSync).
 */
export function openIssuePlan(identifier: string): void {
  useUIStore.getState().setIssuePlanFor(identifier);
  useItervoxStore.getState().setSelectedIdentifier(identifier);
}
