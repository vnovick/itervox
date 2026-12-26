import { fieldLabelCls, helperTextCls, selectCls } from '../formStyles';
import type { AutomationFormValues } from './automationForm';

interface EnteredStateFieldsBlockProps {
  values: AutomationFormValues;
  availableStates: string[];
  onTriggerStateChange: (value: string) => void;
}

/** The issue_entered_state trigger's state: the rule fires when an issue enters it. */
export function EnteredStateFieldsBlock({
  values,
  availableStates,
  onTriggerStateChange,
}: EnteredStateFieldsBlockProps) {
  return (
    <div>
      <label htmlFor="automation-entered-state-select" className={fieldLabelCls}>
        Entered State
      </label>
      <select
        id="automation-entered-state-select"
        aria-label="Entered State"
        value={values.triggerState}
        onChange={(event) => {
          onTriggerStateChange(event.target.value);
        }}
        className={selectCls}
      >
        <option value="">Select state</option>
        {availableStates.map((state) => (
          <option key={state} value={state}>
            {state}
          </option>
        ))}
      </select>
      <p className={helperTextCls}>
        Itervox compares the previous observed issue state with the newly fetched state and fires
        only when the issue enters this state.
      </p>
    </div>
  );
}
