// handoff.ts: what a window leaves for the window it opens (its known
// fields only: never a token, whatever it is given), taken once, by its
// folder only, and only before it expires; malformed entries are dropped;
// the connection a window keeps lasts CONNECTION_MS.

import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  CONNECTION_MS,
  HANDOFFS_KEY,
  HANDOFF_MS,
  keepConnection,
  leaveHandoff,
  readConnection,
  readHandoffs,
  readKept,
  takeHandoff,
  type Handoff,
  type HandoffStorage,
} from '../handoff';

const memory = (): HandoffStorage & { map: Map<string, unknown> } => {
  const map = new Map<string, unknown>();
  return {
    map,
    get: <T>(k: string) => map.get(k) as T | undefined,
    update: async (k: string, v: unknown) => {
      if (v === undefined) map.delete(k);
      else map.set(k, JSON.parse(JSON.stringify(v)) as unknown);
    },
  };
};

const NOW = Date.parse('2026-12-18T12:00:00Z');

describe('handoffs', () => {
  it('is taken once, by the folder it was left for', async () => {
    const g = memory();
    // Whatever else it is given (a found daemon carries its token), only its own fields are written.
    const given = {
      target: '/ws/worktrees/ENG-42',
      base: 'http://127.0.0.1:8090',
      workflow: '/work/app/WORKFLOW.md',
      source: 'file:///work/app',
      identifier: 'ENG-42',
      token: 'secret-token-0123456789abcdef',
      tokenFrom: 'stored',
    } as Omit<Handoff, 'expires'>;
    await leaveHandoff(g, given, NOW);
    const written = JSON.stringify(g.map.get(HANDOFFS_KEY));
    assert.ok(!written.includes('secret-token'), 'no token');
    assert.ok(!written.toLowerCase().includes('token'), 'no field about one');
    assert.equal(await takeHandoff(g, '/ws/worktrees/ENG-9', NOW + 1000), undefined);
    const h = await takeHandoff(g, '/ws/worktrees/ENG-42/', NOW + 1000);
    assert.deepEqual(h, {
      base: 'http://127.0.0.1:8090',
      source: 'file:///work/app',
      workflow: '/work/app/WORKFLOW.md',
      target: '/ws/worktrees/ENG-42',
      identifier: 'ENG-42',
      expires: NOW + HANDOFF_MS,
    });
    assert.equal(await takeHandoff(g, '/ws/worktrees/ENG-42', NOW + 2000), undefined);
    assert.equal(g.map.has(HANDOFFS_KEY), false);
  });

  it('expires, and a newer one for the same folder replaces the older', async () => {
    const g = memory();
    const h = { target: '/ws/a', base: 'http://127.0.0.1:8090', source: 'file:///p' };
    await leaveHandoff(g, { ...h, identifier: 'A-1' }, NOW);
    await leaveHandoff(g, { ...h, identifier: 'A-2' }, NOW + 10);
    assert.deepEqual(
      readHandoffs(g.map.get(HANDOFFS_KEY), NOW + 20).map((x) => x.identifier),
      ['A-2'],
    );
    assert.equal(await takeHandoff(g, '/ws/a', NOW + 10 + HANDOFF_MS), undefined);
  });

  it('drops what is not a handoff', () => {
    const ok = {
      target: '/ws/a',
      base: 'http://127.0.0.1:8090',
      source: 'file:///p',
      expires: NOW + 1000,
    };
    const rows = readHandoffs(
      [
        ok,
        { ...ok, target: 'relative' },
        { ...ok, base: 'file:///etc' },
        { ...ok, base: 'http://127.0.0.1:8090/' },
        { ...ok, source: '' },
        { ...ok, expires: 'soon' },
        { ...ok, expires: NOW + HANDOFF_MS * 10 },
        { ...ok, identifier: 'not an id' },
        null,
      ],
      NOW,
    );
    assert.equal(rows.length, 2);
    assert.equal(rows[1].identifier, undefined, 'a bad identifier is dropped, the rest kept');
    assert.deepEqual(readHandoffs('nope', NOW), []);
    assert.equal(
      readConnection({ base: 'http://127.0.0.1:8090', source: 'file:///p' })?.base,
      'http://127.0.0.1:8090',
    );
    assert.equal(readConnection({ base: 'http://127.0.0.1:8090', source: 1 }), null);
  });

  it('keeps a connection for CONNECTION_MS, its own fields only', () => {
    const c = keepConnection(
      {
        base: 'http://127.0.0.1:8090',
        workflow: '/work/app/WORKFLOW.md',
        source: 'file:///work/app',
        ...({ token: 'secret-token-0123456789abcdef' } as object),
      },
      NOW,
    );
    assert.deepEqual(c, {
      base: 'http://127.0.0.1:8090',
      source: 'file:///work/app',
      workflow: '/work/app/WORKFLOW.md',
      until: NOW + CONNECTION_MS,
    });
    assert.deepEqual(readKept(c, NOW + 1000), c);
    assert.equal(readKept(c, NOW + CONNECTION_MS), null, 'over');
    assert.equal(readKept({ ...c, until: NOW + CONNECTION_MS * 2 }, NOW), null, 'too far off');
    const { until: _until, ...older } = c;
    assert.equal(readKept(older, NOW), null, 'kept by an older version: no end');
  });
});
