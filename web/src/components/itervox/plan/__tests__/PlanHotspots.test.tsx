// Failure hotspots before a run: each plan step whose files fall on a
// hotspot row gets a line under it (paths with counts, linked to the Repo
// page's hotspots, and the issues, linked to their logs); above Approve one
// line counts those steps. Information only: approving stays open, and a
// plan without the field shows none of it.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render as rtlRender, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { render } from '../../../../test/render';
import { configureApiContext } from '../../../../auth/apiBase';
import { PlanSchema } from '../../../../types/schemas';
import { PlanStepHotspots } from '../PlanStepHotspots';
import { PlanView } from '../PlanView';
import { draftPlanJson, hotspotMatchJson, hotspotPlanJson } from './planFixture';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function routes(plan: unknown) {
  let current = plan;
  mockFetch.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const url = input as string;
    if (url.endsWith('/plan/approve')) {
      current = { ...(current as object), status: 'approved' };
      return Promise.resolve(json({ plan: current, queuedAt: 't' }));
    }
    if (url.endsWith('/plan') && (init?.method ?? 'GET') === 'GET') {
      return Promise.resolve(json(current));
    }
    return Promise.resolve(json({}, 200));
  });
}

beforeEach(() => {
  mockFetch.mockReset();
});

afterEach(() => {
  configureApiContext('/');
});

describe('plan steps that touch failure hotspots', () => {
  it('marks each matching step with its paths, counts and issues, linked', async () => {
    routes(hotspotPlanJson);
    render(<PlanView identifier="DEMO-12" />);
    const s1 = await screen.findByTestId('plan-step-hotspots-s1');
    expect(s1).toHaveTextContent(
      'Earlier agent runs went wrong here: internal/money/round.go (2 failed, 1 PR reverted), ' +
        'internal/money/ (2 failed, 1 stalled, 1 PR reverted) · DEMO-3, DEMO-7, DEMO-8',
    );
    expect(within(s1).getByRole('link', { name: 'internal/money/round.go' })).toHaveAttribute(
      'href',
      '/repo#hotspots',
    );
    expect(within(s1).getByRole('link', { name: 'internal/money/' })).toHaveAttribute(
      'href',
      '/repo#hotspots',
    );
    expect(within(s1).getByRole('link', { name: 'DEMO-8' })).toHaveAttribute(
      'href',
      '/logs/DEMO-8',
    );
    expect(screen.getByTestId('plan-step-hotspots-s2')).toHaveTextContent(
      'Earlier agent runs went wrong here: web/src/receipt/Total.tsx (1 change requested) · DEMO-9',
    );
    expect(screen.queryByTestId('plan-step-hotspots-s3')).not.toBeInTheDocument();
  });

  it('counts the matching steps above Approve and still approves', async () => {
    routes(hotspotPlanJson);
    render(<PlanView identifier="DEMO-12" />);
    const line = await screen.findByTestId('plan-hotspots-line');
    expect(line).toHaveTextContent('2 steps touch files where earlier agent runs went wrong.');
    const approve = screen.getByRole('button', { name: 'Approve & dispatch' });
    expect(line.compareDocumentPosition(approve) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(approve).toBeEnabled();

    await userEvent.click(approve);
    await waitFor(() => {
      expect(mockFetch.mock.calls.some(([u]) => (u as string).endsWith('/plan/approve'))).toBe(
        true,
      );
    });
    // Approved: the line goes with the button, the step markers stay.
    await waitFor(() => {
      expect(screen.queryByTestId('plan-hotspots-line')).not.toBeInTheDocument();
    });
    expect(screen.getByTestId('plan-step-hotspots-s1')).toBeInTheDocument();
  });

  it('says "1 step touches" for a single step', async () => {
    const [s1, s2, s3] = hotspotPlanJson.steps;
    routes({ ...hotspotPlanJson, steps: [{ ...s1, hotspots: [] }, s2, s3] });
    render(<PlanView identifier="DEMO-12" />);
    expect(await screen.findByTestId('plan-hotspots-line')).toHaveTextContent(
      '1 step touches files where earlier agent runs went wrong.',
    );
    expect(screen.queryByTestId('plan-step-hotspots-s1')).not.toBeInTheDocument();
  });

  it('shows nothing for a plan without the field, or while hotspots are pending', async () => {
    routes(draftPlanJson);
    const { unmount } = render(<PlanView identifier="ITV-412" />);
    expect(await screen.findByText('Add a by-key lookup to the Jira client')).toBeInTheDocument();
    expect(screen.queryByText(/Earlier agent runs went wrong/)).not.toBeInTheDocument();
    expect(screen.queryByTestId('plan-hotspots-line')).not.toBeInTheDocument();
    unmount();

    routes({
      ...hotspotPlanJson,
      steps: hotspotPlanJson.steps.map((s) => ({ ...s, hotspots: undefined })),
      hotspots: { status: 'pending' },
    });
    render(<PlanView identifier="DEMO-12" />);
    expect(await screen.findByText('Round once, on the total')).toBeInTheDocument();
    expect(screen.queryByText(/Earlier agent runs went wrong/)).not.toBeInTheDocument();
    expect(screen.queryByTestId('plan-hotspots-line')).not.toBeInTheDocument();
  });
});

describe('PlanStepHotspots', () => {
  const m = (path: string, issues: string[]) =>
    PlanSchema.parse({
      identifier: 'DEMO-12',
      status: 'draft',
      steps: [{ id: 's1', title: 't', hotspots: [hotspotMatchJson(path, { failed: 1 }, issues)] }],
    }).steps[0].hotspots[0];

  it('names at most 3 paths and 5 issues', () => {
    render(
      <PlanStepHotspots
        stepId="s1"
        matches={[
          m('a.go', ['DEMO-1', 'DEMO-2']),
          m('b/', ['DEMO-3', 'DEMO-4']),
          m('c/', ['DEMO-5', 'DEMO-6', 'DEMO-1']),
          m('d/', ['DEMO-7']),
        ]}
      />,
    );
    const line = screen.getByTestId('plan-step-hotspots-s1');
    expect(line).toHaveTextContent(
      'a.go (1 failed), b/ (1 failed), c/ (1 failed) and 1 more · DEMO-1, DEMO-2, DEMO-3, DEMO-4, DEMO-5 and 2 more',
    );
    expect(within(line).queryByRole('link', { name: 'd/' })).not.toBeInTheDocument();
    expect(within(line).queryByRole('link', { name: 'DEMO-6' })).not.toBeInTheDocument();
  });

  it('renders nothing without matches', () => {
    const { container } = render(<PlanStepHotspots stepId="s1" matches={[]} />);
    expect(container.querySelector('[data-testid="plan-step-hotspots-s1"]')).toBeNull();
  });

  it('links under the router basename on the companion page, outside the router', () => {
    configureApiContext('/hub/p/shop/companion/DEMO-12');
    rtlRender(<PlanStepHotspots stepId="s1" matches={[m('a.go', ['DEMO-3'])]} />);
    expect(screen.getByRole('link', { name: 'a.go' })).toHaveAttribute(
      'href',
      '/hub/p/shop/repo#hotspots',
    );
    expect(screen.getByRole('link', { name: 'DEMO-3' })).toHaveAttribute(
      'href',
      '/hub/p/shop/logs/DEMO-3',
    );
  });
});
