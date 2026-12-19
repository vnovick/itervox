// What the alerts read from the daemon: GET /api/v1/summary
// (internal/server/summary.go), a few hundred bytes with an ETag, and the
// "Needs you" lane in it and in GET /api/v1/state (needs_you.go): every
// issue whose agent waits on a person, oldest first, with the question or
// approval as one line the daemon has already redacted. Read defensively,
// like the snapshot: a malformed row is dropped, a missing list is empty.

/**
 * What a waiting agent asks for. "other" is a kind this extension does not
 * know (a newer daemon's): it is shown, never answered from the editor.
 */
export type NeedsYouKind = 'question' | 'approval' | 'pipeline-change' | 'other';

/** One issue waiting on a person. */
export interface NeedsYouRow {
  kind: NeedsYouKind;
  identifier: string;
  title?: string;
  sessionId?: string;
  /** The question or approval as one line: redacted by the daemon, at most 200 characters. */
  summary: string;
  /** When it started waiting (RFC 3339), when the daemon knows. */
  waitingSince?: string;
}

export interface Summary {
  projectName?: string;
  /** Agents running now. */
  running: number;
  /** Agents waiting on a person. Exact, while `needsYou` holds at most 20 (the oldest). */
  waiting: number;
  needsYou: NeedsYouRow[];
}

type Obj = Record<string, unknown>;

const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;
const str = (v: unknown): string | undefined =>
  typeof v === 'string' && v.trim() !== '' ? v : undefined;
const count = (v: unknown): number =>
  typeof v === 'number' && Number.isFinite(v) && v > 0 ? Math.floor(v) : 0;

const KINDS: ReadonlySet<string> = new Set(['question', 'approval', 'pipeline-change']);

/** The Needs you rows in `v` (a needsYou list): each needs an identifier. */
export function readNeedsYou(v: unknown): NeedsYouRow[] {
  if (!Array.isArray(v)) return [];
  const out: NeedsYouRow[] = [];
  for (const item of v) {
    const o = obj(item);
    const identifier = str(o?.identifier);
    if (!o || !identifier) continue;
    const kind = typeof o.kind === 'string' && KINDS.has(o.kind) ? o.kind : 'other';
    out.push({
      kind: kind as NeedsYouKind,
      identifier,
      title: str(o.title),
      sessionId: str(o.sessionId),
      summary: typeof o.summary === 'string' ? o.summary : '',
      waitingSince: str(o.waitingSince),
    });
  }
  return out;
}

/** The summary in `raw` (a parsed /api/v1/summary body), or null if it is not one. */
export function readSummary(raw: unknown): Summary | null {
  const o = obj(raw);
  const counts = obj(o?.counts);
  if (!o || !counts) return null;
  const needsYou = readNeedsYou(o.needsYou);
  return {
    projectName: str(o.projectName),
    running: count(counts.running),
    waiting: Math.max(count(counts.inputRequired), needsYou.length),
    needsYou,
  };
}

/**
 * The whole Needs you lane from a parsed /api/v1/state body (the summary
 * holds only the oldest 20), or null if it is not a snapshot.
 */
export function readStateNeedsYou(raw: unknown): NeedsYouRow[] | null {
  const o = obj(raw);
  if (!o || !Array.isArray(o.running)) return null;
  return readNeedsYou(o.needsYou);
}
