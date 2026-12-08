import type { IssueReview, ReviewVerdict } from '../../types/schemas';

type ReviewComment = NonNullable<ReviewVerdict['comments']>[number];

type IssueReviewsProps = {
  review?: IssueReview;
  /** Shown when set: dispatches the configured reviewers again. */
  onRerun?: () => void;
  rerunPending?: boolean;
};

function formatReviewTime(at: string): string {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return at;
  return new Intl.DateTimeFormat(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  }).format(d);
}

/** Keys for items that may repeat: the item's text plus its occurrence. */
function occurrenceKeys<T>(items: readonly T[], text: (item: T) => string): string[] {
  const seen = new Map<string, number>();
  return items.map((item) => {
    const base = text(item);
    const n = (seen.get(base) ?? 0) + 1;
    seen.set(base, n);
    return `${base}#${String(n)}`;
  });
}

const PRIORITY_RANK: Record<string, number> = { P0: 0, P1: 1, P2: 2, P3: 3 };

const PRIORITY_TITLES: Record<string, string> = {
  P0: 'Must fix: blocks merge',
  P1: 'Should fix before merge',
  P2: 'Fix soon',
  P3: 'Nit',
};

/** "P0".."P3", or undefined for a missing or unrecognized priority. */
function normalizePriority(raw: string | undefined): string | undefined {
  const p = raw?.trim().toUpperCase();
  return p !== undefined && p in PRIORITY_TITLES ? p : undefined;
}

/** Comments ordered P0 first, unprioritised last; stable within a priority. */
function sortByPriority(comments: readonly ReviewComment[]): ReviewComment[] {
  const rank = (c: ReviewComment) => PRIORITY_RANK[normalizePriority(c.priority) ?? ''] ?? 4;
  return [...comments].sort((a, b) => rank(a) - rank(b));
}

function PriorityBadge({ priority }: { priority: string }) {
  const tone =
    priority === 'P0'
      ? 'bg-theme-danger-soft text-theme-danger-text'
      : 'bg-theme-bg-soft text-theme-text-secondary';
  return (
    <span
      className={`mr-1 inline-flex rounded px-1 py-px text-[10px] font-semibold ${tone}`}
      title={PRIORITY_TITLES[priority]}
    >
      {priority}
    </span>
  );
}

function VerdictBadge({ verdict }: { verdict: string }) {
  const approved = verdict === 'approve';
  return (
    <span
      className={`inline-flex items-center rounded px-2 py-0.5 text-xs font-medium ${
        approved
          ? 'bg-theme-success-soft text-theme-success-text'
          : 'bg-theme-danger-soft text-theme-danger-text'
      }`}
    >
      {approved ? 'Approved' : 'Changes requested'}
    </span>
  );
}

function VerdictItem({ verdict }: { verdict: ReviewVerdict }) {
  const comments = sortByPriority(verdict.comments ?? []);
  const commentKeys = occurrenceKeys(
    comments,
    (c) => `${c.path}:${String(c.line ?? '')}:${c.body}`,
  );
  return (
    <li className="space-y-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-theme-text text-sm font-medium">{verdict.profile}</span>
        <VerdictBadge verdict={verdict.verdict} />
        <span className="text-theme-muted text-xs">{formatReviewTime(verdict.recordedAt)}</span>
      </div>
      {verdict.reasons && verdict.reasons.length > 0 && (
        <ul className="text-theme-text-secondary list-disc space-y-0.5 pl-5 text-xs">
          {occurrenceKeys(verdict.reasons, (r) => r).map((key, i) => (
            <li key={key}>{verdict.reasons?.[i]}</li>
          ))}
        </ul>
      )}
      {comments.length > 0 && (
        <ul className="space-y-1 text-xs">
          {comments.map((c, i) => {
            const priority = normalizePriority(c.priority);
            return (
              <li key={commentKeys[i]} className="text-theme-text-secondary">
                {priority && <PriorityBadge priority={priority} />}
                <code className="text-theme-text">
                  {c.path}
                  {c.line != null ? `:${String(c.line)}` : ''}
                </code>{' '}
                {c.body}
              </li>
            );
          })}
        </ul>
      )}
    </li>
  );
}

/** #135 — each reviewer's verdict and the quorum result in issue detail. */
export function IssueReviews({ review, onRerun, rerunPending = false }: IssueReviewsProps) {
  if (!review || (review.verdicts.length === 0 && !review.inProgress)) return null;
  const { outcome } = review;

  return (
    <section aria-label="Review" className="glass-card rounded-[18px] px-3.5 py-3">
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <h4 className="text-theme-text text-[13px] font-semibold">Review</h4>
        <div className="flex items-center gap-2">
          {outcome && (
            <span
              className={`text-xs font-medium ${
                outcome.blocked ? 'text-theme-danger-text' : 'text-theme-success-text'
              }`}
            >
              {outcome.blocked ? 'Blocked' : 'Passed'} — {outcome.approvals} approve /{' '}
              {outcome.blocks} block
              {outcome.quorum ? ` (${outcome.quorum})` : ''}
            </span>
          )}
          {review.inProgress && <span className="text-theme-muted text-xs">Reviewing…</span>}
          {onRerun && (
            <button
              type="button"
              onClick={onRerun}
              disabled={rerunPending || review.inProgress}
              className="text-theme-accent-text text-xs hover:underline disabled:opacity-50"
            >
              {rerunPending ? 'Starting…' : 'Re-run review'}
            </button>
          )}
        </div>
      </div>
      <ol className="space-y-3">
        {review.verdicts.map((v) => (
          <VerdictItem key={`${v.profile}:${v.recordedAt}`} verdict={v} />
        ))}
      </ol>
    </section>
  );
}
