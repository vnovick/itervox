// "Create and plan": the task waits for its plan and its Plan tab opens;
// files dropped or pasted into the instructions ride along; plan first is
// the main action when the project or the template says so; without a
// planner the button says why it cannot plan.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { authedFetch } from '../../../../auth/authedFetch';
import { render } from '../../../../test/render';
import { makeSnapshot } from '../../../../test/fixtures/snapshots';
import { useUIStore } from '../../../../store/uiStore';
import { useItervoxStore } from '../../../../store/itervoxStore';
import { createdText } from '../../../../queries/tasks';
import { NewTaskForm } from '../NewTaskForm';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
const mockFetch = vi.mocked(authedFetch);

interface Call {
  url: string;
  method: string;
  body: unknown;
}
let calls: Call[] = [];
let templates: Record<string, unknown> = {};
let holdUpload = false;

function json(status: number, body: unknown): Promise<Response> {
  return Promise.resolve(
    new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
  );
}

beforeEach(() => {
  calls = [];
  holdUpload = false;
  templates = { localTasks: true, planner: true, planFirst: false, templates: [] };
  useUIStore.getState().setIssuePlanFor(null);
  mockFetch.mockReset();
  mockFetch.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const url = input as string;
    const method = init?.method ?? 'GET';
    const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
    calls.push({ url, method, body });
    if (url === '/api/v1/task-templates') return json(200, templates);
    if (url === '/api/v1/playbooks') return json(200, { enabled: false, playbooks: [] });
    if (url.startsWith('/api/v1/attachments?')) {
      if (holdUpload) return new Promise<Response>(() => undefined);
      return json(201, { id: '0123456789abcdef', name: 'shot.png', type: 'image/png', size: 4 });
    }
    if (url === '/api/v1/tasks' && method === 'POST') {
      return json(201, {
        identifier: 'TASK-3',
        title: 'x',
        state: 'Todo',
        local: true,
        started: false,
        planning: true,
        attachments: 1,
      });
    }
    return json(404, {});
  });
  vi.stubGlobal(
    'URL',
    Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() }),
  );
});

const snapshot = makeSnapshot({ availableProfiles: ['implementer'] });
const posts = () => calls.filter((c) => c.url === '/api/v1/tasks' && c.method === 'POST');

describe('New task: Create and plan', () => {
  it('creates the task to plan first, with its files, and opens its Plan tab', async () => {
    const onDone = vi.fn();
    render(<NewTaskForm onDone={onDone} />, { snapshot });
    fireEvent.change(screen.getByRole('textbox', { name: 'Title' }), {
      target: { value: 'Fix totals' },
    });
    fireEvent.change(screen.getByRole('textbox', { name: 'Custom instructions' }), {
      target: { value: 'Totals are off by a cent. See https://example.com/report' },
    });
    const shot = new File([new Uint8Array([137, 80, 78, 71])], 'shot.png', { type: 'image/png' });
    fireEvent.change(screen.getByTestId('composer-file-input'), { target: { files: [shot] } });
    await waitFor(() => {
      expect(screen.getByTestId('attachment-chip')).toHaveAttribute('data-status', 'ready');
    });
    const plan = await screen.findByRole('button', { name: 'Create and plan' });
    await waitFor(() => {
      expect(plan).toBeEnabled();
    });
    fireEvent.click(plan);
    await waitFor(() => {
      expect(onDone).toHaveBeenCalled();
    });
    expect(posts()[0]?.body).toEqual({
      title: 'Fix totals',
      instructions: 'Totals are off by a cent. See https://example.com/report',
      where: 'local',
      start: false,
      plan: true,
      attachments: ['0123456789abcdef'],
    });
    expect(useUIStore.getState().issuePlanFor).toBe('TASK-3');
    expect(useItervoxStore.getState().selectedIdentifier).toBe('TASK-3');
  });

  it('waits for files still uploading before it creates anything', async () => {
    holdUpload = true;
    render(<NewTaskForm onDone={vi.fn()} />, { snapshot });
    fireEvent.change(screen.getByRole('textbox', { name: 'Title' }), {
      target: { value: 'Fix totals' },
    });
    fireEvent.change(screen.getByTestId('composer-file-input'), {
      target: { files: [new File(['log'], 'build.log', { type: 'text/plain' })] },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    expect(
      await screen.findByText('Wait for the attached files to finish uploading.'),
    ).toBeInTheDocument();
    expect(posts()).toHaveLength(0);
  });

  it('makes plan first the main action when the project says so', async () => {
    templates = { ...templates, planFirst: true };
    render(<NewTaskForm onDone={vi.fn()} />, { snapshot });
    const plan = await screen.findByRole('button', { name: 'Create and plan' });
    await waitFor(() => {
      expect(plan.className).toContain('font-semibold');
    });
    expect(screen.getByRole('button', { name: 'Create and start' }).className).not.toContain(
      'font-semibold',
    );
  });

  it('cannot plan without a planner, and says why', async () => {
    templates = { ...templates, planner: false };
    render(<NewTaskForm onDone={vi.fn()} />, { snapshot });
    await waitFor(() => {
      expect(calls.some((c) => c.url === '/api/v1/task-templates')).toBe(true);
    });
    const plan = screen.getByRole('button', { name: 'Create and plan' });
    expect(plan).toBeDisabled();
    expect(plan).toHaveAttribute('title', expect.stringContaining('No planner is configured'));
  });

  it('tells what happened to the plan', () => {
    const base = { identifier: 'TASK-3', title: 'x', state: 'Todo', local: true, started: false };
    expect(createdText({ ...base, planning: true }, true)).toContain('planning started');
    expect(createdText({ ...base, planError: 'the daemon is shutting down' }, true)).toContain(
      'drafting did not start: the daemon is shutting down',
    );
    expect(createdText({ ...base, started: true }, false)).toBe(
      'Created TASK-3; dispatch requested.',
    );
    expect(createdText(base, false)).toBe('Created TASK-3 in Todo.');
    expect(createdText({ ...base, started: true, warning: 'board write refused' }, false)).toBe(
      'Created TASK-3; dispatch requested. A step after creating it failed: board write refused',
    );
    expect(createdText({ ...base, state: '', warning: 'board write refused' }, false)).toBe(
      'Created TASK-3. A step after creating it failed: board write refused',
    );
  });
});
