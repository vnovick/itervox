import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { BATON_MS, STALE_MS, newChoreographer, type FeedEvent } from '../cues';
import type { FloorCue } from '../floor';
import { readSnapshot } from '../snapshot';
import { SAMPLE_NOW as NOW, ago } from './sample';

let seq = 0;
const ev = (
  kind: string,
  payload: Record<string, unknown> = {},
  over: Partial<FeedEvent> = {},
): FeedEvent => ({
  seq: ++seq,
  ts: ago(1000),
  kind,
  identifier: 'DEMO-7',
  payload,
  ...over,
});

const only = (cues: FloorCue[]): FloorCue => {
  assert.equal(cues.length, 1, JSON.stringify(cues));
  return cues[0];
};

describe('choreographer', () => {
  it('passes the baton: the worker meets the reviewer coming in and hands over the page', () => {
    const cue = only(
      newChoreographer().fromFeed(
        [
          ev('run_finished', { runKind: 'worker', outcome: 'succeeded' }, { ts: ago(3000) }),
          ev('run_started', { runKind: 'reviewer' }, { ts: ago(2000) }),
        ],
        null,
        NOW,
      ),
    );
    assert.equal(cue.who, 'DEMO-7:worker');
    assert.deepEqual(cue.steps, [
      { do: 'carry', item: 'page' },
      { do: 'walk', to: { person: 'DEMO-7:reviewer', follow: true } },
      { do: 'give', to: 'DEMO-7:reviewer' },
      { do: 'burst', kind: 'handoff' },
      { do: 'wait', ms: 400 },
    ]);
  });

  it('passes the baton after a finish too old to animate, while the reviewer is new', () => {
    const c = newChoreographer();
    assert.deepEqual(
      c.fromFeed(
        [
          ev(
            'run_finished',
            { runKind: 'worker', outcome: 'succeeded' },
            { ts: ago(STALE_MS + 5000) },
          ),
        ],
        null,
        NOW,
      ),
      [],
    );
    assert.equal(
      only(c.fromFeed([ev('run_started', { runKind: 'reviewer' })], null, NOW)).who,
      'DEMO-7:worker',
    );
  });

  it('passes no baton after a failed worker, a late reviewer or a reviewer alone', () => {
    const c = newChoreographer();
    assert.deepEqual(
      c.fromFeed(
        [
          ev('run_finished', { runKind: 'worker', outcome: 'cancelled' }),
          ev('run_started', { runKind: 'reviewer' }),
        ],
        null,
        NOW,
      ),
      [],
    );
    assert.deepEqual(
      c.fromFeed(
        [
          ev(
            'run_finished',
            { runKind: 'worker', outcome: 'succeeded' },
            { ts: ago(BATON_MS + 5000) },
          ),
          ev('run_started', { runKind: 'reviewer' }, { ts: ago(2000) }),
        ],
        null,
        NOW,
      ),
      [],
    );
    assert.deepEqual(c.fromFeed([ev('run_started', { runKind: 'reviewer' })], null, NOW), []);
    assert.deepEqual(c.fromFeed([ev('run_started', { runKind: 'worker' })], null, NOW), []);
  });

  it('throws sparks with a "!" when a run fails, on the run that failed', () => {
    const c = newChoreographer();
    const cue = only(
      c.fromFeed([ev('run_failed', { runKind: 'reviewer', outcome: 'failed' })], null, NOW),
    );
    assert.equal(cue.who, 'DEMO-7:reviewer');
    assert.deepEqual(cue.steps, [
      { do: 'burst', kind: 'sparks' },
      { do: 'say', icon: 'bang', ms: 1600 },
      { do: 'wait', ms: 1200 },
    ]);
    // Without a run kind, the running row says who it is.
    const snap = readSnapshot({ running: [{ identifier: 'DEMO-7', kind: 'automation' }] });
    assert.equal(only(c.fromFeed([ev('run_failed')], snap, NOW)).who, 'DEMO-7:automation');
  });

  it('shows a question as a "?" with no text, and a held approval as a ticket', () => {
    const c = newChoreographer();
    const q = only(c.fromFeed([ev('input_required', { runKind: 'worker' })], null, NOW));
    assert.equal(q.who, 'DEMO-7:worker');
    assert.deepEqual(q.steps, [{ do: 'say', icon: 'q', ms: 4000 }]);
    assert.ok(!JSON.stringify(q).includes('text'));
    const held = only(
      c.fromFeed(
        [ev('input_required', { runKind: 'worker', kind: 'guardrail_approval' })],
        null,
        NOW,
      ),
    );
    assert.deepEqual(held.steps, [
      { do: 'carry', item: 'ticket' },
      { do: 'say', icon: 'lock', ms: 2000 },
    ]);
  });

  it('stamps the reviewed page, and sends it back down the hall when blocked', () => {
    const c = newChoreographer();
    const passed = only(
      c.fromFeed([ev('review_verdict', { verdict: 'approve', outcome: 'passed' })], null, NOW),
    );
    assert.equal(passed.who, 'DEMO-7:reviewer');
    assert.deepEqual(passed.steps, [
      { do: 'carry', item: 'page' },
      { do: 'burst', kind: 'stamp-ok' },
      { do: 'wait', ms: 700 },
    ]);
    for (const payload of [{ outcome: 'blocked' }, { verdict: 'request_changes' }]) {
      const blocked = only(c.fromFeed([ev('review_verdict', payload)], null, NOW));
      assert.deepEqual(blocked.steps.slice(1), [
        { do: 'burst', kind: 'stamp-no' },
        { do: 'wait', ms: 700 },
        { do: 'walk', to: { place: 'hall' } },
      ]);
    }
  });

  it('sets off fireworks over the city when a PR merges', () => {
    const cue = only(
      newChoreographer().fromFeed(
        [ev('pr_merged', { prUrl: 'https://example.com/pr/1' })],
        null,
        NOW,
      ),
    );
    assert.equal(cue.who, null);
    assert.deepEqual(cue.steps, [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }]);
  });

  it('plays nothing for events older than STALE_MS, or kinds it does not animate', () => {
    const c = newChoreographer();
    assert.deepEqual(c.fromFeed([ev('pr_merged', {}, { ts: ago(STALE_MS + 1) })], null, NOW), []);
    for (const kind of ['input_answered', 'lesson_proposed', 'dispatch_paused', 'pr_opened'])
      assert.deepEqual(c.fromFeed([ev(kind)], null, NOW), [], kind);
  });

  it('gives each cue its own increasing id', () => {
    const c = newChoreographer();
    const first = c.fromFeed([ev('pr_merged'), ev('run_failed'), ev('pr_merged')], null, NOW);
    const next = c.fromFeed([ev('pr_merged')], null, NOW);
    assert.deepEqual(
      [...first, ...next].map((q) => q.id),
      [1, 2, 3, 4],
    );
  });
});
