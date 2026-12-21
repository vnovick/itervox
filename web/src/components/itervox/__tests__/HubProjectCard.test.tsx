import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import { HubProjectCard } from '../HubProjectCard';
import type { HubProject } from '../../../types/schemas';

function project(over: Partial<HubProject>): HubProject {
  return {
    name: 'web-app',
    workflow: '/code/web-app/WORKFLOW.md',
    projectDir: '/code/web-app',
    pid: 1,
    url: 'http://127.0.0.1:8090/',
    version: 'v0.3.1',
    startedAt: '',
    health: 'ok',
    proxied: true,
    capabilities: [],
    ...over,
  };
}

describe('HubProjectCard status', () => {
  it.each([
    [{ summary: { counts: { running: 2, inputRequired: 1 } } }, 'Needs you', 'dot-warn'],
    [{ summary: { counts: { running: 2 } } }, 'Healthy', 'dot-ok'],
    [{ summary: { counts: { running: 0 } } }, 'Idle', 'dot-idle'],
    [{ health: 'unauthorized' }, 'unauthorized', 'dot-warn'],
    [{ health: 'error' }, 'error', 'dot-danger'],
    // #375 — a halt outranks what the project needs.
    [
      { summary: { halted: true, paused: true, counts: { running: 0, inputRequired: 1 } } },
      'Halted',
      'dot-danger',
    ],
  ] as const)('%o shows %s', (over, label, dot) => {
    const { container } = render(<HubProjectCard project={project(over)} />);
    expect(screen.getByText(label)).toBeInTheDocument();
    expect(container.querySelector('.status-dot')).toHaveClass(dot);
  });

  it('says a project is halted, with the halt’s reason (#375)', () => {
    render(
      <HubProjectCard
        project={project({
          summary: {
            halted: true,
            paused: true,
            pauseReason: 'broken builds',
            counts: { running: 0, paused: 2 },
          },
        })}
      />,
    );
    expect(screen.getByText('0 running · halted')).toBeInTheDocument();
    expect(screen.getByTestId('hub-project-halted')).toHaveTextContent(
      'Halted: “broken builds”. Every agent was stopped; nothing starts until it is resumed.',
    );
  });

  it('says a plain pause is not a halt', () => {
    render(
      <HubProjectCard project={project({ summary: { paused: true, counts: { running: 1 } } })} />,
    );
    expect(screen.getByText('1 running · dispatch paused')).toBeInTheDocument();
    expect(screen.queryByTestId('hub-project-halted')).toBeNull();
  });

  it('puts extra actions beside Open dashboard', () => {
    render(
      <HubProjectCard
        project={project({})}
        actions={
          <button type="button" aria-label="Halt web-app">
            Halt
          </button>
        }
      />,
    );
    const open = screen.getByRole('link', { name: 'Open dashboard' });
    expect(open.parentElement).toContainElement(
      screen.getByRole('button', { name: 'Halt web-app' }),
    );
  });

  it('says nothing is running when the member reports no work', () => {
    render(<HubProjectCard project={project({ summary: { counts: { running: 0 } } })} />);
    expect(screen.getByText('Nothing running')).toBeInTheDocument();
  });
});
