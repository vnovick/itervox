import type { DiffFile, LaneFile, Plan, ReviewVerdict } from '../../../types/schemas';
import {
  stepCoversFile,
  stepFileMatches,
  type StepProgress,
} from '../../../components/itervox/plan/planFiles';

/** A reason a changed file deserves a look (a coloured dot in the change map). */
export interface WhyLook {
  kind: 'finding' | 'blocking' | 'tests' | 'lane';
  label: string;
}

export interface ChangeMapRow {
  file: DiffFile;
  /** The file name within its group's directory. */
  name: string;
  /** 1-based numbers of the plan steps whose files name this file. */
  steps: number[];
  /** True when a plan with steps exists and none of them names the file. */
  unplanned: boolean;
  why: WhyLook[];
}

export interface ChangeMapGroup {
  dir: string;
  rows: ChangeMapRow[];
}

/** One reviewer comment on a file. */
export interface FileFinding {
  path: string;
  line?: number;
  body: string;
  priority?: string;
  profile: string;
}

const ROOT_DIR = '';

/** The directory a file is grouped under ('' = the repository root). */
export function packageDir(path: string): string {
  const i = path.lastIndexOf('/');
  return i < 0 ? ROOT_DIR : path.slice(0, i + 1);
}

const TEST_PATH =
  /(_test\.go$|\.(test|spec)\.[cm]?[jt]sx?$|(^|\/)__tests__\/|(^|\/)tests?\/|_test\.py$|(^|\/)test_[^/]+\.py$|_spec\.rb$)/;

/** Whether a path looks like a test file. */
export function isTestPath(path: string): boolean {
  return TEST_PATH.test(path);
}

/** 1-based numbers of the steps whose files name `path`. */
export function stepsForFile(path: string, steps: Plan['steps']): number[] {
  const out: number[] = [];
  steps.forEach((s, i) => {
    if (stepCoversFile(s, path)) out.push(i + 1);
  });
  return out;
}

/** Every comment the reviewers left, flattened with its reviewer. */
export function reviewFindings(verdicts: readonly ReviewVerdict[] | undefined): FileFinding[] {
  const out: FileFinding[] = [];
  for (const v of verdicts ?? []) {
    for (const c of v.comments ?? []) out.push({ ...c, profile: v.profile });
  }
  return out;
}

/** A finding blocks merge when the reviewer marked it P0. */
export function isBlocking(f: Pick<FileFinding, 'priority'>): boolean {
  return f.priority?.toUpperCase() === 'P0';
}

const LANE_LOOK: Record<string, string> = {
  second_opinion: 'Second opinion',
  human: 'Needs a person',
};

/** Why a file deserves a look: reviewer findings, tests, lane flags. */
export function whyLook(
  path: string,
  findings: readonly FileFinding[],
  lanes: ReadonlyMap<string, string>,
): WhyLook[] {
  const out: WhyLook[] = [];
  const mine = findings.filter((f) => f.path === path);
  if (mine.some(isBlocking)) out.push({ kind: 'blocking', label: 'Blocking finding' });
  else if (mine.length > 0)
    out.push({ kind: 'finding', label: mine.length === 1 ? 'Finding' : 'Findings' });
  if (isTestPath(path)) out.push({ kind: 'tests', label: 'Tests' });
  const lane = lanes.get(path);
  if (lane && LANE_LOOK[lane]) out.push({ kind: 'lane', label: LANE_LOOK[lane] });
  return out;
}

/** path → lane, from the Lanes view's files. */
export function laneMap(files: readonly LaneFile[] | undefined): Map<string, string> {
  return new Map((files ?? []).map((f) => [f.path, f.lane]));
}

/**
 * The change map: changed files grouped by their package directory (groups
 * in the order the diff first names them, the repository root last), each
 * with the plan steps that name it and why it deserves a look.
 */
/**
 * Itervox's own bookkeeping (handoffs, decision logs, evidence under
 * .itervox/) is never "not planned": no plan names it, every run writes it.
 */
export function isBookkeeping(path: string): boolean {
  return path.startsWith('.itervox/');
}

export function buildChangeMap(
  files: readonly DiffFile[],
  plan: Plan | null | undefined,
  findings: readonly FileFinding[] = [],
  lanes: ReadonlyMap<string, string> = new Map(),
): ChangeMapGroup[] {
  const steps = plan?.steps ?? [];
  const groups = new Map<string, ChangeMapRow[]>();
  for (const file of files) {
    const dir = packageDir(file.path);
    const s = stepsForFile(file.path, steps);
    const row: ChangeMapRow = {
      file,
      name: file.path.slice(dir.length),
      steps: s,
      unplanned: steps.length > 0 && s.length === 0 && !isBookkeeping(file.path),
      why: whyLook(file.path, findings, lanes),
    };
    groups.set(dir, [...(groups.get(dir) ?? []), row]);
  }
  const out = [...groups.entries()].map(([dir, rows]) => ({ dir, rows }));
  return [...out.filter((g) => g.dir !== ROOT_DIR), ...out.filter((g) => g.dir === ROOT_DIR)];
}

/** The largest added + removed count of any file (the bars' scale); at least 1. */
export function changeScale(files: readonly DiffFile[]): number {
  return Math.max(1, ...files.map((f) => f.additions + f.deletions));
}

export interface PlanVsDiffRow {
  number: number;
  stepId: string;
  title: string;
  progress: StepProgress;
  changed: number;
  total: number;
}

/**
 * Plan vs. diff: for each step, how many of its files the diff changed —
 * all (done), some (partly) or none (not done). A glob counts as changed
 * when any changed path matches it.
 */
export function planVsDiff(
  plan: Plan | null | undefined,
  paths: readonly string[],
): PlanVsDiffRow[] {
  return (plan?.steps ?? []).map((s, i) => {
    const files = s.files.filter((f) => f.trim() !== '');
    const changed = files.filter((f) => paths.some((p) => stepFileMatches(f, p))).length;
    const progress: StepProgress =
      files.length === 0
        ? 'no_files'
        : changed === files.length
          ? 'done'
          : changed > 0
            ? 'partly'
            : 'not_done';
    return { number: i + 1, stepId: s.id, title: s.title, progress, changed, total: files.length };
  });
}

/** Changed paths no plan step names (empty when there is no plan or no step). */
export function unplannedFiles(plan: Plan | null | undefined, paths: readonly string[]): string[] {
  const steps = plan?.steps ?? [];
  if (steps.length === 0) return [];
  return paths.filter((p) => !isBookkeeping(p) && stepsForFile(p, steps).length === 0);
}
