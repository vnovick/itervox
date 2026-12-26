import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { EnteredStateFieldsBlock } from '../EnteredStateFieldsBlock';
import { emptyAutomationValues } from '../automationForm';

const values = {
  ...emptyAutomationValues('implementer', []),
  triggerType: 'issue_entered_state' as const,
  triggerState: 'In Review',
};

describe('EnteredStateFieldsBlock', () => {
  it('offers the tracker states, shows the chosen one and forwards a change', () => {
    const onTriggerStateChange = vi.fn();
    render(
      <EnteredStateFieldsBlock
        values={values}
        availableStates={['Todo', 'In Review', 'Done']}
        onTriggerStateChange={onTriggerStateChange}
      />,
    );

    const select = screen.getByLabelText<HTMLSelectElement>('Entered State');
    expect(select.value).toBe('In Review');
    expect([...select.options].map((o) => o.value)).toEqual(['', 'Todo', 'In Review', 'Done']);

    fireEvent.change(select, { target: { value: 'Done' } });
    expect(onTriggerStateChange).toHaveBeenCalledWith('Done');
  });
});
