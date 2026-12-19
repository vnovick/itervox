import { describe, expect, it } from 'vitest';
import { activityMap } from '../crewActivity';
import { crewBackendFor, crewStateFor } from '../crewState';

describe('crewStateFor', () => {
  const snap = {
    running: [
      { identifier: 'A', kind: 'worker', lastEvent: 'tool_use:Edit', backend: 'codex' },
      { identifier: 'B', kind: 'reviewer' },
      { identifier: 'C' },
    ],
    retrying: [{ identifier: 'D', dueAt: '' }],
    paused: ['E'],
    inputRequired: [
      { identifier: 'F', guardrailApproval: true, backend: 'opencode' },
      { identifier: 'G' },
    ],
  } as unknown as Parameters<typeof crewStateFor>[1];
  const issue = (identifier: string, over: Record<string, unknown> = {}) =>
    ({ identifier, orchestratorState: 'idle', ...over }) as Parameters<typeof crewStateFor>[0];

  it('maps the snapshot to crew states', () => {
    // A running worker with no activity known is working, whatever its
    // last message says: lastEvent is the agent's text, not a tool.
    expect(crewStateFor(issue('A'), snap)).toBe('running');
    expect(crewStateFor(issue('B'), snap)).toBe('reviewing');
    expect(crewStateFor(issue('C'), snap)).toBe('running');
    expect(crewStateFor(issue('D'), snap)).toBe('retrying');
    expect(crewStateFor(issue('E'), snap)).toBe('paused');
    expect(crewStateFor(issue('F'), snap)).toBe('approval');
    expect(crewStateFor(issue('G'), snap)).toBe('input');
    expect(crewStateFor(issue('H', { ineligibleReason: 'plan_required' }), snap)).toBe('plan');
    expect(crewStateFor(issue('I', { ineligibleReason: 'blocked_by:A' }), snap)).toBe('queued');
    expect(crewStateFor(issue('J'), snap)).toBe('idle');
    expect(crewStateFor(issue('K', { orchestratorState: 'running' }), null)).toBe('running');
  });

  it("shows a running worker's activity, and a reviewer as reviewing", () => {
    const t = '2026-12-17T10:00:00Z';
    const activity = activityMap([
      { identifier: 'A', runId: 'r1', lastTool: 'Edit', lastToolAt: t, updatedAt: t },
      { identifier: 'B', runId: 'r2', lastTool: 'Read', lastToolAt: t, updatedAt: t },
      { identifier: 'C', runId: 'r3', subagents: 2 },
    ]);
    expect(crewStateFor(issue('A'), snap, activity)).toBe('editing');
    expect(crewStateFor(issue('B'), snap, activity)).toBe('reviewing');
    expect(crewStateFor(issue('C'), snap, activity)).toBe('delegating');
    // Activity never overrides a person waiting on someone.
    expect(crewStateFor(issue('G'), snap, activity)).toBe('input');
  });

  it('takes the visor from the live run, then the input entry, then the issue', () => {
    expect(crewBackendFor(issue('A', { agentBackend: 'claude' }), snap)).toBe('codex');
    expect(crewBackendFor(issue('F'), snap)).toBe('opencode');
    expect(crewBackendFor(issue('J', { agentBackend: 'cursor' }), snap)).toBe('cursor');
    expect(crewBackendFor(issue('J'), snap)).toBe('claude');
  });
});
