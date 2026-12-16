import { useEffect, useMemo, useRef, useState } from 'react';
import { useShallow } from 'zustand/react/shallow';
import { useItervoxStore } from '../../../store/itervoxStore';
import type { TrackerIssue } from '../../../types/schemas';
import { selectCrewSnap } from '../../../components/itervox/pixel/crewState';
import { CREW_STATES, PERSON_W } from '../../../components/itervox/pixel/sprite';
import { reducedMotion } from '../../../components/itervox/pixel/useCrewFrame';
import { computeFloorLayout } from './floor/floorLayout';
import { drawScene, type Placed } from './floor/floorScene';
import { moving, newMotion, retarget, step } from './floor/floorMotion';

// Crew mode's Floor view: the fleet as a night-shift office in a neon city.
// One desk per agent slot in the local room, a room per SSH host, the help
// desk for questions and held pushes, the lobby for queued, retrying,
// plan-held and paused issues. People walk when their state changes and
// come and go by the elevator. Click a person (or the list under the floor)
// to open the issue.

const FRAME_MS = 33;

export function FloorView({
  issues,
  onSelect,
}: {
  issues: TrackerIssue[];
  onSelect: (identifier: string) => void;
}) {
  const snap = useItervoxStore(useShallow(selectCrewSnap));
  const crew = snap.loaded ? snap : null;
  const [boxW, setBoxW] = useState(0);
  const base = useMemo(() => computeFloorLayout(issues, crew), [issues, crew]);
  const scale = boxW > 0 ? Math.max(1, Math.min(4, Math.floor(boxW / base.w))) : 3;
  const layout = useMemo(
    () => (boxW > 0 ? computeFloorLayout(issues, crew, boxW / scale) : base),
    [issues, crew, boxW, scale, base],
  );
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const motion = useRef(newMotion());
  const placed = useRef<Placed[]>([]);
  const [focus, setFocus] = useState<string | null>(null);

  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const fit = () => {
      setBoxW(el.clientWidth - 16); // p-2 on both sides
    };
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => {
      ro.disconnect();
    };
  }, []);

  useEffect(() => {
    retarget(motion.current, layout);
  }, [layout]);

  useEffect(() => {
    const ctx = canvas.current?.getContext('2d');
    if (!ctx) return;
    ctx.imageSmoothingEnabled = false;
    const still = reducedMotion();
    const paint = (t: number, dt: number) => {
      placed.current = step(motion.current, dt);
      drawScene(ctx, layout, scale, t, placed.current, focus);
    };
    if (still) {
      // No walking, no ambience: everyone at their spot, one frame.
      paint(0, 1e9);
      return;
    }
    let raf = 0;
    let last = performance.now();
    let painted = 0;
    const loop = (now: number) => {
      raf = requestAnimationFrame(loop);
      if (document.hidden || now - painted < FRAME_MS) return;
      const dt = Math.min(100, now - last);
      last = now;
      painted = now;
      paint(now, moving(motion.current) ? dt : 0);
    };
    raf = requestAnimationFrame(loop);
    return () => {
      cancelAnimationFrame(raf);
    };
  }, [layout, scale, focus]);

  const hit = (e: React.MouseEvent<HTMLCanvasElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const x = ((e.clientX - rect.left) / rect.width) * layout.w;
    const y = ((e.clientY - rect.top) / rect.height) * layout.h;
    return placed.current.find(
      (pl) =>
        pl.alpha === 1 && x >= pl.x - 2 && x <= pl.x + PERSON_W && y >= pl.y - 8 && y <= pl.y + 26,
    )?.p;
  };

  return (
    <div className="flex flex-col gap-3" data-testid="floor-view">
      <div ref={box} className="overflow-x-auto rounded-[var(--radius-lg,14px)] bg-[#05060f] p-2">
        <canvas
          ref={canvas}
          width={layout.w * scale}
          height={layout.h * scale}
          style={{ width: layout.w * scale, height: layout.h * scale, imageRendering: 'pixelated' }}
          className="block cursor-pointer"
          role="img"
          aria-label={`The floor: ${String(layout.people.length)} agents. The list below opens each issue.`}
          onClick={(e) => {
            const p = hit(e);
            if (p) onSelect(p.identifier);
          }}
          onMouseMove={(e) => {
            setFocus(hit(e)?.identifier ?? null);
          }}
          onMouseLeave={() => {
            setFocus(null);
          }}
        />
      </div>
      <ul className="flex flex-wrap gap-1.5" aria-label="On the floor">
        {layout.people.map((p) => (
          <li key={p.identifier}>
            <button
              type="button"
              className="glass-chip text-theme-text-secondary hover:text-theme-text inline-flex min-h-8 items-center gap-1.5 px-2.5 text-xs"
              onClick={() => {
                onSelect(p.identifier);
              }}
              onFocus={() => {
                setFocus(p.identifier);
              }}
              onBlur={() => {
                setFocus(null);
              }}
            >
              <span className="font-mono">{p.identifier}</span>
              <span className="text-theme-muted">{CREW_STATES[p.state].label}</span>
            </button>
          </li>
        ))}
        {layout.more > 0 && (
          <li className="text-theme-muted self-center text-xs">+{String(layout.more)} more</li>
        )}
      </ul>
    </div>
  );
}
