// #375 — human labels for StateSnapshot.pauseReasons, the reason
// internal/orchestrator/state.go (PauseReason*) records when it pauses an
// issue. One table so the paused row and the issue detail use the same
// words. An unknown reason renders as itself, truncated; no reason renders
// nothing (older daemons, legacy pause files).

export const PAUSE_REASON_MAX_CHARS = 40;

const LABELS: Record<string, string> = {
  user_cancelled: 'Paused by a person',
  user_dismissed_input: 'Question dismissed',
  retries_exhausted: 'Out of retries',
  transition_failed: 'Tracker move failed',
  budget_exceeded: 'Reached its budget',
  halted: 'Stopped by the halt',
};

/** The label for a pause reason; null when there is none. */
export function pauseReasonLabel(reason: string | undefined): string | null {
  if (!reason) return null;
  const label = LABELS[reason];
  if (label) return label;
  return reason.length > PAUSE_REASON_MAX_CHARS
    ? `${reason.slice(0, PAUSE_REASON_MAX_CHARS - 1)}…`
    : reason;
}

/**
 * When a stop or a halt happened: the time of day when it was today, else
 * the date too. Empty for an unparsable time.
 */
export function stopTimeLabel(iso: string, now: Date = new Date()): string {
  const at = new Date(iso);
  if (Number.isNaN(at.getTime())) return '';
  if (at.toDateString() === now.toDateString()) {
    return at.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }
  return at.toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
  });
}
