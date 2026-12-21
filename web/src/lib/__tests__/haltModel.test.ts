import { describe, expect, it } from 'vitest';
import {
  ISSUE_PAUSE_LINES,
  STOP_REASON_MAX_BYTES,
  haltLines,
  haltResumeLine,
  haltStopLine,
  haltedIssuesLine,
  reasonBytes,
} from '../haltModel';

// #375 — the copy of a stop and its reason limit.
describe('haltModel', () => {
  it('counts the trimmed reason in UTF-8 bytes, as the daemon does', () => {
    expect(reasonBytes('  deploy  ')).toBe(6);
    expect(reasonBytes('é')).toBe(2);
    expect(reasonBytes('é'.repeat(250))).toBe(STOP_REASON_MAX_BYTES);
    expect(reasonBytes('é'.repeat(251))).toBeGreaterThan(STOP_REASON_MAX_BYTES);
  });

  it('says what happens to the agents running now', () => {
    expect(haltStopLine(0)).toBe('No agent is running right now.');
    expect(haltStopLine(1)).toBe('The running agent stops now.');
    expect(haltStopLine(3)).toBe('All 3 running agents stop now.');
  });

  it('says what a halt does: agents stop, nothing starts, work is kept', () => {
    expect(haltLines(2)).toEqual([
      'All 2 running agents stop now.',
      'Nothing new starts until you resume: no dispatch, retries, reviewers or automations.',
      'Workspaces and branches are kept. Each stopped issue stays paused until you resume it.',
    ]);
  });

  it('says what pausing one issue does', () => {
    expect(ISSUE_PAUSE_LINES).toEqual([
      'Its agent stops now. The workspace and branch are kept.',
      'The issue stays paused until you resume it.',
    ]);
  });

  it('says the stopped issues stay paused when the halt ends', () => {
    expect(haltedIssuesLine(0)).toBe('');
    expect(haltedIssuesLine(1)).toBe(
      'The issue the halt stopped stays paused until you resume it.',
    );
    expect(haltResumeLine(0)).toBe('New work starts again as slots allow.');
    expect(haltResumeLine(1)).toBe(
      'New work starts again as slots allow. The issue the halt stopped stays paused until you resume it.',
    );
    expect(haltResumeLine(4)).toBe(
      'New work starts again as slots allow. The 4 issues the halt stopped stay paused until you resume each one.',
    );
  });
});
