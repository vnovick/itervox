// Memory page, Knowledge tab (project brief): every project's brief, stale
// sections and pending proposal. The brief is tracker text: runs get it as
// an untrusted-data block, and nothing from the tracker becomes a brief
// until someone approves it here or with `itervox knowledge approve`.

import { Banner } from '../../components/ui/Banner';
import { EmptyState } from '../../components/ui/EmptyState';
import { useKnowledge } from '../../queries/knowledge';
import { KnowledgeProjectCard } from './KnowledgeProjectCard';

export function KnowledgeTab() {
  const { data, isLoading, isError } = useKnowledge();
  if (isLoading) return <p className="text-theme-muted text-sm">Loading project briefs…</p>;
  if (isError || !data)
    return <p className="text-theme-danger-text text-sm">Could not load the project briefs.</p>;
  return (
    <div className="flex flex-col gap-3">
      {!data.enabled && (
        <Banner tone="info">
          Project briefs are off (<code>knowledge.enabled: false</code>): runs get no project
          context. Approved briefs below stay in the repository.
        </Banner>
      )}
      {data.enabled && !data.supported && (
        <Banner tone="warning">
          This tracker cannot read project context (Linear only); runs get no goal chain.
        </Banner>
      )}
      {data.projects.length === 0 ? (
        <EmptyState
          data-testid="knowledge-empty"
          title="No project briefs yet"
          description="With knowledge.enabled, the daemon proposes a cited brief for each project it polls."
        />
      ) : (
        <ul className="flex flex-col gap-3">
          {data.projects.map((p) => (
            <KnowledgeProjectCard key={p.slug} project={p} />
          ))}
        </ul>
      )}
    </div>
  );
}
