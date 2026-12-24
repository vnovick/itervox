// #390 — a failed run's fault class in words: whether the failure came from
// outside the run (and from what), from the run's own work, or is unknown.

const CAUSE_LABELS: Record<string, string> = {
  provider: 'the model provider',
  network: 'the network',
  disk: 'a full disk',
  forge: 'the git remote',
  tracker: 'the tracker',
  ci_infra: 'CI infrastructure',
  base_red: 'the base branch, already failing',
};

/** The label of a run's fault class and cause; undefined when it has none. */
export function faultLabel(faultClass?: string, faultCause?: string): string | undefined {
  if (!faultClass) return undefined;
  if (faultClass === 'exogenous') {
    const cause = faultCause ? (CAUSE_LABELS[faultCause] ?? faultCause) : 'an unknown cause';
    return `outside the run: ${cause}`;
  }
  if (faultClass === 'run') return "the run's own work";
  if (faultClass === 'unknown') return 'unknown';
  return faultClass;
}
