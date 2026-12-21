// #375 — the rules and copy of a stop (the daemon halt and a person's pause
// of one issue), shared by StopConfirmDialog, the halted banner, the command
// palette, the phone and their tests.

/**
 * The daemon's cap on a halt's or a stop's reason, in UTF-8 bytes (after
 * trimming); it answers 400 beyond it.
 */
export const STOP_REASON_MAX_BYTES = 500;

/** How many stopped issues the halted banner names before "and N more". */
export const HALT_STOPPED_SHOWN = 8;

/** The trimmed reason's size as the daemon counts it (UTF-8 bytes). */
export function reasonBytes(reason: string): number {
  return new TextEncoder().encode(reason.trim()).length;
}

/** What the halt does to the agents running now. */
export function haltStopLine(running: number): string {
  if (running <= 0) return 'No agent is running right now.';
  if (running === 1) return 'The running agent stops now.';
  return `All ${String(running)} running agents stop now.`;
}

/** What a halt does, for its confirm: `running` agents are running now. */
export function haltLines(running: number): string[] {
  return [
    haltStopLine(running),
    'Nothing new starts until you resume: no dispatch, retries, reviewers or automations.',
    'Workspaces and branches are kept. Each stopped issue stays paused until you resume it.',
  ];
}

/** What pausing one running issue does, for its confirm. */
export const ISSUE_PAUSE_LINES: readonly string[] = [
  'Its agent stops now. The workspace and branch are kept.',
  'The issue stays paused until you resume it.',
];

/** That the issues a halt stopped stay paused ('' for none). */
export function haltedIssuesLine(stopped: number): string {
  if (stopped <= 0) return '';
  if (stopped === 1) return 'The issue the halt stopped stays paused until you resume it.';
  return `The ${String(stopped)} issues the halt stopped stay paused until you resume each one.`;
}

/** What ending the halt does; the issues it stopped stay paused. */
export function haltResumeLine(stopped: number): string {
  const start = 'New work starts again as slots allow.';
  return stopped > 0 ? `${start} ${haltedIssuesLine(stopped)}` : start;
}
