import { describe, expect, it } from 'vitest';
import { LAYER_GAP_X, ROW_GAP_Y, SKIP_OFFSET_Y, layoutPlanFlow } from '../planLayout';
import { blastArea, blastRadius, stepFileMatches } from '../planFiles';
import {
  draftedByLabel,
  effectiveAnswers,
  planByline,
  planStatusPill,
  planTokens,
} from '../planFormat';
import { makePlan } from './planFixture';

const n = (id: string) => ({ id, label: id.toUpperCase() });

describe('layoutPlanFlow', () => {
  it('puts each node one layer after its deepest predecessor', () => {
    const placed = layoutPlanFlow(
      [n('a'), n('b'), n('c'), n('d')],
      [
        { from: 'a', to: 'b' },
        { from: 'b', to: 'c' },
        { from: 'a', to: 'c' },
        { from: 'a', to: 'd' },
      ],
    );
    const layer = Object.fromEntries(placed.map((p) => [p.node.id, p.layer]));
    expect(layer).toEqual({ a: 0, b: 1, c: 2, d: 1 });
    const b = placed.find((p) => p.node.id === 'b');
    const d = placed.find((p) => p.node.id === 'd');
    expect(b?.x).toBe(LAYER_GAP_X);
    // Two nodes in layer 1 centred around y = 0, in input order, dropped
    // by SKIP_OFFSET_Y because a -> c jumps over layer 1.
    expect(b?.y).toBe(-ROW_GAP_Y / 2 + SKIP_OFFSET_Y);
    expect(d?.y).toBe(ROW_GAP_Y / 2 + SKIP_OFFSET_Y);
  });

  it('is deterministic, ignores bad edges and places cycle nodes', () => {
    const nodes = [n('a'), n('b'), n('c')];
    const edges = [
      { from: 'a', to: 'b' },
      { from: 'b', to: 'c' },
      { from: 'c', to: 'b' }, // cycle b <-> c
      { from: 'a', to: 'zz' }, // unknown node
      { from: 'a', to: 'a' }, // self edge
    ];
    const first = layoutPlanFlow(nodes, edges);
    expect(layoutPlanFlow(nodes, edges)).toEqual(first);
    const layer = Object.fromEntries(first.map((p) => [p.node.id, p.layer]));
    expect(layer.a).toBe(0);
    expect(layer.b).toBe(1);
    expect(layer.c).toBe(2);
  });

  it('lays out isolated nodes in the first layer and handles no nodes', () => {
    expect(layoutPlanFlow([], [])).toEqual([]);
    const placed = layoutPlanFlow([n('x'), n('y')], []);
    expect(placed.map((p) => [p.layer, p.row])).toEqual([
      [0, 0],
      [0, 1],
    ]);
  });
});

describe('layoutPlanFlow skipped layers', () => {
  it('drops a layer an edge jumps over, so the edge does not run behind it', () => {
    const placed = layoutPlanFlow(
      [
        { id: 'a', label: 'A', status: 'changed' },
        { id: 'b', label: 'B', status: 'new' },
        { id: 'c', label: 'C', status: 'external' },
      ],
      [
        { from: 'a', to: 'b' },
        { from: 'b', to: 'c' },
        { from: 'a', to: 'c' },
      ],
    );
    const y = Object.fromEntries(placed.map((p) => [p.node.id, p.y]));
    expect(y.a).toBe(0);
    expect(y.c).toBe(0);
    expect(y.b).toBe(SKIP_OFFSET_Y);
  });
});

describe('plan files', () => {
  it('matches full paths, path tails and globs', () => {
    expect(stepFileMatches('internal/a/b.go', 'internal/a/b.go')).toBe(true);
    expect(stepFileMatches('a/b.go', 'internal/a/b.go')).toBe(true);
    expect(stepFileMatches('b.go', 'internal/a/xb.go')).toBe(false);
    expect(stepFileMatches('jira/*_test.go', 'internal/tracker/jira/issue_test.go')).toBe(true);
    expect(stepFileMatches('jira/*_test.go', 'internal/tracker/jira/sub/x_test.go')).toBe(false);
    expect(stepFileMatches('internal/**/x.go', 'internal/a/b/x.go')).toBe(true);
    expect(stepFileMatches('  ', 'x')).toBe(false);
  });

  it('groups the blast radius by the top two path segments', () => {
    expect(blastArea('go.sum')).toBe('repo root');
    expect(blastArea('docs/x.md')).toBe('docs');
    expect(blastArea('internal/tracker/jira/issue.go')).toBe('internal/tracker');
    const rows = blastRadius([
      { id: 's1', title: 't', files: ['internal/tracker/a.go', 'internal/tracker/b.go'] },
      { id: 's2', title: 't', files: ['internal/tracker/a.go', 'cmd/itervox/x.go', 'go.sum'] },
    ]);
    expect(rows).toEqual([
      { area: 'internal/tracker', files: 2 },
      { area: 'cmd/itervox', files: 1 },
      { area: 'repo root', files: 1 },
    ]);
  });
});

describe('plan format', () => {
  it('labels status, author, byline and tokens', () => {
    expect(planStatusPill('draft')).toBe('pill-warn');
    expect(planStatusPill('odd')).toBe('pill-neutral');
    expect(draftedByLabel('profile:planner')).toBe('planner');
    expect(draftedByLabel('agent.command')).toBe('the agent command');
    expect(draftedByLabel(undefined)).toBe('');
    const now = Date.parse('2026-12-09T08:24:00Z');
    expect(
      planByline(
        makePlan({ revision: 2, updatedAt: '2026-12-09T08:20:00Z', draftedBy: 'profile:p' }),
        now,
      ),
    ).toBe('Plan v2 · drafted 4m ago by p');
    expect(planByline(makePlan({ status: 'approved' }), now)).toBe('Plan v1 · approved');
    expect(planTokens(makePlan({ tokens: { input: 41000, output: 3200 } }))).toBe(
      '41.0k in · 3.2k out',
    );
    expect(planTokens(makePlan())).toBe('');
  });

  it('answers each question with the pick, else the recommended option', () => {
    const plan = makePlan({
      questions: [
        { id: 'q1', text: 'a', options: ['x', 'y'], recommended: 1 },
        { id: 'q2', text: 'b', options: ['x', 'y'] },
        { id: 'q3', text: 'c', options: ['x', 'y'], recommended: 0 },
      ],
    });
    expect(effectiveAnswers(plan, { q3: 'y' })).toEqual({ q1: 'y', q3: 'y' });
  });
});
