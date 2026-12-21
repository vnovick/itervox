import { ConfirmButton } from '../ui/button/ConfirmButton';
import { plainButtonClass } from '../ui/button/buttonRecipe';
import { SessionAccordion } from './SessionAccordion';
import { AgentProfileSelector } from './selectors';
import { CrewAvatar } from './pixel/CrewAvatar';
import { PauseNoteLine } from './PauseNoteLine';
import type { PauseNote } from '../../types/schemas';

const ACTION_BUTTON = plainButtonClass('secondary', 'sm', { pill: true });

export interface PausedSessionRowProps {
  identifier: string;
  /** The paused issue's open PR, if it has one. */
  prURL?: string;
  /** #375 — why it is paused (StateSnapshot.pauseReasons) and a person's note. */
  pauseReason?: string;
  pauseNote?: PauseNote;
  title?: string;
  expanded: boolean;
  /** Crew mode shows the agent asleep at its desk instead of the dot. */
  crewMode: boolean;
  /** The profile the issue resumes with ('' or absent: the default). */
  profile?: string;
  availableProfiles: string[];
  discardPending: boolean;
  onToggle: (identifier: string) => void;
  onSelect: (identifier: string) => void;
  onSetProfile: (identifier: string, profile: string) => void;
  onResume: (identifier: string) => void;
  onDiscard: (identifier: string) => void;
}

/**
 * One paused session in the Running Sessions panel: its agent (or a dot),
 * identifier, title and PR, the profile to resume with, Resume and Discard,
 * why it is paused (#375: the reason and a person's note, on a line of its
 * own) and the same log accordion as a running row.
 */
export function PausedSessionRow({
  identifier,
  prURL,
  pauseReason,
  pauseNote,
  title,
  expanded,
  crewMode,
  profile,
  availableProfiles,
  discardPending,
  onToggle,
  onSelect,
  onSetProfile,
  onResume,
  onDiscard,
}: PausedSessionRowProps) {
  return (
    <div className="glass-card overflow-hidden">
      {/* Paused row — a mouse click toggles the accordion; the chevron
          button is the keyboard toggle (M5-close). */}
      {/* eslint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-static-element-interactions -- mouse shortcut only; the chevron button is the keyboard toggle (M5-close) */}
      <div
        data-testid={`paused-row-${identifier}`}
        onClick={() => {
          onToggle(identifier);
        }}
        className="flex cursor-pointer flex-wrap items-center gap-2 px-3 py-2.5"
      >
        {/* Chevron — the accordion toggle */}
        <button
          type="button"
          aria-label={`Toggle details for paused issue ${identifier}`}
          aria-expanded={expanded}
          onClick={(e) => {
            e.stopPropagation();
            onToggle(identifier);
          }}
          className="text-theme-text-secondary hover:bg-theme-bg-soft inline-flex h-6 w-6 items-center justify-center rounded-full text-sm"
        >
          <span
            aria-hidden="true"
            className={`inline-block transition-transform duration-200 ${expanded ? 'rotate-90' : ''}`}
          >
            ›
          </span>
        </button>

        {/* Crew mode: the agent asleep at the desk, else the dot. */}
        {crewMode ? (
          <CrewAvatar issue={{ identifier, orchestratorState: 'paused' }} profile={profile} />
        ) : (
          <span aria-hidden="true" className="status-dot dot-warn" />
        )}

        {/* Identifier — opens the detail slide */}
        <button
          type="button"
          aria-label={`View details for paused issue ${identifier}`}
          className="text-theme-text min-h-6 cursor-pointer font-mono text-xs font-semibold hover:underline"
          onClick={(e) => {
            e.stopPropagation();
            onSelect(identifier);
          }}
        >
          {identifier}
        </button>

        {/* Title — truncated, fills remaining space */}
        {title && (
          <span className="text-theme-text-secondary hidden min-w-0 flex-1 truncate text-[13px] sm:inline">
            {title}
          </span>
        )}

        {/* PR badge */}
        <div
          role="presentation"
          className="ml-auto flex items-center gap-2"
          onClick={(e) => {
            e.stopPropagation();
          }}
        >
          {prURL && (
            <a
              href={prURL}
              target="_blank"
              rel="noopener noreferrer"
              className="tag pill-accent flex-shrink-0"
              onClick={(e) => {
                e.stopPropagation();
              }}
            >
              PR
            </a>
          )}
        </div>

        {/* Actions — wrap on mobile */}
        <div
          role="presentation"
          className="mt-1 flex w-full flex-shrink-0 flex-wrap items-center gap-1.5 sm:mt-0 sm:w-auto"
          onClick={(e) => {
            e.stopPropagation();
          }}
        >
          <AgentProfileSelector
            value={profile ?? ''}
            availableProfiles={availableProfiles}
            onChange={(p) => {
              onSetProfile(identifier, p);
            }}
          />
          <button
            type="button"
            onClick={() => {
              onResume(identifier);
            }}
            className={ACTION_BUTTON}
          >
            ▶ Resume
          </button>
          <ConfirmButton
            label="✕ Discard"
            confirmLabel="Yes, discard"
            pendingLabel="Discarding…"
            isPending={discardPending}
            onConfirm={() => {
              onDiscard(identifier);
            }}
          />
        </div>

        {/* #375 — why it is paused: the reason and a person's note. */}
        <PauseNoteLine reason={pauseReason} note={pauseNote} className="basis-full pl-8" />
      </div>

      {/* Expandable accordion — reuses SessionAccordion */}
      {expanded && (
        <SessionAccordion identifier={identifier} workerHost={undefined} sessionId={undefined} />
      )}
    </div>
  );
}
