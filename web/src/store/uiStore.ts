import { create } from 'zustand';
import type { MemoryEntry, MemoryScope, MemoryType } from '../types/schemas';

type ViewMode = 'board' | 'list' | 'agents' | 'deps' | 'notifications';
/** Crew mode's live panel: the sessions list or the Floor. */
export type SessionsView = 'list' | 'floor';
/** Dashboard panels a viewer can fold down to their header. */
export type CollapsiblePanel = 'sessions' | 'issues';

export type AutomationsTab = 'configure' | 'activity';

/** Rules editor (#157): which layer tab, which view, and the preview inputs. */
export type RulesLayerTab = 'user' | 'project' | 'local';
export type RulesEditorView = 'form' | 'json';

/** Memory page (#202): the Entries list or the Lessons review queue. */
export type MemoryTab = 'entries' | 'lessons' | 'knowledge';

/** #375 — the open halt confirm: where it was opened from (its context line). */
export interface HaltDialogState {
  context?: string;
}

/** Lessons tab (#203): the review queue or the approved lessons not helping. */
export type LessonsView = 'queue' | 'approved' | 'not-helping';

export type MemoryUsageFilter = 'all' | 'used' | 'unused';

export interface MemoryFilters {
  search: string;
  type: MemoryType | 'all';
  scope: MemoryScope | 'all';
  profile: string;
  tag: string;
  usage: MemoryUsageFilter;
}

export const DEFAULT_MEMORY_FILTERS: MemoryFilters = {
  search: '',
  type: 'all',
  scope: 'all',
  profile: '',
  tag: '',
  usage: 'all',
};

const CREW_MODE_KEY = 'itervox.crewMode';
const SESSIONS_VIEW_KEY = 'itervox.sessionsView';
const COLLAPSED_KEY = 'itervox.collapsedPanels';

function readCrewMode(): boolean {
  try {
    return localStorage.getItem(CREW_MODE_KEY) === '1';
  } catch {
    return false;
  }
}

/** Which dashboard panels this viewer folded; every panel open by default. */
function readCollapsed(): Record<CollapsiblePanel, boolean> {
  const open = { sessions: false, issues: false };
  try {
    const raw: unknown = JSON.parse(localStorage.getItem(COLLAPSED_KEY) ?? '{}');
    if (raw && typeof raw === 'object') {
      const r = raw as Partial<Record<CollapsiblePanel, unknown>>;
      return { sessions: r.sessions === true, issues: r.issues === true };
    }
  } catch {
    // Unreadable or blocked storage: everything open.
  }
  return open;
}

/** The Floor unless the viewer picked the list (crew mode only). */
function readSessionsView(): SessionsView {
  try {
    return localStorage.getItem(SESSIONS_VIEW_KEY) === 'list' ? 'list' : 'floor';
  } catch {
    return 'floor';
  }
}

interface UIState {
  // Dashboard preferences (ZUSTAND-3) — persist across navigation
  dashboardViewMode: ViewMode;
  dashboardSearch: string;
  dashboardStateFilter: string;

  // Accordion expansion (ZUSTAND-6) — persist across re-renders
  expandedRunningId: string | null;
  expandedPausedId: string | null;

  // /automations sub-tab — Configure (editor) vs Activity (per-rule run history)
  automationsTab: AutomationsTab;

  // Logs page chip — restrict to AUTOMATION FIRED entries.
  logsAutomationOnly: boolean;

  // #298 Sessions: show a tmux session as the live terminal (true) or the
  // polled snapshot (false) when both are available.
  sessionsLiveTerminal: boolean;
  logsIssueSearch: string;

  // Crew mode: agents shown as pixel people, plus the Floor view. A
  // per-viewer preference, kept in this browser's localStorage.
  crewMode: boolean;
  // In crew mode, the live panel shows the Floor or the sessions list
  // (the board stays below either way). Kept in localStorage too.
  sessionsView: SessionsView;
  // Dashboard panels folded to their header (Running Sessions / the Floor,
  // and the Issues board). Per viewer, in localStorage.
  collapsedPanels: Record<CollapsiblePanel, boolean>;

  // Timeline page chip — restrict to runs with an automationId.
  timelineAutomationOnly: boolean;

  // CORE-095 — command palette (Mod+K or the header button).
  commandPaletteOpen: boolean;
  /** #251 — the New task dialog is open. */
  newTaskOpen: boolean;
  /** #375 — the halt confirm (HaltDialogHost); null while closed. */
  haltDialog: HaltDialogState | null;
  /**
   * guardrails.lanes — the issue whose detail should open on Changes →
   * Lanes (an approval card's "Why" link, or ?lanes=1); consumed by the
   * Changes tab when it shows that issue.
   */
  issueLanesFor: string | null;
  /**
   * "Create and plan" — the issue whose detail should open on its Plan
   * tab (a task just created to plan first); consumed when the detail
   * shows that issue.
   */
  issuePlanFor: string | null;

  // #157 — Rules editor, kept across navigation.
  rulesLayer: RulesLayerTab;
  rulesView: RulesEditorView;
  rulesPreviewProfile: string;
  rulesPreviewIssue: string;

  // #158 — schema-driven Settings section: which settings layer a save
  // writes, and the form or JSON view.
  settingsLayer: RulesLayerTab;
  settingsView: RulesEditorView;

  // #202 — Memory page: tab, filters, selected entry, and the entry the
  // last delete removed (its Undo puts it back).
  memoryTab: MemoryTab;
  memoryFilters: MemoryFilters;
  memorySelectedId: string | null;
  memoryUndo: MemoryEntry | null;
  // #203 — Lessons tab: review queue or "not helping".
  memoryLessonsView: LessonsView;
}

interface UIActions {
  setDashboardViewMode: (mode: ViewMode) => void;
  setDashboardSearch: (search: string) => void;
  setDashboardStateFilter: (filter: string) => void;
  setExpandedRunningId: (id: string | null) => void;
  setExpandedPausedId: (id: string | null) => void;
  setAutomationsTab: (tab: AutomationsTab) => void;
  setLogsAutomationOnly: (value: boolean) => void;
  setSessionsLiveTerminal: (value: boolean) => void;
  setCrewMode: (on: boolean) => void;
  setSessionsView: (view: SessionsView) => void;
  setPanelCollapsed: (panel: CollapsiblePanel, collapsed: boolean) => void;
  setLogsIssueSearch: (search: string) => void;
  setTimelineAutomationOnly: (value: boolean) => void;
  setCommandPaletteOpen: (open: boolean) => void;
  setNewTaskOpen: (open: boolean) => void;
  setHaltDialog: (dialog: HaltDialogState | null) => void;
  setIssueLanesFor: (identifier: string | null) => void;
  setIssuePlanFor: (identifier: string | null) => void;
  setRulesLayer: (layer: RulesLayerTab) => void;
  setRulesView: (view: RulesEditorView) => void;
  setRulesPreviewProfile: (profile: string) => void;
  setRulesPreviewIssue: (issue: string) => void;
  setSettingsLayer: (layer: RulesLayerTab) => void;
  setSettingsView: (view: RulesEditorView) => void;
  setMemoryTab: (tab: MemoryTab) => void;
  setMemoryFilters: (patch: Partial<MemoryFilters>) => void;
  setMemorySelectedId: (id: string | null) => void;
  setMemoryUndo: (entry: MemoryEntry | null) => void;
  setMemoryLessonsView: (view: LessonsView) => void;
}

export const useUIStore = create<UIState & UIActions>((set) => ({
  dashboardViewMode: 'board',
  dashboardSearch: '',
  dashboardStateFilter: 'all',
  expandedRunningId: null,
  expandedPausedId: null,
  automationsTab: 'configure',
  logsAutomationOnly: false,
  sessionsLiveTerminal: true,
  crewMode: readCrewMode(),
  sessionsView: readSessionsView(),
  collapsedPanels: readCollapsed(),
  logsIssueSearch: '',
  timelineAutomationOnly: false,
  commandPaletteOpen: false,
  newTaskOpen: false,
  haltDialog: null,
  issueLanesFor: null,
  issuePlanFor: null,
  rulesLayer: 'project',
  rulesView: 'form',
  rulesPreviewProfile: '',
  rulesPreviewIssue: '',
  settingsLayer: 'project',
  settingsView: 'form',
  memoryTab: 'entries',
  memoryFilters: DEFAULT_MEMORY_FILTERS,
  memorySelectedId: null,
  memoryUndo: null,
  memoryLessonsView: 'queue',

  setDashboardViewMode: (dashboardViewMode) => {
    set({ dashboardViewMode });
  },
  setDashboardSearch: (dashboardSearch) => {
    set({ dashboardSearch });
  },
  setDashboardStateFilter: (dashboardStateFilter) => {
    set({ dashboardStateFilter });
  },
  setExpandedRunningId: (expandedRunningId) => {
    set({ expandedRunningId });
  },
  setExpandedPausedId: (expandedPausedId) => {
    set({ expandedPausedId });
  },
  setAutomationsTab: (automationsTab) => {
    set({ automationsTab });
  },
  setLogsAutomationOnly: (logsAutomationOnly) => {
    set({ logsAutomationOnly });
  },
  setSessionsLiveTerminal: (sessionsLiveTerminal) => {
    set({ sessionsLiveTerminal });
  },
  setCrewMode: (crewMode) => {
    try {
      localStorage.setItem(CREW_MODE_KEY, crewMode ? '1' : '0');
    } catch {
      // Private mode or blocked storage: the choice lasts this page only.
    }
    set({ crewMode });
  },
  setSessionsView: (sessionsView) => {
    try {
      localStorage.setItem(SESSIONS_VIEW_KEY, sessionsView);
    } catch {
      // Private mode or blocked storage: the choice lasts this page only.
    }
    set({ sessionsView });
  },
  setPanelCollapsed: (panel, collapsed) => {
    set((s) => {
      const collapsedPanels = { ...s.collapsedPanels, [panel]: collapsed };
      try {
        localStorage.setItem(COLLAPSED_KEY, JSON.stringify(collapsedPanels));
      } catch {
        // Private mode or blocked storage: the choice lasts this page only.
      }
      return { collapsedPanels };
    });
  },
  setLogsIssueSearch: (logsIssueSearch) => {
    set({ logsIssueSearch });
  },
  setTimelineAutomationOnly: (timelineAutomationOnly) => {
    set({ timelineAutomationOnly });
  },
  setCommandPaletteOpen: (commandPaletteOpen) => {
    set({ commandPaletteOpen });
  },
  setNewTaskOpen: (newTaskOpen) => {
    set({ newTaskOpen });
  },
  setHaltDialog: (haltDialog) => {
    set({ haltDialog });
  },
  setIssueLanesFor: (issueLanesFor) => {
    set({ issueLanesFor });
  },
  setIssuePlanFor: (issuePlanFor) => {
    set({ issuePlanFor });
  },
  setRulesLayer: (rulesLayer) => {
    set({ rulesLayer });
  },
  setRulesView: (rulesView) => {
    set({ rulesView });
  },
  setRulesPreviewProfile: (rulesPreviewProfile) => {
    set({ rulesPreviewProfile });
  },
  setRulesPreviewIssue: (rulesPreviewIssue) => {
    set({ rulesPreviewIssue });
  },
  setSettingsLayer: (settingsLayer) => {
    set({ settingsLayer });
  },
  setSettingsView: (settingsView) => {
    set({ settingsView });
  },
  setMemoryTab: (memoryTab) => {
    set({ memoryTab });
  },
  setMemoryFilters: (patch) => {
    set((s) => ({ memoryFilters: { ...s.memoryFilters, ...patch } }));
  },
  setMemorySelectedId: (memorySelectedId) => {
    set({ memorySelectedId });
  },
  setMemoryUndo: (memoryUndo) => {
    set({ memoryUndo });
  },
  setMemoryLessonsView: (memoryLessonsView) => {
    set({ memoryLessonsView });
  },
}));
