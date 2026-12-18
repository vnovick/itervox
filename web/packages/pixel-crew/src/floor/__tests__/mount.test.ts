import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type * as Motion from '../motion';
import type { FloorCue, FloorMotion, Placed } from '../motion';
import type { FloorAgent, FloorInput, FloorLayout } from '../layout';

const playCue = vi.fn(() => true);
/** Each layout the mount applied: identifier → x. */
const layouts: Array<Map<string, number>> = [];
vi.mock('../motion', async (importOriginal) => {
  const real = await importOriginal<typeof Motion>();
  return {
    ...real,
    playCue: (...args: unknown[]) => playCue(...(args as [])),
    retarget: (m: FloorMotion, L: FloorLayout) => {
      layouts.push(new Map(L.people.map((p) => [p.identifier, p.x])));
      real.retarget(m, L);
    },
  };
});

const { mountFloor, orientationFor, personAt } = await import('../mount');

const agent = (identifier: string): FloorAgent => ({
  identifier,
  profile: 'default',
  backend: 'claude',
  state: 'running',
});
const input = (ids: string[]): FloorInput => ({
  slots: 3,
  local: ids.map(agent),
  remote: [],
  help: [],
  lobby: [],
});
const cue = (id: number): FloorCue => ({ id, who: 'A-1', steps: [{ do: 'wait', ms: 100 }] });
const played = () => playCue.mock.calls.map((c) => (c as unknown as [unknown, FloorCue])[1].id);

function reduce(on: boolean) {
  vi.stubGlobal('matchMedia', (q: string) => ({
    matches: on && q.includes('reduce'),
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
  }));
}

describe('mountFloor', () => {
  let host: HTMLElement;
  beforeEach(() => {
    playCue.mockClear();
    layouts.length = 0;
    reduce(false);
    host = document.createElement('div');
    document.body.append(host);
  });
  afterEach(() => {
    host.remove();
    vi.unstubAllGlobals();
  });

  it('adds the background, the floor and the overlay to the host, and removes them', () => {
    const view = mountFloor(host, input(['A-1', 'A-2']), { label: 'Two agents' });
    const canvases = host.querySelectorAll('canvas');
    expect(canvases).toHaveLength(2);
    expect(canvases[0].getAttribute('aria-hidden')).toBe('true');
    expect(canvases[1].getAttribute('role')).toBe('img');
    expect(canvases[1].getAttribute('aria-label')).toBe('Two agents');
    expect(canvases[1].dataset.orientation).toBe('landscape');
    view.destroy();
    expect(host.children).toHaveLength(0);
  });

  it('says how many agents are on the floor when given no label', () => {
    mountFloor(host, input(['A-1', 'A-2', 'A-3']));
    expect(host.querySelector('canvas[role="img"]')?.getAttribute('aria-label')).toBe(
      'The floor: 3 agents.',
    );
  });

  it('keeps people at their desks when someone else leaves', () => {
    const view = mountFloor(host, input(['A-1', 'A-2', 'A-3']));
    const before = layouts[layouts.length - 1];
    view.update(input(['A-2', 'A-3']));
    const after = layouts[layouts.length - 1];
    expect([...after.keys()]).toEqual(['A-2', 'A-3']);
    expect(after.get('A-2')).toBe(before.get('A-2'));
    expect(after.get('A-3')).toBe(before.get('A-3'));
  });

  it('plays each cue once, in id order', () => {
    const view = mountFloor(host, input(['A-1']));
    view.play([cue(3), cue(1)]);
    view.play([cue(1), cue(3), cue(2)]);
    view.play([cue(4)]);
    expect(played()).toEqual([1, 3, 4]);
  });

  it('skips cues under reduced motion, and does not play them later', () => {
    reduce(true);
    const view = mountFloor(host, input(['A-1']));
    view.play([cue(1)]);
    reduce(false);
    view.play([cue(1), cue(2)]);
    expect(played()).toEqual([2]);
  });
});

describe('orientationFor', () => {
  it('is portrait under 600 CSS pixels wide unless told otherwise', () => {
    expect(orientationFor('auto', 599)).toBe('portrait');
    expect(orientationFor(undefined, 600)).toBe('landscape');
    expect(orientationFor('auto', 0)).toBe('landscape');
    expect(orientationFor('landscape', 320)).toBe('landscape');
    expect(orientationFor('portrait', 1200)).toBe('portrait');
  });
});

describe('personAt', () => {
  const layout = { w: 100, h: 50 } as FloorLayout;
  const at = (identifier: string, x: number, y: number, alpha = 1): Placed => ({
    p: { ...agent(identifier), title: identifier, x, y, seated: false },
    x,
    y,
    walking: false,
    seated: false,
    alpha,
    carry: null,
    say: null,
  });
  const rect = { left: 10, top: 20, width: 200, height: 100 };

  it('finds the person under the pointer, scaling from CSS pixels to floor pixels', () => {
    // Floor (20, 10) is client (10 + 40, 20 + 20).
    expect(personAt([at('A-1', 20, 10)], layout, rect, 50, 40)?.identifier).toBe('A-1');
    expect(personAt([at('A-1', 60, 10)], layout, rect, 50, 40)).toBeNull();
  });

  it('ignores someone fading out at the elevator', () => {
    expect(personAt([at('A-1', 20, 10, 0.5)], layout, rect, 50, 40)).toBeNull();
  });
});
