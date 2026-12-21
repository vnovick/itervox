import type { Plan, PlanStep } from '../../../types/schemas';

function escapeRegExp(s: string): string {
  return s.replace(/[.+?^${}()|[\]\\]/g, '\\$&');
}

/**
 * Whether a file a plan step names matches a repository path. The planner
 * may write a full path, a path's tail (`tracker/jira/issue.go` for
 * `internal/tracker/jira/issue.go`) or a glob (`*` within one segment,
 * `**` across segments), so the step's file matches whole trailing path
 * segments.
 */
export function stepFileMatches(stepFile: string, path: string): boolean {
  const pattern = stepFile.trim().replace(/^\.\//, '').replace(/\/+$/, '');
  if (pattern === '') return false;
  if (!pattern.includes('*')) return path === pattern || path.endsWith(`/${pattern}`);
  const re = pattern
    .split('**')
    .map((part) => escapeRegExp(part).replace(/\*/g, '[^/]*'))
    .join('.*');
  return new RegExp(`(^|/)${re}$`).test(path);
}

/** How much of a step the diff covers: all its files changed, some, none, or it names none. */
export type StepProgress = 'done' | 'partly' | 'not_done' | 'no_files';

/** Whether a step's files name `path`. */
export function stepCoversFile(step: PlanStep, path: string): boolean {
  return step.files.some((f) => stepFileMatches(f, path));
}

/** The directory a blast-radius row counts a file under: its top two segments. */
export function blastArea(path: string): string {
  const parts = path.replace(/^\.\//, '').split('/').filter(Boolean);
  if (parts.length <= 1) return 'repo root';
  return parts.slice(0, Math.min(2, parts.length - 1)).join('/');
}

export interface BlastRow {
  area: string;
  files: number;
}

/**
 * The plan's blast radius: every distinct file its steps name, grouped by
 * the top two path segments, largest first (then by name).
 */
export function blastRadius(steps: Plan['steps']): BlastRow[] {
  const files = new Set<string>();
  for (const s of steps) for (const f of s.files) if (f.trim()) files.add(f.trim());
  const counts = new Map<string, number>();
  for (const f of files) {
    const area = blastArea(f);
    counts.set(area, (counts.get(area) ?? 0) + 1);
  }
  return [...counts.entries()]
    .map(([area, n]) => ({ area, files: n }))
    .sort((a, b) => b.files - a.files || a.area.localeCompare(b.area));
}
