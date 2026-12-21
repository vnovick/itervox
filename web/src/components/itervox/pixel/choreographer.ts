// Crew mode's choreographer: what happened (the event feed, and steering
// messages reaching their agents) turned into the Floor's cues. All of
// itervox's meaning lives here, so @itervox/pixel-crew stays generic.
//
// Rules (the crew plan's): every animation of work or conversation stands
// for one event that happened; agents never talk to each other. An event
// older than STALE_MS plays nothing — the tab was hidden or the floor was
// away, and the snapshot already shows how it ended. Bubble text is at most
// BUBBLE_TEXT_MAX characters, only from data the caller's token already
// reads, and only for operator and admin tokens; viewers see icons.

import type { CueStep, FloorCue } from '@itervox/pixel-crew';
import type { FeedEvent } from '../../../types/schemas';
import { floorKey, type CrewSnap } from './floorInput';

/** Events older than this are not animated (ms). */
export const STALE_MS = 10_000;
/** A reviewer that starts this soon after its worker finished gets the baton (ms). */
export const BATON_MS = 30_000;
/** The longest bubble text, in characters. */
export const BUBBLE_TEXT_MAX = 40;

export type MailStatus = 'queued' | 'delivered' | 'dropped';

export interface ChoreoContext {
  /** The snapshot now: who is where, and the questions waiting. */
  snap: CrewSnap | null;
  /** Operator or admin: a bubble may carry text. Viewers get icons only. */
  canReadText: boolean;
  /** Now, in ms since the epoch. */
  now: number;
}

export interface Choreographer {
  /** Cues for new feed events (given in seq order). */
  fromFeed(events: readonly FeedEvent[], ctx: ChoreoContext): FloorCue[];
  /**
   * Cues for steering messages that reached their agent since the last
   * call: the latest message's status per issue identifier.
   */
  fromMail(latest: ReadonlyMap<string, MailStatus>, snap: CrewSnap | null): FloorCue[];
}

/** `text`'s first line, whitespace collapsed, cut to BUBBLE_TEXT_MAX with an ellipsis. */
export function bubbleText(text: string): string {
  const line =
    text
      .split('\n')
      .map((l) => l.replace(/\s+/g, ' ').trim())
      .find((l) => l.length > 0) ?? '';
  return line.length > BUBBLE_TEXT_MAX ? `${line.slice(0, BUBBLE_TEXT_MAX - 1)}…` : line;
}

const str = (v: unknown): string => (typeof v === 'string' ? v : '');

export function newChoreographer(): Choreographer {
  let nextId = 1;
  /** Issues whose worker run just succeeded: when, for the baton. */
  const finished = new Map<string, number>();
  let mail = new Map<string, MailStatus>();

  const cue = (who: string | null, steps: CueStep[]): FloorCue => ({ id: nextId++, who, steps });

  /** The person an event is about: its run kind, else the running row's. */
  const personFor = (e: FeedEvent, snap: CrewSnap | null): string => {
    const runKind = str(e.payload.runKind);
    if (runKind) return floorKey(e.identifier, runKind);
    const run = snap?.running.find((r) => r.identifier === e.identifier);
    return floorKey(e.identifier, run?.kind);
  };

  /** Session events name the session: find its run on the floor. */
  const personForSession = (sessionId: string, snap: CrewSnap | null): string | null => {
    const run = snap?.running.find((r) => r.sessionId === sessionId);
    return run ? floorKey(run.identifier, run.kind) : null;
  };

  const question = (identifier: string, ctx: ChoreoContext): string | undefined => {
    if (!ctx.canReadText) return undefined;
    const entry = ctx.snap?.inputRequired.find((e) => e.identifier === identifier);
    const text = entry ? bubbleText(entry.context) : '';
    return text || undefined;
  };

  const forEvent = (e: FeedEvent, ctx: ChoreoContext): FloorCue | null => {
    const who = personFor(e, ctx.snap);
    switch (e.kind) {
      case 'run_finished': {
        if (str(e.payload.runKind) !== 'reviewer' && str(e.payload.outcome) === 'succeeded')
          finished.set(e.identifier, Date.parse(e.ts) || ctx.now);
        return null;
      }
      case 'run_started': {
        // The baton: the worker walks up to the reviewer coming in and
        // hands over the page, which the reviewer carries to the desk.
        if (str(e.payload.runKind) !== 'reviewer') return null;
        const at = finished.get(e.identifier);
        finished.delete(e.identifier);
        const started = Date.parse(e.ts) || ctx.now;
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
        // Sparks; the striped page it leaves stays with it (floorInput).
        return cue(who, [
          { do: 'burst', kind: 'sparks' },
          { do: 'say', icon: 'bang', ms: 1600 },
          { do: 'wait', ms: 1200 },
        ]);
      case 'input_required': {
        if (str(e.payload.kind) === 'guardrail_approval')
          return cue(who, [
            { do: 'carry', item: 'ticket' },
            { do: 'say', icon: 'lock', ms: 2000 },
          ]);
        // At the help desk, hand up, with the question.
        return cue(who, [{ do: 'say', icon: 'q', text: question(e.identifier, ctx), ms: 4000 }]);
      }
      case 'input_answered':
        // The reply slides across the counter; a nod; then back to work.
        return cue(who, [
          { do: 'burst', kind: 'reply' },
          { do: 'wait', ms: 700 },
          { do: 'say', icon: 'check', ms: 1200 },
          { do: 'wait', ms: 500 },
        ]);
      case 'review_verdict': {
        const outcome = str(e.payload.outcome);
        const verdict = str(e.payload.verdict).toLowerCase();
        const sendBack = outcome === 'blocked' || /change|reject|block|fail/.test(verdict);
        const reviewer = floorKey(e.identifier, 'reviewer');
        const steps: CueStep[] = [
          { do: 'carry', item: 'page' },
          { do: 'burst', kind: sendBack ? 'stamp-no' : 'stamp-ok' },
          { do: 'wait', ms: 700 },
        ];
        // Changes requested: the page goes back down the hall.
        if (sendBack) steps.push({ do: 'walk', to: { place: 'hall' } });
        return cue(reviewer, steps);
      }
      case 'pr_merged':
        return cue(null, [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }]);
      case 'guardrail_blocked':
        return cue(who, [
          { do: 'burst', kind: 'barrier', at: { place: 'door' } },
          { do: 'say', icon: 'bang', ms: 1600 },
        ]);
      case 'guardrail_approved':
        return cue(who, [
          { do: 'carry', item: 'ticket' },
          { do: 'burst', kind: 'stamp-ok' },
          { do: 'wait', ms: 800 },
        ]);
      case 'lesson_proposed':
        return cue(who, [{ do: 'burst', kind: 'bulb' }]);
      case 'session_interrupt_sent':
      case 'session_stopped': {
        // A raised hand; the snapshot then has the agent stand up and leave.
        const person = personForSession(e.identifier, ctx.snap);
        return person
          ? cue(person, [
              { do: 'say', icon: 'hand', ms: 1500 },
              { do: 'wait', ms: 900 },
            ])
          : null;
      }
      default:
        return null;
    }
  };

  return {
    fromFeed(events, ctx) {
      const out: FloorCue[] = [];
      for (const e of events) {
        const at = Date.parse(e.ts);
        const stale = Number.isFinite(at) && ctx.now - at > STALE_MS;
        // A stale finish still primes the baton for a reviewer that starts soon.
        if (stale && e.kind !== 'run_finished') continue;
        const c = forEvent(e, ctx);
        if (c) out.push(c);
      }
      return out;
    },
    fromMail(latest, snap) {
      const out: FloorCue[] = [];
      for (const [identifier, status] of latest)
        if (status === 'delivered' && mail.get(identifier) === 'queued')
          out.push(
            cue(
              floorKey(identifier, snap?.running.find((r) => r.identifier === identifier)?.kind),
              [
                { do: 'burst', kind: 'open' },
                { do: 'say', icon: 'mail', ms: 1400 },
              ],
            ),
          );
      mail = new Map(latest);
      return out;
    },
  };
}
