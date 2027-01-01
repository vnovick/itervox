// The planning conversation: answers in the operator's own words, a reply
// with files that continues it round after round, a failed round tried
// again, and a task that waits for its plan started without one.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { render } from '../../../../test/render';
import { PlanView } from '../PlanView';
import { PlanConversation } from '../PlanConversation';
import { draftPlanJson, makePlan } from './planFixture';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

vi.mock('@xyflow/react', () => ({
  Position: { Left: 'left', Right: 'right', Top: 'top', Bottom: 'bottom' },
  ReactFlow: () => <div data-testid="react-flow" />,
  Background: () => null,
}));

function json(body: unknown, status = 200): Promise<Response> {
  return Promise.resolve(
    new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
  );
}

interface Call {
  url: string;
  method: string;
  body: unknown;
}
let calls: Call[] = [];

const rounds = [
  {
    revision: 1,
    reply: '',
    summary: 'Post every comment again.',
    questions: [{ id: 'q1', text: 'Keep the old key?', options: ['yes', 'no'] }],
    answers: { q1: 'Neither: derive it from the run' },
    message: 'What about **refunds**? See https://example.com/spec',
    attachments: [
      { id: 'aaaaaaaaaaaaaaaa', name: 'log.txt', file: 'log.txt', type: 'text/plain', size: 2048 },
    ],
    at: '2026-12-20T09:00:00Z',
  },
];

function routes(plan: unknown, issueTask?: unknown) {
  let current = plan;
  mockFetch.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const url = input as string;
    const method = init?.method ?? 'GET';
    const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
    calls.push({ url, method, body });
    if (url.endsWith('/plan/continue')) {
      current = { ...(current as object), status: 'drafting', revision: 3 };
      return json(current, 202);
    }
    if (url.endsWith('/plan') && method === 'GET') return json(current);
    if (url.startsWith('/api/v1/attachments?')) {
      return json({ id: '0123456789abcdef', name: 'shot.png', type: 'image/png', size: 4 }, 201);
    }
    if (url === '/api/v1/issues/ITV-412') {
      return json({
        identifier: 'ITV-412',
        title: 'Fix comments',
        state: 'Todo',
        orchestratorState: 'idle',
        labels: [],
        blockedBy: [],
        comments: [],
        task: issueTask,
      });
    }
    if (url.endsWith('/skip-plan')) return json({ identifier: 'ITV-412', planFirst: false });
    return json({}, 200);
  });
}

beforeEach(() => {
  calls = [];
  mockFetch.mockReset();
  vi.stubGlobal(
    'URL',
    Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() }),
  );
});

describe('Plan conversation', () => {
  it('shows each round: what the planner asked, the answers, what the operator wrote and attached', async () => {
    const plan = makePlan({
      identifier: 'ITV-412',
      revision: 2,
      note: 'Start small',
      rounds,
      reply: 'Refunds use the same lookup now.',
    });
    render(<PlanConversation identifier="ITV-412" plan={plan} />);
    expect(screen.getByRole('heading', { name: 'Conversation · 1 round' })).toBeInTheDocument();
    const round = screen.getByTestId('plan-round-1');
    expect(within(round).getByText('Keep the old key?')).toBeInTheDocument();
    expect(within(round).getByText('→ Neither: derive it from the run')).toBeInTheDocument();
    expect(within(round).getByRole('button', { name: /log\.txt/ })).toBeInTheDocument();
    // Messages and replies are Markdown (links stay clickable).
    expect(await screen.findByText('Start small')).toBeInTheDocument();
    expect(await screen.findByText('Refunds use the same lookup now.')).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'https://example.com/spec' })).toHaveAttribute(
      'href',
      'https://example.com/spec',
    );
    expect(screen.getByText('refunds').tagName).toBe('STRONG');
  });

  it('says where a round was answered when it was not the dashboard (#409)', () => {
    const answered = [
      { ...rounds[0], revision: 1, via: 'slack' },
      { ...rounds[0], revision: 2, via: 'tracker' },
      { ...rounds[0], revision: 3 },
    ];
    render(<PlanConversation identifier="ITV-412" plan={makePlan({ rounds: answered })} />);
    expect(
      within(screen.getByTestId('plan-round-1')).getByText('You · in Slack'),
    ).toBeInTheDocument();
    expect(
      within(screen.getByTestId('plan-round-2')).getByText('You · in the tracker'),
    ).toBeInTheDocument();
    expect(within(screen.getByTestId('plan-round-3')).getByText('You')).toBeInTheDocument();
  });

  it('keeps the latest rounds in view and shows the earlier ones on request', () => {
    const many = Array.from({ length: 5 }, (_, i) => ({
      ...rounds[0],
      revision: i + 1,
      message: `message ${String(i + 1)}`,
    }));
    render(<PlanConversation identifier="ITV-412" plan={makePlan({ rounds: many })} />);
    expect(screen.queryByTestId('plan-round-1')).not.toBeInTheDocument();
    expect(screen.getByTestId('plan-round-5')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Show 2 earlier rounds' }));
    expect(screen.getByTestId('plan-round-1')).toBeInTheDocument();
  });

  it('answers in the operator\u2019s own words and continues planning with a message and a file', async () => {
    routes({ ...draftPlanJson, identifier: 'ITV-412', rounds });
    render(<PlanView identifier="ITV-412" />);
    const q = await screen.findByTestId('plan-question-q1');
    await userEvent.click(within(q).getByRole('button', { name: 'Other…' }));
    await userEvent.type(within(q).getByRole('textbox'), 'Neither: post once and remember the key');
    const box = screen.getByRole('textbox', { name: 'Reply to the planner' });
    await userEvent.type(box, 'Also cover edits.');
    const shot = new File([new Uint8Array([137, 80, 78, 71])], 'shot.png', { type: 'image/png' });
    const section = screen.getByRole('region', { name: 'Reply to the planner' });
    fireEvent.change(within(section).getByTestId('composer-file-input'), {
      target: { files: [shot] },
    });
    await waitFor(() => {
      expect(within(section).getByTestId('attachment-chip')).toHaveAttribute(
        'data-status',
        'ready',
      );
    });
    await userEvent.click(screen.getByRole('button', { name: 'Continue planning' }));
    await waitFor(() => {
      expect(calls.some((c) => c.url.endsWith('/plan/continue'))).toBe(true);
    });
    const sent = calls.find((c) => c.url.endsWith('/plan/continue'))?.body as Record<
      string,
      unknown
    >;
    expect(sent.message).toBe('Also cover edits.');
    expect(sent.attachments).toEqual(['0123456789abcdef']);
    expect((sent.answers as Record<string, string>).q1).toBe(
      'Neither: post once and remember the key',
    );
    expect(await screen.findByText('Planning the next version…')).toBeInTheDocument();
    expect(screen.getByText(/Add a by-key lookup/)).toBeInTheDocument();
  });

  it('tries a failed round again without a new one', async () => {
    routes({
      ...draftPlanJson,
      identifier: 'ITV-412',
      status: 'failed',
      error: 'the planner exploded',
      rounds,
    });
    render(<PlanView identifier="ITV-412" />);
    expect(
      await screen.findByText(/could not draft the next version: the planner exploded/),
    ).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Reply to the planner' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await waitFor(() => {
      expect(calls.find((c) => c.url.endsWith('/plan/continue'))?.body).toEqual({ retry: true });
    });
  });

  it('says a task waits for its plan, and starts it without one', async () => {
    routes(
      { ...draftPlanJson, identifier: 'ITV-412' },
      { started: false, planFirst: true, attachments: [] },
    );
    render(<PlanView identifier="ITV-412" />);
    expect(await screen.findByTestId('task-plan-hold')).toHaveTextContent(
      'This task waits for its plan',
    );
    await userEvent.click(screen.getByRole('button', { name: 'Start without a plan' }));
    await waitFor(() => {
      expect(
        calls.some((c) => c.url === '/api/v1/tasks/ITV-412/skip-plan' && c.method === 'POST'),
      ).toBe(true);
    });
  });
});
