import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type * as Motion from '../floor/motion';
import type { FloorCue } from '../floor/motion';
import type { FloorInput } from '../floor/layout';

const playCue = vi.fn(() => true);
vi.mock('../floor/motion', async (importOriginal) => ({
  ...(await importOriginal<typeof Motion>()),
  playCue: (...args: unknown[]) => playCue(...(args as [])),
}));

const { FLOOR_CREDIT_HREF, defineFloorElement, parseFloorInput } = await import('../element');

const input = (ids: string[]): FloorInput => ({
  slots: 3,
  local: ids.map((identifier) => ({
    identifier,
    profile: 'default',
    backend: 'claude',
    state: 'running',
  })),
  remote: [],
  help: [],
  lobby: [],
});

interface Floor extends HTMLElement {
  input: FloorInput;
  play(cues: readonly FloorCue[]): void;
}

let n = 0;
/** A fresh tag per test: a custom element name can be defined only once. */
const tag = () => `test-floor-${String(++n)}`;
const label = (el: Element) =>
  el.shadowRoot?.querySelector('canvas[role="img"]')?.getAttribute('aria-label');

describe('<itervox-floor>', () => {
  beforeEach(() => {
    playCue.mockClear();
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
    }));
  });
  afterEach(() => {
    document.body.replaceChildren();
    vi.unstubAllGlobals();
  });

  it('registers once and returns the same class after', () => {
    const t = tag();
    const first = defineFloorElement(t);
    expect(first).not.toBeNull();
    expect(defineFloorElement(t)).toBe(first);
    expect(customElements.get(t)).toBe(first);
  });

  it('draws the floor from its input attribute, with a link to itervox.dev', () => {
    const t = tag();
    defineFloorElement(t);
    const el = document.createElement(t);
    el.setAttribute('input', JSON.stringify(input(['A-1', 'A-2'])));
    document.body.append(el);
    expect(el.shadowRoot?.querySelectorAll('canvas')).toHaveLength(2);
    expect(label(el)).toBe('The floor: 2 agents.');
    const credit = el.shadowRoot?.querySelector('a.credit');
    expect(credit?.getAttribute('href')).toBe(FLOOR_CREDIT_HREF);
    expect(credit?.textContent).toBe('itervox.dev');
  });

  it('follows its input property and plays cues', () => {
    const t = tag();
    defineFloorElement(t);
    const el = document.createElement(t) as Floor;
    document.body.append(el);
    el.input = input(['A-1', 'A-2', 'A-3']);
    expect(label(el)).toBe('The floor: 3 agents.');
    el.play([{ id: 1, who: 'A-1', steps: [{ do: 'wait', ms: 10 }] }]);
    expect(playCue).toHaveBeenCalledTimes(1);
  });

  it('keeps an input set before the element was defined', () => {
    const t = tag();
    const el = document.createElement(t) as Floor;
    el.input = input(['A-1']);
    document.body.append(el);
    defineFloorElement(t);
    expect(label(el)).toBe('The floor: 1 agent.');
    expect(Object.prototype.hasOwnProperty.call(el, 'input')).toBe(false);
  });

  it('stops drawing when taken off the page, and comes back when put back', () => {
    const t = tag();
    defineFloorElement(t);
    const el = document.createElement(t) as Floor;
    el.input = input(['A-1']);
    document.body.append(el);
    el.remove();
    expect(el.shadowRoot?.querySelectorAll('canvas')).toHaveLength(0);
    document.body.append(el);
    expect(el.shadowRoot?.querySelectorAll('canvas')).toHaveLength(2);
  });
});

describe('parseFloorInput', () => {
  it('reads a FloorInput, filling what is missing', () => {
    expect(parseFloorInput('{"slots":4,"local":[{"identifier":"A-1"}],"more":2}')).toEqual({
      slots: 4,
      local: [{ identifier: 'A-1' }],
      remote: [],
      help: [],
      lobby: [],
      more: 2,
    });
  });

  it('refuses what is not a JSON object', () => {
    for (const bad of [null, '', 'not json', '[1,2]', '"text"', '3'])
      expect(parseFloorInput(bad)).toBeNull();
  });
});
