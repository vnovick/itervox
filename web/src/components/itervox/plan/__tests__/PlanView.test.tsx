import { describe, expect, it, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { render } from '../../../../test/render';
import { quickstartScenario } from '../../../../test/fixtures/scenarios';
import { PlanView } from '../PlanView';
import { draftPlanJson } from './planFixture';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

// React Flow needs a measured canvas: draw nodes and edges as plain text.
vi.mock('@xyflow/react', () => ({
  Position: { Left: 'left', Right: 'right', Top: 'top', Bottom: 'bottom' },
  ReactFlow: ({
    nodes,
    edges,
  }: {
    nodes: { id: string; data: { label: unknown } }[];
    edges: { id: string; label?: string; style?: { strokeDasharray?: string } }[];
  }) => (
    <div data-testid="react-flow">
      {nodes.map((n) => (
        <div key={n.id} data-testid={`node-${n.id}`}>
          {n.data.label as never}
        </div>
      ))}
      {edges.map((e) => (
        <span
          key={e.id}
          data-testid={`edge-${e.id}`}
          data-dashed={String(Boolean(e.style?.strokeDasharray))}
        >
          {e.label}
        </span>
      ))}
    </div>
  ),
  Background: () => null,
}));

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function routes(plan: unknown) {
  mockFetch.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const url = input as string;
    if (url.endsWith('/plan/approve')) {
      return Promise.resolve(
        json({ plan: { ...(plan as object), status: 'approved' }, queuedAt: 't' }),
      );
    }
    if (url.endsWith('/plan') && (init?.method ?? 'GET') === 'GET') {
      return Promise.resolve(plan === null ? json({ error: 'no_plan' }, 404) : json(plan));
    }
    return Promise.resolve(json({}, 200));
  });
}

beforeEach(() => {
  mockFetch.mockReset();
});

describe('PlanView', () => {
  it('shows a draft and approves with the chosen answers', async () => {
    routes(draftPlanJson);
    render(<PlanView identifier="ITV-412" />);
    expect(await screen.findByText('Add a by-key lookup to the Jira client')).toBeInTheDocument();
    expect(screen.getByTestId('plan-status')).toHaveTextContent('draft');
    expect(screen.getByText(/Plan v2/)).toBeInTheDocument();
    // The recommended option is preselected and marked.
    const q = screen.getByTestId('plan-question-q1');
    const fail = within(q).getByRole('button', { name: /Fail the comment/ });
    expect(fail).toHaveAttribute('aria-pressed', 'true');
    expect(fail).toHaveTextContent("planner's pick");
    // The flow: new edges dashed, with labels.
    expect(await screen.findByTestId('react-flow')).toBeInTheDocument();
    expect(screen.getByText('on retry').closest('span')).toHaveAttribute('data-dashed', 'true');
    expect(screen.getByText('reads keys').closest('span')).toHaveAttribute('data-dashed', 'false');
    expect(screen.getByText('outside the repo')).toBeInTheDocument();
    // Blast radius from the step files.
    expect(screen.getByTestId('blast-internal/tracker')).toHaveTextContent('2 files');

    await userEvent.click(within(q).getByRole('button', { name: 'Post without a key' }));
    await userEvent.click(screen.getByRole('button', { name: 'Approve & dispatch' }));
    await waitFor(() => {
      expect(mockFetch.mock.calls.some(([u]) => (u as string).endsWith('/plan/approve'))).toBe(
        true,
      );
    });
    const call = mockFetch.mock.calls.find(([u]) => (u as string).endsWith('/plan/approve'));
    expect(JSON.parse(call?.[1]?.body as string)).toEqual({
      answers: { q1: 'Post without a key' },
      moveToActive: true,
    });
  });

  it('shows the selected step detail', async () => {
    routes(draftPlanJson);
    render(<PlanView identifier="ITV-412" />);
    await userEvent.click(await screen.findByTestId('plan-step-s1'));
    expect(screen.getByText('GET comment properties.')).toBeInTheDocument();
  });

  it('disables approval for a viewer token and hides the operator actions', async () => {
    routes(draftPlanJson);
    render(<PlanView identifier="ITV-412" />, {
      snapshot: { ...quickstartScenario.snapshot, callerScope: 'viewer' },
    });
    expect(await screen.findByRole('button', { name: 'Approve & dispatch' })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Redraft' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Discard' })).not.toBeInTheDocument();
  });

  it('shows drafting, failed and ungrounded states', async () => {
    routes({ identifier: 'A-1', status: 'drafting' });
    const { unmount } = render(<PlanView identifier="A-1" />);
    expect(await screen.findByText('Planning…')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cancel draft' })).toBeInTheDocument();
    unmount();

    routes({ identifier: 'A-1', status: 'failed', error: 'planner timed out', grounded: false });
    render(<PlanView identifier="A-1" />);
    expect(await screen.findByRole('alert')).toHaveTextContent('planner timed out');
    expect(screen.getByRole('button', { name: 'Redraft' })).toBeInTheDocument();
    expect(screen.getByTestId('plan-not-grounded')).toHaveTextContent(
      'Planned from the issue text only',
    );
  });

  it('offers a draft (with guidance) when there is no plan', async () => {
    routes(null);
    render(<PlanView identifier="A-1" />);
    expect(await screen.findByText(/No plan yet/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Add guidance' }));
    await userEvent.type(screen.getByLabelText(/Guidance for the planner/), 'stay small');
    await userEvent.click(screen.getByRole('button', { name: 'Draft plan' }));
    await waitFor(() => {
      const post = mockFetch.mock.calls.find(([, init]) => init?.method === 'POST');
      expect(JSON.parse(post?.[1]?.body as string)).toEqual({ note: 'stay small' });
    });
  });
});
