import { useEffect, useMemo, useRef, useState, type MouseEvent } from 'react';
import { onSceneFrame, reducedMotion } from '../clock';
import { newEffects } from '../floor/effects';
import {
  computeFloorLayout,
  keepDesks,
  type FloorInput,
  type FloorOrientation,
} from '../floor/layout';
import {
  collapse,
  newMotion,
  playCue,
  retarget,
  step,
  type FloorCue,
  type Placed,
} from '../floor/motion';
import { drawBackground, drawForeground, newSceneCache } from '../floor/scene';
import { nextZoom, type Zoom } from '../floor/zoom';
import { PERSON_W } from '../sprite';
import { observeVisibility } from '../visible';

export interface FloorProps {
  input: FloorInput;
  /** A person was clicked. */
  onSelect?: (identifier: string) => void;
  /** The person under the pointer changed (null: nobody). */
  onHover?: (identifier: string | null) => void;
  /** Highlight this person's label (e.g. from a list beside the floor). */
  focus?: string | null;
  /** 'auto' (default) is portrait under 600 CSS pixels wide, else landscape. */
  orientation?: 'auto' | FloorOrientation;
  className?: string;
  /** Accessible description of the canvas. */
  label?: string;
  /**
   * Short animations (motion.ts cues). Each id plays once, in id order;
   * the ones already there when the floor mounts do not. While the floor is
   * off screen, and under reduced motion, they are skipped.
   */
  cues?: readonly FloorCue[];
}

const PORTRAIT_BELOW = 600;
/** A longer gap between two frames means the floor was hidden: the backlog collapses. */
const BACKLOG_MS = 1500;

const OVERLAY = {
  position: 'absolute',
  inset: 0,
  pointerEvents: 'none',
  background: [
    'linear-gradient(to bottom, transparent 55%, rgba(124, 58, 237, 0.09))',
    'repeating-linear-gradient(to bottom, rgba(0, 0, 0, 0.13) 0, rgba(0, 0, 0, 0.13) 1px, transparent 1px, transparent 3px)',
    'radial-gradient(ellipse at center, transparent 45%, rgba(0, 0, 0, 0.62) 100%)',
  ].join(', '),
} as const;

function devicePixelRatio(): number {
  return typeof window === 'undefined' ? 1 : Math.max(1, window.devicePixelRatio || 1);
}

/**
 * The Floor: the office drawn from `input`, people walking when it changes.
 * It fits its container's width at a whole number of device pixels per
 * pixel (sharp on any screen), redraws up to 30 times a second through the
 * shared clock, and stops drawing while off screen or hidden. Under reduced
 * motion it is one still frame with everyone in place.
 */
export function Floor({
  input: given,
  onSelect,
  onHover,
  focus = null,
  orientation = 'auto',
  className = '',
  label,
  cues,
}: FloorProps) {
  const box = useRef<HTMLDivElement>(null);
  const bg = useRef<HTMLCanvasElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const [boxW, setBoxW] = useState(0);
  const [visible, setVisible] = useState(true);
  const dpr = devicePixelRatio();

  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const fit = () => {
      setBoxW(el.clientWidth);
    };
    fit();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => {
      ro.disconnect();
    };
  }, []);

  // People keep their desk when someone else leaves: the assignment is
  // state, adjusted while rendering when the desks given change.
  const [desks, setDesks] = useState(() => ({
    local: given.local,
    slots: given.slots,
    kept: keepDesks(new Map(), given.local, given.slots),
  }));
  let kept = desks.kept;
  if (desks.local !== given.local || desks.slots !== given.slots) {
    kept = keepDesks(desks.kept.desks, given.local, given.slots);
    setDesks({ local: given.local, slots: given.slots, kept });
  }
  const input = useMemo(() => ({ ...given, local: kept.local }), [given, kept]);

  const orient: FloorOrientation =
    orientation === 'auto'
      ? boxW > 0 && boxW < PORTRAIT_BELOW
        ? 'portrait'
        : 'landscape'
      : orientation;
  const base = useMemo(() => computeFloorLayout(input, 0, orient), [input, orient]);
  // Device pixels per floor pixel (floor/zoom.ts): state, adjusted while
  // rendering, so it can stay put while people come and go.
  const [zoom, setZoom] = useState<Zoom | null>(null);
  const z = nextZoom(zoom, input, boxW, dpr, orient);
  if (z !== zoom) setZoom(z);
  const dev = z.dev > 0 ? z.dev : Math.round(3 * dpr);
  const layout = useMemo(
    () => (boxW > 0 ? computeFloorLayout(input, (boxW * dpr) / dev, orient) : base),
    [input, boxW, dpr, dev, orient, base],
  );

  const motion = useRef(newMotion());
  const fx = useRef(newEffects());
  const cache = useRef(newSceneCache());
  /** The newest cue id handled (played or skipped); null until mounted. */
  const played = useRef<number | null>(null);
  const lastNow = useRef<number | null>(null);
  const placed = useRef<Placed[]>([]);
  const latest = useRef({ layout, dev, focus });
  useEffect(() => {
    latest.current = { layout, dev, focus };
  });

  useEffect(() => {
    retarget(motion.current, layout);
  }, [layout]);

  // After the layout above, so a cue can name someone who just arrived.
  useEffect(() => {
    const list = cues ?? [];
    if (played.current === null) {
      played.current = list.reduce((m, c) => Math.max(m, c.id), -Infinity);
      return;
    }
    const seen = played.current;
    const fresh = list.filter((c) => c.id > seen).sort((a, b) => a.id - b.id);
    if (fresh.length === 0) return;
    played.current = fresh[fresh.length - 1].id;
    if (!visible || reducedMotion()) return;
    const now = performance.now();
    for (const c of fresh) playCue(motion.current, c, fx.current, now);
  }, [cues, visible]);

  useEffect(() => {
    const el = canvas.current;
    if (!el) return;
    return observeVisibility(el, setVisible);
  }, []);

  useEffect(() => {
    const ctx = canvas.current?.getContext('2d');
    const bgCtx = bg.current?.getContext('2d');
    if (!ctx || !bgCtx) return;
    // The canvases were just resized (or are new): the background redraws.
    cache.current.bgKey = '';
    const paint = (now: number, dt: number) => {
      const { layout: L, dev: s, focus: f } = latest.current;
      // Back from a hidden tab or from off screen: jump to the end state.
      if (lastNow.current !== null && now - lastNow.current > BACKLOG_MS)
        collapse(motion.current, fx.current);
      lastNow.current = now;
      placed.current = step(motion.current, dt, { fx: fx.current, now });
      drawBackground(bgCtx, L, s, now, cache.current);
      drawForeground(ctx, L, s, now, placed.current, f, cache.current, fx.current);
    };
    if (reducedMotion()) {
      paint(0, 1e9);
      return;
    }
    // Draw now (a resize or new input shows at once), then on the clock
    // while on screen.
    paint(performance.now(), 0);
    if (!visible) return;
    return onSceneFrame(paint);
  }, [layout, dev, focus, visible]);

  const hit = (e: MouseEvent<HTMLCanvasElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const x = ((e.clientX - rect.left) / rect.width) * layout.w;
    const y = ((e.clientY - rect.top) / rect.height) * layout.h;
    return placed.current.find(
      (pl) =>
        pl.alpha === 1 && x >= pl.x - 2 && x <= pl.x + PERSON_W && y >= pl.y - 8 && y <= pl.y + 26,
    )?.p;
  };

  const cssW = (layout.w * dev) / dpr;
  const cssH = (layout.h * dev) / dpr;
  return (
    <div ref={box} className={className} style={{ overflowX: 'auto' }} data-testid="pixel-floor">
      <div style={{ position: 'relative', width: cssW, height: cssH }}>
        {/* The still background: redrawn only when rooms or windows change. */}
        <canvas
          ref={bg}
          aria-hidden="true"
          width={layout.w * dev}
          height={layout.h * dev}
          style={{
            position: 'absolute',
            inset: 0,
            width: cssW,
            height: cssH,
            imageRendering: 'pixelated',
          }}
        />
        <canvas
          ref={canvas}
          width={layout.w * dev}
          height={layout.h * dev}
          style={{
            position: 'relative',
            display: 'block',
            width: cssW,
            height: cssH,
            imageRendering: 'pixelated',
            cursor: onSelect ? 'pointer' : 'default',
          }}
          role="img"
          aria-label={label ?? `The floor: ${String(layout.people.length)} agents.`}
          data-orientation={layout.orientation}
          onClick={(e) => {
            const p = hit(e);
            if (p) onSelect?.(p.identifier);
          }}
          onMouseMove={(e) => {
            onHover?.(hit(e)?.identifier ?? null);
          }}
          onMouseLeave={() => {
            onHover?.(null);
          }}
        />
        {/* Fog, scanlines and vignette: composited by the browser, not drawn. */}
        <div aria-hidden="true" style={OVERLAY} />
      </div>
    </div>
  );
}
