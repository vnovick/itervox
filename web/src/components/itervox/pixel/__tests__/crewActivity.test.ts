import { describe, expect, it } from 'vitest';
import {
  THINKING_GAP_MS,
  activityFor,
  activityMap,
  helpersFor,
  toolActivity,
} from '../crewActivity';

const at = (ms: number) => new Date(Date.UTC(2026, 11, 17, 10, 0, 0) + ms).toISOString();

describe('toolActivity', () => {
  it('reads the tool names of every CLI itervox runs', () => {
    expect(
      ['Read', 'Grep', 'Glob', 'WebFetch', 'read_file', 'codebase_search'].map(toolActivity),
    ).toEqual(Array(6).fill('searching'));
    expect(['Edit', 'MultiEdit', 'Write', 'apply_patch', 'edit_file'].map(toolActivity)).toEqual(
      Array(5).fill('editing'),
    );
    expect(['Bash', 'shell', 'exec_command', 'run_terminal_cmd'].map(toolActivity)).toEqual(
      Array(4).fill('command'),
    );
    expect(['Task', 'Agent', 'spawn_agent'].map(toolActivity)).toEqual(Array(3).fill('delegating'));
  });

  it('calls a tool it does not know plain work', () => {
    expect(toolActivity('mcp__github__get_pull_request')).toBe('running');
    expect(toolActivity('  TodoWrite ')).toBe('running');
  });
});

describe('activityFor', () => {
  const row = (over: Record<string, unknown>) => ({ identifier: 'A-1', runId: 'r1', ...over });

  it('knows nothing without a row', () => {
    expect(activityFor(undefined)).toBeNull();
  });

  it('is thinking before the first tool call', () => {
    expect(activityFor(row({ updatedAt: at(0) }))).toBe('thinking');
  });

  it('shows the latest tool while nothing changed after it', () => {
    expect(activityFor(row({ lastTool: 'Bash', lastToolAt: at(0), updatedAt: at(0) }))).toBe(
      'command',
    );
    // A long command: no update since the call, however old it is.
    expect(
      activityFor(row({ lastTool: 'Edit', lastToolAt: at(0), updatedAt: at(THINKING_GAP_MS - 1) })),
    ).toBe('editing');
  });

  it('is thinking once the context changed after the call', () => {
    expect(
      activityFor(row({ lastTool: 'Read', lastToolAt: at(0), updatedAt: at(THINKING_GAP_MS) })),
    ).toBe('thinking');
  });

  it('is delegating while sub-agents run, whatever they call', () => {
    expect(
      activityFor(row({ lastTool: 'Grep', lastToolAt: at(0), updatedAt: at(9000), subagents: 2 })),
    ).toBe('delegating');
  });

  it('falls back to the tool when a time does not parse', () => {
    expect(activityFor(row({ lastTool: 'Grep', lastToolAt: 'soon', updatedAt: at(0) }))).toBe(
      'searching',
    );
  });
});

describe('helpersFor', () => {
  it('draws up to three helpers', () => {
    const r = (subagents?: number) => ({ identifier: 'A', runId: 'r', subagents });
    expect([undefined, 0, 1, 2, 3, 7, -1, 1.6].map((n) => helpersFor(r(n)))).toEqual([
      0, 0, 1, 2, 3, 3, 0, 1,
    ]);
    expect(helpersFor(undefined)).toBe(0);
  });

  it('indexes rows by identifier', () => {
    const m = activityMap([
      { identifier: 'A', runId: 'r1' },
      { identifier: 'B', runId: 'r2', subagents: 1 },
    ]);
    expect(m.get('B')?.subagents).toBe(1);
    expect(m.size).toBe(2);
  });
});
