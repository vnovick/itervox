import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { Route, Routes } from 'react-router';
import MobileIssuePage from '../index';
import { configureApiContext } from '../../../auth/apiBase';
import { render } from '../../../test/render';
import { makeRunningRow, makeSnapshot } from '../../../test/fixtures/snapshots';
import { HaltDialogHost } from '../../../components/itervox/halt/HaltDialogHost';

// #231 — one issue on a phone through the hub: approve / reject a guardrail
// approval, reply to a question, steer and pause, all against the project's
// proxied API.

function context(run: Record<string, unknown>) {
  return {
    identifier: 'ENG-1',
    run: { runId: 'run-1', live: true, toolCalls: 0, turnCount: 3, ...run },
    changedFiles: [],
    handoffs: [],
  };
}

function mockFetch(ctx: unknown) {
  const calls: { url: string; method: string; body: unknown }[] = [];
  const fn = vi.fn((url: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    calls.push({
      url,
      method,
      body: typeof init?.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined,
    });
    if (url.endsWith('/context')) {
      return Promise.resolve(new Response(JSON.stringify(ctx), { status: 200 }));
    }
    if (url.endsWith('/steering/phrases')) {
      return Promise.resolve(
        new Response(
          JSON.stringify({ phrases: [{ label: 'Run the tests', message: 'Run the tests now.' }] }),
          { status: 200 },
        ),
      );
    }
    if (method === 'POST') return Promise.resolve(new Response('{}', { status: 202 }));
    return Promise.resolve(new Response('{}', { status: 200 }));
  });
  global.fetch = fn as unknown as typeof fetch;
  return calls;
}

function renderIssue() {
  return render(
    <Routes>
      <Route path="/m/:identifier" element={<MobileIssuePage />} />
    </Routes>,
    {
      route: '/m/ENG-1',
      snapshot: makeSnapshot({ callerScope: 'operator', capabilities: ['dispatch_pause'] }),
    },
  );
}

beforeEach(() => {
  configureApiContext('/hub/p/alpha/m/ENG-1');
});
afterEach(() => {
  configureApiContext('/');
  vi.restoreAllMocks();
});

describe('MobileIssuePage', () => {
  it('approves a guardrail request through the project proxy', async () => {
    const calls = mockFetch(
      context({ pendingInput: 'Run `vercel --prod`?', pendingApproval: true }),
    );
    renderIssue();
    const section = await screen.findByRole('region', { name: 'Approval' });
    expect(within(section).getByText('Run `vercel --prod`?')).toBeTruthy();
    expect(within(section).queryByRole('textbox')).toBeNull();
    fireEvent.click(within(section).getByRole('button', { name: 'Approve' }));
    await waitFor(() => {
      expect(calls.some((c) => c.method === 'POST')).toBe(true);
    });
    const post = calls.find((c) => c.method === 'POST');
    expect(post?.url).toBe('/hub/p/alpha/api/v1/issues/ENG-1/provide-input');
    expect(post?.body).toEqual({ message: 'approve' });
    expect(screen.getByText('alpha')).toBeTruthy();
  });

  it('names the pipeline files of a held push on the approval card, once', async () => {
    mockFetch(context({ pendingInput: 'Pipeline change: push?', pendingApproval: true }));
    const paths = Array.from({ length: 12 }, (_, i) =>
      i === 0 ? '.github/workflows/ci.yml' : `.github/workflows/job-${String(i)}.yml`,
    );
    render(
      <Routes>
        <Route path="/m/:identifier" element={<MobileIssuePage />} />
      </Routes>,
      {
        route: '/m/ENG-1',
        snapshot: makeSnapshot({
          callerScope: 'operator',
          inputRequired: [
            {
              identifier: 'ENG-1',
              sessionId: 'run-1',
              state: 'input_required',
              context: 'Pipeline change: push?',
              queuedAt: '2026-10-22T10:00:00Z',
              guardrailApproval: true,
              guardrailLanePaths: paths,
              guardrailLanePathsTotal: 14,
            },
          ],
        }),
      },
    );
    const section = await screen.findByRole('region', { name: 'Approval' });
    const list = within(section).getByRole('list', { name: 'Pipeline files changed' });
    expect(within(list).getAllByRole('listitem')).toHaveLength(10);
    expect(within(list).getByText('.github/workflows/ci.yml')).toBeTruthy();
    expect(within(section).getByText('and 4 more')).toBeTruthy();
    expect(within(section).getByRole('button', { name: 'Approve' })).toBeTruthy();
    // The Now panel below does not repeat it.
    await screen.findByTestId('issue-now-panel');
    expect(screen.getAllByTestId('pipeline-change-notice')).toHaveLength(1);
  });

  it('shows no pipeline notice for an approval that is not a held push', async () => {
    mockFetch(context({ pendingInput: 'Run `vercel --prod`?', pendingApproval: true }));
    renderIssue();
    await screen.findByRole('region', { name: 'Approval' });
    expect(screen.queryByTestId('pipeline-change-notice')).toBeNull();
  });

  it('rejects a guardrail request', async () => {
    const calls = mockFetch(context({ pendingInput: 'Delete the branch?', pendingApproval: true }));
    renderIssue();
    fireEvent.click(await screen.findByRole('button', { name: 'Reject' }));
    await waitFor(() => {
      expect(calls.find((c) => c.method === 'POST')?.body).toEqual({ message: 'reject' });
    });
  });

  it('replies to a question with the shared reply box', async () => {
    const calls = mockFetch(context({ pendingInput: 'Which database?' }));
    renderIssue();
    const section = await screen.findByRole('region', { name: 'Reply' });
    expect(within(section).queryByRole('button', { name: 'Approve' })).toBeNull();
    fireEvent.change(within(section).getByRole('textbox', { name: 'Reply to the agent' }), {
      target: { value: 'Use Postgres' },
    });
    fireEvent.click(within(section).getByRole('button', { name: 'Reply & Resume Agent' }));
    await waitFor(() => {
      const post = calls.find((c) => c.method === 'POST');
      expect(post?.url).toBe('/hub/p/alpha/api/v1/issues/ENG-1/provide-input');
      expect(post?.body).toEqual({ message: 'Use Postgres' });
    });
  });

  it('shows the run now, steering chips and the dispatch pause for a running issue', async () => {
    const calls = mockFetch(context({ currentStep: 'Running the test suite' }));
    renderIssue();
    expect(await screen.findByText('Running the test suite')).toBeTruthy();
    expect(screen.queryByRole('region', { name: 'Reply' })).toBeNull();
    fireEvent.click(await screen.findByRole('button', { name: 'Run the tests' }));
    await waitFor(() => {
      const post = calls.find((c) => c.method === 'POST');
      expect(post?.url).toBe('/hub/p/alpha/api/v1/sessions/run-1/message');
      expect(post?.body).toEqual({ message: 'Run the tests now.' });
    });
    expect(screen.getByTestId('dispatch-pause-toggle').textContent).toBe('Pause dispatch');
    expect(screen.getByRole('link', { name: 'Back to the hub' }).getAttribute('href')).toBe(
      '/hub/m',
    );
  });
});

// #375 — stop this issue's worker with a reason, and halt the project, from
// the phone.
describe('MobileIssuePage pause and halt', () => {
  function renderRunning(callerScope = 'operator', running = true) {
    return render(
      <>
        <Routes>
          <Route path="/m/:identifier" element={<MobileIssuePage />} />
        </Routes>
        <HaltDialogHost />
      </>,
      {
        route: '/m/ENG-1',
        snapshot: makeSnapshot({
          callerScope,
          capabilities: ['dispatch_pause', 'halt'],
          running: running ? [makeRunningRow({ identifier: 'ENG-1' })] : [],
        }),
      },
    );
  }

  it('pauses the running issue with a reason, through the project proxy', async () => {
    const calls = mockFetch(context({ currentStep: 'Running the test suite' }));
    renderRunning();
    fireEvent.click(await screen.findByRole('button', { name: '⏸ Pause this issue' }));
    const dialog = screen.getByRole('dialog', { name: 'Pause ENG-1?' });
    expect(
      within(dialog).getByText('Its agent stops now. The workspace and branch are kept.'),
    ).toBeTruthy();
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
    fireEvent.change(within(dialog).getByLabelText('Reason (optional)'), {
      target: { value: '  wrong approach  ' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Pause' }));
    await waitFor(() => {
      expect(calls.some((c) => c.method === 'POST')).toBe(true);
    });
    const post = calls.find((c) => c.method === 'POST');
    expect(post?.url).toBe('/hub/p/alpha/api/v1/issues/ENG-1/cancel');
    expect(post?.body).toEqual({ reason: 'wrong approach' });
    expect(screen.queryByRole('dialog', { name: 'Pause ENG-1?' })).toBeNull();
  });

  it('pauses with no body when no reason is given', async () => {
    const calls = mockFetch(context({}));
    renderRunning();
    fireEvent.click(await screen.findByRole('button', { name: '⏸ Pause this issue' }));
    const dialog = screen.getByRole('dialog', { name: 'Pause ENG-1?' });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Pause' }));
    await waitFor(() => {
      expect(calls.some((c) => c.method === 'POST')).toBe(true);
    });
    const post = calls.find((c) => c.method === 'POST');
    expect(post?.url).toBe('/hub/p/alpha/api/v1/issues/ENG-1/cancel');
    expect(post?.body).toBeUndefined();
  });

  it('refuses a reason over 500 bytes before sending it', async () => {
    const calls = mockFetch(context({}));
    renderRunning();
    fireEvent.click(await screen.findByRole('button', { name: '⏸ Pause this issue' }));
    const dialog = screen.getByRole('dialog', { name: 'Pause ENG-1?' });
    fireEvent.change(within(dialog).getByLabelText('Reason (optional)'), {
      target: { value: 'x'.repeat(501) },
    });
    expect(within(dialog).getByRole('alert').textContent).toBe(
      'The reason is too long: 500 bytes at most.',
    );
    expect(within(dialog).getByRole('button', { name: 'Pause' })).toHaveProperty('disabled', true);
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
  });

  it('offers no pause to a viewer, nor for an issue that is not running', async () => {
    mockFetch(context({}));
    const { unmount } = renderRunning('viewer');
    await screen.findByTestId('issue-now-panel');
    expect(screen.queryByRole('button', { name: '⏸ Pause this issue' })).toBeNull();
    unmount();
    renderRunning('operator', false);
    await screen.findByTestId('issue-now-panel');
    expect(screen.queryByRole('button', { name: '⏸ Pause this issue' })).toBeNull();
  });

  it('halts the project, naming it in the confirm', async () => {
    const calls = mockFetch(context({}));
    renderRunning();
    fireEvent.click(await screen.findByTestId('halt-button'));
    const dialog = await screen.findByRole('dialog', { name: 'Halt all agents?' });
    expect(within(dialog).getByText('Project alpha')).toBeTruthy();
    expect(within(dialog).getByText('The running agent stops now.')).toBeTruthy();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Halt all agents' }));
    await waitFor(() => {
      expect(calls.some((c) => c.method === 'POST')).toBe(true);
    });
    const post = calls.find((c) => c.method === 'POST');
    expect(post?.url).toBe('/hub/p/alpha/api/v1/halt');
    expect(post?.body).toEqual({});
  });
});
