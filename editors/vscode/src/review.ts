// A review drafted in the editor and sent to the issue's agent. The line
// comments people add on the diff are kept as a draft per issue in the
// workspace's storage until they are sent or discarded. Sending is the
// dashboard's review draft (web/src/queries/review.ts): POST
// /api/v1/issues/{identifier}/review-continue with the comments (path,
// line, side, a range's first line and side, the comment, and the commented
// lines quoted as diff lines), an optional note, moveToActive and
// alsoPostOnPR. Operator scope. A live run gets it as steering; else the
// next run on the issue's branch starts with it. Also here: the diff
// documents' URIs (scheme itervox-review) and the texts the views show.
// Nothing here imports vscode.

import { errorCode, parseJSON, type DaemonClient, type HttpResult } from './client';
import { COMMIT_ID, type ChangeStatus, type ChangedFile, type Hunks } from './git';
import { isIssueId } from './messages';
import { plainText } from './needsYou';

/** RIGHT: the head (new) file; LEFT: the base file (GitHub's sides). */
export type Side = 'LEFT' | 'RIGHT';

/** The daemon's bounds on a review (internal/server/change_review.go). */
export const MAX_COMMENTS = 50;
export const MAX_BODY_BYTES = 8 * 1024;
export const MAX_QUOTE_BYTES = 4 * 1024;

export interface DraftComment {
  /** Unique within its draft. */
  id: string;
  /** The changed file's path at the head (a deleted file's path at the base). */
  path: string;
  side: Side;
  /** The comment's last line (from 1). */
  line: number;
  /** Its first line, on a comment that spans several. */
  startLine?: number;
  body: string;
  /** The commented lines as diff lines (a "+", "-" or " " before each), quoted to the agent. */
  quote: string;
  /** The head commit the comment was written on. */
  head: string;
  /**
   * Written on the issue's worktree, on the file itself (the RIGHT side):
   * how that file stood against `head` then. Only a "clean" one's lines are
   * the commit's lines; the others are lines of the working tree.
   */
  worktree?: WorktreeFileState;
}

/** How a worktree's file stands against a commit (git.ts workingFileState). */
export type WorktreeFileState = 'clean' | 'changed' | 'untracked';

const WORKTREE_STATES: ReadonlySet<string> = new Set(['clean', 'changed', 'untracked']);

/** An issue's draft review. */
export interface ReviewDraft {
  identifier: string;
  title?: string;
  branch?: string;
  comments: DraftComment[];
}

/** Where drafts are kept: the workspace's storage (a vscode.Memento). */
export interface DraftStorage {
  get<T>(key: string): T | undefined;
  update(key: string, value: unknown): PromiseLike<void>;
}

export const DRAFTS_KEY = 'itervox.crew.reviewDrafts';

const utf8Bytes = (s: string): number => Buffer.byteLength(s, 'utf8');

/** `s` cut to at most `max` UTF-8 bytes, on a character boundary. */
export function cutUtf8(s: string, max: number): string {
  if (utf8Bytes(s) <= max) return s;
  let out = '';
  let n = 0;
  for (const ch of s) {
    const b = utf8Bytes(ch);
    if (n + b > max) break;
    out += ch;
    n += b;
  }
  return out;
}

const posInt = (v: unknown): number | undefined =>
  typeof v === 'number' && Number.isInteger(v) && v >= 1 ? v : undefined;

function readComment(v: unknown): DraftComment | null {
  if (typeof v !== 'object' || v === null) return null;
  const c = v as Record<string, unknown>;
  const line = posInt(c.line);
  if (typeof c.id !== 'string' || typeof c.path !== 'string' || c.path === '' || !line) return null;
  if ((c.side !== 'LEFT' && c.side !== 'RIGHT') || typeof c.body !== 'string') return null;
  if (c.body.trim() === '') return null;
  const start = posInt(c.startLine);
  return {
    id: c.id,
    path: c.path,
    side: c.side,
    line,
    ...(start !== undefined && start < line ? { startLine: start } : {}),
    body: c.body,
    quote: typeof c.quote === 'string' ? c.quote : '',
    head: typeof c.head === 'string' ? c.head : '',
    ...(typeof c.worktree === 'string' && WORKTREE_STATES.has(c.worktree)
      ? { worktree: c.worktree as WorktreeFileState }
      : {}),
  };
}

/** The drafts in `raw` (as stored), dropping what does not read as one. */
export function readDrafts(raw: unknown): Record<string, ReviewDraft> {
  const out: Record<string, ReviewDraft> = {};
  if (typeof raw !== 'object' || raw === null) return out;
  for (const [id, d] of Object.entries(raw as Record<string, unknown>)) {
    if (!isIssueId(id) || typeof d !== 'object' || d === null) continue;
    const draft = d as Record<string, unknown>;
    const comments = Array.isArray(draft.comments)
      ? draft.comments.flatMap((c) => readComment(c) ?? [])
      : [];
    if (comments.length === 0) continue;
    out[id] = {
      identifier: id,
      ...(typeof draft.title === 'string' ? { title: draft.title } : {}),
      ...(typeof draft.branch === 'string' ? { branch: draft.branch } : {}),
      comments,
    };
  }
  return out;
}

/** The draft reviews, one per issue, in the workspace's storage. */
export class Drafts {
  readonly #storage: DraftStorage;
  #seq = 0;

  constructor(storage: DraftStorage) {
    this.#storage = storage;
  }

  #all(): Record<string, ReviewDraft> {
    return readDrafts(this.#storage.get(DRAFTS_KEY));
  }

  /** Every issue with a draft. */
  all(): ReviewDraft[] {
    return Object.values(this.#all());
  }

  get(identifier: string): ReviewDraft | undefined {
    return this.#all()[identifier];
  }

  /** How many comments the issue's draft has. */
  count(identifier: string): number {
    return this.get(identifier)?.comments.length ?? 0;
  }

  /** Adds a comment to the issue's draft (made with `meta` when it is the first). */
  async add(
    identifier: string,
    meta: { title?: string; branch?: string },
    comment: Omit<DraftComment, 'id'>,
  ): Promise<DraftComment> {
    const all = this.#all();
    const draft = all[identifier] ?? { identifier, comments: [] };
    const made: DraftComment = {
      ...comment,
      id: `${Date.now().toString(36)}-${(++this.#seq).toString(36)}`,
    };
    all[identifier] = { ...draft, ...meta, identifier, comments: [...draft.comments, made] };
    await this.#storage.update(DRAFTS_KEY, all);
    return made;
  }

  /** Removes the comments `ids` from the issue's draft (the draft goes with its last comment). */
  async remove(identifier: string, ids: readonly string[]): Promise<void> {
    const all = this.#all();
    const draft = all[identifier];
    if (!draft) return;
    const comments = draft.comments.filter((c) => !ids.includes(c.id));
    if (comments.length === 0) delete all[identifier];
    else all[identifier] = { ...draft, comments };
    await this.#storage.update(DRAFTS_KEY, all);
  }

  async clear(identifier: string): Promise<void> {
    const all = this.#all();
    if (!(identifier in all)) return;
    delete all[identifier];
    await this.#storage.update(DRAFTS_KEY, all);
  }
}

/**
 * Why a comment may not go on the pull request (the agent gets it all the
 * same), or null when it may. The daemon posts a review at the pull
 * request's head (`prHead`): a comment written on a worktree's file goes
 * there only when that file was the commit's as it was written (no
 * uncommitted lines) and that commit is the pull request's head; a new file
 * git does not track never does (GitHub refuses the whole review).
 */
export function agentOnlyReason(c: DraftComment, prHead: string | undefined): string | null {
  if (c.worktree === undefined) return null;
  if (c.worktree === 'untracked') return 'a new file, not committed';
  if (c.worktree === 'changed') return 'lines not committed';
  if (!prHead) return 'the pull request’s head is not known';
  return c.head === prHead ? null : 'not the pull request’s head';
}

/** Why a comment cannot go in a draft, or null when it can. */
export function commentProblem(body: string, inDraft: number): string | null {
  if (body.trim() === '') return 'Type a comment first.';
  if (utf8Bytes(body.trim()) > MAX_BODY_BYTES)
    return `A comment can be at most ${String(MAX_BODY_BYTES / 1024)} KiB.`;
  if (inDraft >= MAX_COMMENTS)
    return `A review carries at most ${String(MAX_COMMENTS)} comments: send this one first.`;
  return null;
}

/** One comment of a review-continue request (internal/server ReviewContinueComment). */
export interface ReviewRequestComment {
  path: string;
  line: number;
  side: Side;
  startLine?: number;
  startSide?: Side;
  body: string;
  quote?: string;
}

/** POST /api/v1/issues/{identifier}/review-continue (internal/server ReviewContinueRequest). */
export interface ReviewRequest {
  comments: ReviewRequestComment[];
  note: string;
  moveToActive: boolean;
  alsoPostOnPR: boolean;
}

/** The comments in the order the agent reads them: by file, then by line, the base side first. */
export function inReadingOrder<T extends Pick<DraftComment, 'path' | 'line' | 'side'>>(
  comments: readonly T[],
): T[] {
  return [...comments].sort(
    (a, b) =>
      (a.path < b.path ? -1 : a.path > b.path ? 1 : 0) ||
      (a.side === b.side ? 0 : a.side === 'LEFT' ? -1 : 1) ||
      a.line - b.line,
  );
}

/**
 * The request a draft's comments become, with the fields the dashboard's
 * "Send to agent" sends: each comment's path, line and side, a range's first
 * line and side, the comment and its quote, then the note (trimmed),
 * moveToActive and alsoPostOnPR.
 */
export function reviewRequest(
  comments: readonly DraftComment[],
  note: string,
  opts: { moveToActive: boolean; alsoPostOnPR: boolean },
): ReviewRequest {
  return {
    comments: inReadingOrder(comments).map((c) => ({
      path: c.path,
      line: c.line,
      side: c.side,
      ...(c.startLine !== undefined && c.startLine < c.line
        ? { startLine: c.startLine, startSide: c.side }
        : {}),
      body: c.body.trim(),
      ...(c.quote !== '' ? { quote: cutUtf8(c.quote, MAX_QUOTE_BYTES) } : {}),
    })),
    note: note.trim(),
    moveToActive: opts.moveToActive,
    alsoPostOnPR: opts.alsoPostOnPR,
  };
}

/** The route that takes a review (escaped as the dashboard does: "#12" is %2312). */
export function reviewContinuePath(identifier: string): string {
  return `/api/v1/issues/${encodeURIComponent(identifier)}/review-continue`;
}

export type SendFailure =
  /** 401: no token, or one the daemon does not take. */
  | { why: 'unauthorized' }
  /** 403 insufficient_scope: a token that may not send (viewer). */
  | { why: 'scope' }
  /** 409 input_required: the agent waits for an answer first. */
  | { why: 'waiting' }
  /** 409 run_changed: the run changed while sending; nothing was delivered. */
  | { why: 'run-changed' }
  /** 404 no_live_run: the live run ended while it was steered (part may have arrived). */
  | { why: 'run-ended' }
  /** 409 draining: the daemon is stopping or reloading. */
  | { why: 'draining' }
  /** 409 issue_closed / no_active_state: the issue cannot be continued (message: the daemon's). */
  | { why: 'cannot-continue'; message: string }
  /** 404 not_found: the daemon has no such issue. */
  | { why: 'not-found' }
  /** 503: the daemon is busy, or does not take reviews (code says which). */
  | { why: 'busy'; code: string }
  /** 400: the daemon refused the review as written (message: the daemon's). */
  | { why: 'invalid'; message: string }
  /** No answer: the review may or may not have arrived. */
  | { why: 'unreachable' }
  /** Anything else. */
  | { why: 'refused'; status: number; code: string };

/** What the daemon did with a review it took (internal/server ReviewContinueResponse). */
export interface SendOutcome {
  /** steered: the live run got it; queued: the next run starts with it. */
  delivery: string;
  /** How many steering messages carried it. */
  messages?: number;
  /** The active state the issue was moved to. */
  movedTo?: string;
  /** With alsoPostOnPR: whether it is on the pull request, and why not. */
  pr?: { posted: boolean; url?: string; message?: string };
}

export type SendResult = ({ ok: true } & SendOutcome) | ({ ok: false } & SendFailure);

function errorMessage(body: string): string {
  const m = (parseJSON(body) as { error?: { message?: unknown } } | null)?.error?.message;
  return typeof m === 'string' ? plainText(m, 200) : '';
}

/** Why the daemon refused `res`. */
function sendFailure(res: HttpResult): SendFailure {
  const code = errorCode(res.body);
  switch (res.status) {
    case 400:
      return { why: 'invalid', message: errorMessage(res.body) };
    case 401:
      return { why: 'unauthorized' };
    case 403:
      return code === 'insufficient_scope'
        ? { why: 'scope' }
        : { why: 'refused', status: 403, code };
    case 404:
      if (code === 'no_live_run') return { why: 'run-ended' };
      return code === 'not_found' ? { why: 'not-found' } : { why: 'refused', status: 404, code };
    case 409:
      if (code === 'input_required') return { why: 'waiting' };
      if (code === 'run_changed') return { why: 'run-changed' };
      if (code === 'draining') return { why: 'draining' };
      if (code === 'issue_closed' || code === 'no_active_state')
        return { why: 'cannot-continue', message: errorMessage(res.body) };
      return { why: 'refused', status: 409, code };
    case 503:
      return { why: 'busy', code };
    default:
      return { why: 'refused', status: res.status, code };
  }
}

/** The daemon's 202 body, read defensively: it took the review whatever the body says. */
function sendOutcome(body: string): SendOutcome {
  const o = parseJSON(body) as {
    agent?: { delivery?: unknown; messages?: unknown; movedTo?: unknown };
    pr?: { posted?: unknown; url?: unknown; message?: unknown; error?: unknown };
  } | null;
  const out: SendOutcome = {
    delivery: typeof o?.agent?.delivery === 'string' ? o.agent.delivery : '',
  };
  if (posInt(o?.agent?.messages)) out.messages = o?.agent?.messages as number;
  if (typeof o?.agent?.movedTo === 'string' && o.agent.movedTo !== '')
    out.movedTo = o.agent.movedTo;
  if (o?.pr && typeof o.pr === 'object') {
    const said = [o.pr.message, o.pr.error].find((s) => typeof s === 'string' && s !== '');
    out.pr = {
      posted: o.pr.posted === true,
      ...(typeof o.pr.url === 'string' && o.pr.url !== '' ? { url: o.pr.url } : {}),
      ...(typeof said === 'string' ? { message: plainText(said, 200) } : {}),
    };
  }
  return out;
}

/** Sends `req` as the review of `identifier`. Success only on a 2xx from the daemon. */
export async function sendReview(
  client: DaemonClient,
  identifier: string,
  req: ReviewRequest,
): Promise<SendResult> {
  if (req.comments.length === 0 && req.note === '')
    return { ok: false, why: 'invalid', message: 'a review needs a comment or a note' };
  const res = await client.post(reviewContinuePath(identifier), req);
  if (!res) return { ok: false, why: 'unreachable' };
  if (res.status >= 200 && res.status <= 299) return { ok: true, ...sendOutcome(res.body) };
  return { ok: false, ...sendFailure(res) };
}

// --- The diff documents ---------------------------------------------------

/** The scheme of the review's diff documents (read-only, served from git). */
export const REVIEW_SCHEME = 'itervox-review';

/** One side of one changed file of an issue's review. */
export interface ReviewDoc {
  identifier: string;
  side: 'base' | 'head';
  /** The merge base and the head the review compares (commit ids). */
  mergeBase: string;
  head: string;
  /** The change's path (the head's; a deleted file's at the base). */
  path: string;
  /** A renamed file's path at the base. */
  oldPath?: string;
  status: ChangeStatus;
  /** The head side is the issue's worktree on disk (worktree.ts), not commit `head`. */
  worktree?: boolean;
}

/** The URI query that names `d`. */
export function docQuery(d: ReviewDoc): string {
  const q = new URLSearchParams({
    issue: d.identifier,
    side: d.side,
    base: d.mergeBase,
    head: d.head,
    status: d.status,
    path: d.path,
  });
  if (d.oldPath) q.set('old', d.oldPath);
  if (d.worktree) q.set('wt', '1');
  return q.toString();
}

/** The document a URI query names, or null when it names none. */
export function readDocQuery(query: string): ReviewDoc | null {
  const q = new URLSearchParams(query);
  const identifier = q.get('issue') ?? '';
  const side = q.get('side');
  const mergeBase = q.get('base') ?? '';
  const head = q.get('head') ?? '';
  const status = q.get('status') ?? '';
  const path = q.get('path') ?? '';
  const oldPath = q.get('old');
  if (!isIssueId(identifier) || (side !== 'base' && side !== 'head')) return null;
  if (!COMMIT_ID.test(mergeBase) || !COMMIT_ID.test(head)) return null;
  if (!['A', 'M', 'D', 'R'].includes(status) || path === '' || oldPath === '') return null;
  return {
    identifier,
    side,
    mergeBase,
    head,
    path,
    ...(oldPath ? { oldPath } : {}),
    status: status as ChangeStatus,
    ...(q.get('wt') === '1' ? { worktree: true } : {}),
  };
}

/** The two sides of a changed file. */
export function docsFor(
  identifier: string,
  mergeBase: string,
  head: string,
  f: ChangedFile,
  worktree = false,
): { base: ReviewDoc; head: ReviewDoc } {
  const common = {
    identifier,
    mergeBase,
    head,
    path: f.path,
    ...(f.oldPath ? { oldPath: f.oldPath } : {}),
    status: f.status,
    ...(worktree ? { worktree: true } : {}),
  };
  return { base: { ...common, side: 'base' }, head: { ...common, side: 'head' } };
}

/** The file a side shows (a renamed file's base side shows its old path). */
export function docFile(d: ReviewDoc): string {
  return d.side === 'base' ? (d.oldPath ?? d.path) : d.path;
}

/** The commit a side is read from; null for the empty side (an added file's base, a deleted file's head). */
export function docRev(d: ReviewDoc): string | null {
  if (d.side === 'base') return d.status === 'A' ? null : d.mergeBase;
  return d.status === 'D' ? null : d.head;
}

export const sideOf = (d: ReviewDoc): Side => (d.side === 'base' ? 'LEFT' : 'RIGHT');

/** The lines of a side that take comments: the diff's hunks on that side ([first, last], from 1). */
export function commentableLines(d: ReviewDoc, hunks: Hunks): [number, number][] {
  if (docRev(d) === null) return [];
  return d.side === 'base' ? hunks.base : hunks.head;
}

/**
 * Lines `from`..`to` (from 1) of a side's text as the diff shows them: "+"
 * before a line the head adds, "-" before one it deletes, " " before
 * context. The quote the dashboard sends.
 */
export function quoteLines(
  text: string,
  from: number,
  to: number,
  side: Side,
  hunks: Hunks,
): string {
  const lines = text.split(/\r?\n/);
  const changed = side === 'RIGHT' ? hunks.added : hunks.deleted;
  const mark = side === 'RIGHT' ? '+' : '-';
  const out: string[] = [];
  for (let n = from; n <= to; n++) out.push(`${changed.has(n) ? mark : ' '}${lines[n - 1] ?? ''}`);
  return cutUtf8(out.join('\n'), MAX_QUOTE_BYTES);
}

// --- Texts ------------------------------------------------------------------

const basename = (p: string): string => p.slice(p.lastIndexOf('/') + 1) || p;

/** A diff editor's title: "export.ts (ENG-42)". */
export function diffTitle(path: string, identifier: string): string {
  return `${basename(path)} (${identifier})`;
}

/** "1 comment", "2 comments". */
export function commentsText(n: number): string {
  return `${String(n)} ${n === 1 ? 'comment' : 'comments'}`;
}

/** A review's changed lines: "+120 −8". */
export function linesText(files: readonly ChangedFile[]): string {
  let add = 0;
  let del = 0;
  for (const f of files) {
    add += f.additions;
    del += f.deletions;
  }
  return `+${String(add)} \u2212${String(del)}`;
}

/** A review's size: "3 files, +120 −8". */
export function filesText(files: readonly ChangedFile[]): string {
  return `${String(files.length)} ${files.length === 1 ? 'file' : 'files'}, ${linesText(files)}`;
}

/** Where a comment is: "src/export.ts:12", "src/export.ts:12–14", "(base)" on the base side. */
export function commentPlace(
  c: Pick<DraftComment, 'path' | 'line' | 'startLine' | 'side'>,
): string {
  const lines =
    c.startLine !== undefined && c.startLine < c.line
      ? `${String(c.startLine)}\u2013${String(c.line)}`
      : String(c.line);
  return `${c.path}:${lines}${c.side === 'LEFT' ? ' (base)' : ''}`;
}

/** What a ready-for-review notification says. */
export function readyText(
  identifier: string,
  title: string,
  files?: readonly ChangedFile[],
): string {
  const what = plainText(title, 120);
  const size = files ? filesText(files) : '';
  return `${identifier} is ready for your review${what ? `: ${what}` : ''}${size ? ` · ${size}` : ''}`;
}

/** What is said once the daemon took a review. */
export function sentText(identifier: string, out: SendOutcome): string {
  if (out.delivery === 'steered') {
    return out.messages && out.messages > 1
      ? `Sent to ${identifier}: its running agent gets your review in ${String(out.messages)} messages.`
      : `Sent to ${identifier}: its running agent gets your review as one message.`;
  }
  return out.movedTo
    ? `Sent to ${identifier}: it moves to ${out.movedTo}, and a new run continues with your review.`
    : `Sent to ${identifier}: a new run continues on its branch with your review.`;
}
