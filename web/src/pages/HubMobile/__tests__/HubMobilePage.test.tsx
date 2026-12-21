import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import HubMobilePage from '../index';
import { configureApiContext, configureApiOrigin } from '../../../auth/apiBase';
import { HUB_WHOAMI_KEY } from '../../../queries/hub';
import { pipelineChangeSummary, projectsNeedingAttention } from '../../../queries/hubPhone';
import { useToastStore } from '../../../store/toastStore';
import { HubProjectsResponseSchema } from '../../../types/schemas';

const project = (name: string, counts: Record<string, number>, proxied = true) => ({
  name,
  workflow: `/w/${name}/WORKFLOW.md`,
  projectDir: `/w/${name}`,
  pid: 1,
  url: 'http://127.0.0.1:8090/',
  version: 'v0.2.9',
  startedAt: '',
  health: 'ok',
  proxied,
  capabilities: [],
  summary: { counts, paused: false },
});

const PROJECTS = {
  hub: { version: 'v0.2.9', pid: 42, url: 'http://127.0.0.1:8089/hub/', startedAt: '', headSeq: 7 },
  projects: [
    project('alpha', { running: 1, inputRequired: 1, recentFailures: 1 }),
    project('beta', { running: 2 }),
    project('legacy', { inputRequired: 3 }, false),
  ],
};

const ALPHA_STATE = {
  inputRequired: [
    {
      identifier: 'ENG-1',
      sessionId: 's1',
      state: 'input_required',
      context: 'Which database should I migrate?',
      queuedAt: '2026-10-22T10:00:00Z',
    },
    {
      identifier: 'ENG-2',
      sessionId: 's2',
      state: 'pending_input_resume',
      context: 'already answered',
      queuedAt: '2026-10-22T09:00:00Z',
    },
  ],
  recentFailures: [
    {
      kind: 'worker_failed',
      identifier: 'ENG-3',
      message: 'exit status 1',
      occurredAt: '2026-10-22T11:00:00Z',
      recordedAt: '2026-10-22T11:00:00Z',
      count: 1,
    },
    {
      kind: 'tracker_poll',
      message: 'rate limited',
      occurredAt: '2026-10-22T11:00:00Z',
      recordedAt: '2026-10-22T11:00:00Z',
      count: 1,
    },
  ],
  running: [],
};

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={qc}>
      <HubMobilePage />
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  configureApiContext('/hub/m');
});
afterEach(() => {
  configureApiContext('/');
  configureApiOrigin(null);
  vi.restoreAllMocks();
});

// #231 — the phone's needs-attention list across every project.
describe('HubMobilePage needs-attention list', () => {
  it('lists waiting questions and failed runs across projects, linking to the mobile issue page', async () => {
    const fetchMock = vi.fn((url: string) =>
      Promise.resolve(
        new Response(JSON.stringify(url.endsWith('/state') ? ALPHA_STATE : PROJECTS), {
          status: 200,
        }),
      ),
    );
    global.fetch = fetchMock as unknown as typeof fetch;
    renderPage();

    const section = await screen.findByRole('region', { name: 'Needs attention' });
    const cards = await within(section).findAllByTestId('attention-card');
    expect(cards).toHaveLength(2);
    // Each card: the body link to the issue; a question also gets an Answer link.
    const [question = [], failure = []] = cards.map((c) => within(c).getAllByRole('link'));
    expect(question[0].getAttribute('href')).toBe('/hub/p/alpha/m/ENG-1');
    expect(question[0].textContent).toContain('Which database should I migrate?');
    expect(question[0].textContent).toContain('Needs you');
    expect(within(cards[0]).getByRole('link', { name: 'Answer ENG-1' })).toHaveAttribute(
      'href',
      '/hub/p/alpha/m/ENG-1',
    );
    expect(failure).toHaveLength(1);
    expect(failure[0].getAttribute('href')).toBe('/hub/p/alpha/m/ENG-3');
    expect(failure[0].textContent).toContain('Failed');
    // Only the top card is tinted; links are siblings, never nested.
    expect(cards.map((c) => c.getAttribute('data-top'))).toEqual(['true', null]);
    expect(section.querySelector('a a')).toBeNull();
    expect(within(section).queryByText('already answered')).toBeNull();
    expect(within(section).queryByText('rate limited')).toBeNull();

    const urls = fetchMock.mock.calls.map(([u]) => u);
    expect(urls).toContain('/hub/api/v1/projects');
    expect(urls).toContain('/hub/p/alpha/api/v1/state');
    expect(urls.some((u) => u.includes('/hub/p/beta/'))).toBe(false); // nothing waiting
    expect(urls.some((u) => u.includes('/hub/p/legacy/'))).toBe(false); // not proxied
    expect(screen.getByRole('tab', { name: /Needs you/ }).textContent).toContain('2');
  });

  it('names the pipeline files of a held push on its card', async () => {
    const state = {
      ...ALPHA_STATE,
      inputRequired: [
        {
          identifier: 'ENG-7',
          sessionId: 's7',
          state: 'input_required',
          context: 'Pipeline change: the agent wants to push changes to …',
          queuedAt: '2026-10-22T10:00:00Z',
          guardrailApproval: true,
          guardrailLanePaths: ['.github/workflows/ci.yml', 'Makefile'],
          guardrailLanePathsTotal: 3,
        },
        ALPHA_STATE.inputRequired[0],
      ],
      recentFailures: [],
    };
    global.fetch = vi.fn((url: string) =>
      Promise.resolve(
        new Response(JSON.stringify(url.endsWith('/state') ? state : PROJECTS), { status: 200 }),
      ),
    ) as unknown as typeof fetch;
    renderPage();
    const section = await screen.findByRole('region', { name: 'Needs attention' });
    const cards = await within(section).findAllByTestId('attention-card');
    expect(cards).toHaveLength(2);
    const held = cards.find((c) => c.textContent.includes('ENG-7'));
    const plain = cards.find((c) => c.textContent.includes('ENG-1'));
    expect(within(held as HTMLElement).getByTestId('attention-pipeline').textContent).toBe(
      'Pipeline changechanges .github/workflows/ci.yml (+2)',
    );
    expect(within(plain as HTMLElement).queryByTestId('attention-pipeline')).toBeNull();
  });

  it('summarises pipeline paths for a narrow card', () => {
    expect(pipelineChangeSummary([], 0)).toBe('');
    expect(pipelineChangeSummary(undefined, 4)).toBe('');
    expect(pipelineChangeSummary(['.github/workflows/ci.yml'], 1)).toBe('.github/workflows/ci.yml');
    expect(pipelineChangeSummary(['a', 'b'], 0)).toBe('a (+1)');
    expect(pipelineChangeSummary(['a', 'b'], 60)).toBe('a (+59)');
  });

  it('says nothing needs you, and switches to the projects view', async () => {
    global.fetch = vi.fn(() =>
      Promise.resolve(
        new Response(JSON.stringify({ ...PROJECTS, projects: [project('beta', { running: 2 })] }), {
          status: 200,
        }),
      ),
    ) as unknown as typeof fetch;
    renderPage();
    expect(await screen.findByTestId('attention-empty')).toBeTruthy();
    fireEvent.click(screen.getByRole('tab', { name: 'Projects' }));
    const list = await screen.findByRole('list', { name: 'Projects' });
    expect(within(list).getByText('beta')).toBeTruthy();
  });

  it('reads only proxied projects with something waiting', () => {
    const parsed = HubProjectsResponseSchema.parse(PROJECTS);
    expect(projectsNeedingAttention(parsed.projects).map((p) => p.name)).toEqual(['alpha']);
  });

  it('sends hub calls to a configured API origin', async () => {
    configureApiOrigin('https://hub.example.ts.net');
    const fetchMock = vi.fn(() =>
      Promise.resolve(new Response(JSON.stringify(PROJECTS), { status: 200 })),
    );
    global.fetch = fetchMock as unknown as typeof fetch;
    renderPage();
    await screen.findByRole('region', { name: 'Needs attention' });
    await vi.waitFor(() => {
      expect(fetchMock.mock.calls.map(([u]) => u as string)).toContain(
        'https://hub.example.ts.net/hub/p/alpha/api/v1/state',
      );
    });
    expect(fetchMock.mock.calls[0]?.[0]).toBe('https://hub.example.ts.net/hub/api/v1/projects');
  });
});

// #375 — halt a project from the phone's project list.
describe('HubMobilePage project halt', () => {
  const HALT_PROJECTS = {
    ...PROJECTS,
    projects: [
      { ...project('alpha', { running: 2 }), capabilities: ['dispatch_pause', 'halt'] },
      {
        ...project('beta', { running: 0 }),
        capabilities: ['dispatch_pause', 'halt'],
        summary: {
          counts: { running: 0 },
          paused: true,
          halted: true,
          pauseReason: 'broken builds',
        },
      },
      { ...project('legacy', { running: 1 }, false), capabilities: ['dispatch_pause', 'halt'] },
      project('gamma', { running: 1 }), // a member without the dispatch pause
      { ...project('delta', { running: 1 }), capabilities: ['dispatch_pause'] }, // an older member: pause, no halt
    ],
  };

  function hubFetch(scope: string | null, haltStatus = 200) {
    const calls: { url: string; method: string; body: unknown }[] = [];
    const fn = vi.fn((url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET';
      calls.push({
        url,
        method,
        body: typeof init?.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined,
      });
      const json = (body: unknown, status = 200) =>
        Promise.resolve(new Response(JSON.stringify(body), { status }));
      if (url.endsWith('/hub/api/v1/whoami')) {
        return scope === null
          ? json({ error: { code: 'internal', message: 'no' } }, 500)
          : json({ principal: { scope, tokenId: 't1', name: 'phone' }, hub: true });
      }
      if (url.endsWith('/api/v1/halt')) {
        return haltStatus === 200
          ? json({ dispatchPaused: { pausedAt: '2026-12-21T10:00:00Z', halt: true } })
          : json(
              { error: { code: 'busy', message: 'the orchestrator did not answer; try again' } },
              haltStatus,
            );
      }
      return json(HALT_PROJECTS);
    });
    globalThis.fetch = fn as unknown as typeof fetch;
    return calls;
  }

  async function openProjects() {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={qc}>
        <HubMobilePage />
      </QueryClientProvider>,
    );
    fireEvent.click(screen.getByRole('tab', { name: 'Projects' }));
    const list = await screen.findByRole('list', { name: 'Projects' });
    await within(list).findByText('alpha');
    return { qc, list };
  }

  beforeEach(() => {
    useToastStore.setState({ toasts: [] });
  });

  it('lets an operator halt a project after the confirm, with a reason', async () => {
    const calls = hubFetch('operator');
    const { list } = await openProjects();
    const halt = await within(list).findByRole('button', { name: 'Halt alpha' });
    // Halted, not proxied, without the dispatch pause, and an older member
    // that can pause but not halt: no Halt.
    for (const name of ['beta', 'legacy', 'gamma', 'delta']) {
      expect(within(list).queryByRole('button', { name: `Halt ${name}` })).toBeNull();
    }
    expect(within(list).getByTestId('hub-project-halted')).toHaveTextContent('“broken builds”');

    fireEvent.click(halt);
    const dialog = screen.getByRole('dialog', { name: 'Halt alpha?' });
    expect(within(dialog).getByText('All 2 running agents stop now.')).toBeTruthy();
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
    fireEvent.change(within(dialog).getByLabelText('Reason (optional)'), {
      target: { value: 'broken builds' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Halt all agents' }));

    await waitFor(() => {
      expect(screen.queryByRole('dialog', { name: 'Halt alpha?' })).toBeNull();
    });
    const post = calls.find((c) => c.method === 'POST');
    expect(post?.url).toBe('/hub/p/alpha/api/v1/halt');
    expect(post?.body).toEqual({ reason: 'broken builds' });
    expect(useToastStore.getState().toasts.map((t) => t.message)).toContain(
      'Halted alpha: every agent was stopped.',
    );
    // The list is read again for the halted state.
    await waitFor(() => {
      expect(calls.filter((c) => c.url.endsWith('/hub/api/v1/projects')).length).toBe(2);
    });
  });

  it('keeps the confirm open and says why when the project refuses the halt', async () => {
    const calls = hubFetch('admin', 503);
    const { list } = await openProjects();
    fireEvent.click(await within(list).findByRole('button', { name: 'Halt alpha' }));
    const dialog = screen.getByRole('dialog', { name: 'Halt alpha?' });
    fireEvent.click(within(dialog).getByRole('button', { name: 'Halt all agents' }));
    await waitFor(() => {
      expect(useToastStore.getState().toasts.map((t) => t.message)).toContain(
        'Halting alpha failed: the orchestrator did not answer; try again',
      );
    });
    expect(screen.getByRole('dialog', { name: 'Halt alpha?' })).toBeTruthy();
    expect(calls.filter((c) => c.method === 'POST')).toHaveLength(1);
  });

  it.each([
    ['a viewer hub token', 'viewer'],
    ['a token whose scope cannot be read', null],
  ])('offers no Halt to %s', async (_name, scope) => {
    hubFetch(scope);
    const { qc, list } = await openProjects();
    await waitFor(() => {
      const state = qc.getQueryState(HUB_WHOAMI_KEY);
      expect(state?.status === 'success' || state?.status === 'error').toBe(true);
    });
    expect(within(list).queryByRole('button', { name: /^Halt / })).toBeNull();
    // The halted project still says so.
    expect(within(list).getByTestId('hub-project-halted')).toBeTruthy();
  });
});
