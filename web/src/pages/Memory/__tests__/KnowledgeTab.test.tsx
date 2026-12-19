// Project brief — the Memory page's Knowledge tab: the briefs, their stale
// sections and the proposal waiting for approval; approve/reject/refresh go
// to the daemon (operator), and a viewer sees no controls.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { render } from '../../../test/render';
import { makeSnapshot } from '../../../test/fixtures/snapshots';
import { useToastStore } from '../../../store/toastStore';
import { useUIStore } from '../../../store/uiStore';
import Memory from '../index';

vi.mock('../../../components/common/PageMeta', () => ({ default: () => null }));
vi.mock('../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../auth/authedFetch';

const MEMORY = {
  enabled: true,
  tokenBudget: 2000,
  promptShareTokens: 8000,
  files: [],
  entries: [],
};

const KNOWLEDGE = {
  enabled: true,
  supported: true,
  projects: [
    {
      slug: 'checkout',
      brief: '# Project brief: Checkout\n\nAPPROVED-BRIEF-TEXT',
      briefPath: '.itervox/knowledge/checkout.md',
      citations: [{ kind: 'project', id: 'p1', updatedAt: '2026-11-01T00:00:00Z' }],
      status: {
        slug: 'checkout',
        checkedAt: '2026-11-02T00:00:00Z',
        staleness: { stale: ['document:d1'] },
      },
      proposal: {
        slug: 'checkout',
        createdAt: '2026-11-02T00:00:00Z',
        draftedBy: 'template',
        fingerprint: 'abc',
        reason: 'stale',
        brief: 'PROPOSED-BRIEF-TEXT',
        sources: [],
      },
    },
  ],
};

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function urlOf(input: RequestInfo | URL): string {
  if (typeof input === 'string') return input;
  return input instanceof URL ? input.href : input.url;
}

function serve(knowledge: unknown = KNOWLEDGE) {
  vi.mocked(authedFetch).mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const url = urlOf(input);
    const method = init?.method ?? 'GET';
    if (method === 'GET' && url === '/api/v1/memory') return Promise.resolve(json(MEMORY));
    if (method === 'GET' && url === '/api/v1/knowledge') return Promise.resolve(json(knowledge));
    if (method === 'POST') return Promise.resolve(json({ slug: 'checkout' }));
    return Promise.resolve(json({}, 404));
  });
}

function posts() {
  return vi
    .mocked(authedFetch)
    .mock.calls.filter(([, init]) => init?.method === 'POST')
    .map(([input, init]) => ({ url: urlOf(input), body: init?.body }));
}

describe('Memory page — Knowledge tab (project brief)', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useToastStore.setState({ toasts: [] });
  });

  it('shows the brief, its stale sections and the proposal; approve, reject and refresh call the daemon', async () => {
    serve();
    const user = userEvent.setup();
    render(<Memory />);
    useUIStore.setState({ memoryTab: 'knowledge' });
    const card = await screen.findByTestId('knowledge-checkout');
    expect(within(card).getByTestId('knowledge-stale')).toHaveTextContent('document:d1 changed');
    expect(within(card).getByText(/APPROVED-BRIEF-TEXT/)).toBeInTheDocument();
    const proposal = within(card).getByTestId('knowledge-proposal');
    expect(proposal).toHaveTextContent('sources changed');
    expect(proposal).toHaveTextContent('PROPOSED-BRIEF-TEXT');

    await user.click(within(proposal).getByRole('button', { name: 'Approve' }));
    await waitFor(() => {
      expect(posts().map((p) => p.url)).toContain('/api/v1/knowledge/checkout/approve');
    });
    await user.click(within(proposal).getByRole('button', { name: 'Reject' }));
    await waitFor(() => {
      expect(posts().map((p) => p.url)).toContain('/api/v1/knowledge/checkout/reject');
    });
    await user.click(within(card).getByRole('button', { name: 'Refresh' }));
    await waitFor(() => {
      expect(posts()).toContainEqual({
        url: '/api/v1/knowledge/refresh',
        body: JSON.stringify({ slug: 'checkout' }),
      });
    });
  });

  it('shows a proposal of answers the manager keeps using like any other, and approves or rejects it', async () => {
    const answer = { kind: 'answer', id: '3f2a9c1b7d4e', updatedAt: '2026-11-02T00:00:00Z' };
    serve({
      enabled: true,
      supported: true,
      projects: [
        {
          slug: 'checkout',
          brief: '# Project brief: Checkout\n\nAPPROVED-BRIEF-TEXT',
          briefPath: '.itervox/knowledge/checkout.md',
          citations: [{ kind: 'project', id: 'p1', updatedAt: '2026-11-01T00:00:00Z' }],
          status: { slug: 'checkout' },
          proposal: {
            slug: 'checkout',
            createdAt: '2026-11-02T00:00:00Z',
            draftedBy: 'answers log',
            fingerprint: 'abc',
            reason: 'facts',
            brief:
              '# Project brief: Checkout\n\n## Answers the manager keeps using\n' +
              '<!-- itervox-source: kind=answer id=3f2a9c1b7d4e updated=2026-11-02T00:00:00Z -->\n' +
              '- When an agent asks “Should totals round?”: Round half-up to the cent.\n',
            sources: [{ kind: 'project', id: 'p1' }, answer],
          },
          addedAnswers: [answer],
        },
      ],
    });
    const user = userEvent.setup();
    render(<Memory />);
    useUIStore.setState({ memoryTab: 'knowledge' });
    const card = await screen.findByTestId('knowledge-checkout');
    const proposal = within(card).getByTestId('knowledge-proposal');
    expect(proposal).toHaveTextContent(
      'Proposal (answers the manager keeps using) · drafted by answers log',
    );
    expect(within(proposal).getByTestId('knowledge-added-answers')).toHaveTextContent(
      'Adds an answer the manager keeps using',
    );
    expect(proposal).toHaveTextContent(
      'When an agent asks “Should totals round?”: Round half-up to the cent.',
    );
    expect(within(card).queryByTestId('knowledge-stale')).not.toBeInTheDocument();

    await user.click(within(proposal).getByRole('button', { name: 'Approve' }));
    await waitFor(() => {
      expect(posts().map((p) => p.url)).toContain('/api/v1/knowledge/checkout/approve');
    });
    await user.click(within(proposal).getByRole('button', { name: 'Reject' }));
    await waitFor(() => {
      expect(posts().map((p) => p.url)).toContain('/api/v1/knowledge/checkout/reject');
    });
  });

  it('says nothing about answers for a tracker proposal, and reads an unknown reason as a new brief', async () => {
    serve({
      ...KNOWLEDGE,
      projects: [
        {
          ...KNOWLEDGE.projects[0],
          proposal: { ...KNOWLEDGE.projects[0].proposal, reason: 'later' },
        },
      ],
    });
    render(<Memory />);
    useUIStore.setState({ memoryTab: 'knowledge' });
    const card = await screen.findByTestId('knowledge-checkout');
    expect(within(card).getByTestId('knowledge-proposal')).toHaveTextContent(
      'Proposal (new brief)',
    );
    expect(within(card).queryByTestId('knowledge-added-answers')).not.toBeInTheDocument();
  });

  it('hides the controls from a viewer and explains an empty, disabled feature', async () => {
    serve({ enabled: false, supported: true, projects: [] });
    render(<Memory />, { snapshot: makeSnapshot({ callerScope: 'viewer' }) });
    useUIStore.setState({ memoryTab: 'knowledge' });
    expect(await screen.findByTestId('knowledge-empty')).toBeInTheDocument();
    expect(screen.getByText(/knowledge.enabled: false/)).toBeInTheDocument();
  });

  it('hides approve and reject from a viewer', async () => {
    serve();
    render(<Memory />, { snapshot: makeSnapshot({ callerScope: 'viewer' }) });
    useUIStore.setState({ memoryTab: 'knowledge' });
    const card = await screen.findByTestId('knowledge-checkout');
    expect(within(card).queryByRole('button', { name: 'Approve' })).not.toBeInTheDocument();
    expect(within(card).queryByRole('button', { name: 'Refresh' })).not.toBeInTheDocument();
  });
});
