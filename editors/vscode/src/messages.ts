// The messages between the extension host and the panel's page
// (media/main.js). The page never talks to the daemon: it gets the Floor's
// input, cues and the status from the host, and tells the host what was
// clicked.

import type { FloorCue, FloorInput } from './floor';
import type { Status } from './status';

/** Host → page. */
export type HostMessage =
  | { type: 'floor'; input: FloorInput }
  | { type: 'cues'; cues: FloorCue[] }
  | { type: 'status'; status: Status };

/** Page → host. */
export type PageMessage =
  | { type: 'ready' }
  | { type: 'select'; identifier: string }
  | { type: 'setToken' }
  | { type: 'openDashboard' };

/** A message from the page, or null when it is not one. */
export function readPageMessage(raw: unknown): PageMessage | null {
  if (typeof raw !== 'object' || raw === null) return null;
  const m = raw as { type?: unknown; identifier?: unknown };
  switch (m.type) {
    case 'ready':
    case 'setToken':
    case 'openDashboard':
      return { type: m.type };
    case 'select':
      return typeof m.identifier === 'string' ? { type: 'select', identifier: m.identifier } : null;
    default:
      return null;
  }
}

// Tracker identifiers ("DEMO-12", "#12", "owner/repo#12", "local:7"), as the
// dashboard accepts them in ?issue= (web/src/hooks/useUrlState.ts).
const ISSUE_ID = /^[A-Za-z0-9#][A-Za-z0-9_.\-#/:]{0,127}$/;

/** Whether `s` is an issue identifier the dashboard would accept (and this extension acts on). */
export function isIssueId(s: string): boolean {
  return ISSUE_ID.test(s);
}

/**
 * The dashboard's page for an issue: `<base>/?issue=<identifier>` opens it
 * in the issue panel. The dashboard itself for an identifier it would not
 * accept. Only `#` is escaped (every other character an identifier may hold
 * is fine in a query), so the link has a `%` only when it must.
 */
export function issueLink(base: string, identifier: string): string {
  if (!ISSUE_ID.test(identifier)) return `${base}/`;
  return `${base}/?issue=${identifier.replace(/#/g, '%23')}`;
}
