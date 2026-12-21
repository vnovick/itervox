import { useState } from 'react';
import { scopeAllows } from '../../../auth/scope';
import { useHubCallerScope } from '../../../queries/hub';
import { useHaltHubProject } from '../../../queries/hubPhone';
import { HALT_CAPABILITY } from '../../../pages/Dashboard/components/dispatchPauseModel';
import type { HubProject } from '../../../types/schemas';
import { plainButtonClass } from '../../ui/button/buttonRecipe';
import { haltLines } from '../../../lib/haltModel';
import { StopConfirmDialog } from '../halt/StopConfirmDialog';

const HALT_CLASS = plainButtonClass('glass-danger', 'lg', { pill: true, extra: 'font-semibold' });

/**
 * #375 — halt one project from the phone's project list, after the same
 * confirm as the dashboard: every agent it runs stops now and nothing starts
 * until someone resumes it. Offered to operator and admin hub tokens, for a
 * project reachable through the hub that serves the dispatch pause; a halted
 * project shows its state on the card instead.
 */
export function HubProjectHalt({ project }: { project: HubProject }) {
  const scope = useHubCallerScope();
  const [open, setOpen] = useState(false);
  const halt = useHaltHubProject();
  const offered =
    scope !== null &&
    scopeAllows(scope, 'operator') &&
    project.proxied &&
    !project.summary?.halted &&
    project.capabilities.includes(HALT_CAPABILITY);
  if (!offered) return null;
  return (
    <>
      <button
        type="button"
        className={HALT_CLASS}
        aria-label={`Halt ${project.name}`}
        onClick={() => {
          setOpen(true);
        }}
      >
        Halt
      </button>
      {open && (
        <StopConfirmDialog
          title={`Halt ${project.name}?`}
          context="Hub"
          lines={haltLines(project.summary?.counts?.running ?? 0)}
          confirmLabel="Halt all agents"
          pendingLabel="Halting…"
          pending={halt.isPending}
          onConfirm={(reason) => {
            halt.mutate(
              { project: project.name, reason },
              {
                onSuccess: () => {
                  setOpen(false);
                },
              },
            );
          }}
          onClose={() => {
            setOpen(false);
          }}
        />
      )}
    </>
  );
}
