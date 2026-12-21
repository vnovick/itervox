import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { authedFetch } from '../../../../auth/authedFetch';
import { useItervoxStore } from '../../../../store/itervoxStore';
import { useUIStore } from '../../../../store/uiStore';
import { makeRunningRow, makeSnapshot } from '../../../../test/fixtures/snapshots';
import { CrewActivityProvider } from '../CrewActivityProvider';
import { useActivityMap } from '../crewActivityContext';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

function Probe() {
  const m = useActivityMap();
  return (
    <p>{[...m.values()].map((r) => `${r.identifier}:${r.lastTool ?? ''}`).join(',') || 'none'}</p>
  );
}

function renderWithProvider() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <CrewActivityProvider>
        <Probe />
      </CrewActivityProvider>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  mockFetch.mockReset();
  mockFetch.mockResolvedValue(
    new Response(
      JSON.stringify({ runs: [{ identifier: 'ENG-1', runId: 'r1', lastTool: 'Bash' }] }),
      {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      },
    ),
  );
  useItervoxStore.setState({
    snapshot: makeSnapshot({ running: [makeRunningRow({ identifier: 'ENG-1' })] }),
  });
});

afterEach(() => {
  useUIStore.setState({ crewMode: false });
});

describe('CrewActivityProvider', () => {
  it('is empty without a provider', () => {
    render(<Probe />);
    expect(screen.getByText('none')).toBeInTheDocument();
  });

  it('does not poll while crew mode is off', () => {
    useUIStore.setState({ crewMode: false });
    renderWithProvider();
    expect(screen.getByText('none')).toBeInTheDocument();
    expect(mockFetch).not.toHaveBeenCalled();
  });

  it('polls in crew mode while runs are going, and hands the rows down', async () => {
    useUIStore.setState({ crewMode: true });
    renderWithProvider();
    await waitFor(() => {
      expect(screen.getByText('ENG-1:Bash')).toBeInTheDocument();
    });
    expect(mockFetch.mock.calls[0][0]).toBe('/api/v1/run-activity');
  });
});
