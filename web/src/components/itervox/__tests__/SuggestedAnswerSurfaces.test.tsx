// The drafted answer (suggest_input) on the issue panel and the phone's
// decision card: shown above the reply box, Send replies with it as it is,
// Edit puts it in the box. Real mutation hooks; only the transport is
// mocked, so Send is proven to be the ordinary provide-input reply.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { authedFetch } from '../../../auth/authedFetch';
import { useDismissInput, useProvideInput } from '../../../queries/issues';
import { render } from '../../../test/render';
import { axeViolations } from '../../../test/axe';
import { makeSnapshot } from '../../../test/fixtures/snapshots';
import type { StateSnapshot } from '../../../types/schemas';
import { InputRequiredPanel } from '../InputRequiredPanel';
import { MobileIssueDecision } from '../hubPhone/MobileIssueDecision';

vi.mock('../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

const DRAFT = { text: 'Use Postgres, as on ENG-9.', sources: ['ENG-9'], draftedBy: 'manager' };

function urlOf(input: RequestInfo | URL): string {
  if (typeof input === 'string') return input;
  return input instanceof URL ? input.href : input.url;
}

function provideBodies(identifier: string): unknown[] {
  return mockFetch.mock.calls
    .filter(([u]) => urlOf(u) === `/api/v1/issues/${identifier}/provide-input`)
    .map(([, init]): unknown =>
      typeof init?.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined,
    );
}

function snapWithDraft(extra: Partial<StateSnapshot> = {}): StateSnapshot {
  return {
    ...makeSnapshot({
      inputRequired: [
        {
          identifier: 'ENG-2',
          sessionId: 's2',
          state: 'input_required',
          context: 'Which database should I use?',
          queuedAt: '2026-10-22T09:46:00Z',
          suggestion: DRAFT,
        },
      ],
    }),
    ...extra,
  };
}

function Panel() {
  const provide = useProvideInput();
  const dismiss = useDismissInput();
  return (
    <InputRequiredPanel
      issue={{ identifier: 'ENG-2', orchestratorState: 'input_required' }}
      inlineInput={false}
      provideInputMutation={provide}
      dismissInputMutation={dismiss}
    />
  );
}

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'Content-Type': 'application/json' },
  });
}

beforeEach(() => {
  mockFetch.mockReset();
  mockFetch.mockImplementation((input) => {
    if (urlOf(input) === '/api/v1/issues/ENG-2/context') {
      return Promise.resolve(
        json({
          identifier: 'ENG-2',
          run: {
            runId: 'run-2',
            live: true,
            pendingInput: 'Which database should I use?',
            suggestion: DRAFT,
          },
        }),
      );
    }
    return Promise.resolve(json({}));
  });
});

describe('the drafted answer on the issue panel', () => {
  it('edits into the reply box, then sends the draft as it is', async () => {
    const { container } = render(<Panel />, { snapshot: snapWithDraft() });
    expect(screen.getByText('Use Postgres, as on ENG-9.')).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Edit the suggested answer for ENG-2' }));
    expect(screen.getByRole('textbox', { name: 'Reply to the agent' })).toHaveValue(
      'Use Postgres, as on ENG-9.',
    );
    expect(provideBodies('ENG-2')).toEqual([]);
    fireEvent.click(screen.getByRole('button', { name: 'Send the suggested answer to ENG-2' }));
    await waitFor(() => {
      expect(provideBodies('ENG-2')).toEqual([{ message: 'Use Postgres, as on ENG-9.' }]);
    });
    expect(await axeViolations(container)).toEqual([]);
  });

  it('shows nothing extra without a draft', () => {
    render(<Panel />, { snapshot: makeSnapshot() });
    expect(screen.queryByTestId('suggested-answer')).toBeNull();
  });
});

describe('the drafted answer on the phone', () => {
  it('sends the draft from the run context', async () => {
    render(<MobileIssueDecision identifier="ENG-2" />, { snapshot: makeSnapshot() });
    const send = await screen.findByRole('button', {
      name: 'Send the suggested answer to ENG-2',
    });
    fireEvent.click(send);
    await waitFor(() => {
      expect(provideBodies('ENG-2')).toEqual([{ message: 'Use Postgres, as on ENG-9.' }]);
    });
  });
});
