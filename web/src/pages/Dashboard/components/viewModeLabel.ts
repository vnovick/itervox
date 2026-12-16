// Label resolver for the dashboard view-mode toggle. Notifications mode
// renders a count badge when total > 0. Extracted from Dashboard/index.tsx
// to keep that file under its size-budget cap.

export type DashboardViewMode = 'board' | 'list' | 'agents' | 'deps' | 'notifications' | 'floor';

export function dashboardViewModes(showAgents: boolean, crewMode = false): DashboardViewMode[] {
  return [
    'board',
    ...(crewMode ? (['floor'] as const) : []),
    'list',
    ...(showAgents ? (['agents'] as const) : []),
    'deps',
    'notifications',
  ];
}

export function viewModeLabel(mode: DashboardViewMode, notificationsTotal: number): string {
  switch (mode) {
    case 'board':
      return 'Board';
    case 'floor':
      return 'Floor';
    case 'list':
      return 'List';
    case 'agents':
      return 'Agents';
    case 'deps':
      return 'Deps';
    case 'notifications':
      return notificationsTotal > 0
        ? `Notifications · ${String(notificationsTotal)}`
        : 'Notifications';
  }
}
