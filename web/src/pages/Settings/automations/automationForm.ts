import { AGENT_BACKENDS } from '../../../lib/backends';
import { z } from 'zod';
import { FilterGroupSchema, type AutomationDef } from '../../../types/schemas';
import { AUTOMATION_TRIGGER_TYPES } from '../../../types/automationTriggers';
import {
  PR_EVENT_FILTER_FIELDS,
  prEventFilterFromValues,
  type PREventFilterValues,
} from './prEventFilters';
import type { SuggestedAutomation } from './suggestedAutomations';
import type { AutomationUnknownFields } from '../../../types/configRoundTrip';
import { parseCron } from '../../../lib/cron';

function isValidRegex(value: string): boolean {
  if (value.trim() === '') return true;
  try {
    new RegExp(value);
    return true;
  } catch {
    return false;
  }
}

export const automationFormSchema = z
  .object({
    id: z
      .string()
      .min(1, 'Automation ID is required.')
      .regex(/^\S+$/, 'Automation ID must not contain spaces.'),
    enabled: z.boolean(),
    profile: z.string().min(1, 'Profile is required.'),
    instructions: z.string(),
    triggerType: z.enum(AUTOMATION_TRIGGER_TYPES),
    triggerState: z.string(),
    cron: z.string(),
    timezone: z.string(),
    matchMode: z.enum(['all', 'any']),
    states: z.array(z.string().min(1)),
    labelsAny: z.array(z.string().min(1)),
    // #198 — tracker-filter groups from WORKFLOW.md; carried, not edited here.
    groups: z.array(FilterGroupSchema).optional(),
    identifierRegex: z.string(),
    limit: z.string().refine((value) => value.trim() === '' || /^\d+$/.test(value.trim()), {
      message: 'Limit must be a non-negative integer.',
    }),
    inputContextRegex: z.string(),
    maxAgeMinutes: z.string().refine((value) => value.trim() === '' || /^\d+$/.test(value.trim()), {
      message: 'Max age must be a non-negative integer (in minutes).',
    }),
    // tracker_comment_added body filters from the settings file; carried, not
    // edited here.
    bodyContains: z.array(z.string()).optional(),
    bodyRegex: z.string().optional(),
    autoResume: z.boolean(),
    // Gap E — rate_limited rules carry these. Validated only when
    // triggerType === 'rate_limited'.
    switchToProfile: z.string(),
    switchToBackend: z.enum(['', ...AGENT_BACKENDS]),
    cooldownMinutes: z.string().refine((v) => v.trim() === '' || /^\d+$/.test(v.trim()), {
      message: 'Cooldown must be a non-negative integer (in minutes).',
    }),
    moveToState: z.string(),
    // #173 PR-event filters, persisted only on the trigger they belong to.
    checkNames: z.array(z.string().min(1)),
    conclusions: z.array(z.string().min(1)),
    reviewStates: z.array(z.string().min(1)),
    reviewAuthors: z.array(z.string().min(1)),
    mergeableStates: z.array(z.string().min(1)),
    // #390 — pr_check_completed only.
    runOnBaseFailure: z.boolean().optional(),
    // CORE-047 round 2: raw values from a newer daemon, read-only in the form
    // and restored on save (automationDefToWire).
    unknownFields: z.custom<AutomationUnknownFields>().optional(),
  })
  .superRefine((values, ctx) => {
    // An unknown trigger's own fields are not editable here, so its
    // trigger-specific checks do not apply (the daemon validates on save).
    const triggerKnown = values.unknownFields?.trigger === undefined;
    if (triggerKnown && values.triggerType === 'cron' && values.cron.trim() === '') {
      ctx.addIssue({
        code: 'custom',
        path: ['cron'],
        message: 'Cron automations require a cron expression.',
      });
    } else if (triggerKnown && values.triggerType === 'cron') {
      // #211 — the same rules as the daemon's parser (internal/schedule).
      const parsed = parseCron(values.cron);
      if (!parsed.ok) {
        ctx.addIssue({ code: 'custom', path: ['cron'], message: `Invalid cron: ${parsed.error}` });
      }
    }
    if (
      triggerKnown &&
      values.triggerType === 'issue_entered_state' &&
      values.triggerState.trim() === ''
    ) {
      ctx.addIssue({
        code: 'custom',
        path: ['triggerState'],
        message: 'Issue-entered-state automations require a target state.',
      });
    }
    if (
      triggerKnown &&
      values.triggerType === 'rate_limited' &&
      values.switchToProfile.trim() === ''
    ) {
      ctx.addIssue({
        code: 'custom',
        path: ['switchToProfile'],
        message: 'Rate-limited automations require a profile to switch to.',
      });
    }
    if (triggerKnown && values.triggerType === 'rate_limited' && !values.autoResume) {
      ctx.addIssue({
        code: 'custom',
        path: ['autoResume'],
        message: 'Rate-limited automations require auto-switch.',
      });
    }
    if (!isValidRegex(values.identifierRegex)) {
      ctx.addIssue({
        code: 'custom',
        path: ['identifierRegex'],
        message: 'Identifier regex must be valid.',
      });
    }
    if (!isValidRegex(values.inputContextRegex)) {
      ctx.addIssue({
        code: 'custom',
        path: ['inputContextRegex'],
        message: 'Input-context regex must be valid.',
      });
    }
  });

export type AutomationFormValues = z.infer<typeof automationFormSchema>;

export function automationValuesFromDef(automation: AutomationDef): AutomationFormValues {
  return {
    id: automation.id,
    enabled: automation.enabled,
    profile: automation.profile,
    instructions: automation.instructions ?? '',
    triggerType: automation.trigger.type,
    triggerState: automation.trigger.state ?? '',
    cron: automation.trigger.cron ?? '',
    timezone: automation.trigger.timezone ?? '',
    matchMode: automation.filter?.matchMode ?? 'all',
    states: automation.filter?.states ?? [],
    labelsAny: automation.filter?.labelsAny ?? [],
    groups: automation.filter?.groups ?? [],
    identifierRegex: automation.filter?.identifierRegex ?? '',
    limit:
      automation.filter?.limit !== undefined && automation.filter.limit > 0
        ? String(automation.filter.limit)
        : '',
    inputContextRegex: automation.filter?.inputContextRegex ?? '',
    maxAgeMinutes:
      automation.filter?.maxAgeMinutes !== undefined && automation.filter.maxAgeMinutes > 0
        ? String(automation.filter.maxAgeMinutes)
        : '',
    bodyContains: automation.filter?.bodyContains ?? [],
    bodyRegex: automation.filter?.bodyRegex ?? '',
    autoResume: automation.policy?.autoResume ?? false,
    switchToProfile: automation.policy?.switchToProfile ?? '',
    switchToBackend: automation.policy?.switchToBackend ?? '',
    cooldownMinutes:
      automation.policy?.cooldownMinutes !== undefined && automation.policy.cooldownMinutes > 0
        ? String(automation.policy.cooldownMinutes)
        : '',
    moveToState: automation.policy?.moveToState ?? '',
    ...prEventFilterValues(automation.filter),
    runOnBaseFailure: automation.filter?.runOnBaseFailure ?? false,
    unknownFields: automation.unknownFields,
  };
}

export function automationDefFromValues(values: AutomationFormValues): AutomationDef {
  const filter: NonNullable<AutomationDef['filter']> = {};
  const trimmedLimit = values.limit.trim();
  const parsedLimit = trimmedLimit === '' ? Number.NaN : Number.parseInt(trimmedLimit, 10);

  if (values.matchMode !== 'all') filter.matchMode = values.matchMode;
  if (values.states.length > 0) filter.states = values.states;
  if (values.labelsAny.length > 0) filter.labelsAny = values.labelsAny;
  if (values.groups?.length) filter.groups = values.groups;
  if (values.identifierRegex.trim()) filter.identifierRegex = values.identifierRegex.trim();
  if (!Number.isNaN(parsedLimit) && parsedLimit > 0) filter.limit = parsedLimit;
  if (values.inputContextRegex.trim()) filter.inputContextRegex = values.inputContextRegex.trim();
  // Gap A — only persist max_age_minutes when set AND on input_required.
  // Server-side validator rejects it on other trigger types.
  if (values.triggerType === 'input_required') {
    const trimmedAge = values.maxAgeMinutes.trim();
    const parsedAge = trimmedAge === '' ? Number.NaN : Number.parseInt(trimmedAge, 10);
    if (!Number.isNaN(parsedAge) && parsedAge > 0) filter.maxAgeMinutes = parsedAge;
  }
  // Body filters belong to tracker_comment_added (the server rejects them on
  // any other trigger); an unknown trigger keeps them, as it keeps its own
  // fields.
  if (
    values.triggerType === 'tracker_comment_added' ||
    values.unknownFields?.trigger !== undefined
  ) {
    if (values.bodyContains?.length) filter.bodyContains = values.bodyContains;
    if (values.bodyRegex) filter.bodyRegex = values.bodyRegex;
  }
  Object.assign(filter, prEventFilterFromValues(values.triggerType, values));
  if (values.triggerType === 'pr_check_completed' && values.runOnBaseFailure) {
    filter.runOnBaseFailure = true; // #390
  }

  return {
    id: values.id.trim(),
    enabled: values.enabled,
    profile: values.profile,
    instructions: values.instructions.trim() || undefined,
    trigger: {
      type: values.triggerType,
      cron: values.triggerType === 'cron' ? values.cron.trim() : undefined,
      timezone:
        values.triggerType === 'cron' && values.timezone.trim()
          ? values.timezone.trim()
          : undefined,
      state:
        values.triggerType === 'issue_entered_state' && values.triggerState.trim()
          ? values.triggerState.trim()
          : undefined,
    },
    filter: Object.keys(filter).length > 0 ? filter : undefined,
    policy: buildAutomationPolicy(values),
    ...(values.unknownFields ? { unknownFields: values.unknownFields } : {}),
  };
}

// buildAutomationPolicy assembles AutomationDef.policy, threading the
// gap-E fields only when triggerType === 'rate_limited' so the server
// validator never sees switch_to_* on a non-rate_limited rule.
function buildAutomationPolicy(values: AutomationFormValues): AutomationDef['policy'] {
  const policy: NonNullable<AutomationDef['policy']> = {};
  if (values.autoResume) policy.autoResume = true;
  if (values.triggerType === 'rate_limited') {
    if (values.switchToProfile.trim()) policy.switchToProfile = values.switchToProfile.trim();
    if (values.switchToBackend !== '') policy.switchToBackend = values.switchToBackend;
    const cooldownTrim = values.cooldownMinutes.trim();
    const parsed = cooldownTrim === '' ? Number.NaN : Number.parseInt(cooldownTrim, 10);
    if (!Number.isNaN(parsed) && parsed > 0) policy.cooldownMinutes = parsed;
  }
  if (values.triggerType === 'blockers_resolved' && values.moveToState.trim()) {
    policy.moveToState = values.moveToState.trim();
  }
  return Object.keys(policy).length > 0 ? policy : undefined;
}

export function nextAutomationId(automations: readonly AutomationDef[]): string {
  let index = automations.length + 1;
  while (automations.some((automation) => automation.id === `automation-${String(index)}`)) {
    index += 1;
  }
  return `automation-${String(index)}`;
}

export function emptyAutomationValues(
  defaultProfile: string | undefined,
  automations: readonly AutomationDef[],
): AutomationFormValues {
  return {
    id: nextAutomationId(automations),
    enabled: true,
    profile: defaultProfile ?? '',
    instructions: '',
    triggerType: 'cron',
    triggerState: '',
    cron: '0 9 * * 1-5',
    timezone: '',
    matchMode: 'all',
    states: [],
    labelsAny: [],
    groups: [],
    identifierRegex: '',
    limit: '',
    inputContextRegex: '',
    maxAgeMinutes: '',
    autoResume: false,
    switchToProfile: '',
    switchToBackend: '',
    cooldownMinutes: '',
    moveToState: '',
    ...prEventFilterValues(undefined),
  };
}

function prEventFilterValues(filter: AutomationDef['filter']): PREventFilterValues {
  const out = {} as PREventFilterValues;
  for (const field of PR_EVENT_FILTER_FIELDS) out[field] = filter?.[field] ?? [];
  return out;
}

export function automationValuesFromSuggestion(
  suggestion: SuggestedAutomation,
): AutomationFormValues {
  return {
    id: suggestion.id,
    enabled: true,
    profile: suggestion.profile,
    instructions: suggestion.instructions,
    triggerType: suggestion.triggerType,
    triggerState: suggestion.triggerState ?? '',
    cron: suggestion.cron ?? '',
    timezone: suggestion.timezone ?? '',
    matchMode: suggestion.matchMode ?? 'all',
    states: suggestion.states ?? [],
    labelsAny: suggestion.labelsAny ?? [],
    groups: [],
    identifierRegex: suggestion.identifierRegex ?? '',
    limit: suggestion.limit ? String(suggestion.limit) : '',
    inputContextRegex: suggestion.inputContextRegex ?? '',
    maxAgeMinutes: '',
    autoResume: suggestion.autoResume ?? false,
    switchToProfile: '',
    switchToBackend: '',
    cooldownMinutes: '',
    moveToState: suggestion.moveToState ?? '',
    ...prEventFilterValues(undefined),
  };
}
