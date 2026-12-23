import type { AgentBackend } from '../../../lib/backends';
import type { ReactNode } from 'react';
import { MarkdownPromptEditor } from '../profiles/MarkdownPromptEditor';
import { PROFILE_VARIABLES, TRIGGER_VARIABLES } from '../profiles/promptCompletions';
import { checkboxCls, fieldLabelCls, helperTextCls, selectCls } from '../formStyles';
import type { AutomationFormValues } from './automationForm';
import {
  TRIGGER_OPTIONS,
  triggerDescription,
  type AutomationTriggerType,
} from './automationEditorConstants';
import { AutomationFilterFields } from './AutomationFilterFields';
import { AutomationInstructionsPanel } from './AutomationInstructionsPanel';
import { CronScheduleFields } from './CronScheduleFields';
import { RateLimitedFieldsBlock } from './RateLimitedFieldsBlock';
import { BlockersResolvedFieldsBlock } from './BlockersResolvedFieldsBlock';
import { PREventFilterFields } from './PREventFilterFields';
import type { PREventFilterField } from './prEventFilters';
import { isPREventTrigger } from '../../../types/automationTriggers';

const AUTOMATION_VARIABLES = [...PROFILE_VARIABLES, ...TRIGGER_VARIABLES];

// Composes extracted automation editor sections while the parent owns form state.
export function AutomationEditorFields({
  values,
  availableProfiles,
  availableStates,
  availableLabels,
  onEnabledChange,
  onProfileChange,
  onInstructionsChange,
  onTriggerTypeChange,
  onTriggerStateChange,
  onCronChange,
  onTimezoneChange,
  onMatchModeChange,
  onStatesChange,
  onLabelsAnyChange,
  onIdentifierRegexChange,
  onLimitChange,
  onInputContextRegexChange,
  onMaxAgeMinutesChange,
  onAutoResumeChange,
  onSwitchToProfileChange,
  onSwitchToBackendChange,
  onCooldownMinutesChange,
  onMoveToStateChange,
  onPREventFilterChange,
  onRunOnBaseFailureChange,
  leadingField,
}: {
  /** A field rendered first in the profile / trigger row (the automation id in the form). */
  leadingField?: ReactNode;
  values: AutomationFormValues;
  availableProfiles: string[];
  availableStates: string[];
  availableLabels: string[];
  onEnabledChange: (value: boolean) => void;
  onProfileChange: (value: string) => void;
  onInstructionsChange: (value: string) => void;
  onTriggerTypeChange: (value: AutomationTriggerType) => void;
  onTriggerStateChange: (value: string) => void;
  onCronChange: (value: string) => void;
  onTimezoneChange: (value: string) => void;
  onMatchModeChange: (value: AutomationFormValues['matchMode']) => void;
  onStatesChange: (value: string[]) => void;
  onLabelsAnyChange: (value: string[]) => void;
  onIdentifierRegexChange: (value: string) => void;
  onLimitChange: (value: string) => void;
  onInputContextRegexChange: (value: string) => void;
  onMaxAgeMinutesChange: (value: string) => void;
  onAutoResumeChange: (value: boolean) => void;
  onSwitchToProfileChange: (value: string) => void;
  onSwitchToBackendChange: (value: '' | AgentBackend) => void;
  onCooldownMinutesChange: (value: string) => void;
  onMoveToStateChange: (value: string) => void;
  onPREventFilterChange: (field: PREventFilterField, value: string[]) => void;
  onRunOnBaseFailureChange?: (value: boolean) => void;
}) {
  // CORE-047 round 2: an unknown trigger (newer daemon) is read-only — none
  // of the known trigger-specific sections apply to it.
  const known = values.unknownFields?.trigger === undefined;
  const isCron = known && values.triggerType === 'cron';
  const isInputRequired = known && values.triggerType === 'input_required';
  const isIssueEnteredState = known && values.triggerType === 'issue_entered_state';
  const isRateLimited = known && values.triggerType === 'rate_limited';
  const isBlockersResolved = known && values.triggerType === 'blockers_resolved';
  const isPREvent = known && isPREventTrigger(values.triggerType);
  const supportsBatchLimit =
    isCron ||
    values.triggerType === 'tracker_comment_added' ||
    values.triggerType === 'issue_entered_state' ||
    values.triggerType === 'issue_moved_to_backlog';

  return (
    <div className="space-y-4">
      <div className={`grid gap-3 ${leadingField ? 'md:grid-cols-3' : 'md:grid-cols-2'}`}>
        {leadingField}
        <div>
          <label htmlFor="automation-profile-select" className={fieldLabelCls}>
            Profile
          </label>
          <select
            id="automation-profile-select"
            value={values.profile}
            onChange={(event) => {
              onProfileChange(event.target.value);
            }}
            className={selectCls}
          >
            <option value="">Select profile</option>
            {availableProfiles.map((profile) => (
              <option key={profile} value={profile}>
                {profile}
              </option>
            ))}
          </select>
          <p className={helperTextCls}>
            The selected profile provides the base prompt, backend, and daemon actions.
          </p>
        </div>

        <div>
          <label htmlFor="automation-trigger-select" className={fieldLabelCls}>
            Trigger
          </label>
          <select
            id="automation-trigger-select"
            value={values.triggerType}
            disabled={!known}
            onChange={(event) => {
              onTriggerTypeChange(event.target.value as AutomationTriggerType);
            }}
            className={selectCls}
          >
            {TRIGGER_OPTIONS.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </select>
          <p className={helperTextCls}>{triggerDescription(values.triggerType)}</p>
        </div>
      </div>

      <label className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <input
          type="checkbox"
          checked={values.enabled}
          onChange={(event) => {
            onEnabledChange(event.target.checked);
          }}
          className={checkboxCls}
        />
        <span className="text-theme-text">Enabled</span>
        <span className="field-help">
          Disabled automations stay in configuration but do not dispatch work.
        </span>
      </label>

      {isIssueEnteredState && (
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
            Itervox compares the previous observed issue state with the newly fetched state and
            fires only when the issue enters this state.
          </p>
        </div>
      )}

      {isCron && (
        <CronScheduleFields
          cron={values.cron}
          timezone={values.timezone}
          onCronChange={onCronChange}
          onTimezoneChange={onTimezoneChange}
        />
      )}

      {isInputRequired && (
        <label className="flex items-start gap-3">
          <input
            type="checkbox"
            checked={values.autoResume}
            onChange={(event) => {
              onAutoResumeChange(event.target.checked);
            }}
            className={checkboxCls}
          />
          <span className="min-w-0">
            <span className="text-theme-text block text-sm font-medium">Allow auto-resume</span>
            <span className="text-theme-text-secondary block text-xs">
              When enabled, the helper automation may call{' '}
              <span className="font-mono">itervox action provide-input</span> and resume the blocked
              run automatically.
            </span>
          </span>
        </label>
      )}

      {isRateLimited && (
        <RateLimitedFieldsBlock
          values={values}
          availableProfiles={availableProfiles}
          onAutoResumeChange={onAutoResumeChange}
          onSwitchToProfileChange={onSwitchToProfileChange}
          onSwitchToBackendChange={onSwitchToBackendChange}
          onCooldownMinutesChange={onCooldownMinutesChange}
        />
      )}

      {isBlockersResolved && (
        <BlockersResolvedFieldsBlock
          values={values}
          availableStates={availableStates}
          onMoveToStateChange={onMoveToStateChange}
        />
      )}

      {isPREvent && (
        <PREventFilterFields
          values={values}
          onChange={onPREventFilterChange}
          onRunOnBaseFailureChange={onRunOnBaseFailureChange}
        />
      )}

      <AutomationInstructionsPanel
        triggerType={values.triggerType}
        onInstructionsChange={onInstructionsChange}
      />

      <div className="grid gap-4 lg:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)]">
        <MarkdownPromptEditor
          value={values.instructions}
          onChange={onInstructionsChange}
          label="Instructions"
          variables={AUTOMATION_VARIABLES}
          placeholder="Write small automation-specific instructions in Markdown. These are layered on top of the selected profile."
          helperText={
            <>
              Automation instructions are rendered with Liquid before each run. Use{' '}
              <span className="font-mono">{'{{ issue.* }}'}</span> and{' '}
              <span className="font-mono">{'{{ trigger.* }}'}</span> for runtime context.
            </>
          }
        />

        <AutomationFilterFields
          values={values}
          availableStates={availableStates}
          availableLabels={availableLabels}
          supportsBatchLimit={supportsBatchLimit}
          isInputRequired={isInputRequired}
          onMatchModeChange={onMatchModeChange}
          onStatesChange={onStatesChange}
          onLabelsAnyChange={onLabelsAnyChange}
          onIdentifierRegexChange={onIdentifierRegexChange}
          onLimitChange={onLimitChange}
          onInputContextRegexChange={onInputContextRegexChange}
          onMaxAgeMinutesChange={onMaxAgeMinutesChange}
        />
      </div>
    </div>
  );
}
