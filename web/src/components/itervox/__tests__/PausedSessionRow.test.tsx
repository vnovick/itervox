import { describe, it, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { PausedSessionRow, type PausedSessionRowProps } from '../PausedSessionRow';

function setup(overrides: Partial<PausedSessionRowProps> = {}) {
  const props: PausedSessionRowProps = {
    identifier: 'DEMO-7',
    title: 'Retry the export',
    expanded: false,
    crewMode: false,
    availableProfiles: [],
    discardPending: false,
    onToggle: vi.fn(),
    onSelect: vi.fn(),
    onSetProfile: vi.fn(),
    onResume: vi.fn(),
    onDiscard: vi.fn(),
    ...overrides,
  };
  const view = render(<PausedSessionRow {...props} />);
  return { props, view };
}

describe('PausedSessionRow', () => {
  it('shows the identifier, title and a warning dot outside crew mode', () => {
    const { view } = setup();
    expect(
      screen.getByRole('button', { name: 'View details for paused issue DEMO-7' }),
    ).toHaveTextContent('DEMO-7');
    expect(screen.getByText('Retry the export')).toBeInTheDocument();
    expect(view.container.querySelector('.status-dot.dot-warn')).not.toBeNull();
  });

  it('drops the dot in crew mode (the sleeping agent takes its place)', () => {
    const { view } = setup({ crewMode: true });
    expect(view.container.querySelector('.status-dot')).toBeNull();
  });

  it('links the PR when the paused issue has one', () => {
    setup({ prURL: 'https://example.com/pr/1' });
    expect(screen.getByRole('link', { name: 'PR' })).toHaveAttribute(
      'href',
      'https://example.com/pr/1',
    );
  });

  it('toggles from the chevron and the row, and selects from the identifier', async () => {
    const user = userEvent.setup();
    const { props } = setup();
    await user.click(
      screen.getByRole('button', { name: 'Toggle details for paused issue DEMO-7' }),
    );
    await user.click(screen.getByTestId('paused-row-DEMO-7'));
    expect(props.onToggle).toHaveBeenCalledTimes(2);
    expect(props.onToggle).toHaveBeenCalledWith('DEMO-7');
    await user.click(screen.getByRole('button', { name: 'View details for paused issue DEMO-7' }));
    expect(props.onSelect).toHaveBeenCalledWith('DEMO-7');
    // Selecting does not also toggle the accordion.
    expect(props.onToggle).toHaveBeenCalledTimes(2);
  });

  it('resumes, and discards only after the confirmation', async () => {
    const user = userEvent.setup();
    const { props } = setup();
    await user.click(screen.getByRole('button', { name: '▶ Resume' }));
    expect(props.onResume).toHaveBeenCalledWith('DEMO-7');
    await user.click(screen.getByRole('button', { name: '✕ Discard' }));
    expect(props.onDiscard).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: 'Yes, discard' }));
    expect(props.onDiscard).toHaveBeenCalledWith('DEMO-7');
    expect(props.onToggle).not.toHaveBeenCalled();
  });

  // #375 — why it is paused, on a line of its own.
  it('says why it is paused: the halt, with the note it left', () => {
    setup({
      pauseReason: 'halted',
      pauseNote: { reason: 'broken builds', by: 'dashboard:bootstrap', at: '2026-12-21T10:42:00Z' },
    });
    const note = screen.getByTestId('pause-note');
    expect(note).toHaveTextContent('Stopped by the halt');
    expect(note).toHaveTextContent('“broken builds”');
    expect(note).toHaveTextContent('by dashboard:bootstrap');
  });

  it('has no reason line when the daemon sent none', () => {
    setup();
    expect(screen.queryByTestId('pause-note')).toBeNull();
  });

  it('picks the profile to resume with', async () => {
    const user = userEvent.setup();
    const { props } = setup({ availableProfiles: ['fixer', 'reviewer'], profile: 'fixer' });
    await user.selectOptions(screen.getByRole('combobox'), 'reviewer');
    expect(props.onSetProfile).toHaveBeenCalledWith('DEMO-7', 'reviewer');
  });
});
