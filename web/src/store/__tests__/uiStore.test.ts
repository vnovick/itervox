import { describe, it, expect, beforeEach } from 'vitest';
import { useUIStore } from '../uiStore';

describe('uiStore', () => {
  beforeEach(() => {
    // Reset store between tests
    useUIStore.setState({
      dashboardViewMode: 'board',
      dashboardSearch: '',
      dashboardStateFilter: 'all',
      expandedRunningId: null,
      expandedPausedId: null,
      logsIssueSearch: '',
    });
  });

  it('has correct initial state', () => {
    const state = useUIStore.getState();
    expect(state.dashboardViewMode).toBe('board');
    expect(state.dashboardSearch).toBe('');
    expect(state.dashboardStateFilter).toBe('all');
    // CORE-083 — the store holds exactly these data fields (the never-read
    // search-visibility flag is gone).
    const dataKeys = Object.entries(state)
      .filter(([, v]) => typeof v !== 'function')
      .map(([k]) => k)
      .sort();
    expect(dataKeys).toEqual([
      'automationsTab',
      'collapsedPanels', // dashboard panels folded to their header
      'commandPaletteOpen',
      'crewMode', // crew mode: pixel agents and the Floor view
      'dashboardSearch',
      'dashboardStateFilter',
      'dashboardViewMode',
      'expandedPausedId',
      'expandedRunningId',
      'haltDialog', // #375 — the halt confirm
      'issueLanesFor', // guardrails.lanes — open an issue on Changes → Lanes
      'issuePlanFor', // New task's Create and plan — open an issue on its Plan tab
      'logsAutomationOnly',
      'logsIssueSearch',
      // #202 — Memory page.
      'memoryFilters',
      'memoryLessonsView', // #203
      'memorySelectedId',
      'memoryTab',
      'memoryUndo',
      'newTaskOpen', // #251 — the New task dialog
      'rulesLayer',
      'rulesPreviewIssue',
      'rulesPreviewProfile',
      'rulesView',
      'sessionsLiveTerminal', // #298 — live terminal vs snapshot
      'sessionsView', // crew mode: the live panel shows the Floor or the list
      'settingsLayer',
      'settingsView',
      'timelineAutomationOnly',
    ]);
    expect(state.settingsLayer).toBe('project');
    expect(state.settingsView).toBe('form');
    expect(state.expandedRunningId).toBeNull();
    expect(state.expandedPausedId).toBeNull();
    expect(state.logsIssueSearch).toBe('');
  });

  it('sets dashboard view mode', () => {
    useUIStore.getState().setDashboardViewMode('list');
    expect(useUIStore.getState().dashboardViewMode).toBe('list');
  });

  it('sets dashboard search', () => {
    useUIStore.getState().setDashboardSearch('ENG-');
    expect(useUIStore.getState().dashboardSearch).toBe('ENG-');
  });

  it('sets dashboard state filter', () => {
    useUIStore.getState().setDashboardStateFilter('In Progress');
    expect(useUIStore.getState().dashboardStateFilter).toBe('In Progress');
  });

  it('sets logs issue search', () => {
    useUIStore.getState().setLogsIssueSearch('TIENG-');
    expect(useUIStore.getState().logsIssueSearch).toBe('TIENG-');
  });

  it('sets expanded running ID', () => {
    useUIStore.getState().setExpandedRunningId('ENG-42');
    expect(useUIStore.getState().expandedRunningId).toBe('ENG-42');
  });

  it('clears expanded running ID', () => {
    useUIStore.getState().setExpandedRunningId('ENG-42');
    useUIStore.getState().setExpandedRunningId(null);
    expect(useUIStore.getState().expandedRunningId).toBeNull();
  });

  it('sets expanded paused ID', () => {
    useUIStore.getState().setExpandedPausedId('ENG-99');
    expect(useUIStore.getState().expandedPausedId).toBe('ENG-99');
  });

  it('folded panels are remembered per panel in localStorage', () => {
    expect(useUIStore.getState().collapsedPanels).toEqual({ sessions: false, issues: false });
    useUIStore.getState().setPanelCollapsed('issues', true);
    expect(useUIStore.getState().collapsedPanels).toEqual({ sessions: false, issues: true });
    expect(JSON.parse(localStorage.getItem('itervox.collapsedPanels') ?? '{}')).toEqual({
      sessions: false,
      issues: true,
    });
    useUIStore.getState().setPanelCollapsed('issues', false);
  });

  it('crew mode and its sessions view are remembered in localStorage', () => {
    useUIStore.getState().setCrewMode(true);
    expect(localStorage.getItem('itervox.crewMode')).toBe('1');
    expect(useUIStore.getState().sessionsView).toBe('floor'); // the default
    useUIStore.getState().setSessionsView('list');
    expect(localStorage.getItem('itervox.sessionsView')).toBe('list');
    useUIStore.getState().setCrewMode(false);
    expect(useUIStore.getState().crewMode).toBe(false);
    expect(localStorage.getItem('itervox.crewMode')).toBe('0');
    useUIStore.getState().setSessionsView('floor');
  });

  it('opens the halt confirm with where it came from, and closes it (#375)', () => {
    expect(useUIStore.getState().haltDialog).toBeNull();
    useUIStore.getState().setHaltDialog({ context: 'Command palette' });
    expect(useUIStore.getState().haltDialog).toEqual({ context: 'Command palette' });
    useUIStore.getState().setHaltDialog(null);
    expect(useUIStore.getState().haltDialog).toBeNull();
  });
});
