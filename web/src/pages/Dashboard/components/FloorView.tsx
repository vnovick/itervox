import { useEffect, useMemo, useRef, useState } from 'react';
import { useShallow } from 'zustand/react/shallow';
import { useItervoxStore } from '../../../store/itervoxStore';
import type { TrackerIssue } from '../../../types/schemas';
import {
  crewBackendFor,
  crewStateFor,
  selectCrewSnap,
} from '../../../components/itervox/pixel/crewState';
import {
  CREW_STATES,
  PERSON_W,
  SPRITE_W,
  crewIdentity,
  crewSprite,
  paintGrid,
  type CrewState,
} from '../../../components/itervox/pixel/sprite';
import { useCrewFrame } from '../../../components/itervox/pixel/useCrewFrame';

// Crew mode's Floor view: the fleet as an office, built from the snapshot.
// One desk per agent slot in the local room, a room per SSH host with its
// running agents, the help desk for questions and held pushes, the lobby
// for queued, retrying, plan-held and paused issues. Click a person (or the
// list under the floor) to open the issue.

const DESK_W = 36;
const MAX_LOCAL = 8;
const MAX_ROW = 6;

interface Person {
  identifier: string;
  title: string;
  profile: string;
  backend: string;
  state: CrewState;
  x: number;
  y: number;
  desk: boolean;
}
interface Room {
  name: string;
  x: number;
  y: number;
  w: number;
  h: number;
  tone: [string, string];
}
interface Layout {
  w: number;
  h: number;
  rooms: Room[];
  desks: { x: number; y: number; on: boolean }[];
  people: Person[];
  more: number;
}

const ROOM_TONES: Record<string, [string, string]> = {
  local: ['#27324a', '#2c3852'],
  ssh: ['#2a3446', '#303b4f'],
  help: ['#3a2f2a', '#40342e'],
  lobby: ['#263a35', '#2b403a'],
};
const WORKING: CrewState[] = ['running', 'thinking', 'reviewing'];

function useFloorLayout(issues: TrackerIssue[]): Layout {
  const crew = useItervoxStore(useShallow(selectCrewSnap));
  const snap = crew.loaded ? crew : null;
  return useMemo(() => {
    const byId = new Map(issues.map((i) => [i.identifier, i]));
    const fallback = 'claude';
    const person = (
      identifier: string,
      state: CrewState,
      x: number,
      y: number,
      desk: boolean,
    ): Person => {
      const issue = byId.get(identifier);
      const profile =
        issue?.agentProfile ??
        snap?.inputRequired.find((e) => e.identifier === identifier)?.profile ??
        'default';
      const backend = issue ? crewBackendFor(issue, snap, fallback) : fallback;
      return { identifier, title: issue?.title ?? identifier, profile, backend, state, x, y, desk };
    };
    const running = snap?.running ?? [];
    const local = running.filter((r) => !r.workerHost);
    const hosts = [
      ...new Set([
        ...(snap?.sshHosts ?? []).map((h) => h.host),
        ...running.flatMap((r) => (r.workerHost ? [r.workerHost] : [])),
      ]),
    ].slice(0, 3);
    const slots = Math.max(
      1,
      Math.min(
        MAX_LOCAL,
        snap?.maxConcurrentAgents ?? 3,
        Math.max(local.length, snap?.maxConcurrentAgents ?? 3),
      ),
    );
    const localCols = Math.min(4, slots);
    const localRows = Math.ceil(slots / 4);
    const topH = 26 + localRows * 46;
    const rooms: Room[] = [];
    const desks: Layout['desks'] = [];
    const people: Person[] = [];
    let x = 4;
    rooms.push({
      name: `local · ${String(snap?.maxConcurrentAgents ?? slots)} slots`,
      x,
      y: 4,
      w: 12 + localCols * DESK_W,
      h: topH,
      tone: ROOM_TONES.local,
    });
    for (let i = 0; i < slots; i++) {
      const dx = x + 8 + (i % 4) * DESK_W;
      const dy = 4 + 20 + Math.floor(i / 4) * 46;
      const r = i < local.length ? local[i] : undefined;
      const state = r
        ? crewStateFor(
            byId.get(r.identifier) ?? { identifier: r.identifier, orchestratorState: 'running' },
            snap,
          )
        : null;
      desks.push({ x: dx, y: dy, on: state ? WORKING.includes(state) : false });
      if (r && state) people.push(person(r.identifier, state, dx, dy, true));
    }
    x += 12 + localCols * DESK_W + 6;
    for (const host of hosts) {
      const here = running.filter((r) => r.workerHost === host).slice(0, 4);
      const cols = Math.max(1, here.length);
      rooms.push({ name: host, x, y: 4, w: 12 + cols * DESK_W, h: topH, tone: ROOM_TONES.ssh });
      for (let i = 0; i < cols; i++) {
        const dx = x + 8 + i * DESK_W;
        const dy = 24;
        const r = i < here.length ? here[i] : undefined;
        const state = r
          ? crewStateFor(
              byId.get(r.identifier) ?? { identifier: r.identifier, orchestratorState: 'running' },
              snap,
            )
          : null;
        desks.push({ x: dx, y: dy, on: state ? WORKING.includes(state) : false });
        if (r && state) people.push(person(r.identifier, state, dx, dy, true));
      }
      x += 12 + cols * DESK_W + 6;
    }
    // Bottom row: the help desk and the lobby.
    const help = (snap?.inputRequired ?? []).slice(0, MAX_ROW);
    const waiting: { id: string; state: CrewState }[] = [];
    for (const r of snap?.retrying ?? []) waiting.push({ id: r.identifier, state: 'retrying' });
    for (const id of snap?.paused ?? []) waiting.push({ id, state: 'paused' });
    for (const i of issues) {
      if (
        waiting.some((w) => w.id === i.identifier) ||
        help.some((h) => h.identifier === i.identifier)
      )
        continue;
      if (running.some((r) => r.identifier === i.identifier)) continue;
      const st = crewStateFor(i, snap);
      if (st === 'plan' || st === 'queued') waiting.push({ id: i.identifier, state: st });
    }
    const lobby = waiting.slice(0, MAX_ROW);
    const by = 4 + topH + 6;
    const helpW = Math.max(96, 16 + help.length * 60);
    const lobbyW = Math.max(120, 16 + lobby.length * 60);
    const w = Math.max(x, 4 + helpW + 6 + lobbyW + 4, 320);
    rooms.push({ name: 'help desk', x: 4, y: by, w: helpW, h: 70, tone: ROOM_TONES.help });
    rooms.push({
      name: 'lobby',
      x: 4 + helpW + 6,
      y: by,
      w: w - helpW - 14,
      h: 70,
      tone: ROOM_TONES.lobby,
    });
    help.forEach((e, i) =>
      people.push(
        person(
          e.identifier,
          e.guardrailApproval ? 'approval' : 'input',
          12 + i * 60,
          by + 22,
          false,
        ),
      ),
    );
    lobby.forEach((e, i) =>
      people.push(person(e.id, e.state, 4 + helpW + 6 + 12 + i * 60, by + 22, false)),
    );
    return {
      w,
      h: by + 74,
      rooms,
      desks,
      people,
      more:
        waiting.length -
        lobby.length +
        Math.max(0, (snap?.inputRequired.length ?? 0) - help.length),
    };
  }, [issues, snap]);
}

function drawFloor(
  ctx: CanvasRenderingContext2D,
  L: Layout,
  s: number,
  frame: number,
  focus: string | null,
) {
  const r = (x: number, y: number, w: number, h: number, c: string) => {
    ctx.fillStyle = c;
    ctx.fillRect(x * s, y * s, w * s, h * s);
  };
  const text = (t: string, x: number, y: number, c: string, size: number) => {
    ctx.fillStyle = c;
    ctx.font = `${String(size * s)}px "IBM Plex Mono", ui-monospace, monospace`;
    ctx.fillText(t, x * s, y * s);
  };
  r(0, 0, L.w, L.h, '#0c1220');
  for (const room of L.rooms) {
    for (let yy = 0; yy < room.h; yy += 8)
      for (let xx = 0; xx < room.w; xx += 8)
        r(
          room.x + xx,
          room.y + yy,
          Math.min(8, room.w - xx),
          Math.min(8, room.h - yy),
          ((xx + yy) / 8) % 2 ? room.tone[0] : room.tone[1],
        );
    r(room.x, room.y, room.w, 11, '#141c2e');
    text(room.name, room.x + 3, room.y + 8, '#a3aec2', 6);
  }
  const help = L.rooms.find((rm) => rm.name === 'help desk');
  if (help) {
    r(help.x + 6, help.y + 52, help.w - 12, 8, '#6b4a2c');
    r(help.x + 6, help.y + 52, help.w - 12, 2, '#8a6139');
  }
  const lobby = L.rooms.find((rm) => rm.name === 'lobby');
  if (lobby) r(lobby.x + 8, lobby.y + 56, lobby.w - 16, 4, '#4b5563');
  const deskTop = (x: number, y: number) => {
    r(x - 2, y + 16, 26, 7, '#7b5532');
    r(x - 2, y + 16, 26, 2, '#9a6d42');
  };
  for (const d of L.desks) {
    deskTop(d.x, d.y);
    r(d.x + 7, d.y + 8, 12, 9, '#0f172a');
    r(d.x + 8, d.y + 9, 10, 6, d.on ? '#9db7ff' : '#334155');
  }
  for (const p of L.people) {
    const g = crewSprite(crewIdentity(p.profile, p.backend, p.identifier), p.state, frame, true);
    paintGrid(ctx, g, SPRITE_W, s, (p.x - 2) * s, (p.y - 8) * s);
    if (p.desk) deskTop(p.x, p.y);
    text(
      p.identifier,
      p.x - 1,
      p.y + (p.desk ? 32 : 24),
      focus === p.identifier ? '#ffffff' : '#cbd5e1',
      5,
    );
  }
}

export function FloorView({
  issues,
  onSelect,
}: {
  issues: TrackerIssue[];
  onSelect: (identifier: string) => void;
}) {
  const layout = useFloorLayout(issues);
  const frame = useCrewFrame();
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const [scale, setScale] = useState(3);
  const [focus, setFocus] = useState<string | null>(null);

  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const fit = () => {
      setScale(Math.max(1, Math.min(4, Math.floor(el.clientWidth / layout.w))));
    };
    fit();
    const ro = new ResizeObserver(fit);
    ro.observe(el);
    return () => {
      ro.disconnect();
    };
  }, [layout.w]);

  useEffect(() => {
    const ctx = canvas.current?.getContext('2d');
    if (!ctx) return;
    ctx.imageSmoothingEnabled = false;
    drawFloor(ctx, layout, scale, frame, focus);
  }, [layout, scale, frame, focus]);

  const hit = (e: React.MouseEvent<HTMLCanvasElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    const x = ((e.clientX - rect.left) / rect.width) * layout.w;
    const y = ((e.clientY - rect.top) / rect.height) * layout.h;
    return layout.people.find(
      (p) => x >= p.x - 2 && x <= p.x + PERSON_W && y >= p.y - 8 && y <= p.y + 26,
    );
  };

  return (
    <div className="flex flex-col gap-3" data-testid="floor-view">
      <div ref={box} className="overflow-x-auto rounded-[var(--radius-lg,14px)] bg-[#0c1220] p-2">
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
