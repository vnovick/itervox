/**
 * The chevron that folds a dashboard panel to its header. `label` names the
 * panel ("Running Sessions"); the button says what a press will do.
 */
export function CollapseButton({
  collapsed,
  onToggle,
  label,
  controls,
}: {
  collapsed: boolean;
  onToggle: () => void;
  label: string;
  /** Id of the panel body this button shows and hides. */
  controls: string;
}) {
  return (
    <button
      type="button"
      aria-expanded={!collapsed}
      aria-controls={controls}
      aria-label={`${collapsed ? 'Expand' : 'Collapse'} ${label}`}
      title={collapsed ? `Show ${label}` : `Fold ${label} away`}
      onClick={onToggle}
      className="glass-chip text-theme-text-secondary hover:text-theme-text inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full text-sm transition-colors"
    >
      <span
        aria-hidden="true"
        className={`inline-block transition-transform duration-200 ${collapsed ? '-rotate-90' : ''}`}
      >
        ▾
      </span>
    </button>
  );
}
