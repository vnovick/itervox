// The "Needs you" alerts' decisions, with no editor in them: which waiting
// requests are new since the last read, what the status bar says, what a
// notification says and which answers each request gets. Text from the
// daemon (a question, an issue title) is the agents' and the tracker's
// words, so it is shown as plain text and never as a link or an icon.

import type { NeedsYouKind, NeedsYouRow, Summary } from './summary';

/** One waiting request's identity: a new question on the same issue is a new request. */
export function requestKey(row: NeedsYouRow): string {
  return [row.identifier, row.kind, row.waitingSince ?? '', row.sessionId ?? '', row.summary].join(
    '\n',
  );
}

/** Remembers the requests seen at the last read and reports the new ones. */
export class RequestTracker {
  #seen: Set<string> | null = null;

  /**
   * The rows that were not there at the last read. The first read is a
   * baseline (`first`): every row in it is "new" once, so the caller can
   * say what was already waiting. A request that stops waiting is
   * forgotten, so the same one asked again is new again.
   */
  update(rows: readonly NeedsYouRow[]): { first: boolean; fresh: NeedsYouRow[] } {
    const first = this.#seen === null;
    const seen = this.#seen ?? new Set<string>();
    const fresh = rows.filter((r) => !seen.has(requestKey(r)));
    this.#seen = new Set(rows.map(requestKey));
    return { first, fresh };
  }
}

/** A notification's text: one line, at most `max` characters, with no link the editor would make clickable. */
export function plainText(s: string, max = 160): string {
  const line = s.replace(/\s+/g, ' ').trim();
  const chars = [...line];
  const cut = chars.length > max ? `${chars.slice(0, max - 1).join('')}…` : line;
  // A notification turns [text](command:… | https:… | file:…) into a link
  // that runs or opens its target: a space after `]` keeps it text.
  return cut.replace(/\]\(/g, '] (');
}

/** Text for a quick pick, where `$(name)` would draw an icon: shown as written. */
export function noIcons(s: string): string {
  return s.replace(/\$\(/g, '$\u200b(');
}

/** How long a request has waited, as "45s", "12m", "2h 14m" or "3d 4h"; undefined when unknown. */
export function waitedFor(row: NeedsYouRow, now: number): string | undefined {
  const at = row.waitingSince ? Date.parse(row.waitingSince) : NaN;
  if (!Number.isFinite(at)) return undefined;
  const s = Math.max(0, Math.floor((now - at) / 1000));
  if (s < 60) return `${String(s)}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${String(m)}m`;
  const h = Math.floor(m / 60);
  if (h < 24) return m % 60 ? `${String(h)}h ${String(m % 60)}m` : `${String(h)}h`;
  const d = Math.floor(h / 24);
  return h % 24 ? `${String(d)}d ${String(h % 24)}h` : `${String(d)}d`;
}

export const KIND_LABEL: Record<NeedsYouKind, string> = {
  question: 'Question',
  approval: 'Approval',
  'pipeline-change': 'Pipeline change',
  other: 'Waiting',
};

/** What a notification says about one request. */
export function notificationText(row: NeedsYouRow): string {
  const id = row.identifier;
  const what = plainText(row.summary);
  switch (row.kind) {
    case 'question': {
      const ask = what ? `${id} asks: ${what}` : `${id} has a question for you.`;
      return row.suggestion ? `${ask} A drafted answer is ready.` : ask;
    }
    case 'approval':
      return what ? `${id} waits for your approval: ${what}` : `${id} waits for your approval.`;
    case 'pipeline-change':
      return what
        ? `${id} holds a push that changes pipeline files: ${what}`
        : `${id} holds a push that changes pipeline files.`;
    case 'other':
      return what ? `${id} waits on you: ${what}` : `${id} waits on you.`;
  }
}

/** What a notification says about several requests at once. */
export function manyText(n: number): string {
  return `${String(n)} agents need you.`;
}

/** At most this many requests get a notification each; more get one together. */
export const EACH_MAX = 3;

export type Action = 'send-draft' | 'reply' | 'approve' | 'reject' | 'open';

export const ACTION_LABEL: Record<Action, string> = {
  'send-draft': 'Send draft…',
  reply: 'Reply…',
  approve: 'Approve…',
  reject: 'Reject',
  open: 'Open',
};

/**
 * The answers a request gets in the editor. A question takes typed text,
 * and one with a drafted answer also Send draft (shown in full before it
 * goes; Reply starts from the draft); an approval or a held pipeline push
 * only Approve or Reject (the daemon approves a reply whose first word is
 * "ok", "yes" or "approve", so typed text never goes to one). A token that
 * may not answer (viewer), or a kind this extension does not know, gets
 * Open only.
 */
export function actionsFor(kind: NeedsYouKind, canAnswer: boolean, drafted = false): Action[] {
  if (!canAnswer) return ['open'];
  switch (kind) {
    case 'question':
      return drafted ? ['send-draft', 'reply', 'open'] : ['reply', 'open'];
    case 'approval':
    case 'pipeline-change':
      return ['approve', 'reject', 'open'];
    case 'other':
      return ['open'];
  }
}

/** Whether a token of `scope` may answer (operator and admin); an unknown scope is let try. */
export function scopeCanAnswer(scope: string | undefined): boolean {
  return scope !== 'viewer';
}

export interface StatusBarView {
  text: string;
  /** Plain text: who waits, one line each. */
  tooltip: string;
  /** Someone waits on you: the item is drawn as a warning. */
  attention: boolean;
  /** What a click does: answer who waits, review, or show the crew. */
  click: 'needsYou' | 'review' | 'show';
}

/** An issue ready for your review, as the status bar lists it. */
export interface ToReview {
  identifier: string;
  title: string;
}

/**
 * The status bar item for `sum`, and the issues ready for review: "3
 * working" while nothing waits; "1 needs you · 3 working" while someone
 * waits on you; "1 needs you · 2 to review · 3 working" once reviews wait
 * too, and "2 to review · 3 working" while only reviews wait (drawn as a
 * warning only while someone waits on you).
 */
export function statusBarView(
  sum: Summary,
  now: number,
  review: readonly ToReview[] = [],
): StatusBarView {
  const project = sum.projectName ? ` · ${sum.projectName}` : '';
  const working = `${String(sum.running)} working`;
  if (sum.waiting === 0 && review.length === 0) {
    return {
      text: `$(hubot) ${working}`,
      tooltip: `Itervox${project}: ${working}, nobody waits on you. Click to show the crew.`,
      attention: false,
      click: 'show',
    };
  }
  const lines = sum.needsYou.slice(0, 5).map((r) => {
    const wait = waitedFor(r, now);
    const what = plainText(r.summary, 80);
    return `${r.identifier} · ${KIND_LABEL[r.kind]}${wait ? ` · ${wait}` : ''}${what ? ` · ${what}` : ''}`;
  });
  const more = sum.waiting - lines.length;
  if (more > 0)
    lines.push(
      lines.length > 0
        ? `and ${String(more)} more`
        : `${String(more)} waiting; this daemon does not list them`,
    );
  const needs = `${String(sum.waiting)} ${sum.waiting === 1 ? 'needs' : 'need'} you`;
  if (review.length === 0) {
    return {
      text: `$(bell-dot) ${needs} · ${working}`,
      tooltip: [`Itervox${project}: waiting on you`, ...lines, 'Click to answer.'].join('\n'),
      attention: true,
      click: 'needsYou',
    };
  }
  const toReview = review.slice(0, 5).map((r) => {
    const title = plainText(r.title, 80);
    return title ? `${r.identifier} · ${title}` : r.identifier;
  });
  if (review.length > toReview.length)
    toReview.push(`and ${String(review.length - toReview.length)} more`);
  const waiting = sum.waiting > 0;
  const head = waiting ? `$(bell-dot) ${needs} ·` : '$(git-pull-request)';
  return {
    text: `${head} ${String(review.length)} to review · ${working}`,
    tooltip: [
      ...(waiting ? [`Itervox${project}: waiting on you`, ...lines] : []),
      `${waiting ? 'Ready' : `Itervox${project}: ready`} for your review`,
      ...toReview,
      waiting ? 'Click to answer.' : 'Click to review.',
    ].join('\n'),
    attention: waiting,
    click: waiting ? 'needsYou' : 'review',
  };
}

/** A drafted answer as the Send draft confirmation shows it: the text, who drafted it, and its sources. */
export function draftDetail(row: NeedsYouRow): string {
  const d = row.suggestion;
  if (!d) return '';
  const parts = [plainText(row.summary, 200), '', d.text.replace(/\]\(/g, '] (')];
  const by = d.draftedBy ? `Drafted by ${plainText(d.draftedBy, 60)}` : 'Drafted';
  parts.push(
    '',
    d.sources.length > 0
      ? `${by}, from: ${d.sources.map((x) => plainText(x, 120)).join(', ')}`
      : `${by}.`,
  );
  return parts.join('\n');
}
