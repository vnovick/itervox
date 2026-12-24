import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { render } from '../../../test/render';
import { quickstartScenario } from '../../../test/fixtures/scenarios';
import type { StateSnapshot } from '../../../types/schemas';
import { draftPlanJson } from '../../../components/itervox/plan/__tests__/planFixture';
import Companion from '..';

vi.mock('../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

// The page keeps its own snapshot stream; the store is seeded here instead.
vi.mock('../../../hooks/useItervoxSSE', () => ({ useItervoxSSE: () => undefined }));
vi.mock('@xyflow/react', () => ({
  Position: { Left: 'left', Right: 'right', Top: 'top', Bottom: 'bottom' },
  ReactFlow: () => <div data-testid="react-flow" />,
  Background: () => null,
}));

const ID = 'ITV-412';

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const diff = {
  identifier: ID,
  base: 'main',
  mergeBase: '0123456789abcdef',
  hunksAllowed: true,
  source: 'pr',
  sources: ['pr', 'worktree'],
  prUrl: 'https://github.com/o/r/pull/368',
  files: [
    { path: 'internal/tracker/jira/issue.go', status: 'modified', additions: 164, deletions: 22 },
    { path: 'internal/tracker/jira/issue_test.go', status: 'added', additions: 88, deletions: 0 },
    { path: 'go.sum', status: 'modified', additions: 2, deletions: 2 },
  ],
};

const issue = {
  identifier: ID,
  title: 'Retry Jira comments without posting duplicates',
  state: 'In Review',
  orchestratorState: 'idle',
  branchName: 'itv-412/jira-comment-keys',
  review: {
    verdicts: [
      {
        profile: 'reviewer',
        verdict: 'block',
        recordedAt: '2026-12-09T09:00:00Z',
        comments: [
          {
            path: 'internal/tracker/jira/issue.go',
            line: 209,
            body: 'Short page.',
            priority: 'P0',
          },
        ],
      },
    ],
    outcome: { blocked: true, approvals: 0, blocks: 1 },
  },
};

function routes(planStatus = 'approved') {
  mockFetch.mockImplementation((input: RequestInfo | URL) => {
    const url = input as string;
    if (url.includes('/diff?file=')) {
      return Promise.resolve(
        json({
          identifier: ID,
          base: 'main',
          file: diff.files[0],
          patch: '@@ -1,1 +1,1 @@\n-old line\n+new line\n',
          bytes: 10,
          maxBytes: 100,
        }),
      );
    }
    if (url.endsWith('/diff')) return Promise.resolve(json(diff));
    // Approved by default: a plan still waiting on the operator holds the
    // page on Plan.
    if (url.endsWith('/plan'))
      return Promise.resolve(json({ ...draftPlanJson, identifier: ID, status: planStatus }));
    if (url.endsWith('/lanes')) {
      return Promise.resolve(
        json({
          identifier: ID,
          base: 'main',
          mergeBase: 'x',
          enforced: true,
          lane: 'second_opinion',
          files: [{ ...diff.files[2], lane: 'second_opinion' }],
        }),
      );
    }
    if (url.endsWith('/context'))
      return Promise.resolve(json({ error: { code: 'x', message: 'none' } }, 404));
    if (url.endsWith('/evidence')) {
      return Promise.resolve(json({ error: { code: 'not_supported', message: 'no' } }, 503));
    }
    if (url.endsWith(`/issues/${ID}`)) return Promise.resolve(json(issue));
    return Promise.resolve(json({ error: { code: 'nf', message: 'not found' } }, 404));
  });
}

function snapshot(over: Partial<StateSnapshot> = {}): StateSnapshot {
  return {
    ...quickstartScenario.snapshot,
    capabilities: ['issue_plan', 'run_context', 'issue_evidence'],
    ...over,
  };
}

beforeEach(() => {
  mockFetch.mockReset();
  routes();
});
afterEach(() => {
  window.history.replaceState(null, '', '/');
});

describe('Companion page', () => {
  it('follows the issue into Review: change map, plan vs. diff, findings and a file diff', async () => {
    render(<Companion identifier={ID} />, { snapshot: snapshot() });
    expect(await screen.findByTestId('review-mode')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Review' })).toHaveAttribute('aria-selected', 'true');
    expect(
      await screen.findByText('Retry Jira comments without posting duplicates'),
    ).toBeInTheDocument();

    const row = await screen.findByTestId('change-row-internal/tracker/jira/issue.go');
    expect(row).toHaveTextContent('Blocking finding');
    expect(screen.getByTestId('change-row-internal/tracker/jira/issue_test.go')).toHaveTextContent(
      'Tests',
    );
    await waitFor(() => {
      expect(screen.getByTestId('change-row-go.sum')).toHaveTextContent('Second opinion');
    });
    expect(within(screen.getByTestId('change-row-go.sum')).getByText('none')).toBeInTheDocument();
    expect(screen.getByTestId('plan-vs-diff-s1')).toHaveTextContent('✓');
    expect(screen.getByTestId('plan-vs-diff-s2')).toHaveTextContent('not done');
    expect(screen.getByTestId('plan-vs-diff-unplanned')).toHaveTextContent('go.sum');
    expect(screen.getByText('Review blocks merge')).toBeInTheDocument();

    await userEvent.click(within(row).getByRole('button', { name: 'issue.go' }));
    expect(await screen.findByTestId('diff-viewer')).toHaveTextContent('new line');
    expect(screen.getByText('Short page.')).toBeInTheDocument();
  });

  it('stays on Plan while the plan waits on the operator, even with an older diff', async () => {
    mockFetch.mockReset();
    routes('draft');
    render(<Companion identifier={ID} />, { snapshot: snapshot() });
    expect(await screen.findByTestId('plan-view')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Plan' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.queryByTestId('review-mode')).not.toBeInTheDocument();
  });

  it('opens Run while the issue runs and switches mode on a click', async () => {
    render(<Companion identifier={ID} />, {
      snapshot: snapshot({
        running: [
          {
            ...quickstartScenario.snapshot.running[0],
            identifier: ID,
          } as StateSnapshot['running'][number],
        ],
      }),
    });
    expect(await screen.findByTestId('run-mode')).toBeInTheDocument();
    expect(await screen.findByText('Add a by-key lookup to the Jira client')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('tab', { name: 'Plan' }));
    expect(await screen.findByTestId('plan-view')).toBeInTheDocument();
    expect(window.location.search).toBe('?mode=plan');
  });

  it('tells an older daemon apart in Plan mode', async () => {
    window.history.replaceState(null, '', '/companion/ITV-412?mode=plan');
    render(<Companion identifier={ID} />, { snapshot: snapshot({ capabilities: [] }) });
    expect(await screen.findByText(/does not draft plans/)).toBeInTheDocument();
  });
});
