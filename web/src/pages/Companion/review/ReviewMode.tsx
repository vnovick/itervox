import { lazy, Suspense, useMemo, useState } from 'react';
import { useIssueDiff, useIssueLanes } from '../../../queries/changes';
import { usePlan } from '../../../queries/plan';
import { EVIDENCE_CAPABILITY } from '../../../queries/evidence';
import { useItervoxStore } from '../../../store/itervoxStore';
import { FilePatch } from '../../../components/itervox/changes/FilePatch';
import type { TrackerIssue } from '../../../types/schemas';
import { ChangeMap } from './ChangeMap';
import { PlanVsDiff } from './PlanVsDiff';
import { ReviewFindings } from './ReviewFindings';
import {
  buildChangeMap,
  changeScale,
  laneMap,
  planVsDiff,
  reviewFindings,
  unplannedFiles,
} from './changeMapModel';

// The evidence report is the issue detail's Evidence tab, reused as is.
const IssueEvidenceTab = lazy(
  () => import('../../../components/itervox/evidence/IssueEvidenceTab'),
);

/**
 * The companion's Review mode: the diff (the PR's files once there is a PR)
 * summed up, plan vs. diff, the change map, the selected file's diff (the
 * Changes tab's FilePatch), the reviewers' findings and the evidence
 * report.
 */
export function ReviewMode({
  identifier,
  issue,
  live,
}: {
  identifier: string;
  issue: TrackerIssue | undefined;
  live: boolean;
}) {
  const { data: diff, isLoading, error } = useIssueDiff(identifier, true);
  const { data: plan } = usePlan(identifier);
  const { data: lanes } = useIssueLanes(identifier, true);
  const evidence = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(EVIDENCE_CAPABILITY) ?? false,
  );
  const [selected, setSelected] = useState<string | null>(null);

  const files = useMemo(() => diff?.files ?? [], [diff?.files]);
  const findings = useMemo(
    () => reviewFindings(issue?.review?.verdicts),
    [issue?.review?.verdicts],
  );
  const lanesByPath = useMemo(() => laneMap(lanes?.files), [lanes?.files]);
  const groups = useMemo(
    () => buildChangeMap(files, plan, findings, lanesByPath),
    [files, plan, findings, lanesByPath],
  );
  const paths = useMemo(() => files.map((f) => f.path), [files]);
  const vsDiff = useMemo(() => planVsDiff(plan, paths), [plan, paths]);
  const unplanned = useMemo(() => unplannedFiles(plan, paths), [plan, paths]);

  if (isLoading) return <p className="text-theme-muted text-sm">Loading changes…</p>;
  if (error) return <p className="text-theme-danger-text text-sm">{error.message}</p>;
  if (!diff || files.length === 0) {
    return (
      <p className="text-theme-muted text-sm italic" data-testid="review-empty">
        No changes yet — nothing to review.
      </p>
    );
  }
  const added = files.reduce((n, f) => n + f.additions, 0);
  const removed = files.reduce((n, f) => n + f.deletions, 0);
  const outcome = issue?.review?.outcome;

  return (
    <div className="space-y-4" data-testid="review-mode">
      <p className="flex flex-wrap items-center gap-2 text-xs">
        {issue?.branchName && (
          <code className="glass-chip text-theme-text rounded-lg px-2 py-0.5 font-mono">
            {issue.branchName}
          </code>
        )}
        <span className="text-theme-success-text font-mono">+{added}</span>
        <span className="text-theme-danger-text font-mono">−{removed}</span>
        <span className="text-theme-muted">
          · {files.length} {files.length === 1 ? 'file' : 'files'}
          {diff.source === 'pr' ? ' in the pull request' : ' in the worktree'}
        </span>
        {outcome && (
          <span className={`pill pill-sm ${outcome.blocked ? 'pill-danger' : 'pill-ok'}`}>
            {outcome.blocked ? 'Review blocks merge' : `${String(outcome.approvals)} approved`}
          </span>
        )}
        {diff.prUrl && (
          <a
            href={diff.prUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="text-theme-accent-text ml-auto hover:underline"
          >
            Open the pull request →
          </a>
        )}
      </p>
      <PlanVsDiff rows={vsDiff} unplanned={unplanned} />
      <div className="@container">
        <div className="grid gap-5 @4xl:grid-cols-[minmax(0,1fr)_minmax(0,1.2fr)]">
          <ChangeMap
            groups={groups}
            scale={changeScale(files)}
            hasPlan={(plan?.steps.length ?? 0) > 0}
            selected={selected}
            onSelect={setSelected}
          />
          <div className="min-w-0 space-y-4">
            {selected && diff.hunksAllowed ? (
              <FilePatch
                key={selected}
                identifier={identifier}
                file={selected}
                worktreePath={diff.worktreePath}
                review={false}
              />
            ) : (
              <p className="text-theme-muted text-xs italic">
                {diff.hunksAllowed
                  ? 'Click a file in the change map to read its diff.'
                  : 'File diffs need an operator token; this token can see the file list only.'}
              </p>
            )}
            <ReviewFindings findings={findings} file={selected} />
          </div>
        </div>
      </div>
      {evidence && (
        <section aria-label="Evidence" className="space-y-1.5">
          <h4 className="eyebrow text-theme-muted">Evidence</h4>
          <Suspense fallback={<p className="text-theme-muted text-xs">Loading evidence…</p>}>
            <IssueEvidenceTab identifier={identifier} live={live} />
          </Suspense>
        </section>
      )}
    </div>
  );
}
