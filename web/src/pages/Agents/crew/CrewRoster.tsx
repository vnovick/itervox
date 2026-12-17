import { useMemo } from 'react';
import { useShallow } from 'zustand/react/shallow';
import { useActivityMap } from '../../../components/itervox/pixel/crewActivityContext';
import { useOutcomes } from '../../../queries/outcomes';
import { useItervoxStore } from '../../../store/itervoxStore';
import { useUIStore } from '../../../store/uiStore';
import type { ProfileDef, StateSnapshot } from '../../../types/schemas';
import { CrewCard } from './CrewCard';
import { buildRoster } from './crewBio';

// Crew mode's roster: one card per profile with its pixel person, its name
// and bio from SOUL.md, what it is doing now and its record over the last
// week. Issues with no profile are the temps: no fixed face or name.

const EMPTY_RUNNING: StateSnapshot['running'] = [];
const EMPTY_INPUT: StateSnapshot['inputRequired'] = [];

export function CrewRoster({ profileDefs }: { profileDefs: Record<string, ProfileDef> }) {
  const crewMode = useUIStore((s) => s.crewMode);
  // Only crew mode fetches the outcomes for the roster.
  return crewMode ? <Roster profileDefs={profileDefs} /> : null;
}

function Roster({ profileDefs }: { profileDefs: Record<string, ProfileDef> }) {
  const snap = useItervoxStore(
    useShallow((s) => ({
      running: s.snapshot?.running ?? EMPTY_RUNNING,
      inputRequired: s.snapshot?.inputRequired ?? EMPTY_INPUT,
    })),
  );
  const { data } = useOutcomes('7d');
  const activity = useActivityMap();
  const roster = useMemo(
    () => buildRoster(profileDefs, snap, data?.profiles ?? [], activity),
    [profileDefs, snap, data, activity],
  );
  return (
    <section
      aria-labelledby="section-crew"
      className="flex flex-col gap-3"
      data-testid="crew-roster"
    >
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 id="section-crew" className="text-theme-text text-base font-semibold">
          The crew
        </h2>
        <p className="text-theme-muted text-xs">
          Names and bios come from each profile&apos;s SOUL.md; the record is the last 7 days.
        </p>
      </div>
      <div className="grid gap-3 xl:grid-cols-2">
        {roster.map((m) => (
          <CrewCard key={m.profile} m={m} />
        ))}
      </div>
    </section>
  );
}
