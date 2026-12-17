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
