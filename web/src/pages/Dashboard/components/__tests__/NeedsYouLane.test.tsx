// The "Needs you" lane: what waits on a person, oldest first as the daemon
// sends it, with the live wait and the existing answer paths. Real mutation
// hooks; only the transport (authedFetch) is mocked, so the tests prove the
// lane reuses provide-input ("approve" / "reject" / a reply).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import { authedFetch } from '../../../../auth/authedFetch';
import { NeedsYouLane } from '../NeedsYouLane';
import { render } from '../../../../test/render';
import { axeViolations } from '../../../../test/axe';
import { makeSnapshot } from '../../../../test/fixtures/snapshots';
import type { NeedsYouRow, StateSnapshot } from '../../../../types/schemas';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

const NOW = Date.parse('2026-10-22T12:00:00Z');

function urlOf(input: RequestInfo | URL): string {
  if (typeof input === 'string') return input;
  return input instanceof URL ? input.href : input.url;
}

function rows(): NeedsYouRow[] {
  return [
    {
      kind: 'question',
      identifier: 'ENG-12',
      title: 'Pick a database',
      summary: 'Which database should I use?',
      waitingSince: '2026-10-22T09:46:00Z',
    },
    {
      kind: 'pipeline-change',
      identifier: 'ENG-7',
      summary: 'Pipeline change: the agent wants to push changes to `ci.yml`',
      waitingSince: '2026-10-22T11:20:00Z',
    },
    {
      kind: 'approval',
      identifier: 'ENG-3',
      summary: 'Agent wants to run: `npm publish`',
      waitingSince: '2026-10-22T11:59:30Z',
    },
  ];
}

function snap(extra: Partial<StateSnapshot> = {}): StateSnapshot {
  return {
    ...makeSnapshot({
      inputRequired: [
        {
          identifier: 'ENG-7',
          sessionId: 's7',
          state: 'input_required',
          context: 'Pipeline change',
          queuedAt: '2026-10-22T11:20:00Z',
          guardrailApproval: true,
          guardrailLanePaths: ['.github/workflows/ci.yml'],
          guardrailLanePathsTotal: 1,
        },
      ],
    }),
    needsYou: rows(),
    ...extra,
  };
}

function bodyOf(call: Parameters<typeof authedFetch> | undefined): unknown {
  const body = call?.[1]?.body;
  return typeof body === 'string' ? JSON.parse(body) : undefined;
}

function provideCalls(identifier: string) {
  return mockFetch.mock.calls.filter(
    ([u]) => urlOf(u) === `/api/v1/issues/${identifier}/provide-input`,
  );
}

beforeEach(() => {
  mockFetch.mockReset();
  mockFetch.mockImplementation(() =>
    Promise.resolve(
      new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } }),
    ),
  );
  vi.useFakeTimers({ shouldAdvanceTime: true, now: NOW });
});
afterEach(() => {
  vi.useRealTimers();
});

describe('NeedsYouLane', () => {
  it('renders nothing when nothing waits on a person', () => {
    const { container } = render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
      snapshot: makeSnapshot(),
    });
    expect(container).toBeEmptyDOMElement();
  });

  it('lists every item in the daemon order with its wait, kind and line', async () => {
    const { container } = render(<NeedsYouLane onSelectIssue={vi.fn()} />, { snapshot: snap() });
    expect(screen.getByTestId('needs-you-count')).toHaveTextContent('3');
    const items = screen.getAllByTestId(/^needs-you-item-/);
    expect(items.map((li) => li.getAttribute('data-testid'))).toEqual([
      'needs-you-item-ENG-12',
      'needs-you-item-ENG-7',
      'needs-you-item-ENG-3',
    ]);
    const first = within(items[0]);
    expect(first.getByTestId('needs-you-wait')).toHaveTextContent('2h 14m');
    expect(first.getByText('Question')).toBeInTheDocument();
    expect(first.getByText('Pick a database')).toBeInTheDocument();
    expect(first.getByText('Which database should I use?')).toBeInTheDocument();
    expect(within(items[1]).getAllByText('Pipeline change')[0]).toHaveClass('pill');
    expect(within(items[1]).getByTestId('pipeline-change-notice')).toBeInTheDocument();
    expect(within(items[2]).getByTestId('needs-you-wait')).toHaveTextContent('under 1m');
    expect(await axeViolations(container)).toEqual([]);
  });

  it('moves the wait on its own between snapshot pushes', () => {
    render(<NeedsYouLane onSelectIssue={vi.fn()} />, { snapshot: snap() });
    const last = within(screen.getByTestId('needs-you-item-ENG-3'));
    expect(last.getByTestId('needs-you-wait')).toHaveTextContent('under 1m');
    act(() => {
      vi.advanceTimersByTime(2 * 60_000);
    });
    expect(last.getByTestId('needs-you-wait')).toHaveTextContent('2m');
  });

  it('approves and rejects through provide-input', async () => {
    render(<NeedsYouLane onSelectIssue={vi.fn()} />, { snapshot: snap() });
    fireEvent.click(screen.getByRole('button', { name: 'Approve ENG-3' }));
    await waitFor(() => {
      expect(provideCalls('ENG-3')).toHaveLength(1);
    });
    expect(bodyOf(provideCalls('ENG-3')[0])).toEqual({ message: 'approve' });
    fireEvent.click(screen.getByRole('button', { name: 'Reject ENG-7' }));
    await waitFor(() => {
      expect(provideCalls('ENG-7')).toHaveLength(1);
    });
    expect(bodyOf(provideCalls('ENG-7')[0])).toEqual({ message: 'reject' });
  });

  it('answers a question with the shared reply box and opens the issue', async () => {
    const onSelect = vi.fn();
    render(<NeedsYouLane onSelectIssue={onSelect} />, { snapshot: snap() });
    fireEvent.click(screen.getByRole('button', { name: 'Answer ENG-12' }));
    fireEvent.change(screen.getByRole('textbox', { name: 'Reply to the agent on ENG-12' }), {
      target: { value: 'Postgres' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Send reply to ENG-12' }));
    await waitFor(() => {
      expect(provideCalls('ENG-12')).toHaveLength(1);
    });
    expect(bodyOf(provideCalls('ENG-12')[0])).toEqual({ message: 'Postgres' });
    fireEvent.click(screen.getByRole('button', { name: 'Open ENG-3' }));
    expect(onSelect).toHaveBeenCalledWith('ENG-3');
  });

  describe('with a drafted answer (suggest_input)', () => {
    function draftSnap(extra: Partial<StateSnapshot> = {}): StateSnapshot {
      const withDraft = rows().map((row) =>
        row.identifier === 'ENG-12'
          ? {
              ...row,
              suggestion: {
                text: 'Use Postgres, as on ENG-9.',
                sources: ['issue:ENG-9', 'https://example.com/adr/12', 'memory:mem_1'],
                draftedBy: 'manager',
              },
            }
          : row,
      );
      return snap({ needsYou: withDraft, ...extra });
    }

    it('sends the draft as it is through provide-input', async () => {
      const { container } = render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: draftSnap(),
      });
      const item = within(screen.getByTestId('needs-you-item-ENG-12'));
      expect(item.getByText('Use Postgres, as on ENG-9.')).toBeInTheDocument();
      expect(item.getByText('drafted by manager')).toBeInTheDocument();
      expect(item.queryByRole('button', { name: 'Answer ENG-12' })).toBeNull();
      expect(provideCalls('ENG-12')).toHaveLength(0);
      fireEvent.click(item.getByRole('button', { name: 'Send the suggested answer to ENG-12' }));
      await waitFor(() => {
        expect(provideCalls('ENG-12')).toHaveLength(1);
      });
      expect(bodyOf(provideCalls('ENG-12')[0])).toEqual({ message: 'Use Postgres, as on ENG-9.' });
      expect(await axeViolations(container)).toEqual([]);
    });

    it('puts the draft in the reply box to edit, and Write your own starts empty', async () => {
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, { snapshot: draftSnap() });
      fireEvent.click(screen.getByRole('button', { name: 'Edit the suggested answer for ENG-12' }));
      const box = screen.getByRole('textbox', { name: 'Reply to the agent on ENG-12' });
      expect(box).toHaveValue('Use Postgres, as on ENG-9.');
      fireEvent.change(box, { target: { value: 'Use Postgres 17.' } });
      fireEvent.click(screen.getByRole('button', { name: 'Send reply to ENG-12' }));
      await waitFor(() => {
        expect(provideCalls('ENG-12')).toHaveLength(1);
      });
      expect(bodyOf(provideCalls('ENG-12')[0])).toEqual({ message: 'Use Postgres 17.' });

      // Write your own closes and reopens the box; an untouched draft is cleared.
      fireEvent.click(screen.getByRole('button', { name: 'Write your own answer to ENG-12' }));
      fireEvent.click(screen.getByRole('button', { name: 'Edit the suggested answer for ENG-12' }));
      fireEvent.click(screen.getByRole('button', { name: 'Write your own answer to ENG-12' }));
      fireEvent.click(screen.getByRole('button', { name: 'Write your own answer to ENG-12' }));
      expect(screen.getByRole('textbox', { name: 'Reply to the agent on ENG-12' })).toHaveValue('');
    });

    it('opens an issue source, links a URL and shows anything else as text', () => {
      const onSelect = vi.fn();
      render(<NeedsYouLane onSelectIssue={onSelect} />, { snapshot: draftSnap() });
      const sources = within(
        screen.getByRole('list', { name: 'Sources for the suggested answer on ENG-12' }),
      );
      fireEvent.click(sources.getByRole('button', { name: 'ENG-9' }));
      expect(onSelect).toHaveBeenCalledWith('ENG-9');
      const link = sources.getByRole('link', { name: 'example.com/adr/12' });
      expect(link).toHaveAttribute('href', 'https://example.com/adr/12');
      expect(link).toHaveAttribute('rel', 'noopener noreferrer');
      expect(sources.getByText('memory:mem_1').tagName).toBe('SPAN');
    });

    it('shows the draft without Send when dashboard replies are off', () => {
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: draftSnap({ inlineInput: true }),
      });
      expect(screen.getByText('Use Postgres, as on ENG-9.')).toBeInTheDocument();
      expect(screen.getByTestId('suggested-answer-inline-notice')).toBeInTheDocument();
      expect(
        screen.queryByRole('button', { name: 'Send the suggested answer to ENG-12' }),
      ).toBeNull();
    });

    it('shows a viewer neither the draft nor its controls', () => {
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: draftSnap({ callerScope: 'viewer' }),
      });
      expect(screen.queryByTestId('suggested-answer')).toBeNull();
      expect(
        screen.queryByRole('button', { name: 'Send the suggested answer to ENG-12' }),
      ).toBeNull();
    });
  });

  describe('with a needs-person item (#389)', () => {
    const ITEM: NeedsYouRow = {
      kind: 'needs-person',
      identifier: 'ENG-12',
      summary:
        'PR https://github.com/acme/app/pull/42 reached its round cap for ci at h3abcdef: a person needs to look.',
      waitingSince: '2026-10-22T11:00:00Z',
      key: 'k1',
    };
    function personSnap(extra: Partial<StateSnapshot> = {}): StateSnapshot {
      return snap({ needsYou: [...rows(), ITEM], ...extra });
    }
    function dismissCalls() {
      return mockFetch.mock.calls.filter(
        ([u]) => urlOf(u) === '/api/v1/issues/ENG-12/needs-person/k1/dismiss',
      );
    }

    it('shows the sentence with Answer and Dismiss, beside a question of the same issue', async () => {
      const { container } = render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: personSnap(),
      });
      expect(screen.getByTestId('needs-you-count')).toHaveTextContent('4');
      const items = screen.getAllByTestId('needs-you-item-ENG-12');
      expect(items).toHaveLength(2);
      const person = within(items[1]);
      expect(person.getByText('Needs a person')).toHaveClass('pill');
      expect(person.getByText(ITEM.summary)).toBeInTheDocument();
      expect(person.queryByRole('button', { name: 'Answer ENG-12' })).toBeNull();
      expect(person.getByRole('button', { name: 'Answer the item on ENG-12' })).toBeInTheDocument();
      expect(person.queryByRole('button', { name: 'Approve ENG-12' })).toBeNull();
      expect(person.getByRole('button', { name: 'Open ENG-12' })).toBeInTheDocument();
      expect(await axeViolations(container)).toEqual([]);

      fireEvent.click(person.getByRole('button', { name: 'Dismiss ENG-12' }));
      await waitFor(() => {
        expect(dismissCalls()).toHaveLength(1);
      });
      expect(dismissCalls()[0][1]?.method).toBe('POST');
      expect(provideCalls('ENG-12')).toHaveLength(0);
      expect(within(items[0]).getByRole('button', { name: 'Answer ENG-12' })).toBeInTheDocument();
    });

    it('shows a viewer the item without Answer or Dismiss', () => {
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: personSnap({ callerScope: 'viewer' }),
      });
      expect(screen.getByText(ITEM.summary)).toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Dismiss ENG-12' })).toBeNull();
      expect(screen.queryByRole('button', { name: 'Answer the item on ENG-12' })).toBeNull();
    });

    it('counts an answer in UTF-8 bytes, as the daemon does (#387)', () => {
      const RAISED: NeedsYouRow = {
        kind: 'needs-person',
        identifier: 'ENG-12',
        summary: 'Which name?',
        key: 'k3',
      };
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: snap({ needsYou: [RAISED] }),
      });
      fireEvent.click(screen.getByRole('button', { name: 'Answer the item on ENG-12' }));
      const box = screen.getByRole('textbox', { name: 'Your answer to the item on ENG-12' });
      const send = screen.getByRole('button', { name: 'Send answer' });
      // 2,700 characters of 3 bytes each: 8,100 bytes, under 8,000 characters.
      fireEvent.change(box, { target: { value: '日'.repeat(2700) } });
      expect(send).toBeDisabled();
      expect(screen.getByRole('alert')).toHaveTextContent('8,100 bytes');
      fireEvent.change(box, { target: { value: '日'.repeat(2666) } });
      expect(send).toBeEnabled();
      expect(screen.queryByRole('alert')).toBeNull();
    });

    it('shows a failed answer with its error and offers it again (#387)', () => {
      const FAILED: NeedsYouRow = {
        kind: 'needs-person',
        identifier: 'ENG-12',
        summary: 'Which name?',
        key: 'k4',
        answer: 'Call it Orbit.',
        answerError: 'the answer was not posted on the issue: tracker down',
      };
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: snap({ needsYou: [FAILED] }),
      });
      expect(screen.getByRole('alert')).toHaveTextContent('tracker down');
      fireEvent.click(screen.getByRole('button', { name: 'Answer the item on ENG-12' }));
      expect(
        screen.getByRole('textbox', { name: 'Your answer to the item on ENG-12' }),
      ).toHaveValue('Call it Orbit.');
    });

    it('does not offer Answer while an answer is being posted (#387)', () => {
      render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: snap({
          needsYou: [
            {
              kind: 'needs-person',
              identifier: 'ENG-12',
              summary: 'Which name?',
              key: 'k5',
              answerPending: true,
            },
          ],
        }),
      });
      expect(screen.getByRole('button', { name: 'Answer the item on ENG-12' })).toBeDisabled();
      expect(screen.getByText('Posting your answer on the issue…')).toBeInTheDocument();
    });

    it('answers a run-raised item (#387) with its own box, apart from the question', async () => {
      const RAISED: NeedsYouRow = {
        kind: 'needs-person',
        identifier: 'ENG-12',
        summary: 'Scope question on finding 4: keep the old default or change it?',
        waitingSince: '2026-10-22T11:30:00Z',
        sessionId: 'run-9',
        key: 'k2',
        personKind: 'product',
      };
      const { container } = render(<NeedsYouLane onSelectIssue={vi.fn()} />, {
        snapshot: snap({ needsYou: [...rows(), RAISED] }),
      });
      const items = screen.getAllByTestId('needs-you-item-ENG-12');
      const person = within(items[1]);
      expect(person.getByText('Needs a person · product')).toHaveClass('pill');
      expect(person.getByText(RAISED.summary)).toBeInTheDocument();

      fireEvent.click(person.getByRole('button', { name: 'Answer the item on ENG-12' }));
      const box = person.getByRole('textbox', { name: 'Your answer to the item on ENG-12' });
      expect(within(items[0]).queryByRole('textbox')).toBeNull();
      const send = person.getByRole('button', { name: 'Send answer' });
      expect(send).toBeDisabled();
      expect(await axeViolations(container)).toEqual([]);
      fireEvent.change(box, { target: { value: '  Keep the old default.  ' } });
      fireEvent.click(send);
      const answerCalls = () =>
        mockFetch.mock.calls.filter(
          ([u]) => urlOf(u) === '/api/v1/issues/ENG-12/needs-person/k2/answer',
        );
      await waitFor(() => {
        expect(answerCalls()).toHaveLength(1);
      });
      expect(answerCalls()[0][1]?.method).toBe('POST');
      expect(bodyOf(answerCalls()[0])).toEqual({ message: 'Keep the old default.' });
      expect(provideCalls('ENG-12')).toHaveLength(0);
      await waitFor(() => {
        expect(person.queryByRole('textbox')).toBeNull();
      });
    });
  });

  it('shows a viewer the lane without the answer controls', () => {
    render(<NeedsYouLane onSelectIssue={vi.fn()} />, { snapshot: snap({ callerScope: 'viewer' }) });
    expect(screen.getAllByTestId(/^needs-you-item-/)).toHaveLength(3);
    expect(screen.queryByRole('button', { name: 'Approve ENG-3' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Answer ENG-12' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Open ENG-12' })).toBeInTheDocument();
  });
});
