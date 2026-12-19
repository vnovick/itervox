// A profile's track record over the outcomes window: the facts the Agents
// page shows on every profile (and crew mode on its cards), from
// GET /api/v1/outcomes. Measured, never estimated.

import type { OutcomesResponse } from '../../types/schemas';

export type OutcomeRow = NonNullable<OutcomesResponse['profiles']>[number];
export interface RecordFact {
  label: string;
  value: string;
}

/** The outcomes row for a profile; the default profile's runs have no name. */
export function recordFor(name: string, rows: readonly OutcomeRow[]): OutcomeRow | undefined {
  const unnamed = name === '' || name === 'default';
  return rows.find((r) => r.name === name || (unnamed && r.name === ''));
}

const pct = (n: number) => `${String(Math.round(n * 100))}%`;

function duration(ms: number): string {
  const min = Math.round(ms / 60000);
  if (min < 1) return '<1 min';
  if (min < 90) return `${String(min)} min`;
  return `${(min / 60).toFixed(1)} h`;
}

/** The record as short facts; empty when the profile has not run lately. */
export function trackRecord(row: OutcomeRow | undefined): RecordFact[] {
  if (!row || row.runs === 0) return [];
  const out = [
    { label: 'Runs', value: String(row.runs) },
    { label: 'Succeeded', value: row.finished > 0 ? pct(row.successRate) : '—' },
  ];
  if (row.prs > 0) {
    const reverted = row.prsReverted > 0 ? `, ${String(row.prsReverted)} reverted` : '';
    out.push({
      label: 'PRs merged',
      value: `${String(row.prsMerged)} of ${String(row.prs)}${reverted}`,
    });
  }
  if (row.medianElapsedMs > 0)
    out.push({ label: 'Typical run', value: duration(row.medianElapsedMs) });
  return out;
}
