import { useCallback, useMemo } from 'react';
import { useMutation } from '@tanstack/react-query';
import type { FilterPill } from '../../../components/itervox/FilterPills';
import { apiRequest } from '../../../auth/apiRequest';
import { UnauthorizedError } from '../../../auth/UnauthorizedError';
import { useSettingsActions } from '../../../hooks/useSettingsActions';
import { useInvalidateIssues } from '../../../queries/issues';
import { useItervoxStore } from '../../../store/itervoxStore';
import { useToastStore } from '../../../store/toastStore';
import { useUIStore } from '../../../store/uiStore';
import type {
  DependencyCycleRow,
  DependencyGraphEdge,
  DependencyGraphNode,
  DepsAnalyzeJob,
  ProfileDef,
  StateSnapshot,
  TrackerIssue,
} from '../../../types/schemas';
import { boardColumnCounts } from './issuesSummary';
import { DashboardIssuesHeader } from './DashboardIssuesHeader';
import { DashboardIssueViews } from './DashboardIssueViews';
import { useNotificationsTotal } from './useNotificationsTotal';
import { buildStateFilterPills } from './stateFilterPills';

interface DashboardIssuesPanelProps {
  issues: TrackerIssue[];
  activeStates: string[];
  backlogStates: string[];
  terminalStates: string[];
  completionState: string;
  availableProfiles: string[];
  profileDefs?: Record<string, ProfileDef>;
  availableModels?: StateSnapshot['availableModels'];
  supportedAgentActions?: StateSnapshot['supportedAgentActions'];
  runningBackendByIdentifier: Record<string, string>;
  defaultBackend?: string;
  dependencyGraphNodes: DependencyGraphNode[];
  dependencyGraphEdges: DependencyGraphEdge[];
  dependencyCycles?: DependencyCycleRow[];
  depsAnalyzerProfile?: string;
  depsLastAnalyzedAt?: string;
  depsAnalyzeJob?: DepsAnalyzeJob;
  onIssueSelect: (identifier: string) => void;
  onStateChange: (identifier: string, newState: string) => void;
  onProfileChange: (identifier: string, profile: string) => void;
}

export function DashboardIssuesPanel({
  issues,
  activeStates,
  backlogStates,
  terminalStates,
  completionState,
  availableProfiles,
  profileDefs,
  availableModels,
  supportedAgentActions,
  runningBackendByIdentifier,
  defaultBackend,
  dependencyGraphNodes,
  dependencyGraphEdges,
  dependencyCycles,
  depsAnalyzerProfile,
  depsLastAnalyzedAt,
  depsAnalyzeJob,
  onIssueSelect,
  onStateChange,
  onProfileChange,
}: DashboardIssuesPanelProps) {
  const viewMode = useUIStore((s) => s.dashboardViewMode);
  const collapsed = useUIStore((s) => s.collapsedPanels.issues);
  const setPanelCollapsed = useUIStore((s) => s.setPanelCollapsed);
  const summary = useMemo(
    () =>
      collapsed
        ? boardColumnCounts(issues, {
            backlogStates,
            activeStates,
            completionState,
            terminalStates,
          })
        : [],
    [collapsed, issues, backlogStates, activeStates, completionState, terminalStates],
  );
  const setViewMode = useUIStore((s) => s.setDashboardViewMode);
  const search = useUIStore((s) => s.dashboardSearch);
  const setSearch = useUIStore((s) => s.setDashboardSearch);
  const stateFilter = useUIStore((s) => s.dashboardStateFilter);
  const setStateFilter = useUIStore((s) => s.setDashboardStateFilter);
  const invalidateIssues = useInvalidateIssues();
  const { upsertProfile } = useSettingsActions();
  const notificationsTotal = useNotificationsTotal(issues);

  const filterPills = useMemo<FilterPill[]>(
    () => buildStateFilterPills({ activeStates, backlogStates, completionState, terminalStates }),
    [activeStates, backlogStates, terminalStates, completionState],
  );

  const activePillStates = useMemo(() => {
    if (stateFilter === 'all') return null;
    const pill = filterPills.find((p) => p.id === stateFilter);
    return pill?.states ?? null;
  }, [stateFilter, filterPills]);

  const filtered = useMemo(
    () =>
      issues.filter((issue) => {
        const q = search.trim().toLowerCase();
        if (
          q &&
          !issue.identifier.toLowerCase().includes(q) &&
          !issue.title.toLowerCase().includes(q)
        )
          return false;
        if (activePillStates !== null) {
          const match = activePillStates.some((s) => s.toLowerCase() === issue.state.toLowerCase());
          if (!match) return false;
        }
        return true;
      }),
    [issues, search, activePillStates],
  );

  // v0.2.0 audit P1-10 — refresh wraps three state-layer concerns (HTTP,
  // TanStack invalidation, Zustand snapshot refresh). Owning the loading
  // state in a useMutation centralises it in the query layer so future
  // maintainers do not have to reason about which `loading` flag is the
  // source of truth.
  const refreshMutation = useMutation({
    mutationFn: async () => {
      // A failed refresh request now reaches onError instead of being ignored.
      await apiRequest('/api/v1/refresh', { op: 'refresh', method: 'POST' });
      await useItervoxStore.getState().refreshSnapshot();
    },
    onSuccess: () => {
      void invalidateIssues();
      // The board often looks the same after a refresh; say it happened.
      useToastStore.getState().addToast('Issues refreshed from the tracker.', 'success');
    },
    onError: (err) => {
      if (!(err instanceof UnauthorizedError)) {
        useToastStore.getState().addToast('Refresh failed - check the server.', 'error');
      }
    },
  });
  const handleRefresh = useCallback(() => {
    refreshMutation.mutate();
  }, [refreshMutation]);
  const loading = refreshMutation.isPending;

  const handleEditProfile = useCallback(
    async (name: string, def: ProfileDef & { originalName?: string }) => {
      await upsertProfile(
        name,
        def.command,
        def.backend,
        def.prompt,
        def.soul,
        def.instructions,
        def.soulFile,
        def.instructionsFile,
        def.enabled,
        def.allowedActions,
        def.createIssueState,
        def.originalName,
        def.modelServer,
      );
    },
    [upsertProfile],
  );

  return (
    <section
      aria-label="Issues"
      className="glass-panel flex flex-col gap-3 overflow-hidden rounded-[var(--radius-shell)] p-3 sm:p-4"
    >
      <DashboardIssuesHeader
        filteredCount={filtered.length}
        availableProfileCount={availableProfiles.length}
        notificationsTotal={notificationsTotal}
        viewMode={viewMode}
        setViewMode={setViewMode}
        loading={loading}
        onRefresh={handleRefresh}
        filterPills={filterPills}
        stateFilter={stateFilter}
        setStateFilter={setStateFilter}
        search={search}
        setSearch={setSearch}
        collapsed={collapsed}
        onToggleCollapsed={() => {
          setPanelCollapsed('issues', !collapsed);
        }}
        summary={summary}
      />
      {!collapsed && (
        <div id="issues-body" className="flex min-w-0 flex-col gap-3">
          <DashboardIssueViews
            viewMode={viewMode}
            filteredIssues={filtered}
            allIssues={issues}
            backlogStates={backlogStates}
            availableProfiles={availableProfiles}
            profileDefs={profileDefs}
            availableModels={availableModels}
            supportedAgentActions={supportedAgentActions}
            runningBackendByIdentifier={runningBackendByIdentifier}
            defaultBackend={defaultBackend}
            dependencyGraphNodes={dependencyGraphNodes}
            dependencyGraphEdges={dependencyGraphEdges}
            dependencyCycles={dependencyCycles}
            depsAnalyzerProfile={depsAnalyzerProfile}
            depsLastAnalyzedAt={depsLastAnalyzedAt}
            depsAnalyzeJob={depsAnalyzeJob}
            onIssueSelect={onIssueSelect}
            onStateChange={onStateChange}
            onProfileChange={onProfileChange}
            onEditProfile={handleEditProfile}
          />
        </div>
      )}
    </section>
  );
}
