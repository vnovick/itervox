import type { ReactNode } from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AutomationsCard } from '../AutomationsCard';
import { useSettingsActions } from '../../../hooks/useSettingsActions';
import { useItervoxStore } from '../../../store/itervoxStore';
import { StateSnapshotSchema, type StateSnapshot } from '../../../types/schemas';

// A tracker_comment_added rule's body filters (filter.body_contains /
// body_regex, from the settings file) reach the dashboard in the snapshot.
// The Automations page saves the whole list, so they must be in the PUT
// whether the rule itself or another rule was edited; the rule's row names
// them.

const MERGE_GATE_FILTER = {
  bodyContains: ['ready for merge', 'LGTM'],
  bodyRegex: '^\\s*/merge\\b',
};

const RAW_SNAPSHOT = {
  generatedAt: 'x',
  counts: { running: 0, retrying: 0, paused: 0 },
  running: [],
  retrying: [],
  paused: [],
  maxConcurrentAgents: 1,
  maxRetries: 1,
  maxSwitchesPerIssuePerWindow: 1,
  switchWindowHours: 1,
  rateLimits: null,
  availableProfiles: ['merge-bot'],
  automations: [
    {
      id: 'merge-gate',
      enabled: true,
      profile: 'merge-bot',
      trigger: { type: 'tracker_comment_added' },
      filter: MERGE_GATE_FILTER,
    },
    {
      id: 'nightly',
      enabled: true,
      profile: 'merge-bot',
      trigger: { type: 'cron', cron: '0 9 * * 1' },
    },
  ],
};

type FetchFn = (input: string, init?: RequestInit) => Promise<Response>;
let fetchMock: ReturnType<typeof vi.fn<FetchFn>>;
let snapshot: StateSnapshot;

function withQueryClient(children: ReactNode) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
}

function Automations() {
  const actions = useSettingsActions();
  return withQueryClient(
    <AutomationsCard
      automations={snapshot.automations ?? []}
      availableProfiles={['merge-bot']}
      availableStates={['Todo']}
      availableLabels={[]}
      onSave={actions.setAutomations}
      onSaveTyped={actions.setAutomationsTyped}
    />,
  );
}

async function savedMergeGate(): Promise<Record<string, unknown> | undefined> {
  const puts = () =>
    fetchMock.mock.calls.filter(
      ([url, init]) => url === '/api/v1/settings/automations' && init?.method === 'PUT',
    );
  await waitFor(() => {
    expect(puts()).toHaveLength(1);
  });
  const { automations } = JSON.parse(puts()[0][1]?.body as string) as {
    automations: Record<string, unknown>[];
  };
  return automations.find((a) => a.id === 'merge-gate');
}

beforeEach(() => {
  snapshot = StateSnapshotSchema.parse(RAW_SNAPSHOT);
  useItervoxStore.setState({ snapshot, refreshSnapshot: vi.fn().mockResolvedValue(undefined) });
  fetchMock = vi
    .fn<FetchFn>()
    .mockImplementation(() => Promise.resolve(new Response('{}', { status: 200 })));
  globalThis.fetch = fetchMock as unknown as typeof fetch;
});

afterEach(() => {
  vi.restoreAllMocks();
});

describe('comment body filters on the Automations page', () => {
  it('names them on the rule row', () => {
    render(<Automations />);
    const summary = screen.getByText(/body: ready for merge, LGTM/);
    expect(summary.textContent).toContain('body regex: ^\\s*/merge\\b');
  });

  it('keeps them when the rule itself is edited and saved', async () => {
    const user = userEvent.setup();
    render(<Automations />);
    // Rows are sorted by id: merge-gate, then nightly.
    await user.click(screen.getAllByRole('button', { name: /edit/i })[0]);
    await user.click(screen.getByRole('button', { name: /Save Changes/i }));
    expect((await savedMergeGate())?.filter).toEqual(MERGE_GATE_FILTER);
  }, 15000);

  it('keeps them when another rule is edited and saved', async () => {
    const user = userEvent.setup();
    render(<Automations />);
    await user.click(screen.getAllByRole('button', { name: /edit/i })[1]);
    await user.click(screen.getByRole('button', { name: /Save Changes/i }));
    expect((await savedMergeGate())?.filter).toEqual(MERGE_GATE_FILTER);
  }, 15000);
});
