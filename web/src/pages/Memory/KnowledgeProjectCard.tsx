// Memory page, Knowledge tab (project brief): one project — its approved
// brief with stale sections, and the proposal waiting for approval.

import { RequireScope } from '../../components/itervox/RequireScope';
import { Button } from '../../components/ui/button';
import { useDecideKnowledge, useRefreshKnowledge } from '../../queries/knowledge';
import type { KnowledgeProject, KnowledgeProposal, KnowledgeStaleness } from '../../types/schemas';

// Why a proposal was drafted, in words.
const REASON_LABELS: Record<KnowledgeProposal['reason'], string> = {
  new: 'new brief',
  stale: 'sources changed',
  facts: 'answers the manager keeps using',
};

function staleParts(s: KnowledgeStaleness | undefined): string[] {
  if (!s) return [];
  return [
    ...s.stale.map((k) => `${k} changed`),
    ...s.removed.map((k) => `${k} removed`),
    ...s.new.map((k) => `${k} new`),
  ];
}

export function KnowledgeProjectCard({ project }: { project: KnowledgeProject }) {
  const decide = useDecideKnowledge();
  const refresh = useRefreshKnowledge();
  const stale = project.brief ? staleParts(project.status.staleness) : [];
  const proposal = project.proposal;
  const added = project.addedAnswers.length;
  const busy = decide.isPending;

  return (
    <li className="glass-card px-4 py-3.5 text-sm" data-testid={`knowledge-${project.slug}`}>
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="text-theme-text text-[15px] font-semibold">{project.slug}</h2>
        <RequireScope scope="operator">
          <Button
            variant="glass"
            pill
            disabled={refresh.isPending}
            onClick={() => {
              refresh.mutate(project.slug);
            }}
          >
            Refresh
          </Button>
        </RequireScope>
      </div>
      <p className="text-theme-text-secondary mt-1 text-xs">
        {project.brief
          ? `Approved brief · ${String(project.citations.length)} cited sources · ${project.briefPath}`
          : 'No approved brief: runs get the goal chain only'}
        {project.status.checkedAt ? ` · checked ${project.status.checkedAt}` : ''}
      </p>
      {stale.length > 0 && (
        <p className="text-theme-warning-text mt-1 text-xs" data-testid="knowledge-stale">
          Stale: {stale.join(', ')}
        </p>
      )}
      {project.status.error && (
        <p role="alert" className="text-theme-danger-text mt-1 text-xs">
          Last refresh failed: {project.status.error}
        </p>
      )}
      {project.brief && (
        <details className="mt-2">
          <summary className="text-theme-text-secondary cursor-pointer text-xs">
            Approved brief
          </summary>
          <pre className="text-theme-text mt-1 max-h-72 overflow-auto text-xs whitespace-pre-wrap">
            {project.brief}
          </pre>
        </details>
      )}
      {proposal && (
        <div className="mt-3" data-testid="knowledge-proposal">
          <p className="text-theme-text text-[13px] font-medium">
            Proposal ({REASON_LABELS[proposal.reason]}) · drafted by {proposal.draftedBy} · not used
            until approved
          </p>
          {added > 0 && (
            <p
              className="text-theme-text-secondary mt-1 text-xs"
              data-testid="knowledge-added-answers"
            >
              Adds {added === 1 ? 'an answer' : `${String(added)} answers`} the manager keeps using:
              questions agents asked on several issues, with the answer people sent each time.
            </p>
          )}
          <pre className="text-theme-text mt-1 max-h-72 overflow-auto text-xs whitespace-pre-wrap">
            {proposal.brief}
          </pre>
          <RequireScope scope="operator">
            <div className="mt-2 flex flex-wrap gap-2">
              <Button
                variant="primary"
                pill
                disabled={busy}
                onClick={() => {
                  decide.mutate({ slug: project.slug, decision: 'approve' });
                }}
              >
                Approve
              </Button>
              <Button
                variant="glass-danger"
                pill
                disabled={busy}
                onClick={() => {
                  decide.mutate({ slug: project.slug, decision: 'reject' });
                }}
              >
                Reject
              </Button>
            </div>
          </RequireScope>
        </div>
      )}
    </li>
  );
}
