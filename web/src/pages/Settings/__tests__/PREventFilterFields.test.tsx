import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { PREventFilterFields } from '../automations/PREventFilterFields';
import { emptyAutomationValues, type AutomationFormValues } from '../automations/automationForm';

function values(over: Partial<AutomationFormValues>): AutomationFormValues {
  return { ...emptyAutomationValues('fixer', []), ...over };
}

describe('PREventFilterFields run_on_base_failure (#390)', () => {
  it('offers the opt-in on pr_check_completed and reports a change', () => {
    const onRun = vi.fn();
    render(
      <PREventFilterFields
        values={values({ triggerType: 'pr_check_completed' })}
        onChange={vi.fn()}
        onRunOnBaseFailureChange={onRun}
      />,
    );
    const box = screen.getByTestId('automation-pr-run-on-base-failure');
    expect(box).not.toBeChecked();
    fireEvent.click(box);
    expect(onRun).toHaveBeenCalledWith(true);
    expect(screen.getByText(/starts no run \(the feed says why\)/)).toBeInTheDocument();
  });

  it('is not offered on another PR trigger', () => {
    render(
      <PREventFilterFields
        values={values({ triggerType: 'pr_synchronized' })}
        onChange={vi.fn()}
        onRunOnBaseFailureChange={vi.fn()}
      />,
    );
    expect(screen.queryByTestId('automation-pr-run-on-base-failure')).not.toBeInTheDocument();
  });
});
