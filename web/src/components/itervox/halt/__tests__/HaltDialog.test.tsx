import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi, type Mock } from 'vitest';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));

import { authedFetch } from '../../../../auth/authedFetch';
import { useItervoxStore } from '../../../../store/itervoxStore';
import { useToastStore } from '../../../../store/toastStore';
import { useUIStore } from '../../../../store/uiStore';
import { makeRunningRow, makeSnapshot } from '../../../../test/fixtures/snapshots';
import { HaltDialogHost } from '../HaltDialogHost';

// #375 — the halt's confirm step, opened through uiStore from the strip,
// the phone view and the command palette.

const mockAuthedFetch = vi.mocked(authedFetch);

function renderHost() {
  const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <HaltDialogHost />
    </QueryClientProvider>,
  );
}

const halted = () =>
  new Response(
    JSON.stringify({ dispatchPaused: { pausedAt: '2026-12-21T10:00:00Z', halt: true } }),
    { status: 200 },
  );

let refresh: Mock<() => Promise<void>>;
beforeEach(() => {
  mockAuthedFetch.mockReset();
  useToastStore.setState({ toasts: [] });
  refresh = vi.fn<() => Promise<void>>().mockResolvedValue(undefined);
  useItervoxStore.setState({
    refreshSnapshot: refresh,
    snapshot: makeSnapshot({
      running: [makeRunningRow({ identifier: 'ENG-1' }), makeRunningRow({ identifier: 'ENG-2' })],
    }),
  });
  useUIStore.setState({ haltDialog: null });
});

async function openDialog(context?: string) {
  useUIStore.setState({ haltDialog: { context } });
  renderHost();
  return screen.findByRole('dialog', { name: 'Halt all agents?' });
}

describe('HaltDialog', () => {
  it('renders nothing while closed', () => {
    renderHost();
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('says what the halt does, then halts with the reason given', async () => {
    const user = userEvent.setup();
    mockAuthedFetch.mockResolvedValueOnce(halted());
    const dialog = await openDialog('Dashboard · status strip');
    expect(within(dialog).getByText('Dashboard · status strip')).toBeInTheDocument();
    expect(within(dialog).getByText('All 2 running agents stop now.')).toBeInTheDocument();
    expect(within(dialog).getByText(/Nothing new starts until you resume/)).toBeInTheDocument();
    expect(within(dialog).getByText(/Workspaces and branches are kept/)).toBeInTheDocument();
    expect(mockAuthedFetch).not.toHaveBeenCalled();

    await user.type(within(dialog).getByLabelText('Reason (optional)'), 'broken builds');
    await user.click(within(dialog).getByRole('button', { name: 'Halt all agents' }));

    await waitFor(() => {
      expect(useUIStore.getState().haltDialog).toBeNull();
    });
    expect(mockAuthedFetch).toHaveBeenCalledTimes(1);
    const [url, init] = mockAuthedFetch.mock.calls[0];
    expect(url).toBe('/api/v1/halt');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe(JSON.stringify({ reason: 'broken builds' }));
    expect(refresh).toHaveBeenCalled();
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('Enter in the reason field halts; without a reason the body is empty', async () => {
    const user = userEvent.setup();
    mockAuthedFetch.mockResolvedValueOnce(halted());
    const dialog = await openDialog();
    await user.click(within(dialog).getByLabelText('Reason (optional)'));
    await user.keyboard('{Enter}');
    await waitFor(() => {
      expect(mockAuthedFetch).toHaveBeenCalledTimes(1);
    });
    expect(mockAuthedFetch.mock.calls[0][1]?.body).toBe('{}');
  });

  it('Cancel closes it and sends nothing', async () => {
    const user = userEvent.setup();
    const dialog = await openDialog();
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(useUIStore.getState().haltDialog).toBeNull();
    expect(mockAuthedFetch).not.toHaveBeenCalled();
  });

  it('stays open when the daemon refuses, so the halt can be sent again', async () => {
    const user = userEvent.setup();
    mockAuthedFetch.mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          error: { code: 'busy', message: 'the orchestrator did not answer; try again' },
        }),
        { status: 503 },
      ),
    );
    const dialog = await openDialog();
    const confirm = within(dialog).getByRole('button', { name: 'Halt all agents' });
    await user.click(confirm);
    await waitFor(() => {
      expect(useToastStore.getState().toasts.map((t) => t.message)).toContain(
        'Halting failed: the orchestrator did not answer; try again',
      );
    });
    expect(useUIStore.getState().haltDialog).not.toBeNull();
    expect(screen.getByRole('dialog', { name: 'Halt all agents?' })).toBeInTheDocument();
    expect(refresh).not.toHaveBeenCalled();

    mockAuthedFetch.mockResolvedValueOnce(halted());
    await waitFor(() => {
      expect(confirm).toBeEnabled();
    });
    await user.click(confirm);
    await waitFor(() => {
      expect(useUIStore.getState().haltDialog).toBeNull();
    });
    expect(mockAuthedFetch).toHaveBeenCalledTimes(2);
  });

  it('refuses a reason over the daemon limit before sending it', async () => {
    const user = userEvent.setup();
    const dialog = await openDialog();
    const field = within(dialog).getByLabelText('Reason (optional)');
    await user.click(field);
    await user.paste('é'.repeat(251)); // 502 bytes
    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'The reason is too long: 500 bytes at most.',
    );
    expect(field).toHaveAttribute('aria-invalid', 'true');
    const confirm = within(dialog).getByRole('button', { name: 'Halt all agents' });
    expect(confirm).toBeDisabled();
    await user.keyboard('{Enter}');
    expect(mockAuthedFetch).not.toHaveBeenCalled();
  });

  it('names a single running agent, or none', async () => {
    useItervoxStore.setState({ snapshot: makeSnapshot({ running: [] }) });
    const dialog = await openDialog();
    expect(within(dialog).getByText('No agent is running right now.')).toBeInTheDocument();
  });
});
