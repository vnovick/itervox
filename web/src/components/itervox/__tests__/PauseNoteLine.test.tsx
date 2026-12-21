import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';
import { IssuePauseNote, PauseNoteLine } from '../PauseNoteLine';
import { stopTimeLabel } from '../../../lib/pauseReasonLabel';
import { useItervoxStore } from '../../../store/itervoxStore';
import { makeSnapshot } from '../../../test/fixtures/snapshots';

// #375 — why a paused issue is paused: the reason's label and the note a
// person's stop or the halt left on it.

const AT = '2026-12-21T10:42:00Z';

describe('PauseNoteLine', () => {
  it('labels an issue the halt stopped and shows the note: reason, who, when', () => {
    render(
      <PauseNoteLine
        reason="halted"
        note={{ reason: 'broken builds', by: 'dashboard:bootstrap', at: AT }}
      />,
    );
    const line = screen.getByTestId('pause-note');
    expect(line).toHaveTextContent('Stopped by the halt');
    expect(line).toHaveTextContent('“broken builds”');
    expect(line).toHaveTextContent('by dashboard:bootstrap');
    expect(screen.getByText(stopTimeLabel(AT))).toHaveAttribute('datetime', AT);
    expect(screen.getByText('Stopped by the halt')).toHaveAttribute('title', 'halted');
  });

  it('leaves out who when the daemon withheld it (viewer tokens)', () => {
    render(<PauseNoteLine reason="user_cancelled" note={{ reason: 'flaky', at: AT }} />);
    const line = screen.getByTestId('pause-note');
    expect(line).toHaveTextContent('Paused by a person');
    expect(line).toHaveTextContent('“flaky”');
    expect(screen.queryByText(/^by /)).toBeNull();
  });

  it('shows the label alone for a pause without a note', () => {
    render(<PauseNoteLine reason="retries_exhausted" />);
    expect(screen.getByTestId('pause-note')).toHaveTextContent(/^Out of retries$/);
  });

  it('renders nothing without a reason or a note', () => {
    const { container } = render(<PauseNoteLine />);
    expect(container).toBeEmptyDOMElement();
    render(<PauseNoteLine note={{}} />);
    expect(screen.queryByTestId('pause-note')).toBeNull();
  });

  it('cuts a long reason to one line in a row and shows it whole when asked', () => {
    const long = 'a long reason '.repeat(20).trim();
    const { unmount } = render(<PauseNoteLine reason="halted" note={{ reason: long }} />);
    expect(screen.getByText(`“${long}”`)).toHaveClass('truncate');
    expect(screen.getByText(`“${long}”`)).toHaveAttribute('title', long);
    unmount();
    render(<PauseNoteLine reason="halted" note={{ reason: long }} wrap />);
    expect(screen.getByText(`“${long}”`)).not.toHaveClass('truncate');
  });
});

describe('IssuePauseNote', () => {
  beforeEach(() => {
    useItervoxStore.setState({
      snapshot: makeSnapshot({
        paused: ['ENG-1', 'ENG-2'],
        pauseReasons: { 'ENG-1': 'halted' },
        pauseNotes: { 'ENG-1': { reason: 'broken builds', by: 'hub:ana', at: AT } },
      }),
    });
  });

  it('reads the issue’s reason and note from the snapshot', () => {
    render(<IssuePauseNote identifier="ENG-1" />);
    const block = screen.getByTestId('issue-pause-note');
    expect(block).toHaveTextContent('Why it is paused');
    expect(block).toHaveTextContent('Stopped by the halt');
    expect(block).toHaveTextContent('“broken builds”');
    expect(block).toHaveTextContent('by hub:ana');
  });

  it('renders nothing for an issue with neither', () => {
    const { container } = render(<IssuePauseNote identifier="ENG-2" />);
    expect(container).toBeEmptyDOMElement();
  });
});
