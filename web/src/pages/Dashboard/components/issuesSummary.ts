// The folded board's one-line summary: how many issues sit in each board
// column, in the board's own column order (backlog, active, completion,
// terminal; the issues' own states when none are configured).

import type { TrackerIssue } from '../../../types/schemas';

export interface ColumnCount {
  state: string;
  count: number;
}

export function boardColumnCounts(
  issues: readonly Pick<TrackerIssue, 'state'>[],
  states: {
    backlogStates: readonly string[];
    activeStates: readonly string[];
    completionState: string;
    terminalStates: readonly string[];
  },
): ColumnCount[] {
  const configured = [
    ...states.backlogStates,
    ...states.activeStates,
    ...(states.completionState ? [states.completionState] : []),
    ...states.terminalStates,
  ];
  const order = [...new Set(configured.length > 0 ? configured : issues.map((i) => i.state))];
  return order.map((state) => ({
    state,
    count: issues.filter((i) => i.state === state).length,
  }));
}
