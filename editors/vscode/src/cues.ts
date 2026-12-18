// What happened (the event feed, GET /api/v1/feed) as the Floor's cues: a
// few of the dashboard's (web/src/components/itervox/pixel/choreographer.ts).
// Each cue stands for one event. An event older than STALE_MS plays nothing:
// the snapshot already shows how it ended. Bubbles are icons only, so no
// text from the daemon reaches the panel.

import type { CueStep, FloorCue } from './floor';
import { floorKey } from './floorInput';
import type { Snapshot } from './snapshot';

/** Events older than this are not animated (ms). */
export const STALE_MS = 10_000;
/** A reviewer that starts this soon after its worker finished gets the baton (ms). */
export const BATON_MS = 30_000;

/** One event of the feed. */
export interface FeedEvent {
  seq: number;
  ts: string;
  kind: string;
  identifier: string;
  payload: Record<string, unknown>;
}

export interface Choreographer {
  /** Cues for new feed events (given in seq order); `now` in ms since the epoch. */
  fromFeed(events: readonly FeedEvent[], snap: Snapshot | null, now: number): FloorCue[];
}

const str = (v: unknown): string => (typeof v === 'string' ? v : '');

export function newChoreographer(): Choreographer {
  let nextId = 1;
  /** Issues whose worker run just succeeded: when, for the baton. */
  const finished = new Map<string, number>();

  const cue = (who: string | null, steps: CueStep[]): FloorCue => ({ id: nextId++, who, steps });

  /** The person an event is about: its run kind, else the running row's. */
  const personFor = (e: FeedEvent, snap: Snapshot | null): string => {
    const runKind = str(e.payload.runKind);
    if (runKind) return floorKey(e.identifier, runKind);
    return floorKey(e.identifier, snap?.running.find((r) => r.identifier === e.identifier)?.kind);
  };

  const forEvent = (e: FeedEvent, snap: Snapshot | null, now: number): FloorCue | null => {
    switch (e.kind) {
      case 'run_finished':
        if (str(e.payload.runKind) !== 'reviewer' && str(e.payload.outcome) === 'succeeded')
          finished.set(e.identifier, Date.parse(e.ts) || now);
        return null;
      case 'run_started': {
        // The baton: the worker walks up to the reviewer coming in and
        // hands over the page, which the reviewer carries to the desk.
        if (str(e.payload.runKind) !== 'reviewer') return null;
        const at = finished.get(e.identifier);
        finished.delete(e.identifier);
        const started = Date.parse(e.ts) || now;
        if (at === undefined || started - at > BATON_MS) return null;
        const reviewer = floorKey(e.identifier, 'reviewer');
        return cue(floorKey(e.identifier, 'worker'), [
          { do: 'carry', item: 'page' },
          { do: 'walk', to: { person: reviewer, follow: true } },
          { do: 'give', to: reviewer },
          { do: 'burst', kind: 'handoff' },
          { do: 'wait', ms: 400 },
        ]);
      }
      case 'run_failed':
        return cue(personFor(e, snap), [
          { do: 'burst', kind: 'sparks' },
          { do: 'say', icon: 'bang', ms: 1600 },
          { do: 'wait', ms: 1200 },
        ]);
      case 'input_required':
        // A held approval is a ticket; a question is a "?" (never its text).
        if (str(e.payload.kind) === 'guardrail_approval')
          return cue(personFor(e, snap), [
            { do: 'carry', item: 'ticket' },
            { do: 'say', icon: 'lock', ms: 2000 },
          ]);
        return cue(personFor(e, snap), [{ do: 'say', icon: 'q', ms: 4000 }]);
      case 'review_verdict': {
        const outcome = str(e.payload.outcome);
        const verdict = str(e.payload.verdict).toLowerCase();
        const sendBack = outcome === 'blocked' || /change|reject|block|fail/.test(verdict);
        const steps: CueStep[] = [
          { do: 'carry', item: 'page' },
          { do: 'burst', kind: sendBack ? 'stamp-no' : 'stamp-ok' },
          { do: 'wait', ms: 700 },
        ];
        // Changes requested: the page goes back down the hall.
        if (sendBack) steps.push({ do: 'walk', to: { place: 'hall' } });
        return cue(floorKey(e.identifier, 'reviewer'), steps);
      }
      case 'pr_merged':
        return cue(null, [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }]);
      default:
        return null;
    }
  };

  return {
    fromFeed(events, snap, now) {
      // A finish no reviewer can still take the baton from is forgotten.
      for (const [id, at] of finished) if (now - at > BATON_MS + STALE_MS) finished.delete(id);
      const out: FloorCue[] = [];
      for (const e of events) {
        const at = Date.parse(e.ts);
        const stale = Number.isFinite(at) && now - at > STALE_MS;
        // A stale finish still primes the baton for a reviewer that starts soon.
        if (stale && e.kind !== 'run_finished') continue;
        const c = forEvent(e, snap, now);
        if (c) out.push(c);
      }
      return out;
    },
  };
}
