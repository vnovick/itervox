import { useShallow } from 'zustand/react/shallow';
import { CollapseButton } from '../../../components/itervox/CollapseButton';
import { CrewStrip } from '../../../components/itervox/pixel/CrewStrip';
import { SessionsViewToggle } from '../../../components/itervox/pixel/SessionsViewToggle';
import { useItervoxStore } from '../../../store/itervoxStore';
import { useUIStore } from '../../../store/uiStore';
import type { TrackerIssue } from '../../../types/schemas';
import { FloorView } from './FloorView';

// Crew mode's live panel as the Floor: the same running, paused, waiting
// and asking sessions as the Running Sessions list, drawn as the office.
// It takes the full row; folded, it keeps a strip of small agents, so the
// board below comes up while the crew stays in view.

export function FloorPanel({
  issues,
  onSelect,
}: {
  issues: TrackerIssue[];
  onSelect: (identifier: string) => void;
}) {
  const { running, paused } = useItervoxStore(
    useShallow((s) => ({
      running: s.snapshot?.running.length ?? 0,
      paused: s.snapshot?.paused.length ?? 0,
    })),
  );
  const collapsed = useUIStore((s) => s.collapsedPanels.sessions);
  const setCollapsed = useUIStore((s) => s.setPanelCollapsed);
  return (
    <section
      id="running-sessions"
      aria-labelledby="floor-heading"
      className="glass-panel flex scroll-mt-20 flex-col gap-2 px-3 py-4 sm:px-[18px]"
    >
      <div className="flex items-center gap-2 px-1">
        <h3 id="floor-heading" className="section-title">
          Running Sessions
        </h3>
        <span className="text-theme-text-secondary inline-flex items-center gap-1.5 text-xs">
          {running > 0 && (
            <span aria-hidden="true" className="status-dot dot-ok h-1.5 w-1.5 animate-pulse" />
          )}
          {running} active{paused > 0 ? ` · ${String(paused)} paused` : ''}
        </span>
        <div className="ml-auto flex items-center gap-2">
          <SessionsViewToggle />
          <CollapseButton
            collapsed={collapsed}
            onToggle={() => {
              setCollapsed('sessions', !collapsed);
            }}
            label="Running Sessions"
            controls="running-sessions-body"
          />
        </div>
      </div>
      <div id="running-sessions-body">
        {collapsed ? (
          <CrewStrip onSelect={onSelect} />
        ) : (
          <FloorView issues={issues} onSelect={onSelect} />
        )}
      </div>
    </section>
  );
}
