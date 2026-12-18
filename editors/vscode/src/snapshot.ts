// The parts of GET /api/v1/state the Floor reads (the dashboard's
// StateSnapshotSchema in web/src/types/schemas.ts), read defensively: a
// malformed row is dropped and a missing list is empty, so an older or newer
// daemon never breaks the panel.

/** A running run (a desk). */
export interface RunRow {
  identifier: string;
  /** "worker" (the default), "reviewer" or "automation". */
  kind: string;
  backend?: string;
  profile?: string;
  title?: string;
  /** The SSH worker host; absent for a local run. */
  workerHost?: string;
}

/** An issue waiting on a person: a question, or a held guardrail approval. */
export interface AskRow {
  identifier: string;
  backend?: string;
  profile?: string;
  guardrailApproval: boolean;
}

export interface RetryRow {
  identifier: string;
  error?: string;
}

/** A finished run (the snapshot's history): what a waiting issue last ran as. */
export interface PastRun {
  identifier: string;
  finishedAt: number;
  kind: string;
  profile?: string;
  backend?: string;
  title?: string;
}

export interface Snapshot {
  running: RunRow[];
  inputRequired: AskRow[];
  retrying: RetryRow[];
  paused: string[];
  sshHosts: string[];
  history: PastRun[];
  maxConcurrentAgents?: number;
  defaultBackend?: string;
  /** The event feed's newest seq (GET /api/v1/feed?since=). */
  feedSeq?: number;
}

type Obj = Record<string, unknown>;

const obj = (v: unknown): Obj | null =>
  typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Obj) : null;
const str = (v: unknown): string | undefined =>
  typeof v === 'string' && v.trim() !== '' ? v : undefined;
const num = (v: unknown): number | undefined =>
  typeof v === 'number' && Number.isFinite(v) ? v : undefined;

/** The objects in `v` that have a string identifier, mapped by `fn`. */
function rows<T>(v: unknown, fn: (o: Obj, identifier: string) => T): T[] {
  if (!Array.isArray(v)) return [];
  const out: T[] = [];
  for (const item of v) {
    const o = obj(item);
    const id = o ? str(o.identifier) : undefined;
    if (o && id) out.push(fn(o, id));
  }
  return out;
}

/** The snapshot in `raw` (a parsed /api/v1/state body), or null if it is not one. */
export function readSnapshot(raw: unknown): Snapshot | null {
  const o = obj(raw);
  if (!o || !Array.isArray(o.running)) return null;
  return {
    running: rows(o.running, (r, identifier) => ({
      identifier,
      kind: str(r.kind) ?? 'worker',
      backend: str(r.backend),
      profile: str(r.profile),
      title: str(r.title),
      workerHost: str(r.workerHost),
    })),
    inputRequired: rows(o.inputRequired, (r, identifier) => ({
      identifier,
      backend: str(r.backend),
      profile: str(r.profile),
      guardrailApproval: r.guardrailApproval === true,
    })),
    retrying: rows(o.retrying, (r, identifier) => ({ identifier, error: str(r.error) })),
    paused: Array.isArray(o.paused) ? o.paused.flatMap((p) => str(p) ?? []) : [],
    sshHosts: Array.isArray(o.sshHosts) ? o.sshHosts.flatMap((h) => str(obj(h)?.host) ?? []) : [],
    history: rows(o.history, (r, identifier) => ({
      identifier,
      finishedAt: Date.parse(str(r.finishedAt) ?? '') || 0,
      kind: str(r.kind) ?? 'worker',
      profile: str(r.profileName),
      backend: str(r.backend),
      title: str(r.title),
    })),
    maxConcurrentAgents: num(o.maxConcurrentAgents),
    defaultBackend: str(o.defaultBackend),
    feedSeq: num(o.feedSeq),
  };
}
