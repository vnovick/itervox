// Answering a waiting agent from the editor. A question gets the text you
// type; an approval or a held pipeline push gets "approve" or "reject". It
// is the same POST /api/v1/issues/{identifier}/provide-input the
// dashboard, the phone and `itervox approve` send, and it needs an operator
// token. Before sending, the whole Needs you lane is read again (GET
// /api/v1/state; the summary holds only 20 rows), and the answer goes only
// if the issue still waits on the same request. So a reply typed for a
// question never reaches an approval that took its place, which the daemon
// would approve if the reply began with "ok", "yes" or "approve".

import { errorCode, parseJSON, type DaemonClient, type HttpResult } from './client';
import { requestKey } from './needsYou';
import { readStateNeedsYou, type NeedsYouRow } from './summary';

export type Answer = { kind: 'reply'; text: string } | { kind: 'approve' } | { kind: 'reject' };

export type AnswerFailure =
  /** The issue now waits on another request: nothing was sent. */
  | { why: 'changed'; now: NeedsYouRow }
  /** The issue waits on nothing now (answered elsewhere): nothing was sent. */
  | { why: 'gone' }
  /** The answer does not fit the request (typed text for an approval): nothing was sent. */
  | { why: 'mismatch' }
  /** 401: no token, or one the daemon does not take. */
  | { why: 'unauthorized' }
  /** 403 insufficient_scope: a token that may not answer (viewer). */
  | { why: 'scope' }
  /** 409 inline_input_enabled: this project answers agents in the tracker. */
  | { why: 'inline-input' }
  /** 503: the daemon's queue is full. */
  | { why: 'busy' }
  /** No answer; `sent` when it came after the answer went out (it may have arrived). */
  | { why: 'unreachable'; sent: boolean }
  /** Any other refusal. */
  | { why: 'refused'; status: number; code: string };

export type AnswerResult = { ok: true } | ({ ok: false } & AnswerFailure);

/** Whether answer `a` fits the request in `row`. */
export function fits(row: NeedsYouRow, a: Answer): boolean {
  if (a.kind === 'reply') return row.kind === 'question' && a.text.trim() !== '';
  return row.kind === 'approval' || row.kind === 'pipeline-change';
}

/** The route that answers `identifier` (escaped as the dashboard does: "#12" is %2312). */
export function provideInputPath(identifier: string): string {
  return `/api/v1/issues/${encodeURIComponent(identifier)}/provide-input`;
}

/** What the daemon gets: the typed text, or "approve" / "reject". */
export function answerMessage(a: Answer): string {
  return a.kind === 'reply' ? a.text.trim() : a.kind;
}

/** Sends answer `a` to the request in `row`, if the issue still waits on it. */
export async function answer(
  client: DaemonClient,
  row: NeedsYouRow,
  a: Answer,
): Promise<AnswerResult> {
  if (!fits(row, a)) return { ok: false, why: 'mismatch' };
  const state = await client.get('/api/v1/state');
  if (!state) return { ok: false, why: 'unreachable', sent: false };
  const refused = failure(state);
  if (refused) return { ok: false, ...refused };
  const lane = readStateNeedsYou(parseJSON(state.body));
  if (!lane) return { ok: false, why: 'refused', status: state.status, code: 'not_a_snapshot' };
  const now = lane.find((r) => r.identifier === row.identifier);
  if (!now) return { ok: false, why: 'gone' };
  if (requestKey(now) !== requestKey(row)) return { ok: false, why: 'changed', now };
  const res = await client.post(provideInputPath(row.identifier), { message: answerMessage(a) });
  if (!res) return { ok: false, why: 'unreachable', sent: true };
  const failed = failure(res);
  return failed ? { ok: false, ...failed } : { ok: true };
}

/** Why the daemon refused `res`, or null when it took it (2xx). */
function failure(res: HttpResult): AnswerFailure | null {
  if (res.status >= 200 && res.status <= 299) return null;
  const code = errorCode(res.body);
  if (res.status === 401) return { why: 'unauthorized' };
  if (res.status === 403 && code === 'insufficient_scope') return { why: 'scope' };
  if (res.status === 409 && code === 'inline_input_enabled') return { why: 'inline-input' };
  if (res.status === 503) return { why: 'busy' };
  return { why: 'refused', status: res.status, code };
}
