import { Fragment } from 'react';
import { logsPath } from '../../../hooks/useUrlState';
import { countsText } from '../../../pages/Repo/hotspots/hotspotSignals';
import type { PlanHotspotMatch } from '../../../types/schemas';
import { AppLink } from './AppLink';

/** Hotspot paths a step's line names before "and N more". */
const MAX_PATHS = 3;
/** Issues a step's line links before "and N more". */
const MAX_ISSUES = 5;

/**
 * The line under a plan step whose files fall on failure hotspots: each
 * row's path, linked to the Repo page's hotspots, with its counts (at most
 * MAX_PATHS), then the issues of those runs, linked to their logs. Only the
 * hotspot rows' own facts; nothing for a step without matches.
 */
export function PlanStepHotspots({
  stepId,
  matches,
}: {
  stepId: string;
  matches: readonly PlanHotspotMatch[];
}) {
  if (matches.length === 0) return null;
  const shown = matches.slice(0, MAX_PATHS);
  const morePaths = matches.length - shown.length;
  const issues = [...new Set(matches.flatMap((m) => m.issues))];
  const moreIssues = issues.length - MAX_ISSUES;
  return (
    <p
      className="text-theme-warning-text mt-1 pl-[42px] text-[11px] leading-snug"
      data-testid={`plan-step-hotspots-${stepId}`}
    >
      Earlier agent runs went wrong here:{' '}
      {shown.map((m, i) => (
        <Fragment key={m.path}>
          {i > 0 && ', '}
          <AppLink
            to="/repo#hotspots"
            title="Failure hotspots on the Repo page"
            className="font-mono hover:underline"
          >
            {m.path}
          </AppLink>{' '}
          ({countsText(m)})
        </Fragment>
      ))}
      {morePaths > 0 && ` and ${String(morePaths)} more`}
      {issues.length > 0 && ' · '}
      {issues.slice(0, MAX_ISSUES).map((id, i) => (
        <Fragment key={id}>
          {i > 0 && ', '}
          <AppLink to={logsPath(id)} className="text-theme-accent-text font-mono hover:underline">
            {id}
          </AppLink>
        </Fragment>
      ))}
      {moreIssues > 0 && ` and ${String(moreIssues)} more`}
    </p>
  );
}
