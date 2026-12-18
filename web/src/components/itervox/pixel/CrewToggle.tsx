import { useUIStore } from '../../../store/uiStore';
import { PixelAgent } from '@itervox/pixel-crew/react';

/** Crew mode on/off, in the top bar. A per-viewer preference. */
export function CrewToggle() {
  const on = useUIStore((s) => s.crewMode);
  const set = useUIStore((s) => s.setCrewMode);
  return (
    <button
      type="button"
      aria-pressed={on}
      title={
        on
          ? 'Crew mode is on: agents as pixel people, and the Floor view'
          : 'Show agents as pixel people'
      }
      className={`glass-chip inline-flex h-9 shrink-0 items-center gap-1.5 overflow-hidden px-2.5 text-[13px] font-medium transition-colors ${
        on
          ? 'text-theme-text ring-theme-accent ring-1'
          : 'text-theme-text-secondary hover:text-theme-text'
      }`}
      onClick={() => {
        set(!on);
      }}
    >
      <span aria-hidden="true" className="-my-1 flex h-7 items-end overflow-hidden">
        <PixelAgent
          profile="crew"
          backend="claude"
          state={on ? 'done' : 'idle'}
          scale={1}
          bubble={false}
        />
      </span>
      {/* The word shows only where the top bar has room for it: below
          1440 px the button is the avatar alone (its name stays "Crew"),
          so the status pills keep their space and nothing spills over. */}
      <span className="sr-only min-[1440px]:not-sr-only">Crew</span>
    </button>
  );
}
