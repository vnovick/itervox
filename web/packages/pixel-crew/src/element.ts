// <itervox-floor>: the Floor as a custom element, for docs, READMEs on the
// web and status pages. Give it `input` (a FloorInput, as a property or as
// JSON in the `input` attribute) and call `play(cues)`; it fits its width,
// draws only while on screen, and carries a small link to itervox.dev.
// defineFloorElement() registers it; the single-file build
// (itervox-floor.js) registers it on load.

import type { FloorInput } from './floor/layout';
import type { FloorCue } from './floor/motion';
import { mountFloor, type FloorView } from './floor/mount';

/** The tag defineFloorElement registers by default. */
export const FLOOR_ELEMENT_TAG = 'itervox-floor';
/** Where the element's credit link points. */
export const FLOOR_CREDIT_HREF = 'https://itervox.dev';

const EMPTY: FloorInput = { slots: 1, local: [], remote: [], help: [], lobby: [] };

const STYLE = `
:host { display: block; position: relative; contain: content; }
:host([hidden]) { display: none; }
.floor { line-height: 0; }
.credit {
  position: absolute; right: 8px; bottom: 6px;
  padding: 2px 6px; border-radius: 6px;
  font: 600 10px/1.4 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  color: rgba(226, 232, 240, 0.78); background: rgba(5, 6, 15, 0.6);
  text-decoration: none;
}
.credit:hover, .credit:focus-visible { color: #fff; }
`;

/**
 * Styles the shadow root. A constructed stylesheet is not an inline style, so
 * a page whose Content-Security-Policy allows no inline styles (a style-src
 * without 'unsafe-inline', as in an editor's webview) still styles the
 * element; a <style> element is the fallback where there are no
 * constructable stylesheets.
 */
function styleShadow(root: ShadowRoot): void {
  if ('adoptedStyleSheets' in root && typeof CSSStyleSheet === 'function') {
    try {
      const sheet = new CSSStyleSheet();
      sheet.replaceSync(STYLE);
      root.adoptedStyleSheets = [sheet];
      return;
    } catch {
      // A CSSStyleSheet that cannot be constructed: the <style> element.
    }
  }
  const style = document.createElement('style');
  style.textContent = STYLE;
  root.prepend(style);
}

/** The element's own API, beyond HTMLElement's. */
export interface FloorElement extends HTMLElement {
  /** Who is where: people walk to their new places when it changes. */
  get input(): FloorInput;
  /** A FloorInput, or its JSON (as React 19 passes the `input` attribute). */
  set input(next: FloorInput | string);
  /** Plays cues (each id once, in id order). */
  play(cues: readonly FloorCue[]): void;
}

/** A FloorInput from the `input` attribute's JSON, or null if it is not one. */
export function parseFloorInput(json: string | null): FloorInput | null {
  if (!json) return null;
  let v: unknown;
  try {
    v = JSON.parse(json);
  } catch {
    return null;
  }
  if (typeof v !== 'object' || v === null || Array.isArray(v)) return null;
  const o = v as Record<string, unknown>;
  const list = <T>(x: unknown): T[] => (Array.isArray(x) ? (x as T[]) : []);
  const out: FloorInput = {
    slots: typeof o.slots === 'number' ? o.slots : 1,
    local: list(o.local),
    remote: list(o.remote),
    help: list(o.help),
    lobby: list(o.lobby),
  };
  if (typeof o.capacity === 'number') out.capacity = o.capacity;
  if (typeof o.more === 'number') out.more = o.more;
  return out;
}

/**
 * Registers the Floor element as `tag` and returns its class; returns the
 * class already registered under `tag` if there is one, and null where
 * there are no custom elements (a server render).
 */
export function defineFloorElement(tag = FLOOR_ELEMENT_TAG): CustomElementConstructor | null {
  if (typeof customElements === 'undefined' || typeof HTMLElement === 'undefined') return null;
  const existing = customElements.get(tag);
  if (existing) return existing;

  class ItervoxFloor extends HTMLElement implements FloorElement {
    static observedAttributes = ['input', 'orientation', 'label'];
    #input: FloorInput = EMPTY;
    #view: FloorView | null = null;
    #host: HTMLDivElement | null = null;

    get input(): FloorInput {
      return this.#input;
    }

    /**
     * A FloorInput, or its JSON: React 19 sets a custom element's known
     * properties directly, so `<itervox-floor input='{…}'>` in JSX arrives
     * here as a string. JSON that is not a FloorInput changes nothing.
     */
    set input(next: FloorInput | string) {
      const value = typeof next === 'string' ? parseFloorInput(next) : next;
      if (!value) return;
      this.#input = value;
      this.#view?.update(value);
    }

    play(cues: readonly FloorCue[]): void {
      this.#view?.play(cues);
    }

    connectedCallback(): void {
      // A value set before the element was defined shadows the accessor.
      if (Object.prototype.hasOwnProperty.call(this, 'input')) {
        const early = (this as { input?: FloorInput | string }).input;
        delete (this as { input?: FloorInput | string }).input;
        if (early) this.input = early;
      }
      if (!this.#host) {
        const root = this.attachShadow({ mode: 'open' });
        const host = document.createElement('div');
        host.className = 'floor';
        const credit = document.createElement('a');
        credit.className = 'credit';
        credit.href = FLOOR_CREDIT_HREF;
        credit.target = '_blank';
        credit.rel = 'noopener';
        credit.textContent = 'itervox.dev';
        credit.title = 'Made with Itervox';
        root.append(host, credit);
        styleShadow(root);
        this.#host = host;
        const fromAttr = parseFloorInput(this.getAttribute('input'));
        if (fromAttr) this.#input = fromAttr;
      }
      this.#mount();
    }

    disconnectedCallback(): void {
      this.#view?.destroy();
      this.#view = null;
    }

    attributeChangedCallback(name: string, old: string | null, value: string | null): void {
      if (old === value) return;
      if (name === 'input') {
        const parsed = parseFloorInput(value);
        if (parsed) this.input = parsed;
        return;
      }
      if (this.#view) this.#mount();
    }

    #mount(): void {
      this.#view?.destroy();
      if (!this.#host) return;
      const o = this.getAttribute('orientation');
      this.#view = mountFloor(this.#host, this.#input, {
        orientation: o === 'portrait' || o === 'landscape' ? o : 'auto',
        label: this.getAttribute('label') ?? undefined,
        onSelect: (identifier) => {
          this.dispatchEvent(
            new CustomEvent('floor-select', {
              detail: { identifier },
              bubbles: true,
              composed: true,
            }),
          );
        },
      });
    }
  }

  customElements.define(tag, ItervoxFloor);
  return ItervoxFloor;
}
