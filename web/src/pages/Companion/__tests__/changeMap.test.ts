import { describe, expect, it } from 'vitest';
import {
  isBookkeeping,
  buildChangeMap,
  changeScale,
  isTestPath,
  laneMap,
  packageDir,
  planVsDiff,
  reviewFindings,
  stepsForFile,
  unplannedFiles,
  whyLook,
} from '../review/changeMapModel';
import { PlanSchema } from '../../../types/schemas';
import { draftPlanJson } from '../../../components/itervox/plan/__tests__/planFixture';

const plan = PlanSchema.parse(draftPlanJson);
const file = (path: string, additions = 1, deletions = 0) => ({
  path,
  status: 'modified',
  additions,
  deletions,
});

describe('change map', () => {
  const files = [
    file('internal/tracker/jira/issue.go', 164, 22),
    file('internal/tracker/jira/issue_test.go', 88),
    file('go.sum', 2, 2),
    file('cmd/itervox/outbox_flusher.go', 71, 30),
    file('internal/tracker/jira/writes.go', 58, 9),
  ];

  it('groups by package directory, the repository root last', () => {
    const groups = buildChangeMap(files, plan);
    expect(groups.map((g) => g.dir)).toEqual(['internal/tracker/jira/', 'cmd/itervox/', '']);
    expect(groups[0]?.rows.map((r) => r.name)).toEqual(['issue.go', 'issue_test.go', 'writes.go']);
  });

  it('maps each file to the plan steps naming it and flags unplanned files', () => {
    expect(stepsForFile('internal/tracker/jira/issue.go', plan.steps)).toEqual([1]);
    expect(stepsForFile('internal/tracker/jira/writes.go', plan.steps)).toEqual([2]);
    expect(stepsForFile('internal/tracker/jira/issue_test.go', plan.steps)).toEqual([3]);
    const groups = buildChangeMap(files, plan);
    const root = groups.find((g) => g.dir === '');
    expect(root?.rows[0]?.unplanned).toBe(true);
    expect(root?.rows[0]?.steps).toEqual([]);
    // Without a plan nothing is "unplanned".
    expect(buildChangeMap(files, null).every((g) => g.rows.every((r) => !r.unplanned))).toBe(true);
  });

  it('says why to look: findings, tests and lane flags only', () => {
    const findings = reviewFindings([
      {
        profile: 'reviewer',
        verdict: 'block',
        recordedAt: 'x',
        comments: [
          { path: 'internal/tracker/jira/issue.go', line: 209, body: 'short page', priority: 'P0' },
          { path: 'cmd/itervox/outbox_flusher.go', body: 'nit', priority: 'P2' },
        ],
      },
    ]);
    expect(findings[0]?.profile).toBe('reviewer');
    const lanes = laneMap([
      { ...file('go.sum'), lane: 'second_opinion', findings: [] },
      { ...file('internal/tracker/jira/writes.go'), lane: 'auto', findings: [] },
    ]);
    expect(whyLook('internal/tracker/jira/issue.go', findings, lanes)).toEqual([
      { kind: 'blocking', label: 'Blocking finding' },
    ]);
    expect(whyLook('cmd/itervox/outbox_flusher.go', findings, lanes)).toEqual([
      { kind: 'finding', label: 'Finding' },
    ]);
    expect(whyLook('internal/tracker/jira/issue_test.go', findings, lanes)).toEqual([
      { kind: 'tests', label: 'Tests' },
    ]);
    expect(whyLook('go.sum', findings, lanes)).toEqual([{ kind: 'lane', label: 'Second opinion' }]);
    expect(whyLook('internal/tracker/jira/writes.go', findings, lanes)).toEqual([]);
    expect(reviewFindings(undefined)).toEqual([]);
  });

  it('recognises test paths and package dirs, and scales to the largest file', () => {
    expect(isTestPath('web/src/x/__tests__/a.ts')).toBe(true);
    expect(isTestPath('web/src/a.test.tsx')).toBe(true);
    expect(isTestPath('pkg/a_test.go')).toBe(true);
    expect(isTestPath('pkg/attest.go')).toBe(false);
    expect(packageDir('a/b/c.go')).toBe('a/b/');
    expect(packageDir('c.go')).toBe('');
    expect(changeScale(files)).toBe(186);
    expect(changeScale([])).toBe(1);
  });
});

describe('plan vs. diff', () => {
  it('marks each step done, partly or not done, and lists unplanned files', () => {
    const paths = ['internal/tracker/jira/issue.go', 'cmd/itervox/outbox_flusher.go', 'go.sum'];
    const rows = planVsDiff(plan, paths);
    expect(rows.map((r) => [r.number, r.progress, r.changed, r.total])).toEqual([
      [1, 'done', 1, 1],
      [2, 'partly', 1, 2],
      [3, 'not_done', 0, 1],
    ]);
    expect(unplannedFiles(plan, paths)).toEqual(['go.sum']);
  });

  it('handles steps without files and a missing plan', () => {
    const p = PlanSchema.parse({
      identifier: 'A',
      status: 'draft',
      steps: [{ id: 's', title: 't' }],
    });
    expect(planVsDiff(p, ['x'])[0]?.progress).toBe('no_files');
    expect(planVsDiff(null, ['x'])).toEqual([]);
    expect(unplannedFiles(undefined, ['x'])).toEqual([]);
  });
});

describe('itervox bookkeeping', () => {
  it('never counts .itervox/ files as not planned', () => {
    const plan = { steps: [{ id: 's1', title: 'T', files: ['a.go'] }] } as unknown as Parameters<
      typeof unplannedFiles
    >[0];
    expect(isBookkeeping('.itervox/handoff/x_plan.md')).toBe(true);
    expect(unplannedFiles(plan, ['.itervox/handoff/x_agent.md', 'b.go', 'a.go'])).toEqual(['b.go']);
  });
});
