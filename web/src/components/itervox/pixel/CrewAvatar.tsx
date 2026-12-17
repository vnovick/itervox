import { useShallow } from 'zustand/react/shallow';
import { useItervoxStore } from '../../../store/itervoxStore';
import { useUIStore } from '../../../store/uiStore';
import type { TrackerIssue } from '../../../types/schemas';
import { crewBackendFor, crewStateFor, selectCrewSnap } from './crewState';
import { PixelAgent } from '@itervox/pixel-crew/react';

type IssueLike = Pick<
  TrackerIssue,
  'identifier' | 'orchestratorState' | 'ineligibleReason' | 'agentProfile' | 'agentBackend'
>;

/**
 * An issue's agent as a pixel person, in crew mode only (renders nothing
 * otherwise). The state comes from the snapshot; `profile`/`backend`
 * override the issue's own (an input-required row knows its run's).
 */
export function CrewAvatar({
  issue,
  profile,
  backend,
  scale = 2,
  bubble = true,
}: {
  issue: IssueLike;
  profile?: string;
  backend?: string;
  scale?: number;
  bubble?: boolean;
}) {
  const on = useUIStore((s) => s.crewMode);
  const crew = useItervoxStore(useShallow(selectCrewSnap));
  const snap = crew.loaded ? crew : null;
  if (!on) return null;
  return (
    <PixelAgent
      profile={
        profile ??
        issue.agentProfile ??
        snap?.inputRequired.find((e) => e.identifier === issue.identifier)?.profile ??
        'default'
      }
      backend={backend ?? crewBackendFor(issue, snap)}
      state={crewStateFor(issue, snap)}
      scale={scale}
      bubble={bubble}
      identifier={issue.identifier}
    />
  );
}
