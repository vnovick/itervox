import { useEffect, useMemo, useRef, useState, type MouseEvent } from 'react';
import { onSceneFrame, reducedMotion } from '../clock';
import { computeFloorLayout, type FloorInput, type FloorOrientation } from '../floor/layout';
import { newMotion, retarget, step, type Placed } from '../floor/motion';
import { drawBackground, drawForeground, newSceneCache } from '../floor/scene';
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
}

const PORTRAIT_BELOW = 600;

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
  input,
  onSelect,
  onHover,
  focus = null,
  orientation = 'auto',
  className = '',
  label,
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

  const orient: FloorOrientation =
    orientation === 'auto'
      ? boxW > 0 && boxW < PORTRAIT_BELOW
        ? 'portrait'
        : 'landscape'
      : orientation;
  const base = useMemo(() => computeFloorLayout(input, 0, orient), [input, orient]);
  // Device pixels per floor pixel: a whole number, so every pixel is sharp.
  const dev =
    boxW > 0
      ? Math.max(1, Math.min(Math.round(4 * dpr), Math.floor((boxW * dpr) / base.w)))
      : Math.round(3 * dpr);
  const layout = useMemo(
    () => (boxW > 0 ? computeFloorLayout(input, (boxW * dpr) / dev, orient) : base),
    [input, boxW, dpr, dev, orient, base],
  );

  const motion = useRef(newMotion());
  const cache = useRef(newSceneCache());
  const placed = useRef<Placed[]>([]);
  const latest = useRef({ layout, dev, focus });
  useEffect(() => {
    latest.current = { layout, dev, focus };
  });

  useEffect(() => {
    retarget(motion.current, layout);
  }, [layout]);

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
      placed.current = step(motion.current, dt);
      drawBackground(bgCtx, L, s, now, cache.current);
      drawForeground(ctx, L, s, now, placed.current, f, cache.current);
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
