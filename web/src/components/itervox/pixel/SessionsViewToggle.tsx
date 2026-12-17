import { useUIStore, type SessionsView } from '../../../store/uiStore';

const VIEWS: readonly { id: SessionsView; label: string }[] = [
  { id: 'floor', label: 'Floor' },
  { id: 'list', label: 'List' },
];

/**
 * Crew mode's switch for the live panel: the Floor or the sessions list.
 * Renders nothing outside crew mode, where the list is the only view.
 */
export function SessionsViewToggle() {
  const crewMode = useUIStore((s) => s.crewMode);
  const view = useUIStore((s) => s.sessionsView);
  const setView = useUIStore((s) => s.setSessionsView);
  if (!crewMode) return null;
  return (
    <div
      role="group"
      aria-label="Show running sessions as"
      className="glass-chip ml-auto inline-flex items-center gap-0.5 rounded-full p-0.5"
    >
      {VIEWS.map((v) => (
        <button
          key={v.id}
          type="button"
          aria-pressed={view === v.id}
          onClick={() => {
            setView(v.id);
          }}
          className={`min-h-7 rounded-full px-3 text-xs font-semibold transition-colors ${
            view === v.id
              ? 'bg-theme-accent text-white'
              : 'text-theme-text-secondary hover:text-theme-text'
          }`}
        >
          {v.label}
        </button>
      ))}
    </div>
  );
}
