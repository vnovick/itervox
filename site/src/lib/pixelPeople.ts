// Pixel people on the site's own pages: every <canvas data-pixel-person>
// (PixelPerson.astro) becomes an animated person from @itervox/pixel-crew,
// the same sprites the dashboard's crew mode draws. The shared animator
// draws a canvas only while it is on screen and only when its frame
// changes; under reduced motion each person holds one still frame and
// keeps its first state.
//
// data-script ("editing:5200,input:3200,done:2400") cycles the person
// through states, starting data-offset ms in; a [data-state-label] element
// in the same [data-pixel-item] shows the state's name. Hovering the item
// makes the person hop. Bubbles follow the page's theme: paper (white) on
// a dark page, neon (dark, outlined in the icon's colour) on a light one,
// where a white bubble would lose its edge.

import {
  CREW_STATES,
  PERSON_W,
  SPRITE_H,
  SPRITE_W,
  animateAgent,
  crewIdentity,
  type BubbleStyle,
  type CrewState,
  type SpriteSpec,
} from "@itervox/pixel-crew";

interface Step {
  state: CrewState;
  ms: number;
}

const isState = (s: string): s is CrewState => s in CREW_STATES;

/** "editing:5200,input:3200" → steps; unknown states and bad times are skipped. */
export function parseScript(script: string | undefined): Step[] {
  if (!script) return [];
  const steps: Step[] = [];
  for (const part of script.split(",")) {
    const [state, ms] = part.trim().split(":");
    const n = Number(ms);
    if (state && isState(state) && Number.isFinite(n) && n > 0)
      steps.push({ state, ms: n });
  }
  return steps;
}

/** The page's theme: data-theme on the root (landing and docs), else the system's. */
function pageIsDark(): boolean {
  const theme = document.documentElement.dataset.theme;
  if (theme === "dark" || theme === "light") return theme === "dark";
  return (
    typeof matchMedia === "function" &&
    matchMedia("(prefers-color-scheme: dark)").matches
  );
}

let bubbleStyle: BubbleStyle | null = null;
const onStyle = new Set<() => void>();

/** The bubble style for the page's theme, watching theme switches once. */
function currentBubbleStyle(): BubbleStyle {
  if (bubbleStyle) return bubbleStyle;
  bubbleStyle = pageIsDark() ? "paper" : "neon";
  const check = () => {
    const next: BubbleStyle = pageIsDark() ? "paper" : "neon";
    if (next === bubbleStyle) return;
    bubbleStyle = next;
    for (const redraw of onStyle) redraw();
  };
  new MutationObserver(check).observe(document.documentElement, {
    attributes: true,
    attributeFilter: ["data-theme"],
  });
  if (typeof matchMedia === "function")
    matchMedia("(prefers-color-scheme: dark)").addEventListener(
      "change",
      check,
    );
  return bubbleStyle;
}

const reducedMotion = () =>
  typeof matchMedia === "function" &&
  matchMedia("(prefers-reduced-motion: reduce)").matches;

/** Sizes the canvas's bitmap to its CSS box: whole device pixels per sprite pixel. */
function fit(canvas: HTMLCanvasElement, bubble: boolean): void {
  const style = getComputedStyle(canvas);
  const cssPx =
    parseFloat(style.getPropertyValue("--pixel-scale")) ||
    parseFloat(style.getPropertyValue("--pixel-scale-default")) ||
    3;
  const dpr = Math.max(1, Math.round(window.devicePixelRatio || 1));
  const k = Math.max(1, Math.round(cssPx * dpr));
  const w = (bubble ? SPRITE_W : PERSON_W) * k;
  const h = SPRITE_H * k;
  if (canvas.width !== w) canvas.width = w;
  if (canvas.height !== h) canvas.height = h;
}

function mount(canvas: HTMLCanvasElement): void {
  canvas.dataset.mounted = "1";
  const bubble = canvas.dataset.bubble !== "false";
  const identity = crewIdentity(
    canvas.dataset.profile || "default",
    canvas.dataset.backend || "claude",
  );
  const steps = parseScript(canvas.dataset.script);
  const first =
    canvas.dataset.state && isState(canvas.dataset.state)
      ? canvas.dataset.state
      : (steps[0]?.state ?? "idle");
  const item = canvas.closest<HTMLElement>("[data-pixel-item]");
  const label = item?.querySelector<HTMLElement>("[data-state-label]") ?? null;

  let current: CrewState = first;
  let shown: CrewState = first;
  let hovered = false;
  const spec = (state: CrewState): SpriteSpec => ({
    identity,
    state,
    bubble,
    style: currentBubbleStyle(),
  });

  fit(canvas, bubble);
  const handle = animateAgent(canvas, spec(first));
  onStyle.add(() => handle.update(spec(shown)));
  const show = (state: CrewState) => {
    if (state === shown) return;
    shown = state;
    handle.update(spec(state));
  };
  const setState = (state: CrewState) => {
    current = state;
    if (label) label.textContent = CREW_STATES[state].label;
    if (!hovered) show(state);
  };

  // A new CSS size (a breakpoint) needs a new bitmap; update() redraws it.
  if (typeof ResizeObserver === "function") {
    new ResizeObserver(() => {
      const w = canvas.width;
      fit(canvas, bubble);
      if (canvas.width !== w) handle.update(spec(shown));
    }).observe(canvas);
  }

  if (reducedMotion()) return;

  const hoverTarget = item ?? canvas;
  hoverTarget.addEventListener("pointerenter", () => {
    hovered = true;
    show("done");
  });
  hoverTarget.addEventListener("pointerleave", () => {
    hovered = false;
    show(current);
  });

  if (steps.length < 2) return;
  let i = Math.max(
    0,
    steps.findIndex((s) => s.state === first),
  );
  const offset = Math.max(0, Number(canvas.dataset.offset) || 0);
  const next = () => {
    i = (i + 1) % steps.length;
    setState(steps[i].state);
    setTimeout(next, steps[i].ms);
  };
  setTimeout(next, steps[i].ms + offset);
}

/** Mounts every pixel person under `root` that is not mounted yet. */
export function mountPixelPeople(root: ParentNode = document): void {
  for (const canvas of root.querySelectorAll<HTMLCanvasElement>(
    "canvas[data-pixel-person]:not([data-mounted])",
  )) {
    mount(canvas);
  }
}
