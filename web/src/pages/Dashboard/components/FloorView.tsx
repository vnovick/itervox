import { useMemo, useState } from 'react';
import { useShallow } from 'zustand/react/shallow';
import { CREW_STATES, NIGHT, computeFloorLayout } from '@itervox/pixel-crew';
import { Floor } from '@itervox/pixel-crew/react';
import { useItervoxStore } from '../../../store/itervoxStore';
import type { TrackerIssue } from '../../../types/schemas';
import { useActivityMap } from '../../../components/itervox/pixel/crewActivityContext';
import { selectCrewSnap } from '../../../components/itervox/pixel/crewState';
import { toFloorInput } from '../../../components/itervox/pixel/floorInput';
import { useFloorCues } from '../../../components/itervox/pixel/useFloorCues';

// Crew mode's Floor view: the fleet as a night-shift office in a neon city,
// drawn by @itervox/pixel-crew from the snapshot, with short animations for
// what just happened (the event feed, through choreographer.ts). Under the
// canvas, a button per person opens the issue (the keyboard and
// screen-reader way in); hovering either highlights the other.

export function FloorView({
  issues,
  onSelect,
}: {
  issues: TrackerIssue[];
  onSelect: (identifier: string) => void;
}) {
  const snap = useItervoxStore(useShallow(selectCrewSnap));
  const activity = useActivityMap();
  const { cues, mail } = useFloorCues(snap.loaded ? snap : null, true);
  const input = useMemo(
    () => toFloorInput(issues, snap.loaded ? snap : null, activity, mail),
    [issues, snap, activity, mail],
  );
  // Who is on the floor and how many did not fit, for the list below.
  const listed = useMemo(() => computeFloorLayout(input), [input]);
  const [focus, setFocus] = useState<string | null>(null);

  return (
    <div className="flex flex-col gap-3" data-testid="floor-view">
      <div className="rounded-[var(--radius-lg,14px)] p-2" style={{ background: NIGHT.floor }}>
        <Floor
          input={input}
          onSelect={onSelect}
          onHover={setFocus}
          focus={focus}
          cues={cues}
          label={`The floor: ${String(listed.people.length)} agents. The list below opens each issue.`}
        />
      </div>
      <ul className="flex flex-wrap gap-1.5" aria-label="On the floor">
        {listed.people.map((p) => (
          <li key={p.key ?? p.identifier}>
            <button
              type="button"
              className="glass-chip text-theme-text-secondary hover:text-theme-text inline-flex min-h-8 items-center gap-1.5 px-2.5 text-xs"
              onClick={() => {
                onSelect(p.identifier);
              }}
              onFocus={() => {
                setFocus(p.identifier);
              }}
              onBlur={() => {
                setFocus(null);
              }}
              onMouseEnter={() => {
                setFocus(p.identifier);
              }}
              onMouseLeave={() => {
                setFocus(null);
              }}
            >
              <span className="font-mono">{p.identifier}</span>
              <span className="text-theme-muted">{CREW_STATES[p.state].label}</span>
            </button>
          </li>
        ))}
        {listed.more > 0 && (
          <li className="text-theme-muted self-center text-xs">+{String(listed.more)} more</li>
        )}
      </ul>
    </div>
  );
}
