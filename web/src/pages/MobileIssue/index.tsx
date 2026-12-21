import { useParams } from 'react-router';
import { getApiContext } from '../../auth/apiBase';
import { IssueNowPanel } from '../../components/itervox/changes/IssueNowPanel';
import { IssueSteerBox } from '../../components/itervox/IssueSteerBox';
import { MobileIssueDecision } from '../../components/itervox/hubPhone/MobileIssueDecision';
import { MobileIssuePause } from '../../components/itervox/hubPhone/MobileIssuePause';
import { DispatchPauseToggle } from '../Dashboard/components/DispatchPauseToggle';
import { buttonClass } from '../../components/ui/button/buttonStyles';

// #231 — one issue on a phone, inside its project through the hub
// (/hub/p/{project}/m/{issue}): what the run is doing now, the answer it
// waits for (reply, or approve / reject), steering chips, pausing this issue
// with an optional reason (#375), and the project's dispatch pause and halt.
// Every piece is the dashboard's own component over the project's proxied
// API.

export default function MobileIssuePage() {
  const { identifier = '' } = useParams();
  const ctx = getApiContext();
  const project = ctx.mode === 'hubProject' ? ctx.project : '';

  return (
    <main className="mx-auto flex min-h-screen max-w-xl flex-col gap-3 px-4 pt-[max(2.5rem,env(safe-area-inset-top))] pb-[max(1.5rem,env(safe-area-inset-bottom))]">
      <header className="flex items-center gap-2.5 pb-1">
        <a
          href="/hub/m"
          className={buttonClass('secondary', 'lg', 'font-semibold', true)}
          aria-label="Back to the hub"
        >
          ‹ Hub
        </a>
        <h1 className="text-theme-text font-mono text-xl font-bold">{identifier}</h1>
        {project && (
          <span className="text-theme-text-secondary ml-auto truncate text-xs">{project}</span>
        )}
      </header>
      <MobileIssueDecision identifier={identifier} />
      {/* The approval card above names a held push's pipeline files. */}
      <IssueNowPanel identifier={identifier} live pipelineNotice={false} />
      <IssueSteerBox identifier={identifier} />
      <MobileIssuePause identifier={identifier} />
      <section aria-label="Project dispatch" className="grid gap-2">
        {/* The confirms name the project: the hub serves many. */}
        <DispatchPauseToggle context={project ? `Project ${project}` : undefined} />
      </section>
      {project && (
        <a
          href={`/hub/p/${encodeURIComponent(project)}/?issue=${encodeURIComponent(identifier)}`}
          className="text-theme-accent-text self-center text-sm underline underline-offset-2"
        >
          Open in the full dashboard
        </a>
      )}
    </main>
  );
}
