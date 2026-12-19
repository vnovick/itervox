import { describe, expect, it, vi, beforeEach } from 'vitest';
import { render } from '@testing-library/react';
import type * as Motion from '../../floor/motion';
import type { FloorCue, FloorMotion } from '../../floor/motion';
import type { FloorInput, FloorLayout } from '../../floor/layout';

const playCue = vi.fn(() => true);
/** The people of each layout the Floor applied (identifier → x), and its width. */
const layouts: Array<Map<string, number>> = [];
const widths: number[] = [];
vi.mock('../../floor/motion', async (importOriginal) => {
  const real = await importOriginal<typeof Motion>();
  return {
    ...real,
    playCue: (...args: unknown[]) => playCue(...(args as [])),
    retarget: (m: FloorMotion, L: FloorLayout) => {
      layouts.push(new Map(L.people.map((p) => [p.identifier, p.x])));
      widths.push(L.w);
      real.retarget(m, L);
    },
  };
});

const { Floor } = await import('../Floor');

const input: FloorInput = {
  slots: 2,
  local: [{ identifier: 'A-1', profile: 'default', backend: 'claude', state: 'running' }],
  remote: [],
  help: [],
  lobby: [],
};
const cue = (id: number): FloorCue => ({ id, who: 'A-1', steps: [{ do: 'wait', ms: 100 }] });
const played = () => playCue.mock.calls.map((c) => (c as unknown as [unknown, FloorCue])[1].id);

function reduce(on: boolean) {
  vi.stubGlobal('matchMedia', (q: string) => ({
    matches: on && q.includes('reduce'),
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
  }));
}

describe('Floor cues', () => {
  beforeEach(() => {
    playCue.mockClear();
    reduce(false);
  });

  it('plays each new cue once, in id order, and not the ones there at mount', () => {
    const { rerender } = render(<Floor input={input} cues={[cue(1)]} />);
    expect(played()).toEqual([]);
    rerender(<Floor input={input} cues={[cue(1), cue(3), cue(2)]} />);
    expect(played()).toEqual([2, 3]);
    rerender(<Floor input={input} cues={[cue(1), cue(3), cue(2)]} />);
    expect(played()).toEqual([2, 3]);
    rerender(<Floor input={input} cues={[cue(4)]} />);
    expect(played()).toEqual([2, 3, 4]);
  });

  it('skips cues under reduced motion, and does not play them later', () => {
    reduce(true);
    const { rerender } = render(<Floor input={input} cues={[]} />);
    rerender(<Floor input={input} cues={[cue(1)]} />);
    expect(played()).toEqual([]);
    reduce(false);
    rerender(<Floor input={input} cues={[cue(1), cue(2)]} />);
    expect(played()).toEqual([2]);
  });

  it('keeps people at their desks when someone else leaves', () => {
    const three: FloorInput = {
      ...input,
      slots: 3,
      local: ['A-1', 'A-2', 'A-3'].map((identifier) => ({
        identifier,
        profile: 'default',
        backend: 'claude',
        state: 'running' as const,
      })),
    };
    layouts.length = 0;
    const { rerender } = render(<Floor input={three} cues={[]} />);
    const before = layouts[layouts.length - 1];
    rerender(<Floor input={{ ...three, local: three.local.slice(1) }} cues={[]} />);
    const after = layouts[layouts.length - 1];
    expect([...after.keys()]).toEqual(['A-2', 'A-3']);
    expect(after.get('A-2')).toBe(before.get('A-2'));
    expect(after.get('A-3')).toBe(before.get('A-3'));
  });

  it('keeps its zoom when someone joins the lobby (it only shrinks when the floor no longer fits)', () => {
    // 1400 px wide: the old rule zoomed 3x with three in the lobby, 2x with four.
    const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1400);
    const who = (n: number) =>
      Array.from({ length: n }, (_, i) => ({
        identifier: `L-${String(i)}`,
        profile: 'default',
        backend: 'claude',
        state: 'queued' as const,
      }));
    const at = (lobby: number, help = 2): FloorInput => ({
      slots: 2,
      local: [],
      remote: [],
      help: who(help).map((a) => ({
        ...a,
        identifier: `H-${a.identifier}`,
        state: 'input' as const,
      })),
      lobby: who(lobby),
    });
    widths.length = 0;
    const { rerender } = render(<Floor input={at(3)} cues={[]} />);
    const before = widths[widths.length - 1];
    rerender(<Floor input={at(4)} cues={[]} />);
    expect(widths[widths.length - 1]).toBe(before);
    // Six at the help desk and six in the lobby no longer fit at that zoom: now it shrinks.
    rerender(<Floor input={at(6, 6)} cues={[]} />);
    expect(widths[widths.length - 1]).toBeGreaterThan(before);
    width.mockRestore();
  });

  it('leaves room for arrivals at the cost of one zoom step at most', () => {
    vi.stubGlobal('devicePixelRatio', 2);
    const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1150);
    const one = (identifier: string, state: 'input' | 'queued') => ({
      identifier,
      profile: 'default',
      backend: 'claude',
      state,
    });
    widths.length = 0;
    render(
      <Floor
        input={{
          slots: 2,
          local: [],
          remote: [],
          help: [one('H-1', 'input')],
          lobby: [one('L-1', 'queued'), one('L-2', 'queued')],
        }}
        cues={[]}
      />,
    );
    // 2300 device px: the floor fits at 6, with room for arrivals at 4; it takes 5.
    expect(widths[widths.length - 1]).toBe(2300 / 5);
    width.mockRestore();
    vi.unstubAllGlobals();
  });
});
