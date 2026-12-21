import { describe, expect, it } from 'vitest';
import { PAUSE_REASON_MAX_CHARS, pauseReasonLabel, stopTimeLabel } from '../pauseReasonLabel';

// #375 — the paused issue's reason, in words.
describe('pauseReasonLabel', () => {
  it.each([
    ['halted', 'Stopped by the halt'],
    ['user_cancelled', 'Paused by a person'],
    ['user_dismissed_input', 'Question dismissed'],
    ['retries_exhausted', 'Out of retries'],
    ['transition_failed', 'Tracker move failed'],
    ['budget_exceeded', 'Reached its budget'],
  ])('%s reads "%s"', (reason, label) => {
    expect(pauseReasonLabel(reason)).toBe(label);
  });

  it('shows nothing without a reason (older daemons, legacy pause files)', () => {
    expect(pauseReasonLabel(undefined)).toBeNull();
    expect(pauseReasonLabel('')).toBeNull();
  });

  it('shows an unknown reason as itself, cut to the limit', () => {
    expect(pauseReasonLabel('new_reason')).toBe('new_reason');
    const long = 'x'.repeat(PAUSE_REASON_MAX_CHARS + 10);
    const label = pauseReasonLabel(long) ?? '';
    expect(label).toHaveLength(PAUSE_REASON_MAX_CHARS);
    expect(label.endsWith('…')).toBe(true);
  });
});

describe('stopTimeLabel', () => {
  it('gives the time of day for today and adds the date otherwise', () => {
    const now = new Date(2026, 11, 21, 15, 0);
    const today = new Date(2026, 11, 21, 10, 42);
    const earlier = new Date(2026, 11, 19, 10, 42);
    expect(stopTimeLabel(today.toISOString(), now)).toBe(
      today.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }),
    );
    expect(stopTimeLabel(earlier.toISOString(), now)).toBe(
      earlier.toLocaleString([], {
        month: 'short',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit',
      }),
    );
  });

  it('is empty for a time it cannot read', () => {
    expect(stopTimeLabel('not a time')).toBe('');
  });
});
