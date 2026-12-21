// What a window hands the window it opens on an issue's worktree: the
// daemon it is connected to (its address and WORKFLOW.md), the folder whose
// stored token it uses, which the new window may send to a daemon of that
// same project, the issue whose review the new window opens at once, and
// until when the new window may take it. Kept in the editor's global
// storage, which every window shares, under the new window's folder; never
// a token (only these fields are written). The new window takes its entry
// once, and keeps the connection in its own workspace storage for a reload,
// for CONNECTION_MS at most. Nothing here imports vscode.

import { isAbsolute } from 'node:path';
import type { Connection } from './discovery';
import { isIssueId } from './messages';
import { httpBase, samePath } from './registry';

/** The global storage key. */
export const HANDOFFS_KEY = 'itervox.crew.handoffs';
/** The workspace storage key of a window's handed-over connection. */
export const CONNECTION_KEY = 'itervox.crew.connection';
/** How long a new window may take its handoff (ms). */
export const HANDOFF_MS = 2 * 60_000;
/** The most handoffs kept at once. */
export const HANDOFFS_MAX = 20;
/** How long a window keeps the connection it was handed (ms): a week. */
export const CONNECTION_MS = 7 * 24 * 60 * 60_000;

export interface Handoff extends Connection {
  /** The new window's folder (its real path). */
  target: string;
  /** The issue whose review the new window opens. */
  identifier?: string;
  /** Until when it may be taken (ms since the epoch). */
  expires: number;
}

/** Global or workspace storage (a vscode.Memento). */
export interface HandoffStorage {
  get<T>(key: string): T | undefined;
  update(key: string, value: unknown): PromiseLike<void>;
}

type Obj = Record<string, unknown>;
const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;

/** The connection in `v` (as stored), or null. */
export function readConnection(v: unknown): Connection | null {
  const o = obj(v);
  const base = typeof o?.base === 'string' ? httpBase(o.base) : null;
  if (!o || !base || base !== o.base || typeof o.source !== 'string' || o.source === '')
    return null;
  const workflow = typeof o.workflow === 'string' && isAbsolute(o.workflow) ? o.workflow : '';
  return { base, source: o.source, ...(workflow ? { workflow } : {}) };
}

/** A connection a window keeps (workspace storage), and until when (ms since the epoch). */
export interface KeptConnection extends Connection {
  until: number;
}

/** The connection a window keeps, `c`, kept from `now` for CONNECTION_MS (only its own fields). */
export function keepConnection(c: Connection, now: number): KeptConnection {
  return {
    base: c.base,
    source: c.source,
    ...(c.workflow ? { workflow: c.workflow } : {}),
    until: now + CONNECTION_MS,
  };
}

/** The kept connection in `v` while it lasts, or null (expired, malformed, or kept by an older version). */
export function readKept(v: unknown, now: number): KeptConnection | null {
  const conn = readConnection(v);
  const until = obj(v)?.until;
  if (!conn || typeof until !== 'number' || until <= now || until > now + CONNECTION_MS)
    return null;
  return { ...conn, until };
}

/** The live handoffs in `raw` (as stored); expired and malformed ones are dropped. */
export function readHandoffs(raw: unknown, now: number): Handoff[] {
  if (!Array.isArray(raw)) return [];
  const out: Handoff[] = [];
  for (const item of raw) {
    const o = obj(item);
    const conn = readConnection(o);
    if (!o || !conn || typeof o.target !== 'string' || !isAbsolute(o.target)) continue;
    if (typeof o.expires !== 'number' || o.expires <= now || o.expires > now + HANDOFF_MS) continue;
    const id = typeof o.identifier === 'string' && isIssueId(o.identifier) ? o.identifier : '';
    out.push({ ...conn, target: o.target, ...(id ? { identifier: id } : {}), expires: o.expires });
  }
  return out.slice(-HANDOFFS_MAX);
}

/**
 * Leaves a handoff for the window that opens `h.target` (replacing any
 * older one for it): its known fields only, whatever else `h` holds.
 */
export async function leaveHandoff(
  storage: HandoffStorage,
  h: Omit<Handoff, 'expires'>,
  now: number,
): Promise<void> {
  const kept = readHandoffs(storage.get(HANDOFFS_KEY), now).filter(
    (x) => !samePath(x.target, h.target),
  );
  const entry: Handoff = {
    target: h.target,
    base: h.base,
    source: h.source,
    ...(h.workflow ? { workflow: h.workflow } : {}),
    ...(h.identifier ? { identifier: h.identifier } : {}),
    expires: now + HANDOFF_MS,
  };
  await storage.update(HANDOFFS_KEY, [...kept, entry]);
}

/** Takes the handoff left for the folder at `real` (its real path), if one is live. */
export async function takeHandoff(
  storage: HandoffStorage,
  real: string,
  now: number,
): Promise<Handoff | undefined> {
  const all = readHandoffs(storage.get(HANDOFFS_KEY), now);
  const mine = all.find((x) => samePath(x.target, real));
  const rest = all.filter((x) => x !== mine);
  const raw = storage.get<unknown[]>(HANDOFFS_KEY);
  if (mine || (Array.isArray(raw) && raw.length !== rest.length))
    await storage.update(HANDOFFS_KEY, rest.length > 0 ? rest : undefined);
  return mine;
}
