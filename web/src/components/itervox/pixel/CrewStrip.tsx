import { useMemo } from 'react';
import { useShallow } from 'zustand/react/shallow';
import { useItervoxStore } from '../../../store/itervoxStore';
import type { TrackerIssue } from '../../../types/schemas';
import { CrewAvatar } from './CrewAvatar';

interface StripPerson {
  identifier: string;
  orchestratorState: TrackerIssue['orchestratorState'];
  profile?: string;
  backend?: string;
}

/**
 * A folded Running Sessions panel: one entry per asking, running or paused
 * session, each a button that opens its issue. In crew mode each shows its
 * small animated agent; otherwise just the identifier. Nothing when nobody
 * is on the floor.
 */
export function CrewStrip({ onSelect }: { onSelect: (identifier: string) => void }) {
  const { running, paused, inputRequired } = useItervoxStore(
    useShallow((s) => ({
      running: s.snapshot?.running,
      paused: s.snapshot?.paused,
      inputRequired: s.snapshot?.inputRequired,
    })),
  );
  const people = useMemo(() => {
    const out: StripPerson[] = [];
    const seen = new Set<string>();
    const add = (p: StripPerson) => {
      if (seen.has(p.identifier)) return;
      seen.add(p.identifier);
      out.push(p);
    };
    for (const e of inputRequired ?? [])
      add({ identifier: e.identifier, orchestratorState: 'idle', profile: e.profile });
    for (const r of running ?? [])
      add({
        identifier: r.identifier,
        orchestratorState: 'running',
        profile: r.profile,
        backend: r.backend,
      });
    for (const id of paused ?? []) add({ identifier: id, orchestratorState: 'paused' });
    return out;
  }, [running, paused, inputRequired]);
  if (people.length === 0) return null;
  return (
    <ul
      className="flex flex-wrap items-end gap-1 px-1"
      aria-label="On the floor"
      data-testid="crew-strip"
    >
      {people.map((p) => (
        <li key={p.identifier}>
          <button
            type="button"
            title={p.identifier}
            aria-label={`Open ${p.identifier}`}
            onClick={() => {
              onSelect(p.identifier);
            }}
            className="hover:bg-theme-bg-soft flex flex-col items-center rounded-lg px-1 pt-1"
          >
            <CrewAvatar
              issue={{ identifier: p.identifier, orchestratorState: p.orchestratorState }}
              profile={p.profile}
              backend={p.backend}
            />
            <span className="text-theme-muted font-mono text-[10px]">{p.identifier}</span>
          </button>
        </li>
      ))}
    </ul>
  );
}
