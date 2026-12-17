// One IntersectionObserver for every avatar and scene: off-screen canvases
// are not redrawn. Without IntersectionObserver everything counts as
// visible.

type Callback = (visible: boolean) => void;

const callbacks = new Map<Element, Callback>();
let observer: IntersectionObserver | null = null;

function shared(): IntersectionObserver | null {
  if (observer) return observer;
  if (typeof IntersectionObserver === 'undefined') return null;
  observer = new IntersectionObserver(
    (entries) => {
      for (const e of entries) callbacks.get(e.target)?.(e.isIntersecting);
    },
    // A little margin so a person scrolled into view is already drawn.
    { rootMargin: '64px' },
  );
  return observer;
}

/** Tells `cb` whenever `el` enters or leaves the viewport; returns the stop. */
export function observeVisibility(el: Element, cb: Callback): () => void {
  const io = shared();
  if (!io) {
    cb(true);
    return () => undefined;
  }
  callbacks.set(el, cb);
  io.observe(el);
  return () => {
    callbacks.delete(el);
    io.unobserve(el);
  };
}
