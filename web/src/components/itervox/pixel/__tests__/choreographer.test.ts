import { describe, expect, it } from 'vitest';
import type { FloorCue } from '@itervox/pixel-crew';
import type { FeedEvent } from '../../../../types/schemas';
import {
  BATON_MS,
  BUBBLE_TEXT_MAX,
  STALE_MS,
  bubbleText,
  newChoreographer,
  type ChoreoContext,
} from '../choreographer';
import type { CrewSnap } from '../floorInput';
import { deskMail, latestMail } from '../useFloorCues';

const NOW = Date.parse('2026-12-17T12:00:00Z');
const at = (msAgo: number) => new Date(NOW - msAgo).toISOString();

let seq = 0;
const ev = (
  kind: string,
  payload: Record<string, unknown> = {},
  over: Partial<FeedEvent> = {},
): FeedEvent => ({
  seq: ++seq,
  ts: at(1000),
  kind,
  identifier: 'DEMO-7',
  payload,
  ...over,
});

const snap = (over: Partial<CrewSnap> = {}): CrewSnap => ({
  running: [],
  retrying: [],
  paused: [],
  inputRequired: [],
  maxConcurrentAgents: 3,
  sshHosts: [],
  loaded: true,
  ...over,
});

const ctx = (over: Partial<ChoreoContext> = {}): ChoreoContext => ({
  snap: snap(),
  canReadText: true,
  now: NOW,
  ...over,
});

const only = (cues: FloorCue[]): FloorCue => {
  expect(cues).toHaveLength(1);
  return cues[0];
};

describe('choreographer', () => {
  it('passes the baton: the worker meets the reviewer coming in and hands over the page', () => {
    const c = newChoreographer();
    const cues = c.fromFeed(
      [
        ev('run_finished', { runKind: 'worker', outcome: 'succeeded' }, { ts: at(3000) }),
        ev('run_started', { runKind: 'reviewer' }, { ts: at(2000) }),
      ],
      ctx(),
    );
    const cue = only(cues);
    expect(cue.who).toBe('DEMO-7:worker');
    expect(cue.steps).toEqual([
      { do: 'carry', item: 'page' },
      { do: 'walk', to: { person: 'DEMO-7:reviewer', follow: true } },
      { do: 'give', to: 'DEMO-7:reviewer' },
      { do: 'burst', kind: 'handoff' },
      { do: 'wait', ms: 400 },
    ]);
  });

  it('passes no baton after a failed worker, a late reviewer or a reviewer alone', () => {
    const c = newChoreographer();
    expect(
      c.fromFeed(
        [
          ev('run_finished', { runKind: 'worker', outcome: 'cancelled' }),
          ev('run_started', { runKind: 'reviewer' }),
        ],
        ctx(),
      ),
    ).toEqual([]);
    expect(
      c.fromFeed(
        [
          ev(
            'run_finished',
            { runKind: 'worker', outcome: 'succeeded' },
            { ts: at(BATON_MS + 5000) },
          ),
          ev('run_started', { runKind: 'reviewer' }, { ts: at(2000) }),
        ],
        ctx(),
      ),
    ).toEqual([]);
    expect(c.fromFeed([ev('run_started', { runKind: 'reviewer' })], ctx())).toEqual([]);
  });

  it('raises a question at the help desk: text for operators, an icon for viewers', () => {
    const question = 'Which of the two export formats should the API keep for v2?';
    const s = snap({
      inputRequired: [
        { identifier: 'DEMO-7', context: `\n  ${question}\nMore detail.` },
      ] as CrewSnap['inputRequired'],
    });
    const op = only(
      newChoreographer().fromFeed([ev('input_required', { runKind: 'worker' })], ctx({ snap: s })),
    );
    expect(op.who).toBe('DEMO-7:worker');
    const say = op.steps[0];
    expect(say).toMatchObject({ do: 'say', icon: 'q' });
    const text = (say as { text?: string }).text ?? '';
    expect(text.length).toBeLessThanOrEqual(BUBBLE_TEXT_MAX);
    expect(text.startsWith('Which of the two export formats')).toBe(true);

    const viewer = only(
      newChoreographer().fromFeed(
        [ev('input_required', { runKind: 'worker' })],
        ctx({ snap: s, canReadText: false }),
      ),
    );
    expect(viewer.steps[0]).toEqual({ do: 'say', icon: 'q', text: undefined, ms: 4000 });
  });

  it('holds a guardrail approval as a ticket, and stamps it when granted', () => {
    const c = newChoreographer();
    const held = only(
      c.fromFeed([ev('input_required', { runKind: 'worker', kind: 'guardrail_approval' })], ctx()),
    );
    expect(held.steps).toContainEqual({ do: 'carry', item: 'ticket' });
    const granted = only(c.fromFeed([ev('guardrail_approved', { via: 'dashboard' })], ctx()));
    expect(granted.steps).toContainEqual({ do: 'burst', kind: 'stamp-ok' });
  });

  it('slides the reply across the counter and nods when a question is answered', () => {
    const cue = only(
      newChoreographer().fromFeed([ev('input_answered', { via: 'dashboard' })], ctx()),
    );
    expect(cue.steps).toContainEqual({ do: 'burst', kind: 'reply' });
    expect(cue.steps).toContainEqual({ do: 'say', icon: 'check', ms: 1200 });
  });

  it('throws sparks when a run fails', () => {
    const cue = only(
      newChoreographer().fromFeed(
        [ev('run_failed', { runKind: 'worker', outcome: 'failed' })],
        ctx(),
      ),
    );
    expect(cue.who).toBe('DEMO-7:worker');
    expect(cue.steps[0]).toEqual({ do: 'burst', kind: 'sparks' });
  });

  it('stamps the reviewed page, and sends it back down the hall when blocked', () => {
    const c = newChoreographer();
    const passed = only(
      c.fromFeed([ev('review_verdict', { verdict: 'approve', outcome: 'passed' })], ctx()),
    );
    expect(passed.who).toBe('DEMO-7:reviewer');
    expect(passed.steps).toContainEqual({ do: 'burst', kind: 'stamp-ok' });
    expect(passed.steps.some((s) => s.do === 'walk')).toBe(false);
    const blocked = only(
      c.fromFeed([ev('review_verdict', { verdict: 'changes', outcome: 'blocked' })], ctx()),
    );
    expect(blocked.steps).toContainEqual({ do: 'burst', kind: 'stamp-no' });
    expect(blocked.steps).toContainEqual({ do: 'walk', to: { place: 'hall' } });
  });

  it('sets off fireworks over the city when a PR merges', () => {
    const cue = only(
      newChoreographer().fromFeed([ev('pr_merged', { prUrl: 'https://example.com/pr/1' })], ctx()),
    );
    expect(cue.who).toBeNull();
    expect(cue.steps).toEqual([{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }]);
  });

  it('drops a barrier at the door when a guardrail blocks', () => {
    const s = snap({ running: [{ identifier: 'DEMO-7', kind: 'worker' }] as CrewSnap['running'] });
    const cue = only(
      newChoreographer().fromFeed([ev('guardrail_blocked', { kind: 'push' })], ctx({ snap: s })),
    );
    expect(cue.who).toBe('DEMO-7:worker');
    expect(cue.steps[0]).toEqual({ do: 'burst', kind: 'barrier', at: { place: 'door' } });
  });

  it('lights a bulb over the desk when a lesson is proposed', () => {
    const cue = only(
      newChoreographer().fromFeed([ev('lesson_proposed', { outcome: 'proposed' })], ctx()),
    );
    expect(cue.steps).toEqual([{ do: 'burst', kind: 'bulb' }]);
  });

  it('raises a hand for a stopped session, found by its session id', () => {
    const s = snap({
      running: [
        { identifier: 'DEMO-9', kind: 'reviewer', sessionId: 'sess-1' },
      ] as CrewSnap['running'],
    });
    const c = newChoreographer();
    const cue = only(
      c.fromFeed(
        [ev('session_stopped', { outcome: 'stopped' }, { identifier: 'sess-1' })],
        ctx({ snap: s }),
      ),
    );
    expect(cue.who).toBe('DEMO-9:reviewer');
    expect(cue.steps[0]).toEqual({ do: 'say', icon: 'hand', ms: 1500 });
    expect(
      c.fromFeed([ev('session_interrupt_sent', {}, { identifier: 'other' })], ctx({ snap: s })),
    ).toEqual([]);
  });

  it('plays nothing for events older than STALE_MS, or kinds it does not animate', () => {
    const c = newChoreographer();
    expect(c.fromFeed([ev('pr_merged', {}, { ts: at(STALE_MS + 1) })], ctx())).toEqual([]);
    expect(c.fromFeed([ev('dispatch_paused', { reason: 'x' })], ctx())).toEqual([]);
  });

  it('gives each cue its own increasing id', () => {
    const c = newChoreographer();
    const cues = c.fromFeed([ev('pr_merged'), ev('lesson_proposed'), ev('pr_merged')], ctx());
    expect(cues.map((q) => q.id)).toEqual([1, 2, 3]);
  });

  it('opens the envelope when a waiting steering message is delivered', () => {
    const c = newChoreographer();
    const s = snap({ running: [{ identifier: 'DEMO-7', kind: 'worker' }] as CrewSnap['running'] });
    expect(c.fromMail(new Map([['DEMO-7', 'queued']]), s)).toEqual([]);
    const cue = only(c.fromMail(new Map([['DEMO-7', 'delivered']]), s));
    expect(cue.who).toBe('DEMO-7:worker');
    expect(cue.steps).toContainEqual({ do: 'burst', kind: 'open' });
    // Delivered without having waited (the floor came after): nothing to open.
    expect(c.fromMail(new Map([['DEMO-8', 'delivered']]), s)).toEqual([]);
  });
});

describe('bubbleText', () => {
  it('takes the first line, collapses whitespace and cuts at BUBBLE_TEXT_MAX', () => {
    expect(bubbleText('\n   Rename   the flag?  \nwhy')).toBe('Rename the flag?');
    const long = bubbleText('x'.repeat(80));
    expect(long).toHaveLength(BUBBLE_TEXT_MAX);
    expect(long.endsWith('…')).toBe(true);
  });
});

describe('desk mail', () => {
  it('keeps the latest message per issue, and puts waiting and dropped ones on desks', () => {
    const latest = latestMail([
      {
        id: 's1',
        owner: 'itervox',
        identifier: 'DEMO-7',
        status: 'running',
        messages: [
          { id: 'm1', text: 'a', status: 'delivered', queuedAt: '2026-12-17T10:00:00Z' },
          { id: 'm2', text: 'b', status: 'queued', queuedAt: '2026-12-17T10:05:00Z' },
        ],
      },
      {
        id: 's2',
        owner: 'itervox',
        identifier: 'DEMO-8',
        status: 'running',
        messages: [{ id: 'm3', text: 'c', status: 'delivered', queuedAt: '2026-12-17T10:01:00Z' }],
      },
      { id: 's3', owner: 'external', identifier: '', status: 'running', messages: [] },
    ]);
    expect([...latest]).toEqual([
      ['DEMO-7', 'queued'],
      ['DEMO-8', 'delivered'],
    ]);
    expect([...deskMail(latest)]).toEqual([['DEMO-7', 'queued']]);
  });
});
