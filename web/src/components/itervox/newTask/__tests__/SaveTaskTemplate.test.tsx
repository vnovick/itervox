// Saving the form as a template keeps whether it plans first.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import { render } from '../../../../test/render';
import { makeSnapshot } from '../../../../test/fixtures/snapshots';
import { SaveTaskTemplate } from '../SaveTaskTemplate';
import { EMPTY_DRAFT } from '../newTaskModel';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

let bodies: unknown[] = [];
beforeEach(() => {
  bodies = [];
  mockFetch.mockReset();
  mockFetch.mockImplementation((_input: RequestInfo | URL, init?: RequestInit) => {
    if (typeof init?.body === 'string') bodies.push(JSON.parse(init.body));
    return Promise.resolve(new Response('{}', { status: 201 }));
  });
});

describe('SaveTaskTemplate', () => {
  it('saves Plan first from the template, and as the box says', async () => {
    render(
      <SaveTaskTemplate draft={{ ...EMPTY_DRAFT, title: 'Fix {{what}}', planFirst: true }} />,
      {
        snapshot: makeSnapshot({ callerScope: 'admin' }),
      },
    );
    const box = screen.getByRole('checkbox', { name: 'Plan first' });
    expect(box).toBeChecked();
    fireEvent.change(screen.getByRole('textbox', { name: 'Template name' }), {
      target: { value: 'fix' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Save as template' }));
    await waitFor(() => {
      expect(bodies[0]).toMatchObject({ name: 'fix', title: 'Fix {{what}}', plan: true });
    });
    fireEvent.click(box);
    fireEvent.click(screen.getByRole('button', { name: 'Save as template' }));
    await waitFor(() => {
      expect(bodies).toHaveLength(2);
    });
    expect((bodies[1] as { plan?: boolean }).plan).toBeUndefined();
  });
});
