// What a running agent is doing, from GET /api/v1/run-activity. Open
// sub-agents mean it is delegating; otherwise its latest tool call's name
// says reading, editing, running a command or delegating, and a context
// that changed after that call (the agent wrote since) means thinking.

import type { CrewState } from '@itervox/pixel-crew';
import type { RunActivityRow } from '../../../types/schemas';

export type Activity = Extract<
  CrewState,
  'running' | 'thinking' | 'searching' | 'editing' | 'command' | 'delegating'
>;

/** Tool names (lower case) per activity, across the CLIs itervox runs. */
const TOOLS: Record<Exclude<Activity, 'running' | 'thinking'>, readonly string[]> = {
  searching: [
    'read',
    'grep',
    'glob',
    'ls',
    'list',
    'list_dir',
    'find',
    'search',
    'view',
    'notebookread',
    'webfetch',
    'websearch',
    'web_search',
    'fetch',
    'read_file',
    'list_files',
    'search_files',
    'file_search',
    'grep_search',
    'codebase_search',
  ],
  editing: [
    'edit',
    'multiedit',
    'write',
    'notebookedit',
    'apply_patch',
    'patch',
    'str_replace',
    'str_replace_editor',
    'create',
    'write_file',
    'edit_file',
    'delete_file',
  ],
  command: [
    'bash',
    'shell',
    'exec',
    'exec_command',
    'local_shell',
    'run_terminal_cmd',
    'terminal',
    'powershell',
  ],
  delegating: ['task', 'agent', 'spawn_agent'],
};

const BY_TOOL: ReadonlyMap<string, Activity> = new Map(
  Object.entries(TOOLS).flatMap(([activity, names]) =>
    names.map((n) => [n, activity as Activity] as const),
  ),
);

/** The activity a tool call stands for; `running` for one it does not know (an MCP tool). */
export function toolActivity(name: string): Activity {
  return BY_TOOL.get(name.trim().toLowerCase()) ?? 'running';
}

/**
 * The context changed at least this long after the latest tool call: the
 * agent wrote text since, so it is between tool calls. The daemon sends at
 * most one update a second, so a shorter gap is the same update.
 */
export const THINKING_GAP_MS = 1_500;

/** What the run is doing; null without a row (no activity known yet). */
export function activityFor(row: RunActivityRow | undefined): Activity | null {
  if (!row) return null;
  if ((row.subagents ?? 0) > 0) return 'delegating';
  if (!row.lastTool) return 'thinking';
  const at = Date.parse(row.lastToolAt ?? '');
  const changed = Date.parse(row.updatedAt ?? '');
  if (Number.isFinite(at) && Number.isFinite(changed) && changed - at >= THINKING_GAP_MS)
    return 'thinking';
  return toolActivity(row.lastTool);
}

/** How many sub-agent holograms the run's agent gets on the Floor (0 to 3). */
export function helpersFor(row: RunActivityRow | undefined): number {
  return Math.min(3, Math.max(0, Math.floor(row?.subagents ?? 0)));
}

/** Rows by issue identifier. */
export type ActivityMap = ReadonlyMap<string, RunActivityRow>;

export function activityMap(rows: readonly RunActivityRow[]): ActivityMap {
  return new Map(rows.map((r) => [r.identifier, r]));
}
