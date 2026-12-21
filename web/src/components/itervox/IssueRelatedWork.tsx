import { useIssueRelated } from '../../queries/related';
import { useItervoxStore } from '../../store/itervoxStore';
import type { RelatedItem } from '../../types/schemas';

// Related work (docs/design/manager.md §3): the issues a run of this issue
// gets in its `## Related work` block — titles and links only, each with
// why it was picked. Renders nothing while the feature is off, before the
// daemon's index is built, or when nothing is related. When the tracker did
// not answer for the issue, it says the list may be incomplete above the
// links the daemon knows locally.

const EMPTY_RELATED: readonly RelatedItem[] = [];

const KIND_LABELS: Record<RelatedItem['kind'], string> = {
  declared: 'Linked',
  files: 'Same files',
  answer: 'Answered',
  text: 'Similar',
};

const PR_LABELS: Record<string, string> = {
  open: 'PR open',
  merged: 'PR merged',
  closed: 'PR closed',
  reverted: 'PR reverted',
};

function RelatedLink({ item }: { item: RelatedItem }) {
  const href = item.prUrl ?? item.url;
  if (!href) return null;
  const label = item.prUrl ? (PR_LABELS[item.prState ?? ''] ?? 'PR') : 'Open in tracker';
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="text-theme-accent-text hover:underline"
    >
      {label} →
    </a>
  );
}

export function IssueRelatedWork({ identifier }: { identifier: string }) {
  const { data } = useIssueRelated(identifier);
  const select = useItervoxStore((s) => s.setSelectedIdentifier);
  const items = data?.enabled ? data.items : EMPTY_RELATED;
  const unavailable = data?.enabled === true && data.unavailable === true;
  if (items.length === 0 && !unavailable) return null;
  return (
    <section data-testid="issue-related" aria-label="Related work">
      <h4 className="field-label mb-1.5">Related</h4>
      {unavailable && (
        <p data-testid="issue-related-unavailable" className="text-theme-muted mb-1.5 text-xs">
          {items.length > 0
            ? "Couldn't read this issue from the tracker, so only its linked issues are shown."
            : "Couldn't read this issue from the tracker, and no linked issues are known."}
        </p>
      )}
      {items.length > 0 && (
        <ul className="space-y-1.5">
          {items.map((item) => (
            <li key={`${identifier}-${item.identifier}`} className="text-xs">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <button
                  type="button"
                  onClick={() => {
                    select(item.identifier);
                  }}
                  className="text-theme-accent-text font-mono hover:underline"
                  title={`Open ${item.identifier}`}
                >
                  {item.identifier}
                </button>
                <span className="text-theme-text">{item.title}</span>
                <span className="pill pill-neutral py-0 text-[10px]">{item.state}</span>
                {item.live && (
                  <span className="pill pill-accent py-0 text-[10px]">agent running</span>
                )}
                <RelatedLink item={item} />
              </div>
              <p className="text-theme-muted mt-0.5">
                {KIND_LABELS[item.kind]}: {item.reason}
              </p>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
