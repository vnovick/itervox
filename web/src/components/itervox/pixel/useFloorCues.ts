import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { FloorCue } from '@itervox/pixel-crew';
import { useFeedReader } from '../../../hooks/useFeedReader';
import { useScopeAllows } from '../../../hooks/useCallerScope';
import { useSessions } from '../../../queries/sessions';
import type { FeedEvent, SessionRow } from '../../../types/schemas';
import { newChoreographer, type MailStatus } from './choreographer';
import type { CrewSnap, DeskMail } from './floorInput';

/** Cues kept for the Floor (it plays each id once; older ones are done). */
const KEEP = 64;

/** The latest steering message's status per issue identifier. */
export function latestMail(sessions: readonly SessionRow[]): Map<string, MailStatus> {
  const out = new Map<string, MailStatus>();
  for (const s of sessions) {
    if (!s.identifier || !s.messages || s.messages.length === 0) continue;
    let last = s.messages[0];
    for (const m of s.messages) if (m.queuedAt >= last.queuedAt) last = m;
    out.set(s.identifier, last.status);
  }
  return out;
}

/** What lies on desks: messages still waiting, and dropped ones (greyed). */
export function deskMail(latest: ReadonlyMap<string, MailStatus>): Map<string, DeskMail> {
  const out = new Map<string, DeskMail>();
  for (const [id, status] of latest) if (status !== 'delivered') out.set(id, status);
  return out;
}

/**
 * The Floor's cues and desk mail while it is shown (`enabled`): new feed
 * events and steering deliveries, turned into cues by the choreographer.
 * The sessions list (steering messages) is polled only while agents run.
 */
export function useFloorCues(
  snap: CrewSnap | null,
  enabled: boolean,
): { cues: readonly FloorCue[]; mail: ReadonlyMap<string, DeskMail> } {
  const [choreo] = useState(newChoreographer);
  const canReadText = useScopeAllows('operator');
  const [cues, setCues] = useState<FloorCue[]>([]);
  const snapRef = useRef(snap);
  useEffect(() => {
    snapRef.current = snap;
  });
  const push = useCallback((more: FloorCue[]) => {
    if (more.length > 0) setCues((prev) => [...prev, ...more].slice(-KEEP));
  }, []);

  useFeedReader(enabled, (events: FeedEvent[]) => {
    push(choreo.fromFeed(events, { snap: snapRef.current, canReadText, now: Date.now() }));
  });

  const running = (snap?.running.length ?? 0) > 0;
  const { sessions } = useSessions({ poll: enabled && running });
  const latest = useMemo(() => latestMail(sessions), [sessions]);
  useEffect(() => {
    if (enabled) push(choreo.fromMail(latest, snapRef.current));
  }, [latest, enabled, choreo, push]);
  const mail = useMemo(() => deskMail(latest), [latest]);
  return { cues, mail };
}
