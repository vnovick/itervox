// The Projects view's list: one row per itervox project running on this
// machine. While the editor is connected to the hub, the hub's members
// (each with its own summary, as the hub last read it), plus any daemon
// the hub does not serve (--no-hub, hub.enabled: false); otherwise every
// live daemon in the registry, each asked for its health and, with a token
// this editor may send it, its summary. Text from daemons is shown as plain
// text. Nothing here imports vscode.

import { daemonClient, parseJSON } from './client';
import type { HubState } from './hub';
import { plainText } from './needsYou';
import type { DaemonRecord } from './registry';
import { readSummary, type Summary } from './summary';
import { basename } from 'node:path';

export type ProjectHealth = 'ok' | 'unreachable' | 'unauthorized' | 'error';

/** One project on the machine. */
export interface ProjectRow {
  /** Its WORKFLOW.md: the row's identity. */
  key: string;
  name: string;
  /** Its folder (what Open project opens). */
  dir: string;
  /** The daemon's own address (Open dashboard). */
  base: string;
  version: string;
  health: ProjectHealth;
  /** Why it is not ok, as plain text. */
  problem?: string;
  summary?: Summary;
  /** The daemon this window is connected to. */
  thisWindow: boolean;
  /** Where the row came from. */
  from: 'hub' | 'registry';
}

export interface ProjectsState {
  hub: HubState['kind'];
  /** The hub's address, while one serves. */
  hubOrigin?: string;
  rows: ProjectRow[];
}

export interface ProjectsDeps {
  hub(): Promise<HubState>;
  daemons(): Promise<readonly DaemonRecord[]>;
  /** Whether the record's daemon answers its health check, as itself (machine.ts). */
  healthy(rec: DaemonRecord): Promise<boolean>;
  /**
   * The token a daemon's summary may be read with: this window's, for the
   * daemon this window found; else the daemon's own token file. Never one
   * found for another daemon.
   */
  tokenFor(rec: DaemonRecord): Promise<string | undefined>;
  /** The WORKFLOW.md of the daemon this window is connected to. */
  thisWindow(): string | undefined;
  fetch?: typeof fetch;
}

const HEALTH_TEXT: Record<Exclude<ProjectHealth, 'ok'>, string> = {
  unreachable: 'not answering',
  unauthorized: 'needs an access token',
  error: 'answered with an error',
};

/** A row's line in the view: "2 running · 1 needs you", or what is wrong; "this window" after it. */
export function projectDescription(row: ProjectRow): string {
  const parts: string[] = [];
  if (row.health !== 'ok') parts.push(HEALTH_TEXT[row.health]);
  else if (row.summary) {
    parts.push(`${String(row.summary.running)} running`);
    const n = row.summary.waiting;
    if (n > 0) parts.push(`${String(n)} ${n === 1 ? 'needs' : 'need'} you`);
  }
  if (row.thisWindow) parts.push('this window');
  return parts.join(' · ');
}

/** A row's tooltip: the project, its folder, the daemon's address and version, and what is wrong. */
export function projectTooltip(row: ProjectRow): string {
  const lines = [row.name, row.dir, `${row.base}${row.version ? ` · itervox ${row.version}` : ''}`];
  const desc = projectDescription(row);
  if (desc) lines.push(desc);
  if (row.problem) lines.push(row.problem);
  lines.push(row.from === 'hub' ? 'Listed by the hub.' : 'Listed from the daemon registry.');
  return lines.join('\n');
}

async function registryRow(
  deps: ProjectsDeps,
  rec: DaemonRecord,
  thisWindow: string | undefined,
): Promise<ProjectRow> {
  const row: ProjectRow = {
    key: rec.workflow,
    name: basename(rec.projectDir) || rec.projectDir,
    dir: rec.projectDir,
    base: rec.base,
    version: rec.version,
    health: 'ok',
    thisWindow: rec.workflow === thisWindow,
    from: 'registry',
  };
  if (!(await deps.healthy(rec))) return { ...row, health: 'unreachable' };
  const token = rec.tokenRequired ? ((await deps.tokenFor(rec)) ?? '') : '';
  if (rec.tokenRequired && token === '') {
    return {
      ...row,
      health: 'unauthorized',
      problem:
        rec.tokenSource === 'supervisor'
          ? 'The Itervox app started it and keeps its token: connect to the hub to see it here.'
          : 'Its token cannot be read here: connect to the hub, or open the project and set a token.',
    };
  }
  const res = await daemonClient(rec.base, token, deps.fetch).get('/api/v1/summary');
  if (!res) return { ...row, health: 'unreachable' };
  if (res.status === 401 || res.status === 403)
    return { ...row, health: 'unauthorized', problem: 'It refused the token this editor has.' };
  const summary = res.status === 200 ? readSummary(parseJSON(res.body)) : null;
  return summary
    ? { ...row, summary }
    : { ...row, health: 'error', problem: `It answered ${String(res.status)}.` };
}

const byName = (a: ProjectRow, b: ProjectRow): number =>
  a.name.localeCompare(b.name) || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0);

/** The projects on the machine now. */
export async function readProjects(deps: ProjectsDeps): Promise<ProjectsState> {
  const [hub, daemons] = await Promise.all([deps.hub(), deps.daemons()]);
  const thisWindow = deps.thisWindow();
  const hubOrigin = hub.kind === 'absent' ? undefined : hub.lock.origin;
  const rows: ProjectRow[] = [];
  const listed = new Set<string>();
  if (hub.kind === 'connected') {
    for (const p of hub.projects) {
      listed.add(p.workflow);
      rows.push({
        key: p.workflow,
        name: p.name,
        dir: p.projectDir,
        base: p.base,
        version: p.version,
        health: p.health,
        ...(p.health !== 'ok' && p.error ? { problem: plainText(p.error, 200) } : {}),
        ...(p.summary ? { summary: p.summary } : {}),
        thisWindow: p.workflow === thisWindow,
        from: 'hub',
      });
    }
  }
  const rest = daemons.filter((d) => !listed.has(d.workflow));
  rows.push(...(await Promise.all(rest.map((d) => registryRow(deps, d, thisWindow)))));
  return { hub: hub.kind, ...(hubOrigin ? { hubOrigin } : {}), rows: rows.sort(byName) };
}
