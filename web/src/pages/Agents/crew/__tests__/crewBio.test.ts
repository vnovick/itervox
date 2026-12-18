import { describe, expect, it } from 'vitest';
import type { ProfileDef, StateSnapshot } from '../../../../types/schemas';
import { activityMap } from '../../../../components/itervox/pixel/crewActivity';
import { buildRoster, profileBackend, rosterNow, soulPersona } from '../crewBio';
import { trackRecord, type OutcomeRow } from '../../trackRecord';

const row = (over: Partial<OutcomeRow>): OutcomeRow => ({
  name: 'reviewer',
  runs: 0,
  finished: 0,
  succeeded: 0,
  successRate: 0,
  retries: 0,
  retryRate: 0,
  prs: 0,
  prsMerged: 0,
  prsClosed: 0,
  prsReverted: 0,
  prsOpen: 0,
  medianElapsedMs: 0,
  medianTokens: 0,
  totalTokens: 0,
  cacheReadTokens: 0,
  ...over,
});

describe('soulPersona', () => {
  it('names the agent from the first heading and takes the first paragraph as the bio', () => {
    const soul = `# Ada — reviewer\n\n- a list item\n\nYou read **every** diff twice and\nsay plainly what [breaks](http://x).\n\nSecond paragraph.`;
    expect(soulPersona(soul)).toEqual({
      name: 'Ada',
      bio: 'You read every diff twice and say plainly what breaks.',
    });
  });

  it('a generic heading names nothing; no SOUL gives nothing', () => {
    expect(soulPersona('# Who you are\n\nA careful planner.').name).toBeNull();
    expect(soulPersona('# SOUL\n\nText.').name).toBeNull();
    // What `itervox init` writes: the profile's own name stays the card's.
    expect(
      soulPersona('# implementer SOUL\n\n## Identity\nYou are the implementer agent.'),
    ).toEqual({ name: null, bio: 'You are the implementer agent.' });
    expect(soulPersona('# Ada — the soul of the team\n\nText.').name).toBe('Ada');
    expect(soulPersona(undefined)).toEqual({ name: null, bio: null });
  });

  it('skips code fences and shortens a long bio at a word', () => {
    const long = 'word '.repeat(100);
    const { bio } = soulPersona('```\ncode here\n```\n' + long);
    expect(bio?.endsWith('…')).toBe(true);
    expect(bio?.length).toBeLessThanOrEqual(261);
    expect(bio).not.toContain('code here');
  });
});

describe('roster', () => {
  it('reads the backend off the profile or its command', () => {
    expect(profileBackend({ command: 'codex exec', backend: undefined })).toBe('codex');
    expect(profileBackend({ command: 'claude', backend: 'opencode' })).toBe('opencode');
    expect(profileBackend({ command: '/usr/bin/claude' })).toBe('claude');
    expect(profileBackend({ command: 'claude', backend: 'local' })).toBe('claude');
  });

  it('says what a profile is doing now', () => {
    const snap = {
      running: [{ identifier: 'A-1', profile: 'reviewer', kind: 'reviewer' }],
      inputRequired: [{ identifier: 'B-2', profile: 'planner' }],
    } as unknown as Pick<StateSnapshot, 'running' | 'inputRequired'>;
    expect(rosterNow('reviewer', snap)).toEqual({ state: 'reviewing', identifier: 'A-1', busy: 1 });
    expect(rosterNow('planner', snap)).toMatchObject({ state: 'input', identifier: 'B-2' });
    expect(rosterNow('idle-one', snap)).toEqual({ state: 'idle', busy: 0 });
  });

  it("shows a working profile's activity, or plain work without one", () => {
    const snap = {
      running: [{ identifier: 'C-3', profile: 'implementer', kind: 'worker' }],
      inputRequired: [],
    } as unknown as Pick<StateSnapshot, 'running' | 'inputRequired'>;
    expect(rosterNow('implementer', snap).state).toBe('running');
    const t = '2026-12-17T10:00:00Z';
    const activity = activityMap([
      { identifier: 'C-3', runId: 'r3', lastTool: 'Bash', lastToolAt: t, updatedAt: t },
    ]);
    expect(rosterNow('implementer', snap, activity)).toEqual({
      state: 'command',
      identifier: 'C-3',
      busy: 1,
    });
  });

  it('turns the outcomes row into facts, and nothing without runs', () => {
    expect(trackRecord(undefined)).toEqual([]);
    expect(
      trackRecord(
        row({
          runs: 12,
          finished: 10,
          successRate: 0.9,
          prs: 5,
          prsMerged: 4,
          prsReverted: 1,
          medianElapsedMs: 18 * 60000,
        }),
      ),
    ).toEqual([
      { label: 'Runs', value: '12' },
      { label: 'Succeeded', value: '90%' },
      { label: 'PRs merged', value: '4 of 5, 1 reverted' },
      { label: 'Typical run', value: '18 min' },
    ]);
  });

  it('builds one card per named profile, busy first, and the temps last', () => {
    const defs = {
      default: { command: 'claude' },
      zed: { command: 'claude', soul: '# Zed\n\nQuiet.' },
      reviewer: { command: 'codex', soul: '# Ada\n\nReads diffs.', allowedActions: ['comment'] },
    } as unknown as Record<string, ProfileDef>;
    const snap = {
      running: [{ identifier: 'A-1', profile: 'zed', lastEvent: 'tool_use:Edit' }],
      inputRequired: [],
    } as unknown as Pick<StateSnapshot, 'running' | 'inputRequired'>;
    const r = buildRoster(defs, snap, [
      row({ name: 'reviewer', runs: 3, finished: 3, successRate: 1 }),
    ]);
    expect(r.map((m) => m.name)).toEqual(['Zed', 'Ada', 'The temps']);
    expect(r[1]).toMatchObject({ profile: 'reviewer', backend: 'codex', bio: 'Reads diffs.' });
    expect(r[1].record[0]).toEqual({ label: 'Runs', value: '3' });
    expect(r[0].now.state).toBe('running');
    expect(r[2].temps).toBe(true);
  });
});
