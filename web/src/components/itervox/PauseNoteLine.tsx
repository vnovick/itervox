import { useShallow } from 'zustand/react/shallow';
import { pauseReasonLabel, stopTimeLabel } from '../../lib/pauseReasonLabel';
import { useItervoxStore } from '../../store/itervoxStore';
import type { PauseNote } from '../../types/schemas';

/** What a pause line shows; null when there is nothing to show. */
function noteParts(reason: string | undefined, note: PauseNote | undefined) {
  const parts = {
    label: pauseReasonLabel(reason),
    text: note?.reason?.trim() ?? '',
    by: note?.by ?? '',
    when: note?.at ? stopTimeLabel(note.at) : '',
  };
  return parts.label || parts.text || parts.by || parts.when ? parts : null;
}

/**
 * #375 — why a paused issue is paused: the daemon's reason as a label
 * ("Stopped by the halt") and, when a person's stop or the halt left one,
 * its note: the reason given, who asked (operator and admin tokens only)
 * and when. Renders nothing when there is neither. `wrap` shows a long
 * reason in full (the issue detail); otherwise it is cut to one line.
 */
export function PauseNoteLine({
  reason,
  note,
  wrap = false,
  className = '',
}: {
  reason?: string;
  note?: PauseNote;
  wrap?: boolean;
  className?: string;
}) {
  const parts = noteParts(reason, note);
  if (!parts) return null;
  const { label, text, by, when } = parts;
  return (
    <span
      data-testid="pause-note"
      className={`text-theme-text-secondary flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-xs ${className}`}
    >
      {label && (
        <span className="tag pill-warn" title={reason}>
          {label}
        </span>
      )}
      {text && (
        <span
          className={wrap ? 'min-w-0 break-words' : 'max-w-full truncate'}
          title={wrap ? undefined : text}
        >
          “{text}”
        </span>
      )}
      {by && <span>by {by}</span>}
      {when && <time dateTime={note?.at}>{when}</time>}
    </span>
  );
}

/** The issue detail's pause line, read from the snapshot. */
export function IssuePauseNote({ identifier }: { identifier: string }) {
  const { reason, note } = useItervoxStore(
    useShallow((s) => ({
      reason: s.snapshot?.pauseReasons?.[identifier],
      note: s.snapshot?.pauseNotes?.[identifier],
    })),
  );
  if (!noteParts(reason, note)) return null;
  return (
    <div data-testid="issue-pause-note">
      <h4 className="field-label mb-1.5">Why it is paused</h4>
      <PauseNoteLine reason={reason} note={note} wrap />
    </div>
  );
}
