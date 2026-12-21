import { describe, expect, it } from 'vitest';
import {
  DispatchPauseRowSchema,
  FeedEventSchema,
  FeedPageSchema,
  StateSnapshotSchema,
} from '../schemas';

// #375 — the halt on the wire: the dispatch pause row's halt/by/stopped, the
// snapshot's pauseNotes and the feed's identifiers. All optional, so a
// daemon predating the halt still parses.

const minimalSnapshot = {
  generatedAt: '2026-12-21T10:00:00Z',
  counts: { running: 0, retrying: 0, paused: 0 },
  running: [],
  retrying: [],
  paused: [],
  maxConcurrentAgents: 3,
  maxRetries: 5,
  maxSwitchesPerIssuePerWindow: 2,
  switchWindowHours: 6,
  rateLimits: null,
};

describe('DispatchPauseRowSchema (#375)', () => {
  it('parses a plain pause from a daemon predating the halt', () => {
    const row = DispatchPauseRowSchema.parse({
      reason: 'deploy',
      pausedAt: '2026-12-21T10:00:00Z',
    });
    expect(row).toEqual({ reason: 'deploy', pausedAt: '2026-12-21T10:00:00Z' });
    expect(row.halt).toBeUndefined();
  });

  it('parses a halt with who halted and the issues it stopped', () => {
    const row = DispatchPauseRowSchema.parse({
      reason: 'broken builds',
      pausedAt: '2026-12-21T10:00:00Z',
      halt: true,
      by: 'dashboard:bootstrap',
      stopped: ['ENG-1', 'ENG-2'],
    });
    expect(row.halt).toBe(true);
    expect(row.by).toBe('dashboard:bootstrap');
    expect(row.stopped).toEqual(['ENG-1', 'ENG-2']);
  });

  it('parses a halt without who (the daemon withholds it below operator)', () => {
    const row = DispatchPauseRowSchema.parse({ pausedAt: '2026-12-21T10:00:00Z', halt: true });
    expect(row.by).toBeUndefined();
    expect(row.stopped).toBeUndefined();
  });

  it('rides the snapshot', () => {
    const snap = StateSnapshotSchema.parse({
      ...minimalSnapshot,
      dispatchPaused: { pausedAt: '2026-12-21T10:00:00Z', halt: true, stopped: ['ENG-1'] },
    });
    expect(snap.dispatchPaused?.halt).toBe(true);
  });
});

describe('StateSnapshot pauseNotes (#375)', () => {
  it('parses each paused issue’s note beside a halted pause reason', () => {
    const snap = StateSnapshotSchema.parse({
      ...minimalSnapshot,
      paused: ['ENG-1', 'ENG-2'],
      pauseReasons: { 'ENG-1': 'halted', 'ENG-2': 'user_cancelled' },
      pauseNotes: {
        'ENG-1': { reason: 'broken builds', by: 'hub:ana', at: '2026-12-21T10:00:00Z' },
        'ENG-2': { reason: 'wrong approach' },
      },
    });
    expect(snap.pauseReasons?.['ENG-1']).toBe('halted');
    expect(snap.pauseNotes?.['ENG-1']).toEqual({
      reason: 'broken builds',
      by: 'hub:ana',
      at: '2026-12-21T10:00:00Z',
    });
    expect(snap.pauseNotes?.['ENG-2'].by).toBeUndefined();
  });

  it('parses snapshots that omit them (nothing noted, older daemon)', () => {
    expect(StateSnapshotSchema.parse(minimalSnapshot).pauseNotes).toBeUndefined();
  });

  it('drops a zero time rather than show year one', () => {
    const snap = StateSnapshotSchema.parse({
      ...minimalSnapshot,
      pauseNotes: { 'ENG-1': { reason: 'x', at: '0001-01-01T00:00:00Z' } },
    });
    expect(snap.pauseNotes?.['ENG-1'].at).toBeUndefined();
  });
});

describe('FeedEventSchema payload (#375)', () => {
  it('types the issues a halt stopped and keeps the other fields', () => {
    const ev = FeedEventSchema.parse({
      seq: 7,
      ts: '2026-12-21T10:00:00Z',
      kind: 'halted',
      payload: {
        reason: 'broken builds',
        actor: 'dashboard:bootstrap',
        identifiers: ['ENG-1', 'ENG-2'],
        count: 2,
      },
    });
    expect(ev.payload.identifiers).toEqual(['ENG-1', 'ENG-2']);
    expect(ev.payload.count).toBe(2);
    expect(ev.payload.actor).toBe('dashboard:bootstrap');
  });

  it('parses an issue_stopped event, which carries no identifiers', () => {
    const ev = FeedEventSchema.parse({
      seq: 8,
      ts: '2026-12-21T10:01:00Z',
      kind: 'issue_stopped',
      identifier: 'ENG-3',
      payload: { reason: 'wrong approach', actor: 'dashboard:tok_1' },
    });
    expect(ev.identifier).toBe('ENG-3');
    expect(ev.payload.identifiers).toBeUndefined();
    expect(ev.payload.reason).toBe('wrong approach');
  });

  it('drops malformed identifiers instead of failing the page', () => {
    const page = FeedPageSchema.parse({
      events: [
        { seq: 1, ts: '2026-12-21T10:00:00Z', kind: 'halted', payload: { identifiers: 'ENG-1' } },
        { seq: 2, ts: '2026-12-21T10:00:01Z', kind: 'run_started' },
      ],
      nextSeq: 3,
      headSeq: 3,
    });
    expect(page.events[0].payload.identifiers).toBeUndefined();
    expect(page.events[1].payload).toEqual({});
  });
});
