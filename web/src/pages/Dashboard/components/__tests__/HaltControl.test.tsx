import { render as rtlRender, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router';
import type { ReactElement, ReactNode } from 'react';
import { beforeEach, describe, expect, it, vi, type Mock } from 'vitest';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));

import { authedFetch } from '../../../../auth/authedFetch';
import { HaltDialogHost } from '../../../../components/itervox/halt/HaltDialogHost';
import { haltResumeLine } from '../../../../lib/haltModel';
import { stopTimeLabel } from '../../../../lib/pauseReasonLabel';
import { useItervoxStore } from '../../../../store/itervoxStore';
import { useToastStore } from '../../../../store/toastStore';
import { useUIStore } from '../../../../store/uiStore';
import { makeRunningRow, makeSnapshot } from '../../../../test/fixtures/snapshots';
import { DispatchPauseToggle } from '../DispatchPauseToggle';
import { LiveOpsStrip } from '../LiveOpsStrip';

// #375 — "Halt all agents" beside the dispatch pause, and the halted state
// that replaces the paused chip.

const mockAuthedFetch = vi.mocked(authedFetch);

function render(ui: ReactElement) {
  const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
  return rtlRender(ui, { wrapper });
}

const HALT = {
  pausedAt: '2026-12-21T10:42:00Z',
  halt: true,
  reason: 'broken builds',
  by: 'dashboard:bootstrap',
  stopped: ['ENG-1', 'ENG-2'],
};

let refresh: Mock<() => Promise<void>>;
beforeEach(() => {
  mockAuthedFetch.mockReset();
  useToastStore.setState({ toasts: [] });
  refresh = vi.fn<() => Promise<void>>().mockResolvedValue(undefined);
  useItervoxStore.setState({ refreshSnapshot: refresh, selectedIdentifier: null });
  useUIStore.setState({ haltDialog: null });
});

function setSnapshot(overrides: Parameters<typeof makeSnapshot>[0]) {
  useItervoxStore.setState({ snapshot: makeSnapshot(overrides) });
}

describe('Halt all agents', () => {
  it('is offered to an operator beside the pause toggle', () => {
    setSnapshot({
      capabilities: ['dispatch_pause', 'halt'],
      dispatchPaused: null,
      callerScope: 'operator',
    });
    render(<DispatchPauseToggle />);
    expect(screen.getByTestId('dispatch-pause-toggle')).toHaveTextContent('Pause dispatch');
    expect(screen.getByTestId('halt-button')).toHaveTextContent('Halt all agents');
  });

  it('is offered while dispatch is only paused: the pause lets running agents finish', () => {
    setSnapshot({
      capabilities: ['dispatch_pause', 'halt'],
      dispatchPaused: { pausedAt: '2026-12-21T10:00:00Z', reason: 'deploy' },
    });
    render(<DispatchPauseToggle />);
    expect(screen.getByTestId('dispatch-paused-chip')).toHaveTextContent('deploy');
    expect(screen.getByTestId('halt-button')).toBeInTheDocument();
  });

  it('is hidden from a viewer', () => {
    setSnapshot({ capabilities: ['dispatch_pause'], dispatchPaused: null, callerScope: 'viewer' });
    render(<DispatchPauseToggle />);
    expect(screen.queryByTestId('halt-button')).toBeNull();
  });

  it('is hidden on a daemon without the dispatch_pause capability', () => {
    setSnapshot({ capabilities: [] });
    render(<DispatchPauseToggle />);
    expect(screen.queryByTestId('halt-button')).toBeNull();
  });

  it('is hidden on a daemon that can pause but not halt (an older daemon)', () => {
    setSnapshot({
      capabilities: ['dispatch_pause'],
      dispatchPaused: null,
      callerScope: 'operator',
    });
    render(<DispatchPauseToggle />);
    expect(screen.getByTestId('dispatch-pause-toggle')).toBeInTheDocument();
    expect(screen.queryByTestId('halt-button')).toBeNull();
  });

  it('asks first, then halts with the reason given', async () => {
    const user = userEvent.setup();
    setSnapshot({
      capabilities: ['dispatch_pause', 'halt'],
      dispatchPaused: null,
      running: [makeRunningRow({ identifier: 'ENG-1' })],
    });
    mockAuthedFetch.mockResolvedValueOnce(
      new Response(JSON.stringify({ dispatchPaused: { ...HALT, stopped: ['ENG-1'] } }), {
        status: 200,
      }),
    );
    render(
      <>
        <DispatchPauseToggle context="Dashboard · status strip" />
        <HaltDialogHost />
      </>,
    );

    await user.click(screen.getByTestId('halt-button'));
    const dialog = await screen.findByRole('dialog', { name: 'Halt all agents?' });
    expect(within(dialog).getByText('Dashboard · status strip')).toBeInTheDocument();
    expect(within(dialog).getByText('The running agent stops now.')).toBeInTheDocument();
    expect(mockAuthedFetch).not.toHaveBeenCalled();

    await user.type(within(dialog).getByLabelText('Reason (optional)'), 'broken builds');
    await user.click(within(dialog).getByRole('button', { name: 'Halt all agents' }));

    await waitFor(() => {
      expect(refresh).toHaveBeenCalled();
    });
    const [url, init] = mockAuthedFetch.mock.calls[0];
    expect(url).toBe('/api/v1/halt');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe(JSON.stringify({ reason: 'broken builds' }));
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).toBeNull();
    });
  });
});

describe('Halted', () => {
  it('replaces the paused chip and the toggles with why, who, since when and what stopped', () => {
    setSnapshot({ capabilities: ['dispatch_pause'], dispatchPaused: HALT });
    render(<DispatchPauseToggle />);
    const banner = screen.getByTestId('dispatch-halted');
    expect(banner).toHaveAttribute('role', 'alert');
    expect(banner).toHaveTextContent('Halted.');
    expect(banner).toHaveTextContent('nothing starts until dispatch is resumed');
    expect(screen.getByTestId('dispatch-halted-meta')).toHaveTextContent(
      `“broken builds” · by dashboard:bootstrap · since ${stopTimeLabel(HALT.pausedAt)}`,
    );
    expect(screen.getByTestId('dispatch-halted-stopped')).toHaveTextContent(
      'Stopped: ENG-1, ENG-2. Each stays paused until it is resumed.',
    );
    expect(screen.queryByTestId('dispatch-paused-chip')).toBeNull();
    expect(screen.queryByTestId('dispatch-pause-toggle')).toBeNull();
    expect(screen.queryByTestId('halt-button')).toBeNull();
    expect(screen.getByTestId('halt-resume')).toHaveTextContent('Resume dispatch');
  });

  it('lets an operator resume, which ends the halt and leaves the stopped issues paused', async () => {
    const user = userEvent.setup();
    setSnapshot({ capabilities: ['dispatch_pause'], dispatchPaused: HALT });
    mockAuthedFetch.mockResolvedValueOnce(
      new Response(JSON.stringify({ dispatchPaused: null }), { status: 200 }),
    );
    render(<DispatchPauseToggle context="Dashboard · status strip" />);

    await user.click(screen.getByTestId('halt-resume'));
    const dialog = screen.getByRole('dialog', { name: 'End the halt?' });
    expect(within(dialog).getByText(haltResumeLine(2))).toBeInTheDocument();
    expect(mockAuthedFetch).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole('button', { name: 'Resume dispatch' }));

    await waitFor(() => {
      expect(refresh).toHaveBeenCalled();
    });
    const [url, init] = mockAuthedFetch.mock.calls[0];
    expect(url).toBe('/api/v1/dispatch/resume');
    expect(init?.method).toBe('POST');
  });

  it('shows a viewer the halt without controls', () => {
    setSnapshot({
      capabilities: ['dispatch_pause'],
      // The daemon leaves out who halted below operator.
      dispatchPaused: { ...HALT, by: undefined },
      callerScope: 'viewer',
    });
    render(<DispatchPauseToggle />);
    expect(screen.getByTestId('dispatch-halted-meta')).toHaveTextContent('“broken builds”');
    expect(screen.getByTestId('dispatch-halted-meta')).not.toHaveTextContent('by ');
    expect(screen.queryByTestId('halt-resume')).toBeNull();
    expect(screen.queryByTestId('halt-button')).toBeNull();
    expect(screen.queryByTestId('dispatch-pause-toggle')).toBeNull();
  });

  it('opens a stopped issue, where it is resumed', async () => {
    const user = userEvent.setup();
    setSnapshot({ capabilities: ['dispatch_pause'], dispatchPaused: HALT });
    render(<DispatchPauseToggle />);
    await user.click(screen.getByRole('button', { name: 'Open ENG-2' }));
    expect(useItervoxStore.getState().selectedIdentifier).toBe('ENG-2');
  });

  it('names the first eight stopped issues and counts the rest; says when no reason was given', () => {
    const stopped = Array.from({ length: 11 }, (_, i) => `ENG-${String(i + 1)}`);
    setSnapshot({
      capabilities: ['dispatch_pause'],
      dispatchPaused: { pausedAt: HALT.pausedAt, halt: true, stopped },
    });
    render(<DispatchPauseToggle />);
    const line = screen.getByTestId('dispatch-halted-stopped');
    expect(within(line).getAllByRole('button')).toHaveLength(8);
    expect(line).toHaveTextContent('ENG-8 and 3 more.');
    expect(line).not.toHaveTextContent('ENG-9');
    expect(screen.getByTestId('dispatch-halted-meta')).toHaveTextContent('No reason given');
  });

  it('leads the LiveOps strip as a row of its own', () => {
    setSnapshot({ capabilities: ['dispatch_pause'], dispatchPaused: HALT });
    render(<LiveOpsStrip />);
    const strip = screen.getByTestId('live-ops-strip');
    const banner = within(strip).getByTestId('dispatch-halted');
    expect(banner).toHaveClass('order-first', 'basis-full');
  });
});
