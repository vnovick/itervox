import { describe, expect, it } from 'vitest';
import {
  CREW_STATES,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  crewIdentity,
  crewSprite,
  type CrewState,
} from '../sprite';
import { crewBackendFor, crewStateFor } from '../crewState';

const filled = (g: (string | null)[][], x0: number, x1: number) =>
  g.reduce((n, row) => n + row.slice(x0, x1 + 1).filter(Boolean).length, 0);

describe('crew sprite', () => {
  it('gives a profile the same person every time, and the backend only changes the visor', () => {
    const a = crewIdentity('reviewer', 'codex');
    const b = crewIdentity('reviewer', 'claude');
    expect({ ...a, backend: '' }).toEqual({ ...b, backend: '' });
    expect(crewIdentity('implementer', 'codex')).not.toEqual(a);
    const ga = crewSprite(a, 'running', 0, false);
    const gb = crewSprite(b, 'running', 0, false);
    expect(ga).not.toEqual(gb);
    // Only visor pixels differ (two rows of the head).
    const rows = new Set<number>();
    ga.forEach((row, y) => {
      row.forEach((c, x) => c !== gb[y][x] && rows.add(y));
    });
    expect([...rows].sort()).toEqual([10, 11]);
  });

  it('draws every state at 30×24 with a bubble only where the state has one', () => {
    for (const state of Object.keys(CREW_STATES) as CrewState[]) {
      const g = crewSprite(crewIdentity('qa', 'omp'), state, 0, true);
      expect(g).toHaveLength(SPRITE_H);
      expect(g[0]).toHaveLength(SPRITE_W);
      expect(filled(g, 0, PERSON_W - 1)).toBeGreaterThan(150);
      const bubble = filled(g, PERSON_W + 1, SPRITE_W - 1) > 0;
      expect(bubble, state).toBe(CREW_STATES[state].bubble !== null);
    }
  });

  it('animates: frames differ while running, a reduced-motion frame 0 is stable', () => {
    const id = crewIdentity('fixer', 'opencode');
    expect(crewSprite(id, 'running', 0, true)).not.toEqual(crewSprite(id, 'running', 1, true));
    expect(crewSprite(id, 'paused', 0, true)).toEqual(crewSprite(id, 'paused', 0, true));
  });
});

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
    expect(crewStateFor(issue('A'), snap)).toBe('running');
    expect(crewStateFor(issue('B'), snap)).toBe('reviewing');
    expect(crewStateFor(issue('C'), snap)).toBe('thinking');
    expect(crewStateFor(issue('D'), snap)).toBe('retrying');
    expect(crewStateFor(issue('E'), snap)).toBe('paused');
    expect(crewStateFor(issue('F'), snap)).toBe('approval');
    expect(crewStateFor(issue('G'), snap)).toBe('input');
    expect(crewStateFor(issue('H', { ineligibleReason: 'plan_required' }), snap)).toBe('plan');
    expect(crewStateFor(issue('I', { ineligibleReason: 'blocked_by:A' }), snap)).toBe('queued');
    expect(crewStateFor(issue('J'), snap)).toBe('idle');
    expect(crewStateFor(issue('K', { orchestratorState: 'running' }), null)).toBe('running');
  });

  it('takes the visor from the live run, then the input entry, then the issue', () => {
    expect(crewBackendFor(issue('A', { agentBackend: 'claude' }), snap)).toBe('codex');
    expect(crewBackendFor(issue('F'), snap)).toBe('opencode');
    expect(crewBackendFor(issue('J', { agentBackend: 'cursor' }), snap)).toBe('cursor');
    expect(crewBackendFor(issue('J'), snap)).toBe('claude');
  });
});

describe('unnamed profiles', () => {
  it('give each issue its own person, while a named profile keeps one face', () => {
    expect(crewIdentity('default', 'claude', 'DEMO-1')).not.toEqual(
      crewIdentity('default', 'claude', 'DEMO-2'),
    );
    expect({ ...crewIdentity('', 'claude', 'DEMO-1'), profile: '' }).toEqual({
      ...crewIdentity('default', 'claude', 'DEMO-1'),
      profile: '',
    });
    expect(crewIdentity('reviewer', 'codex', 'DEMO-1')).toEqual(
      crewIdentity('reviewer', 'codex', 'DEMO-2'),
    );
  });
});
