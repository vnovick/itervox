import { describe, expect, it } from 'vitest';
import {
  CREW_STATES,
  FRAME_PERIOD,
  HELPER_H,
  HELPER_W,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  WORKING_STATES,
  bubbleFor,
  crewIdentity,
  crewSprite,
  helperSprite,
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

describe('activity states', () => {
  const activities: CrewState[] = ['running', 'searching', 'editing', 'command', 'delegating'];

  it('shows the activity it is given and never cycles through others', () => {
    for (const state of activities) {
      const seen = new Set(Array.from({ length: FRAME_PERIOD }, (_, f) => bubbleFor(state, f)));
      expect([...seen], state).toEqual([CREW_STATES[state].bubble]);
    }
    // Thinking alone blinks: its bubble and nothing.
    const thinking = new Set(Array.from({ length: 4 }, (_, f) => bubbleFor('thinking', f)));
    expect([...thinking].sort()).toEqual(['dots', null].sort());
  });

  it('lights the desk for every activity and gives each its own icon', () => {
    for (const state of [...activities, 'thinking', 'reviewing'] as CrewState[])
      expect(WORKING_STATES, state).toContain(state);
    const icons = [...activities, 'thinking', 'reviewing'].map(
      (s) => CREW_STATES[s as CrewState].bubble,
    );
    expect(new Set(icons).size).toBe(icons.length);
  });

  it('centres the 7-wide two-person icon inside the bubble', () => {
    const g = crewSprite(crewIdentity('lead', 'claude'), 'delegating', 0, true, 'paper');
    // Row 2 of the icon is "###.###" from x 20: both people, a gap between.
    expect(g[2][20]).toBe('#0d9488');
    expect(g[2][26]).toBe('#0d9488');
    expect(g[2][23]).toBe('#ffffff');
  });
});

describe('helper hologram', () => {
  const id = crewIdentity('implementer', 'codex');

  it('is a small, outlined figure of its agent', () => {
    const g = helperSprite(id, 0);
    expect(g).toHaveLength(HELPER_H);
    expect(g[0]).toHaveLength(HELPER_W);
    expect(filled(g, 0, HELPER_W - 1)).toBeGreaterThan(40);
    // The same agent's helper looks the same every time, frame by frame.
    expect(helperSprite(id, 0)).toEqual(g);
    expect(helperSprite(crewIdentity('implementer', 'claude'), 0)).not.toEqual(g);
  });

  it('is tinted toward the hologram colour, with scanlines that drift', () => {
    const colours = new Set(helperSprite(id, 0).flat().filter(Boolean));
    expect(colours.has(id.shirt)).toBe(false);
    expect(helperSprite(id, 1)).not.toEqual(helperSprite(id, 0));
    expect(helperSprite(id, 2)).toEqual(helperSprite(id, 0));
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
