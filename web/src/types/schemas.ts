/**
 * Zod schemas for all shapes returned by the Itervox HTTP API.
 *
 * These are the authoritative type definitions. `itervox.ts` re-exports the
 * inferred TypeScript types for backward compatibility with existing imports.
 *
 * At every API boundary (fetch + SSE parse), call `.parse()` so a field rename
 * in the Go server throws a clear error in the browser console instead of
 * producing silent undefined values.
 */
import { z } from 'zod';
import { AGENT_BACKENDS } from '../lib/backends';
import { AUTOMATION_TRIGGER_TYPES } from './automationTriggers';
import {
  extraKeys,
  type AutomationExtraKeys,
  type AutomationUnknownFields,
  type JsonValue,
  type RawAutomationPolicy,
  type RawAutomationTrigger,
} from './configRoundTrip';

/**
 * Optional timestamp schema. Belt-and-braces guard against the v0.2.0
 * audit P1-5 year-0001 leak: even after the Go side migrated time.Time-typed
 * optional fields to *time.Time, a future DTO addition could re-introduce
 * the sentinel. This refine drops "0001-01-01T00:00:00Z" as if the field
 * were undefined so callers do not have to repeat the guard at every
 * consumer.
 */
const YEAR_ZERO_SENTINEL = '0001-01-01T00:00:00Z';
const optionalTimeString = z
  .string()
  .optional()
  .transform((v) => (v === YEAR_ZERO_SENTINEL ? undefined : v));

/**
 * Optional safe-integer schema. Belt-and-braces guard against the v0.2.0
 * audit P1-11 int64 → number precision loss: any Go int64 field exposed via
 * JSON loses precision above 2^53 in JavaScript. The bound below converts
 * silent corruption into a parse error at the wire boundary.
 */
const optionalSafeInt = z
  .number()
  .int()
  .lte(Number.MAX_SAFE_INTEGER)
  .gte(-Number.MAX_SAFE_INTEGER)
  .optional();

/**
 * CORE-047 — closed snapshot enums must degrade, not reject.
 *
 * A strict `z.enum()` rejects the WHOLE snapshot when the daemon emits a value
 * this bundle does not know (a new Go mode/status), which freezes the
 * production dashboard. The single policy for every closed enum on the
 * snapshot wire: `tolerantEnum` parses known values as-is and replaces an
 * unknown one with a documented fallback (the same `.catch()` pattern the
 * dependency-graph enums already used), notifying the fallback listener so
 * the drift is still reported (CORE-048). Lists of enum values
 * (`tolerantEnumList`) drop unknown members instead — a fallback member would
 * invent a permission or capability that was never granted.
 *
 * Form-side schemas (profileForm/automationForm) keep strict enums: there an
 * unknown value is a user-input error, not wire drift.
 */
export type SchemaFallbackListener = (label: string, value: unknown) => void;
let schemaFallbackListener: SchemaFallbackListener | null = null;

/** Registers (or clears, with null) the listener told about every enum fallback. */
export function setSchemaFallbackListener(fn: SchemaFallbackListener | null): void {
  schemaFallbackListener = fn;
}

function noteSchemaFallback(label: string, value: unknown): void {
  try {
    schemaFallbackListener?.(label, value);
  } catch {
    // A reporting failure must never break the parse.
  }
}

function tolerantEnum<const T extends readonly [string, ...string[]]>(
  label: string,
  values: T,
  fallback: T[number],
) {
  return z.enum(values).catch((ctx) => {
    noteSchemaFallback(label, ctx.value);
    return fallback;
  });
}

function tolerantEnumList<const T extends readonly [string, ...string[]]>(
  label: string,
  values: T,
) {
  const known = new Set<string>(values);
  return z.array(z.string()).transform((items) => {
    const kept = items.filter((v) => known.has(v)) as T[number][];
    if (kept.length !== items.length) {
      noteSchemaFallback(
        label,
        items.filter((v) => !known.has(v)),
      );
    }
    return kept;
  });
}

export const CommentRowSchema = z.object({
  author: z.string(),
  body: z.string(),
  createdAt: z.string().optional(), // omitempty — absent when nil
});

// System visibility — a run's resource use (sampled every 2s by the
// daemon; RSS is summed over the run's processes) and the machine status.
export const ChildCommandSchema = z.object({
  pid: z.number(),
  name: z.string(),
  args: z.string().optional(), // absent below operator scope
  cpuPercent: z.number(),
  rssBytes: z.number(),
});
export type ChildCommand = z.infer<typeof ChildCommandSchema>;

export const RunUsageSchema = z.object({
  runId: z.string().optional(),
  identifier: z.string(),
  live: z.boolean(),
  remote: z.boolean().optional(), // an SSH worker: only the local ssh client is seen
  cpuPercent: z.number(),
  cpuSeconds: z.number(),
  rssBytes: z.number(),
  peakRssBytes: z.number(),
  processes: z.number(),
  peakProcesses: z.number(),
  diskReadBytes: z.number(),
  diskWriteBytes: z.number(),
  diskIoKnown: z.boolean(), // false where the OS does not report it (macOS)
  netConnections: z.number(),
  topCommands: z
    .array(ChildCommandSchema)
    .nullish()
    .transform((v) => v ?? []),
  samples: z.number(),
  startedAt: z.string().optional(),
  sampledAt: z.string().optional(),
  finishedAt: z.string().optional(),
});
export type RunUsage = z.infer<typeof RunUsageSchema>;

export const RunSummarySchema = z.object({
  cpuSeconds: z.number(),
  peakCpuPercent: z.number(),
  lastRssBytes: z.number(),
  peakRssBytes: z.number(),
  peakProcesses: z.number(),
  diskReadBytes: z.number().optional(),
  diskWriteBytes: z.number().optional(),
  commands: z.number().optional(),
  filesWritten: z.number().optional(),
  connections: z.number().optional(),
  activityMode: z.string().optional(),
  samples: z.number(),
});
export type RunSummary = z.infer<typeof RunSummarySchema>;

export const MachineStatusSchema = z.object({
  load1: z.number(),
  load5: z.number(),
  load15: z.number(),
  loadKnown: z.boolean(), // false on Windows
  cpuCount: z.number(),
  memTotalBytes: z.number(),
  memAvailableBytes: z.number(),
  memPressure: z.string(), // ok | moderate | high (a string: a new level never fails the parse)
  disk: z.object({ path: z.string(), freeBytes: z.number(), totalBytes: z.number() }).optional(),
  diskWarnBytes: z.number(),
  diskPauseBytes: z.number(),
  diskLow: z.boolean(),
  diskCritical: z.boolean(),
  sampledAt: z.string().optional(),
});
export type MachineStatus = z.infer<typeof MachineStatusSchema>;

export const SystemStatusSchema = z.object({
  machine: MachineStatusSchema,
  runs: z.object({
    runs: z.number(),
    cpuPercent: z.number(),
    rssBytes: z.number(),
    processes: z.number(),
  }),
  activityMode: z.string(), // off | sampled | precise
  activityModeReason: z.string().optional(),
  platform: z.string(),
});
export type SystemStatus = z.infer<typeof SystemStatusSchema>;

const ActivityTimesSchema = {
  count: z.number(),
  firstAt: z.string(),
  lastAt: z.string(),
};

export const ActivityReportSchema = z.object({
  identifier: z.string(),
  runId: z.string().optional(),
  live: z.boolean(),
  mode: z.string(),
  modeReason: z.string().optional(),
  platform: z.string(),
  supports: z.object({ commands: z.boolean(), files: z.boolean(), connections: z.boolean() }),
  notes: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  workspace: z.string().optional(),
  remote: z.boolean().optional(),
  startedAt: z.string().optional(),
  updatedAt: z.string().optional(),
  finishedAt: z.string().optional(),
  commands: z
    .array(
      z.object({
        name: z.string(),
        args: z.string().optional(),
        pid: z.number(),
        ...ActivityTimesSchema,
      }),
    )
    .nullish()
    .transform((v) => v ?? []),
  files: z
    .array(
      z.object({
        path: z.string(),
        write: z.boolean(),
        outsideWorkspace: z.boolean().optional(),
        command: z.string().optional(),
        ...ActivityTimesSchema,
      }),
    )
    .nullish()
    .transform((v) => v ?? []),
  connections: z
    .array(
      z.object({
        protocol: z.string(),
        remote: z.string(),
        state: z.string().optional(),
        command: z.string().optional(),
        ...ActivityTimesSchema,
      }),
    )
    .nullish()
    .transform((v) => v ?? []),
  dropped: z
    .object({ commands: z.number(), files: z.number(), connections: z.number() })
    .optional(),
  runs: z
    .array(
      z.object({
        runId: z.string(),
        startedAt: z.string().optional(),
        finishedAt: z.string().optional(),
        live: z.boolean().optional(),
      }),
    )
    .nullish()
    .transform((v) => v ?? []),
});
export type ActivityReport = z.infer<typeof ActivityReportSchema>;

export const RunningRowSchema = z.object({
  identifier: z.string(),
  state: z.string(),
  turnCount: z.number(),
  tokens: z.number(),
  inputTokens: z.number(),
  outputTokens: z.number(),
  lastEvent: z.string().optional(), // omitempty — absent before first event
  lastEventAt: z.string().optional(), // omitempty — absent before first event
  sessionId: z.string().optional(), // omitempty — absent until session starts
  workerHost: z.string().optional(), // omitempty — absent for local execution
  backend: z.string().optional(), // omitempty — absent when unknown
  kind: z.string().optional(), // omitempty — "worker" (default) | "reviewer" | "automation"
  subagentCount: z.number().optional(), // omitempty — 0 when no subagents
  elapsedMs: z.number(),
  startedAt: z.string(),
  // Automation context — only set when the run was dispatched by a rule.
  // Manual runs omit both fields entirely (Go side uses `omitempty`).
  automationId: z.string().optional(),
  triggerType: z.string().optional(),
  // Reviewer/comment-count surface (T-6). Absent when zero.
  commentCount: z.number().optional(),
  // #182 — the issue left the tracker scope mid-run (reassigned away, moved
  // out of the project): the run finishes, no new run is dispatched.
  outOfScope: z.boolean().optional(),
  // #157 — the rule set the run was given; absent when no rule applied.
  rulesHash: z.string().optional(),
  ruleIds: z.array(z.string()).optional(),
  // #240 — issue title, resolved profile (absent for the default) and the
  // run's estimated cost (absent until the backend reports one).
  title: z.string().optional(),
  profile: z.string().optional(),
  costUsdEstimated: z.number().optional(),
  // #258 — the sandbox the run's agent runs in ("bubblewrap", "landlock",
  // "sandbox-exec"); absent when it runs unsandboxed.
  isolation: z.string().optional(),
  // System visibility — the latest resource sample; absent before the
  // first one or on daemons without the run monitor.
  resources: RunUsageSchema.optional(),
});

// #186 — per-component digests of a run's prompt version (hashes only).
export const PromptPartsSchema = z.object({
  soul: z.string().optional(),
  instructions: z.string().optional(),
  rules: z.string().optional(),
  memory: z.string().optional(), // #202 — absent when the run had no memory block
  playbook: z.string().optional(), // #218 — absent when the run had no playbook
  task: z.string().optional(), // #251 — absent when the run had no task instructions
  pack: z.string().optional(), // packs §8 — absent when the profile came from no pack
  skills: z.string().optional(), // packs §5.2 — absent unless an inlined pack's skills block was in the prompt
  knowledge: z.string().optional(), // project brief — absent when the run had no approved brief
  related: z.string().optional(), // related work — absent when the run had no related-work block
  template: z.string().optional(),
});

// #186 — one operator message delivered to a run. Unknown delivery values
// fall back to 'resume' (the path every backend supports).
export const RunSteerSchema = z.object({
  text: z.string(),
  at: z.string(),
  delivery: tolerantEnum('history.steers.delivery', ['live', 'resume'], 'resume'),
});

export const HistoryRowSchema = z.object({
  identifier: z.string(),
  title: z.string().optional(),
  startedAt: z.string(),
  finishedAt: z.string(),
  elapsedMs: z.number(),
  turnCount: z.number(),
  tokens: z.number(),
  inputTokens: z.number(),
  outputTokens: z.number(),
  // Unknown → 'cancelled': the neutral terminal status (not a red 'failed').
  status: tolerantEnum(
    'history.status',
    ['succeeded', 'failed', 'cancelled', 'stalled', 'input_required'],
    'cancelled',
  ),
  workerHost: z.string().optional(),
  backend: z.string().optional(),
  sessionId: z.string().optional(),
  appSessionId: z.string().optional(),
  kind: z.string().optional(), // omitempty — "worker" (default) | "reviewer" | "automation"
  // Automation context propagated from the live run; absent for manual runs.
  automationId: z.string().optional(),
  triggerType: z.string().optional(),
  commentCount: z.number().optional(),
  // #157 — the rule set the run used; absent when no rule applied.
  rulesHash: z.string().optional(),
  ruleIds: z.array(z.string()).optional(),
  // #202 — the memory entries the run's prompt carried; absent when none.
  memoryIds: z.array(z.string()).optional(),
  // Related work (docs/design/manager.md §3) — the issues the run's
  // related-work block listed; absent when it had none.
  relatedIds: z.array(z.string()).optional(),
  // #186 — run provenance; all absent on rows recorded before it existed.
  profileName: z.string().optional(),
  runId: z.string().optional(),
  // Prompt version: 64-hex SHA-256 of SOUL.md + INSTRUCTIONS.md + rules +
  // template. Opaque; the dashboard shows the first 12 characters.
  promptDigest: z.string().optional(),
  promptParts: PromptPartsSchema.optional(),
  // #218 — the task-type playbook the run was given; absent when none.
  playbook: z.string().optional(),
  // Packs §8 — the pack ("publisher/name@version") the run's profile came
  // from and its lock hash; absent for a project profile.
  pack: z.string().optional(),
  packLockHash: z.string().optional(),
  packOverridePermissions: z.boolean().optional(),
  // Approval integrity — governing files / config keys that changed while
  // the run ran (names only); absent when nothing changed.
  policyChanged: z.array(z.string()).optional(),
  // Operator messages delivered to the run (redacted, bounded).
  steers: z.array(RunSteerSchema).optional(),
  steersDropped: z.number().optional(),
  // Review and continue — the run took an operator review queued while no
  // run was live; reviewComments counts its line comments.
  continuedFromReview: z.boolean().optional(),
  reviewComments: z.number().optional(),
  // System visibility — the run's resource summary; absent without the monitor.
  resources: RunSummarySchema.optional(),
  // Cost and outcome visibility — prompt-cache tokens where the backend
  // reports them, the retry attempt (absent: a first run), the run's PR and
  // what became of it. All omitempty.
  cacheReadTokens: z.number().optional(),
  cacheWriteTokens: z.number().optional(),
  attempt: z.number().optional(),
  prUrl: z.string().optional(),
  prOutcome: z.string().optional(),
  // #390 — a failed or stalled run's fault class: "exogenous" with a cause
  // (provider, network, disk, forge, tracker, ci_infra, base_red), "run" or
  // "unknown". Absent for a run that did not fail.
  faultClass: z.string().optional(),
  faultCause: z.string().optional(),
});

export const RetryRowSchema = z.object({
  identifier: z.string(),
  attempt: z.number(),
  dueAt: z.string(),
  error: z.string().optional(), // omitempty
});

export const CountsSchema = z.object({
  running: z.number(),
  retrying: z.number(),
  paused: z.number(),
});

export const RateLimitInfoSchema = z.object({
  requestsLimit: z.number(),
  requestsRemaining: z.number(),
  requestsReset: z.string().optional(), // omitempty *time.Time — absent when unset
  complexityLimit: z.number().optional(),
  complexityRemaining: z.number().optional(),
});

export const SSHHostInfoSchema = z.object({
  host: z.string(),
  description: z.string().optional(),
});

// Keep in sync with internal/config/agent_actions.go (the Go source of truth).
// A value the daemon emits that is missing here is dropped from the snapshot's
// action lists (tolerantEnumList, CORE-047) rather than rejecting the snapshot.
const AGENT_ACTIONS = [
  'comment',
  'comment_pr',
  'create_issue',
  'memory_search',
  'merge_pr',
  'move_state',
  'provide_input',
  'research',
  'suggest_input',
] as const;
// Strict: used by the profile form. Snapshot fields use tolerantEnumList.
export const AllowedAgentActionSchema = z.enum(AGENT_ACTIONS);

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v);
}

// CORE-047 round 2: profileDefs round-trip through upsertProfile, so unknown
// allowed actions are kept raw in `unknownAllowedActions` (and re-sent by
// upsertProfile) instead of being dropped by tolerantEnumList.
const PROFILE_KNOWN_KEYS = [
  'command',
  'prompt',
  'soul',
  'instructions',
  'soulFile',
  'instructionsFile',
  'backend',
  'enabled',
  'allowedActions',
  'createIssueState',
  'modelServer',
];

function captureProfileUnknowns(input: unknown): unknown {
  if (!isRecord(input)) return input;
  if (!Array.isArray(input.allowedActions)) {
    const extra = extraKeys(input, PROFILE_KNOWN_KEYS);
    return extra ? { ...input, unknownKeys: extra } : input;
  }
  const known = new Set<string>(AGENT_ACTIONS);
  const unknown = input.allowedActions.filter(
    (a): a is string => typeof a === 'string' && !known.has(a),
  );
  const out: Record<string, unknown> =
    unknown.length > 0 ? { ...input, unknownAllowedActions: unknown } : { ...input };
  // Keys this bundle does not know at all (z.object would strip them).
  const extra = extraKeys(input, PROFILE_KNOWN_KEYS);
  if (extra) out.unknownKeys = extra;
  return out;
}

const ProfileDefCoreSchema = z.object({
  command: z.string(),
  prompt: z.string().optional(),
  soul: z.string().optional(),
  instructions: z.string().optional(),
  soulFile: z.string().optional(),
  instructionsFile: z.string().optional(),
  backend: z.string().optional(),
  enabled: z.boolean().optional(),
  allowedActions: tolerantEnumList('profileDefs.allowedActions', AGENT_ACTIONS).optional(),
  createIssueState: z.string().optional(),
  // agent.profiles.<name>.model_server as configured: an http(s) URL or a
  // whole $VAR. Absent: none.
  modelServer: z.string().optional(),
  // Client-only: raw allowed actions this bundle does not know (round 2).
  unknownAllowedActions: z.array(z.string()).optional(),
  // Client-only: keys this bundle does not know, re-sent by upsertProfile.
  unknownKeys: z.custom<Record<string, JsonValue>>(isRecord).optional(),
});

export const ProfileDefSchema = z.preprocess(captureProfileUnknowns, ProfileDefCoreSchema);

export const ModelOptionSchema = z.object({
  id: z.string(),
  label: z.string(),
});

export const AutomationTriggerSchema = z.object({
  // Unknown → 'cron' for rendering only; the raw trigger is kept in
  // AutomationDef.unknownFields and restored on save.
  type: tolerantEnum('automations.trigger.type', AUTOMATION_TRIGGER_TYPES, 'cron'),
  cron: z.string().optional(),
  timezone: z.string().optional(),
  state: z.string().optional(),
});

// #198 — one group of a tracker filter: its conditions AND; the groups of a
// filter OR. Keys are the WORKFLOW.md condition names (snake_case), the same
// on the wire, so tracker.filter and automation filter groups read alike.
export const FilterGroupSchema = z.object({
  projects: z.array(z.string()).optional(),
  teams: z.array(z.string()).optional(),
  assignee: z.string().optional(),
  labels_any: z.array(z.string()).optional(),
  labels_all: z.array(z.string()).optional(),
  labels_none: z.array(z.string()).optional(),
  priority: z.array(z.number()).optional(),
  states: z.array(z.string()).optional(),
  cycle: z.string().optional(),
  milestone: z.string().optional(),
});
export type FilterGroup = z.infer<typeof FilterGroupSchema>;

export const AutomationFilterSchema = z.object({
  matchMode: tolerantEnum('automations.filter.matchMode', ['all', 'any'], 'all').optional(),
  states: z.array(z.string()).optional(),
  labelsAny: z.array(z.string()).optional(),
  // #198 — tracker-filter groups (any group matching), kept on save.
  groups: z.array(FilterGroupSchema).optional(),
  identifierRegex: z.string().optional(),
  limit: z.number().optional(),
  inputContextRegex: z.string().optional(),
  // Gap A — only meaningful on input_required triggers; the server validator
  // rejects it on other types. Skip stale entries (queued > N minutes ago)
  // and drive the dashboard's stale badge.
  maxAgeMinutes: z.number().optional(),
  // tracker_comment_added only (filter.body_contains / body_regex): the
  // comment body must contain one of bodyContains (case-insensitive) and match
  // bodyRegex. The server validator rejects both on other triggers.
  bodyContains: z.array(z.string()).optional(),
  bodyRegex: z.string().optional(),
  // #173 PR-event filters; the server validator rejects each on other triggers.
  checkNames: z.array(z.string()).optional(),
  conclusions: z.array(z.string()).optional(),
  reviewStates: z.array(z.string()).optional(),
  reviewAuthors: z.array(z.string()).optional(),
  mergeableStates: z.array(z.string()).optional(),
  // #390 — pr_check_completed only (filter.run_on_base_failure): run even on a
  // check that also fails on the base branch, or ended for an infrastructure
  // reason (the run sees trigger.base_also_failing).
  runOnBaseFailure: z.boolean().optional(),
});

export const AutomationPolicySchema = z.object({
  autoResume: z.boolean().optional(),
  // Gap E — rate_limited rules carry these. Server validator enforces:
  //  - switchToProfile required when triggerType === 'rate_limited'
  //  - switchToBackend ∈ {'', ...AGENT_BACKENDS}
  //  - cooldownMinutes >= 0
  // and rejects all three on non-rate_limited triggers.
  switchToProfile: z.string().optional(),
  switchToBackend: tolerantEnum(
    'automations.policy.switchToBackend',
    ['', ...AGENT_BACKENDS],
    '',
  ).optional(),
  cooldownMinutes: z.number().int().nonnegative().optional(),
  moveToState: z.string().optional(),
});

// CORE-047 round 2: the automation list round-trips through
// PUT /settings/automations, so the raw values behind every fallback are kept
// in `unknownFields` and restored by automationDefToWire (configRoundTrip.ts).
const AUTOMATION_KNOWN_KEYS = {
  top: ['id', 'enabled', 'profile', 'instructions', 'trigger', 'filter', 'policy'],
  trigger: Object.keys(AutomationTriggerSchema.shape),
  filter: Object.keys(AutomationFilterSchema.shape),
  policy: Object.keys(AutomationPolicySchema.shape),
} as const;

function captureAutomationUnknowns(input: unknown): unknown {
  if (!isRecord(input)) return input;
  const unknown: AutomationUnknownFields = {};
  const trigger = input.trigger;
  if (isRecord(trigger) && typeof trigger.type === 'string') {
    if (!(AUTOMATION_TRIGGER_TYPES as readonly string[]).includes(trigger.type)) {
      unknown.trigger = { ...trigger } as unknown as RawAutomationTrigger;
      if (isRecord(input.policy)) unknown.policy = { ...input.policy } as RawAutomationPolicy;
    }
  }
  const filter = input.filter;
  if (isRecord(filter) && typeof filter.matchMode === 'string') {
    if (!['all', 'any'].includes(filter.matchMode)) unknown.matchMode = filter.matchMode;
  }
  const policy = input.policy;
  if (isRecord(policy) && typeof policy.switchToBackend === 'string') {
    if (!(['', ...AGENT_BACKENDS] as string[]).includes(policy.switchToBackend)) {
      unknown.switchToBackend = policy.switchToBackend;
    }
  }
  const extra: AutomationExtraKeys = {};
  const top = extraKeys(input, AUTOMATION_KNOWN_KEYS.top);
  if (top) extra.top = top;
  for (const section of ['trigger', 'filter', 'policy'] as const) {
    const obj = input[section];
    // An unknown trigger already keeps its raw trigger and policy whole.
    if (unknown.trigger && section !== 'filter') continue;
    const found = isRecord(obj) ? extraKeys(obj, AUTOMATION_KNOWN_KEYS[section]) : undefined;
    if (found) extra[section] = found;
  }
  if (Object.keys(extra).length > 0) unknown.extra = extra;
  return Object.keys(unknown).length > 0 ? { ...input, unknownFields: unknown } : input;
}

const AutomationDefCoreSchema = z.object({
  id: z.string(),
  enabled: z.boolean(),
  profile: z.string(),
  instructions: z.string().optional(),
  trigger: AutomationTriggerSchema,
  filter: AutomationFilterSchema.optional(),
  policy: AutomationPolicySchema.optional(),
  // Client-only: raw values this bundle does not know (round 2).
  unknownFields: z.custom<AutomationUnknownFields>(isRecord).optional(),
});

export const AutomationDefSchema = z.preprocess(captureAutomationUnknowns, AutomationDefCoreSchema);

// ConfigInvalidStatusSchema mirrors server.ConfigInvalidStatus (Go) — wire
// shape for a current WORKFLOW.md validation failure. The dashboard renders
// a banner when this is present so the operator knows their last edit didn't
// take and the daemon is running on the previously-valid config.
export const ConfigInvalidStatusSchema = z.object({
  path: z.string().optional(),
  error: z.string(),
  retryAttempt: z.number(),
  retryAt: z.string().optional(),
});

// PolicyChangedStatusSchema mirrors server.PolicyChangedStatus (Go): a
// change to a file that governs agents (WORKFLOW.md, settings and rules
// layers, playbooks, profiles) seen while runs were active. Names only.
export const PolicyChangedStatusSchema = z.object({
  at: z.string(),
  source: z.string(),
  files: z.array(z.string()).nullable().optional(),
  runIds: z.array(z.string()).nullable().optional(),
  possiblyAgent: z.boolean().optional(),
});
// guardrails.lanes — one concrete reason a change is in its lane: an audit
// finding on an added line ("finding": rule id, line, the line's text), the
// lane pattern a path matched ("lane_rule": rule = the glob), or a tool
// whose behaviour changed ("tool_behaviour", reserved). Unknown kinds are
// kept and shown by their message.
export const LaneReasonSchema = z.object({
  kind: z.string(),
  path: z.string(),
  line: z.number().optional(),
  lane: z.string().optional(),
  rule: z.string().optional(),
  message: z.string().optional(),
  text: z.string().optional(),
});
export type LaneReason = z.infer<typeof LaneReasonSchema>;

// InputSuggestionSchema mirrors server.InputSuggestionView
// (internal/server/input_suggestion.go): a waiting question's drafted
// answer (suggest_input). A person sends it as it is, edits it or writes
// their own through the ordinary reply paths; a draft never answers
// anything itself. Redacted and bounded by the daemon.
export const InputSuggestionSchema = z.object({
  text: z.string(),
  sources: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  draftedBy: z.string().optional(),
  draftedAt: z.string().optional(),
});
export type InputSuggestion = z.infer<typeof InputSuggestionSchema>;

export const InputRequiredEntrySchema = z.object({
  identifier: z.string(),
  sessionId: z.string(),
  state: tolerantEnum(
    'inputRequired.state',
    ['input_required', 'pending_input_resume'],
    'input_required',
  ),
  context: z.string(),
  backend: z.string().optional(),
  profile: z.string().optional(),
  queuedAt: z.string(),
  // Gap A: stale + ageMinutes flow from the snapshot path so the dashboard
  // can render a "Stale" badge + age tooltip without re-parsing queuedAt.
  stale: z.boolean().optional(),
  ageMinutes: z.number().optional(),
  // #240 — a guardrail approval request (#204): "approve" runs the held
  // command once, any other reply rejects it.
  guardrailApproval: z.boolean().optional(),
  // guardrails.lanes — a push held because it changes human-lane files (a
  // "pipeline change"): the files (at most 50) and how many there were.
  guardrailLanePaths: z.array(z.string()).optional(),
  guardrailLanePathsTotal: z.number().optional(),
  // Why that push needs a person, with file and line (at most 20, computed
  // and redacted by the daemon), and how many there were. A finding's
  // `text` (the added line) is withheld below operator scope.
  guardrailLaneReasons: z.array(LaneReasonSchema).optional(),
  guardrailLaneReasonsTotal: z.number().optional(),
  // The daemon could not recompute the reasons from the worktree (it never
  // shows the agent's own): only the paths are known.
  guardrailLaneReasonsUnavailable: z.boolean().optional(),
  // A drafted answer for the question (suggest_input); never on an approval.
  suggestion: InputSuggestionSchema.optional(),
});

// NeedsYouRowSchema mirrors server.NeedsYouRow (internal/server/needs_you.go):
// one item of the "Needs you" lane — an issue blocked on a person, with the
// one-line question or approval (already redacted for every scope) and when
// it started waiting; or a needs-person item (#389, #387), which no run
// waits on and which is dismissed or answered by its key. The daemon sends
// the lane oldest first.
export const NeedsYouRowSchema = z.object({
  kind: tolerantEnum(
    'needsYou.kind',
    ['question', 'approval', 'pipeline-change', 'needs-person'],
    'question',
  ),
  identifier: z.string(),
  title: z.string().optional(),
  project: z.string().optional(),
  sessionId: z.string().optional(),
  summary: z.string(),
  waitingSince: z.string().optional(),
  // A drafted answer for a question row (suggest_input).
  suggestion: InputSuggestionSchema.optional(),
  // A needs-person row's key: what its dismiss and answer routes take (#389).
  key: z.string().optional(),
  // A needs-person row's own kind (#387): product, architecture, a capped
  // check…
  personKind: z.string().optional(),
  // #387: a needs-person answer being posted, or why its post failed and
  // the answer the daemon kept, to send again.
  answerPending: z.boolean().optional(),
  answerError: z.string().optional(),
  answer: z.string().optional(),
});

export const AutomationQueueBackpressureSchema = z.object({
  length: z.number(),
  maxLength: z.number(),
  saturated: z.boolean(),
  pausedProducers: z.boolean(),
  rejectedSinceBoot: z.number(),
  lastRejectedAt: optionalTimeString,
  lastRejectedReason: z.string().optional(),
});

// DispatchPressureSchema mirrors server.DispatchPressureRow. It answers
// "would raising max_concurrent_agents help?": slotBoundTicks means yes
// (work was ready and every slot was busy), dependencyBoundTicks means no
// (slots sat idle because the remaining work was blocked).
//
// The two tick counters are mutually exclusive per tick and do NOT sum to
// observedTicks — idle ticks are charged to neither.
export const DispatchPressureSchema = z.object({
  observedTicks: z.number(),
  slotBoundTicks: z.number(),
  dependencyBoundTicks: z.number(),
  utilizationPercent: z.number(),
  // Most-recent-tick counts, unlike the cumulative counters above.
  blockedByDependency: z.number(),
  eligibleWaiting: z.number(),
});

export type DispatchPressure = z.infer<typeof DispatchPressureSchema>;

export const BlockerRefSchema = z.object({
  id: z.string().optional(),
  identifier: z.string().optional(),
  state: z.string().optional(),
  url: z.string().optional(),
});

export const AutomationQueueRowSchema = z.object({
  id: z.string(),
  automationId: z.string(),
  triggerType: z.string(),
  identifier: z.string(),
  title: z.string().optional(),
  issueState: z.string().optional(),
  profile: z.string(),
  backend: z.string().optional(),
  status: tolerantEnum('automationQueue.status', ['queued', 'blocked', 'dispatching'], 'queued'),
  reason: z.string(),
  reasonDetail: z.string().optional(),
  queuedAt: z.string(),
  firedAt: z.string(),
  lastFiredAt: optionalTimeString,
  lastAttemptAt: optionalTimeString,
  attemptCount: z.number(),
  cron: z.string().optional(),
  timezone: z.string().optional(),
  prUrl: z.string().optional(),
  inputContext: z.string().optional(),
  errorMessage: z.string().optional(),
  switchedToProfile: z.string().optional(),
  switchedToBackend: z.string().optional(),
  moveToState: z.string().optional(),
});

export const DependencyAuditRowSchema = z.object({
  identifier: z.string(),
  issueState: z.string(),
  status: tolerantEnum('dependencyAudit.status', ['unknown', 'blocked', 'unblocked'], 'unknown'),
  sources: z.array(z.string()).optional(),
  blockedBy: z.array(BlockerRefSchema).optional(),
  unresolvedBlockers: z.array(BlockerRefSchema).optional(),
  resolvedBlockers: z.array(BlockerRefSchema).optional(),
  wasBlocked: z.boolean(),
  firstBlockedAt: optionalTimeString,
  unblockedAt: optionalTimeString,
  lastAuditedAt: optionalTimeString,
  lastTransitionVersion: optionalSafeInt,
  lastTransitionReason: z.string().optional(),
  degraded: z.boolean().optional(),
});

// DependencyCycleRowSchema mirrors server.DependencyCycleRow (critical-path-
// ordering Task 5/6) — one strongly-connected-component cycle (or self-edge)
// in the tick graph. `kind` follows the same catch-fallback pattern as
// DependencyGraphEdgeSchema.origin above: an unrecognised/future value from a
// newer daemon should not fail the whole snapshot parse, so it falls back to
// 'mixed' (the least-specific classification) rather than throwing.
export const DependencyCycleRowSchema = z.object({
  members: z.array(z.string()),
  kind: tolerantEnum('dependencyCycles.kind', ['tracker', 'inferred', 'mixed'], 'mixed'),
  detectedAt: z.string(),
});

// DependencyAttentionRowSchema mirrors server.DependencyAttentionRow —
// operator-facing dependency alerts: cycle members and issues blocked past
// the configured `dependencies.escalate_blocked_after_hours` window.
export const DependencyAttentionRowSchema = z.object({
  identifier: z.string(),
  blockers: z.array(z.string()),
  blockedSince: z.string(),
  kind: tolerantEnum('dependencyAttention.kind', ['cycle', 'stale_blocker'], 'stale_blocker'),
});

export const DependencyGraphNodeSchema = z.object({
  id: z.string(),
  identifier: z.string(),
  title: z.string().optional(),
  state: z.string().optional(),
  status: tolerantEnum(
    'dependencyGraphNodes.status',
    ['unknown', 'blocked', 'unblocked'],
    'unknown',
  ).optional(),
  running: z.boolean(),
  queued: z.boolean(),
  terminal: z.boolean(),
  updatedAt: z.string().optional(),
  url: z.string().optional(),
});

export const DependencyGraphEdgeSchema = z.object({
  id: z.string(),
  sourceIdentifier: z.string(),
  targetIdentifier: z.string(),
  sourceState: z.string().optional(),
  targetState: z.string().optional(),
  resolved: z.boolean(),
  sourceKnown: z.boolean(),
  // v0.2.0 todolist6 — provenance tag for the inferred-dependency layer.
  // Absent treated as 'tracker' for back-compat with snapshots written before
  // the Phase 2.2 enrichment landed.
  origin: z.enum(['tracker', 'inferred']).optional().catch('tracker'),
  // Inferred edges carry an evidence string from the analyzer agent.
  evidence: z.string().optional(),
  // unified-dependency-graph Task 8 — analyzer confidence score ([0,1]) for
  // an inferred edge. Absent/omitted for tracker edges and for snapshots
  // written before this field existed (old-payload back-compat).
  confidence: z.number().optional(),
  // True when an inferred edge has aged past the configured
  // dependencies.staleness_hours window. Always absent/false for tracker
  // edges.
  stale: z.boolean().optional(),
  // True when an operator has dismissed this issue's inferred blockers via
  // POST/DELETE /api/v1/issues/{identifier}/deps-override.
  overridden: z.boolean().optional(),
  // True when this edge currently blocks dispatch of its target issue,
  // considering confidence/staleness/override/dependencies.inferred_gating.
  gating: z.boolean().optional(),
});

// v0.2.0 todolist6 — Phase 2.3 job-status wire shape returned by
// POST /api/v1/deps/analyze and GET /api/v1/deps/analyze/:jobId.
export const DepsAnalyzeJobSchema = z.object({
  jobId: z.string(),
  profile: z.string().optional(),
  // Unknown → 'failed': a terminal state, so the Cancel affordance and the
  // running spinner never stick on a job this bundle cannot interpret.
  status: tolerantEnum(
    'depsAnalyzeJob.status',
    ['queued', 'running', 'succeeded', 'failed', 'cancelled'],
    'failed',
  ),
  queuedAt: z.string(),
  startedAt: optionalTimeString,
  finishedAt: optionalTimeString,
  issuesScanned: z.number().optional(),
  edgesFound: z.number().optional(),
  chunksTotal: z.number().optional(),
  issuesAnalyzed: z.number().optional(),
  chunksDone: z.number().optional(),
  // Last analyzer progress heartbeat — the only liveness signal on a
  // single-chunk run, where chunksTotal/chunksDone never move.
  lastActivityAt: optionalTimeString,
  error: z.string().optional(),
  // analyzer-autonomy Task 5 — distinguishes an operator-initiated run
  // ("manual" — dashboard button, direct API call, CLI) from a
  // scheduler-initiated one ("auto"). Additive on the wire (server.go's
  // DepsAnalyzeJobRow.Trigger, `omitempty`); an older daemon predating the
  // field, or any unrecognized value, falls back to 'manual' rather than
  // failing the whole job-status parse.
  trigger: tolerantEnum('depsAnalyzeJob.trigger', ['manual', 'auto'], 'manual').optional(),
});

// The POST /api/v1/deps/analyze 202 body — partial shape that overlaps with
// DepsAnalyzeJobSchema but is parsed separately because the server returns
// just {jobId, profile, queuedAt} for the enqueue acknowledgement.
export const DepsAnalyzeEnqueueResponseSchema = z.object({
  jobId: z.string(),
  profile: z.string().optional(),
  queuedAt: z.string(),
});

// OutboxEntryRowSchema mirrors server.OutboxEntryRow (write-ahead-outbox
// design, "Surfaces" / Task 4) — one pending write-ahead-outbox entry as
// exposed on the snapshot for the dashboard's Outbox panel.
export const OutboxEntryRowSchema = z.object({
  id: z.string(),
  kind: z.string(),
  identifier: z.string(),
  targetState: z.string().optional(),
  attempts: z.number(),
  lastError: z.string().optional(),
  degraded: z.boolean().optional(),
  // RateLimitedUntil mirrors server.OutboxEntryRow.RateLimitedUntil
  // (*time.Time, omitempty) — the tracker-published instant this entry is
  // waiting for when the last delivery attempt was deferred by a rate limit.
  rateLimitedUntil: z.string().optional(),
  enqueuedAt: z.string(),
  nextAttemptAt: z.string(),
  // CORE-044 — server.OutboxEntryRow.LastFailedAt (*time.Time, omitempty):
  // when the entry's most recent real delivery failure happened. Absent until
  // the first failure and on snapshots from older daemons.
  lastFailedAt: optionalTimeString,
});

// TrackerErrorRowSchema mirrors server.TrackerErrorRow (CORE-044): the most
// recent tracker failure the event loop observed. op is "poll" or
// "update_state"; kind is "outage" or "rate_limited". Kept as plain strings
// (not enums) so a future op/kind never fails the whole snapshot parse.
/** The Go DepsAnalysisMode constants this bundle knows (parity-tested). */
export const DEPS_ANALYSIS_MODES = ['auto', 'manual'] as const;

export const TrackerErrorRowSchema = z.object({
  at: z.string(),
  op: z.string(),
  kind: z.string(),
  message: z.string(),
  resetAt: optionalTimeString,
  consecutiveFailures: optionalSafeInt,
});

// SyncStatusRowSchema mirrors server.SyncStatusRow (#117): the tracker sync
// status. mode is "store" (local tracker store pulling in the background),
// "direct" (each poll reads the tracker) or "local_sync" (local issue files
// synced with Linear or GitHub, #118), kept a plain string so a future
// mode never fails the snapshot parse. lastPullAt is absent until a pull
// succeeds; lagMs is the lag at snapshot time (the dashboard recomputes it
// from lastPullAt on its own clock). lastError.kind is a tracker error class
// (rate_limited, auth, not_found, api_status, graphql, timeout, network,
// canceled, unknown), also a plain string. The pending* counts describe the
// write-ahead outbox and overlap (an urgent write can also be retrying).
const syncCount = z.number().int().nonnegative();
export const SyncStatusRowSchema = z.object({
  mode: z.string(),
  lastPullAt: optionalTimeString,
  lagMs: optionalSafeInt,
  lagWarnAfterMs: syncCount,
  stale: z.boolean(),
  syncIntervalMs: syncCount,
  cursorAt: optionalTimeString,
  consecutiveFailures: optionalSafeInt,
  lastError: z
    .object({
      at: z.string(),
      kind: z.string(),
      message: z.string(),
    })
    .optional(),
  pendingWrites: syncCount,
  pendingUrgent: syncCount,
  pendingBatched: syncCount,
  pendingRetrying: syncCount,
  pendingDegraded: syncCount,
  pendingRateLimited: syncCount,
  oldestPendingAt: optionalTimeString,
  nextPushAt: optionalTimeString,
  pushIntervalMs: syncCount,
});
export type SyncStatusRow = z.infer<typeof SyncStatusRowSchema>;

// TrackerPollRowSchema mirrors server.TrackerPollRow (#187): the off-loop
// tracker poll — whether one is in flight and for how long, whether it (or
// the last one) passed the slow threshold, and whether the tracker breaker
// has the poll degraded after consecutive transport failures.
export const TrackerPollRowSchema = z.object({
  inFlight: z.boolean(),
  startedAt: optionalTimeString,
  runningForMs: optionalSafeInt,
  lastFinishedAt: optionalTimeString,
  lastDurationMs: syncCount,
  slowAfterMs: syncCount,
  slow: z.boolean(),
  degraded: z.boolean(),
  breakerOpenUntil: optionalTimeString,
  consecutiveTransportFailures: optionalSafeInt,
});
export type TrackerPollRow = z.infer<typeof TrackerPollRowSchema>;

// FailureRowSchema mirrors server.FailureRow (CORE-046): one entry of the
// daemon's RecentFailures ring. kind is worker_failed | worker_stalled |
// tracker_poll | tracker_write | persist | outbox | panic | client, kept as a
// plain string so a future kind never fails the snapshot parse (CORE-047).
// message is redacted daemon-side.
export const TotalsSchema = z.object({
  inputTokens: z.number().int().nonnegative(),
  outputTokens: z.number().int().nonnegative(),
  costUsdEstimated: z.number().nonnegative().nullable(),
  costCoverage: z
    .object({
      claudeRuns: z.number().int().nonnegative(),
      codexRuns: z.number().int().nonnegative(),
      // Runs per backend, and the backends that reported a cost; a backend
      // with runs that is not listed is left out of the estimate. Optional:
      // older daemons send only the two counts above.
      runsByBackend: z.record(z.string(), z.number().int().nonnegative()).optional(),
      costBackends: z.array(z.string()).optional(),
    })
    .optional(),
});

export const FailureRowSchema = z.object({
  kind: z.string(),
  identifier: z.string().optional(),
  source: z.string().optional(),
  message: z.string(),
  occurredAt: z.string(),
  recordedAt: z.string(),
  count: z.number().int().nonnegative(),
});

// CORE-055 — BackendHealthRowSchema mirrors server.BackendHealthRow: one
// AGENT backend circuit breaker (CORE-053). Unrelated to rateLimits (the
// tracker API budget) and outboxEntries[].rateLimitedUntil (tracker
// writes). limitedUntil is nullable and always present on the wire: null
// means healthy or "reset unknown" (retryAt then carries the cooldown end).
// An unknown future status degrades to 'warning' — visible, never 'healthy'.
export const BACKEND_HEALTH_STATUSES = ['healthy', 'warning', 'limited', 'probing'] as const;
export const BackendHealthRowSchema = z.object({
  backend: z.string(),
  host: z.string().optional(),
  status: tolerantEnum('backendHealth.status', BACKEND_HEALTH_STATUSES, 'warning'),
  kind: z.string().optional(),
  limitType: z.string().optional(),
  limitedUntil: z.string().nullable().optional(),
  retryAt: optionalTimeString,
  since: optionalTimeString,
  probeIssue: z.string().optional(),
  heldIssues: z.number().int().nonnegative().optional(),
  reroutedIssues: z.number().int().nonnegative().optional(),
});

// CORE-055 — AutoSwitchRowSchema mirrors server.AutoSwitchRow: an issue's
// automatic override (rate_limited automation or backend_fallback) and its
// provenance. Describes the NEXT dispatch, never the running session.
// source is a plain string ("automation" | "backend_fallback" | "unknown").
export const AutoSwitchRowSchema = z.object({
  identifier: z.string(),
  source: z.string(),
  fromBackend: z.string().optional(),
  fromProfile: z.string().optional(),
  toBackend: z.string().optional(),
  toProfile: z.string().optional(),
  reason: z.string().optional(),
  switchedAt: optionalTimeString,
});

// #213 — StateSnapshot.dispatchPaused: why and until when nothing new starts.
// #375 — a halt is this pause with `halt` set: every running agent was
// cancelled and only a resume ends it. `by` names who halted (operator and
// admin tokens only); `stopped` lists the issues it stopped. All three are
// absent on a plain pause and on daemons predating the halt.
export const DispatchPauseRowSchema = z.object({
  reason: z.string().optional(),
  until: z.string().optional(),
  pausedAt: z.string(),
  halt: z.boolean().optional(),
  by: z.string().optional(),
  stopped: z.array(z.string()).optional(),
});
export type DispatchPauseRow = z.infer<typeof DispatchPauseRowSchema>;

// #213 — the answer of POST /api/v1/dispatch/pause, /dispatch/resume and
// (#375) /halt: the pause the daemon applied (null once resumed). A resume
// that ended a halt also lists the issues the halt stopped that are still
// paused (haltedIssues), so the caller can say so.
export const DispatchPauseResultSchema = z.object({
  dispatchPaused: DispatchPauseRowSchema.nullish(),
  haltedIssues: z.array(z.string()).optional(),
});
export type DispatchPauseResult = z.infer<typeof DispatchPauseResultSchema>;

// #375 — StateSnapshot.pauseNotes: the note a person's stop or the halt left
// on a paused issue: the reason given, who asked (operator and admin tokens
// only) and when.
export const PauseNoteSchema = z.object({
  reason: z.string().optional(),
  by: z.string().optional(),
  // .optional() again so the key stays optional after the year-zero drop.
  at: optionalTimeString.optional(),
});
export type PauseNote = z.infer<typeof PauseNoteSchema>;

// Review and continue — one operator review waiting for its next run.
export const QueuedReviewRowSchema = z.object({
  identifier: z.string(),
  comments: z.number(),
  hasNote: z.boolean().optional(),
  moveToActive: z.boolean(),
  queuedAt: z.string(),
  // Plan & review companion — the queued handoff carries an approved plan.
  hasPlan: z.boolean().optional(),
});
export type QueuedReviewRow = z.infer<typeof QueuedReviewRowSchema>;

export const StateSnapshotSchema = z.object({
  generatedAt: z.string(),
  pollIntervalMs: z.number().optional(), // omitempty — matches Go StateSnapshot.PollIntervalMs
  counts: CountsSchema,
  running: z.array(RunningRowSchema),
  history: z.array(HistoryRowSchema).optional(),
  retrying: z.array(RetryRowSchema),
  paused: z.array(z.string()),
  pausedWithPR: z.record(z.string(), z.string()).optional(),
  // M6-close BH-M6-3 — why each paused issue is paused: 'user_cancelled' |
  // 'user_dismissed_input' | 'retries_exhausted' | 'transition_failed' |
  // 'budget_exceeded' | 'halted' (#375)
  // (open set; unknown values are opaque). Absent on older daemons.
  pauseReasons: z.record(z.string(), z.string()).optional(),
  // #375 — a person's note on a paused issue (a stop's or the halt's
  // reason, who, when). Absent when nothing is noted and on older daemons.
  pauseNotes: z.record(z.string(), PauseNoteSchema).optional(),
  maxConcurrentAgents: z.number(),
  // G: per-issue retry budget. 0 means "unlimited" (matches Go semantics).
  // Required (no Zod default) per gap §10.3 — a server bug that omits the
  // field should fail loudly at the parse boundary rather than silently
  // defaulting. Test fixtures supply the value (5 matches the Go default).
  maxRetries: z.number(),
  // G: tracker state issues are moved to when retries exhaust.
  // Empty / absent = "Pause (do not move)".
  failedState: z.string().optional(),
  // E: per-issue cap on rate_limited automation switches in a rolling window.
  // 0 = unlimited (operator opt-out). Required (no Zod default) per §10.3.
  maxSwitchesPerIssuePerWindow: z.number(),
  switchWindowHours: z.number(),
  rateLimits: RateLimitInfoSchema.nullable(),
  trackerKind: z.string().optional(),
  demoMode: z.boolean().optional(),
  activeProjectFilter: z.array(z.string()).optional(),
  // #182 — the tracker's combined read scope (projects AND assignee AND
  // any-of labels): its header label ("ENG · assigned to me · label:
  // agent"), the assignee spec and who it resolved to, and the labels.
  // Absent for trackers without a combinable scope.
  trackerScope: z.string().optional(),
  scopeAssignee: z.string().optional(),
  scopeAssigneeName: z.string().optional(),
  scopeLabels: z.array(z.string()).optional(),
  // #198 — the tracker filter conditions the tracker supports; present
  // when the tracker reads through a filter (Settings shows the group
  // builder).
  filterConditions: z.array(z.string()).optional(),
  projectName: z.string().optional(),
  availableProfiles: z.array(z.string()).optional(),
  profileDefs: z.record(z.string(), ProfileDefSchema).optional(),
  availableModels: z.record(z.string(), z.array(ModelOptionSchema)).optional(),
  supportedAgentActions: tolerantEnumList('supportedAgentActions', AGENT_ACTIONS).optional(),
  reviewerProfile: z.string().optional(),
  autoReview: z.boolean().optional(),
  activeStates: z.array(z.string()).optional(),
  terminalStates: z.array(z.string()).optional(),
  completionState: z.string().optional(),
  // CORE-070 — tracker.working_state (the state an issue is moved to when an
  // agent picks it up). Read-only after startup. Absent from daemons that do
  // not publish it; IssueDetailSlide then falls back to the config default.
  workingState: z.string().optional(),
  backlogStates: z.array(z.string()).optional(),
  autoClearWorkspace: z.boolean().optional(),
  // deps-analysis-mode Task 1/3 — mirrors server.StateSnapshot.DepsAnalysisMode
  // (omitempty on the wire). "auto" | "manual"; absent from snapshots emitted
  // by daemons predating this field, in which case Settings/the Deps tab
  // treat it as "auto" (the pre-existing default behaviour).
  // CORE-047: unknown → 'auto' (the absent-field default) instead of
  // rejecting the whole snapshot.
  depsAnalysisMode: tolerantEnum('depsAnalysisMode', DEPS_ANALYSIS_MODES, 'auto').optional(),
  currentAppSessionId: z.string().optional(),
  sshHosts: z.array(SSHHostInfoSchema).optional(),
  dispatchStrategy: z.string().optional(),
  defaultBackend: z.string().optional(),
  inlineInput: z.boolean().optional(),
  automations: z.array(AutomationDefSchema).optional(),
  inputRequired: z.array(InputRequiredEntrySchema).optional(),
  // The "Needs you" lane (server.NeedsYouRow), oldest first; absent when
  // nothing waits on a person or from an older daemon.
  needsYou: z.array(NeedsYouRowSchema).optional(),
  automationQueue: z.array(AutomationQueueRowSchema).optional(),
  automationQueueBackpressure: AutomationQueueBackpressureSchema.optional(),
  // Go-side omitempty: absent (not a zero row) until the daemon completes
  // its first tick, and absent from snapshots emitted by older daemons.
  dispatchPressure: DispatchPressureSchema.optional(),
  // gaps_11 G-11 — monotonic count of input_required automation dispatches
  // suppressed by the self-reentry guard. Go-side omitempty: absent (not 0)
  // until the first drop, and absent from snapshots emitted by older daemons.
  automationDropsSelfReentryTotal: optionalSafeInt,
  dependencyAudit: z.array(DependencyAuditRowSchema).optional(),
  // depsRefreshInFlight is the off-loop refresher's current batch size, not
  // a boolean latch — 0/absent means idle (or a states-only batch with no
  // row targets; see LiveOpsStrip's depsChipLabel for why that case renders
  // no "refreshing" suffix rather than "refreshing 0").
  depsRefreshInFlight: optionalSafeInt,
  // depsRefreshLastDurationMs is the wall-clock of the last completed
  // refresh batch. int64 on the wire, hence optionalSafeInt (not a plain
  // z.number()) per the v0.2.0 audit P1-11 precision guard above.
  depsRefreshLastDurationMs: optionalSafeInt,
  // depsRefreshDegradedCount is how many dependency-audit rows are past the
  // orchestrator's consecutive-failure threshold.
  depsRefreshDegradedCount: optionalSafeInt,
  // #210 — only nodes that are an endpoint of at least one edge are sent
  // (Go: cmd/itervox dependencyGraphRows); an edgeless audited issue lives in
  // dependencyAudit only. The daemon no longer serializes candidateSeen,
  // which this schema never declared.
  dependencyGraphNodes: z.array(DependencyGraphNodeSchema).optional(),
  dependencyGraphEdges: z.array(DependencyGraphEdgeSchema).optional(),
  // v0.2.0 todolist6 — gates the dashboard "Analyze dependencies" button.
  // Absent / empty disables the button. The frontend ALSO checks that the
  // named profile exists in profileDefs and is enabled before enabling the
  // button — empty here is the only daemon-side gate.
  depsAnalyzerProfile: z.string().optional(),
  // v0.2.0 todolist6 — surfaced as a "Last analyzed N ago" label on the Deps
  // toolbar. Absent means the sidecar has never been written; the label
  // reads "Never" in that case.
  depsLastAnalyzedAt: optionalTimeString.optional(),
  // #46-1 — the analyzer JobManager's CURRENT job (running or most recently
  // terminal), independent of which browser tab/click started it. Reuses
  // DepsAnalyzeJobSchema (the GET /api/v1/deps/analyze/:jobId shape) so a
  // page refresh/navigation during a running job can still derive the
  // Cancel affordance and the passive "auto" badge from server state
  // instead of mutation-local frontend state, which dies on reload. Absent
  // when no analyzer job has ever run this daemon process lifetime.
  depsAnalyzeJob: DepsAnalyzeJobSchema.optional(),
  // ConfigInvalid surfaces a failed WORKFLOW.md reload to the banner. Absent
  // when the daemon is reading a valid config; present (non-null) when the
  // most recent reload tick failed and the daemon is exponentially backing
  // off retries on the last-valid config (T-26).
  configInvalid: ConfigInvalidStatusSchema.optional(),
  // Approval integrity — the latest governing-file change seen while runs
  // were active (the policy-change banner). Absent when none was seen.
  policyChanged: PolicyChangedStatusSchema.optional(),
  // CORE-044 — most recent tracker failure (poll outage/rate limit, or a
  // failed failed-state move). Absent when none is recorded and on snapshots
  // from daemons predating the field.
  lastTrackerError: TrackerErrorRowSchema.optional(),
  // #117 — tracker sync status (pull lag, pending writes, last sync error).
  // Absent on daemons predating it; the LiveOps sync chip then hides.
  syncStatus: SyncStatusRowSchema.optional(),
  // #187 — the off-loop tracker poll (in flight, slow, degraded). Absent on
  // daemons predating it; the LiveOps tracker poll chip then hides.
  trackerPoll: TrackerPollRowSchema.optional(),
  // CORE-046 — bounded ring of recent failures, oldest recorded first.
  // Always an array on a current daemon; absent on older daemons.
  recentFailures: z.array(FailureRowSchema).optional(),
  // CORE-091 — daemon-session cumulative token and estimated-cost totals
  // (reset on daemon restart, not persisted). costUsdEstimated is null until a
  // Claude run reports total_cost_usd; Codex reports no cost, so
  // costCoverage says which runs the estimate covers. Optional: daemons
  // without the Go half (M6-W3 handoff) omit it and the tile hides.
  totals: TotalsSchema.optional(),
  // CORE-175 — optional daemon features the dashboard may use; an absent
  // entry hides the matching UI (older daemons omit the whole field).
  capabilities: z.array(z.string()).optional(),
  // Review and continue — operator reviews waiting for their issue's next
  // worker run (counts only, never the text). Absent when none.
  queuedReviews: z.array(QueuedReviewRowSchema).optional(),
  // #213 — the daemon-wide dispatch pause: null while dispatch runs, absent
  // on daemons predating it. feedSeq is the newest event-feed seq
  // (GET /api/v1/feed?since=).
  dispatchPaused: DispatchPauseRowSchema.nullable().optional(),
  feedSeq: z.number().optional(),
  // System visibility — machine load, memory, workspace disk, the live
  // runs' totals and the activity mode. Absent without the run monitor.
  system: SystemStatusSchema.optional(),
  // #214 — the requesting token's scope (viewer | operator | admin), set per
  // caller by GET /state and /events. Absent on daemons predating scopes,
  // which treat every caller as admin. A string, not an enum, so a future
  // scope never fails the whole snapshot parse (auth/scope.ts normalises).
  callerScope: z.string().optional(),
  // CORE-175 — per-issue failure acknowledgements (event-loop state): the
  // attention inbox hides worker_failed/stalled entries with occurredAt <= upTo.
  failureAcks: z.array(z.object({ identifier: z.string(), upTo: z.string() })).optional(),
  // critical-path-ordering Task 4/5/6 — this tick's cycle-detection output
  // and derived operator-attention entries. Both omitempty on the wire:
  // absent on snapshots from daemons predating this feature, and on ticks
  // with no cycles / no attention-worthy blockers.
  dependencyCycles: z.array(DependencyCycleRowSchema).optional(),
  dependencyAttention: z.array(DependencyAttentionRowSchema).optional(),
  // outbox Task 4 — write-ahead-outbox surfaces. outboxEntries is this
  // tick's outbox contents in global enqueue order; outboxSyncing is the
  // sorted join-key list (issue identifiers) the frontend matches against
  // /api/v1/issues rows by identifier to render the "syncing" badge —
  // TrackerIssue has no Syncing field of its own (see
  // server.StateSnapshot.OutboxSyncing's doc comment). Both additive/
  // omitempty on the wire: absent on snapshots from daemons predating this
  // feature.
  outboxEntries: z.array(OutboxEntryRowSchema).optional(),
  outboxSyncing: z.array(z.string()).optional(),
  // CORE-055 — agent backend breakers and auto-switch provenance. Both
  // optional/omitempty: absent on daemons predating CORE-053/055.
  backendHealth: z.array(BackendHealthRowSchema).optional(),
  autoSwitches: z.array(AutoSwitchRowSchema).optional(),
  // #203 — proposed lessons waiting for review (the Memory nav count).
  proposedLessons: z.number().optional(),
});

export const LogEventTypeSchema = z.enum([
  'text',
  'action',
  'subagent',
  'pr',
  'turn',
  'warn',
  'info',
  'error',
  // Surfaces the orchestrator's AUTOMATION FIRED log block in the per-issue
  // timeline so operators can confirm dispatch decisions.
  'automation',
]);

export const IssueLogEntrySchema = z.object({
  level: z.string(),
  // codex-B5: `info` remains the catch fallback because the orchestrator's
  // text logging defaults to `info` for any unstructured line — preserving
  // that as the parse sentinel means a future trailing line without a
  // recognised event tag renders as a plain info entry instead of being
  // dropped from the per-issue log view.
  event: LogEventTypeSchema.catch('info'),
  message: z.string(),
  tool: z.string().optional(),
  time: z.string().optional(),
  detail: z.string().optional(),
  sessionId: z.string().optional(),
});

export const BlockerDetailSchema = z.object({
  identifier: z.string(),
  state: z.string().optional(),
  url: z.string().optional(),
});

export const IssueStatusChangeSchema = z.object({
  fromState: z.string().optional(),
  toState: z.string(),
  source: z.string(),
  automationId: z.string().optional(),
  triggerType: z.string().optional(),
  profileName: z.string().optional(),
  backend: z.string().optional(),
  workerHost: z.string().optional(),
  at: z.string(),
});

// #135 — an issue's latest review: each reviewer's verdict and the quorum.
export const ReviewCommentSchema = z.object({
  path: z.string(),
  line: z.number().optional(),
  body: z.string(),
  // "P0".."P3" (P0 blocks merge); absent when the reviewer gave none.
  priority: z.string().optional(),
});

export const ReviewVerdictSchema = z.object({
  profile: z.string(),
  verdict: z.string(),
  reasons: z.array(z.string()).optional(),
  comments: z.array(ReviewCommentSchema).optional(),
  recordedAt: z.string(),
});

export const ReviewOutcomeSchema = z.object({
  blocked: z.boolean(),
  approvals: z.number(),
  blocks: z.number(),
  quorum: z.string().optional(),
});

export const IssueReviewSchema = z.object({
  verdicts: z.array(ReviewVerdictSchema),
  outcome: ReviewOutcomeSchema.optional(),
  inProgress: z.boolean().optional(),
});

export const TrackerIssueSchema = z.object({
  identifier: z.string(),
  title: z.string(),
  state: z.string(),
  description: z.string().optional(), // omitempty — absent when ""
  url: z.string().optional(), // omitempty — absent when ""
  orchestratorState: tolerantEnum(
    'issues.orchestratorState',
    ['idle', 'running', 'retrying', 'paused', 'input_required', 'pending_input_resume'],
    'idle',
  ),
  turnCount: z.number().optional(), // omitempty — absent when 0
  tokens: z.number().optional(), // omitempty — absent when 0
  elapsedMs: z.number().optional(), // omitempty — absent when 0
  lastMessage: z.string().optional(), // omitempty — absent when ""
  error: z.string().optional(), // omitempty — absent when ""
  labels: z.array(z.string()).optional(),
  priority: z.number().nullable().optional(),
  branchName: z.string().nullable().optional(),
  blockedBy: z.array(z.string()).optional(),
  blockedByDetails: z.array(BlockerDetailSchema).optional(),
  comments: z.array(CommentRowSchema).optional(),
  statusChanges: z.array(IssueStatusChangeSchema).optional(),
  review: IssueReviewSchema.optional(),
  ineligibleReason: z.string().optional(),
  agentProfile: z.string().optional(),
  agentBackend: z.string().optional(),
  // CORE-055 — set when agentProfile/agentBackend come from an automatic
  // switch rather than an operator pin.
  autoSwitch: AutoSwitchRowSchema.optional(),
  // #218 — the playbook the issue's next (or current) run gets, how it was
  // chosen, and the operator's override ('none' or a name; absent: auto).
  playbook: z.string().optional(),
  playbookSource: z.string().optional(),
  playbookOverride: z.string().optional(),
  // #251 — the issue's New task record (single-issue read only): its custom
  // instructions, editable until the task first starts.
  task: z
    .object({
      instructions: z.string().optional(),
      baseBranch: z.string().optional(),
      local: z.boolean().optional(),
      started: z.boolean(),
      // "Create and plan": waits for an approved plan.
      planFirst: z.boolean().optional(),
      attachments: z
        .array(z.lazy(() => AttachmentSchema))
        .nullish()
        .transform((v) => v ?? []),
    })
    .optional(),
  // Cost and outcome visibility — the issue's recorded runs summed, and its
  // latest PR's outcome (single-issue read only; internal/server/outcomes.go).
  outcome: z
    .object({
      runs: z.number(),
      succeeded: z.number(),
      retries: z.number(),
      turns: z.number(),
      elapsedMs: z.number(),
      inputTokens: z.number(),
      outputTokens: z.number(),
      cacheReadTokens: z.number().optional(),
      cacheWriteTokens: z.number().optional(),
      lastStatus: z.string(),
      prUrl: z.string().optional(),
      prOutcome: z.string().optional(),
    })
    .optional(),
});

// Inferred TypeScript types — re-exported from itervox.ts for backward compatibility.
export type SSHHostInfo = z.infer<typeof SSHHostInfoSchema>;
export type CommentRow = z.infer<typeof CommentRowSchema>;
export type RunningRow = z.infer<typeof RunningRowSchema>;
export type HistoryRow = z.infer<typeof HistoryRowSchema>;
export type RunSteer = z.infer<typeof RunSteerSchema>;
export type PromptParts = z.infer<typeof PromptPartsSchema>;
export type RetryRow = z.infer<typeof RetryRowSchema>;
export type Counts = z.infer<typeof CountsSchema>;
export type RateLimitInfo = z.infer<typeof RateLimitInfoSchema>;
export type Totals = z.infer<typeof TotalsSchema>;
export type ProfileDef = z.infer<typeof ProfileDefSchema>;
export type AutomationDef = z.infer<typeof AutomationDefSchema>;
export type StateSnapshot = z.infer<typeof StateSnapshotSchema>;
export type BackendHealthRow = z.infer<typeof BackendHealthRowSchema>;
export type AutoSwitchRow = z.infer<typeof AutoSwitchRowSchema>;
export type LogEventType = z.infer<typeof LogEventTypeSchema>;
export type IssueLogEntry = z.infer<typeof IssueLogEntrySchema>;
export type BlockerDetail = z.infer<typeof BlockerDetailSchema>;
export type IssueStatusChange = z.infer<typeof IssueStatusChangeSchema>;
export type IssueReview = z.infer<typeof IssueReviewSchema>;
export type ReviewVerdict = z.infer<typeof ReviewVerdictSchema>;
export type TrackerIssue = z.infer<typeof TrackerIssueSchema>;
export type InputRequiredEntry = z.infer<typeof InputRequiredEntrySchema>;
export type NeedsYouRow = z.infer<typeof NeedsYouRowSchema>;
export type AutomationQueueRow = z.infer<typeof AutomationQueueRowSchema>;
export type AutomationQueueBackpressure = z.infer<typeof AutomationQueueBackpressureSchema>;
export type DependencyAuditRow = z.infer<typeof DependencyAuditRowSchema>;
export type DependencyGraphNode = z.infer<typeof DependencyGraphNodeSchema>;
export type DependencyGraphEdge = z.infer<typeof DependencyGraphEdgeSchema>;
export type DependencyCycleRow = z.infer<typeof DependencyCycleRowSchema>;
export type DependencyAttentionRow = z.infer<typeof DependencyAttentionRowSchema>;
export type DepsAnalyzeJob = z.infer<typeof DepsAnalyzeJobSchema>;
export type DepsAnalyzeEnqueueResponse = z.infer<typeof DepsAnalyzeEnqueueResponseSchema>;
export type ConfigInvalidStatus = z.infer<typeof ConfigInvalidStatusSchema>;
export type PolicyChangedStatus = z.infer<typeof PolicyChangedStatusSchema>;
export type OutboxEntryRow = z.infer<typeof OutboxEntryRowSchema>;
export type FailureRow = z.infer<typeof FailureRowSchema>;

// --- Skills inventory (T-89) ---
//
// Mirrors the Go types in `internal/skills/types.go`. The Go side encodes via
// the default `json` tags (PascalCase → camelCase via library convention is
// NOT applied; encoding/json keeps PascalCase by default). We mirror that
// here so .parse() round-trips a daemon JSON response unchanged.

export const SkillSchema = z.object({
  Name: z.string(),
  Description: z.string().optional(),
  Provider: z.string(),
  Source: z.string(),
  FilePath: z.string().optional(),
  ApproxTokens: z.number(),
  TriggerPatterns: z.array(z.string()).nullable().optional(),
});

// Claude Code subagent from .claude/agents (project / user) or a plugin (#86).
export const SubagentSchema = z.object({
  Name: z.string(),
  Description: z.string().optional(),
  Tools: z.array(z.string()).nullable().optional(),
  Model: z.string().optional(),
  Provider: z.string(),
  Source: z.string(),
  FilePath: z.string().optional(),
  ApproxTokens: z.number(),
});

// Codex custom prompt from ~/.codex/prompts/*.md, run as /prompts:<name> (#123).
export const PromptSchema = z.object({
  Name: z.string(),
  Description: z.string().optional(),
  Provider: z.string(),
  Source: z.string(),
  FilePath: z.string().optional(),
  ApproxTokens: z.number(),
});

// omp slash command from .omp/commands or the omp agent directory, run as /<name>.
export const SlashCommandSchema = z.object({
  Name: z.string(),
  Description: z.string().optional(),
  Provider: z.string(),
  Source: z.string(),
  FilePath: z.string().optional(),
  ApproxTokens: z.number(),
});

// omp custom tool (tools/*): listed by name and path, never run.
export const CustomToolSchema = z.object({
  Name: z.string(),
  Provider: z.string(),
  Source: z.string(),
  FilePath: z.string(),
});

// omp extension module. NoTrustStep: a project-level module omp loads
// without asking whether the directory is trusted.
export const ExtensionSchema = z.object({
  Name: z.string(),
  Provider: z.string(),
  Source: z.string(),
  Scope: z.string(),
  FilePath: z.string(),
  NoTrustStep: z.boolean().optional(),
});

// omp rule file (rules/*.md, *.mdc).
export const RuleFileSchema = z.object({
  Name: z.string(),
  Description: z.string().optional(),
  Provider: z.string(),
  Source: z.string(),
  FilePath: z.string().optional(),
  ApproxTokens: z.number(),
});

export const InstructionDocSchema = z.object({
  Name: z.string(),
  Provider: z.string(),
  Scope: z.string(),
  FilePath: z.string(),
  ApproxTokens: z.number(),
});

export const HookEntrySchema = z.object({
  Event: z.string(),
  Matcher: z.string().optional(),
  Command: z.string(),
  Provider: z.string(),
  Source: z.string(),
  ApproxTokens: z.number(),
});

export const MCPServerSchema = z.object({
  Name: z.string(),
  Transport: z.string().optional(),
  Command: z.string().optional(),
  URL: z.string().optional(),
  Source: z.string(),
  Tools: z.array(z.string()).nullable().optional(),
});

export const PluginSchema = z.object({
  Name: z.string(),
  Version: z.string().optional(), // omp marketplace plugins
  Provider: z.string(),
  FilePath: z.string().optional(),
  Source: z.string(),
  ApproxTokens: z.number(),
  Skills: z.array(SkillSchema).nullable().optional(),
  Hooks: z.array(HookEntrySchema).nullable().optional(),
  Agents: z
    .array(
      z.object({
        Name: z.string(),
        Description: z.string().optional(),
        FilePath: z.string().optional(),
      }),
    )
    .nullable()
    .optional(),
  Commands: z
    .array(
      z.object({
        Name: z.string(),
        Description: z.string().optional(),
        FilePath: z.string().optional(),
      }),
    )
    .nullable()
    .optional(),
});

export const InventoryFixSchema = z.object({
  Label: z.string(),
  Action: z.string(),
  Target: z.string().optional(),
  Destructive: z.boolean(),
});

export const InventoryIssueSchema = z.object({
  ID: z.string(),
  Severity: z.string(),
  Title: z.string(),
  Description: z.string(),
  Affected: z.array(z.string()).nullable().optional(),
  Fix: InventoryFixSchema.nullable().optional(),
});

export const InventorySchema = z.object({
  ScanTime: z.string(),
  Partial: z.boolean().optional(),
  ScanError: z.string().optional(),
  Stale: z.boolean().optional(),
  Skills: z.array(SkillSchema).nullable().optional(),
  Subagents: z.array(SubagentSchema).nullable().optional(),
  Prompts: z.array(PromptSchema).nullable().optional(),
  Commands: z.array(SlashCommandSchema).nullable().optional(),
  Tools: z.array(CustomToolSchema).nullable().optional(),
  Extensions: z.array(ExtensionSchema).nullable().optional(),
  Rules: z.array(RuleFileSchema).nullable().optional(),
  Plugins: z.array(PluginSchema).nullable().optional(),
  MCPServers: z.array(MCPServerSchema).nullable().optional(),
  Hooks: z.array(HookEntrySchema).nullable().optional(),
  Instructions: z.array(InstructionDocSchema).nullable().optional(),
  Issues: z.array(InventoryIssueSchema).nullable().optional(),
  // Other fields intentionally omitted — added when the corresponding
  // Phase-2/Phase-3 features land in the frontend.
});

// POST /api/v1/skills/check-refs (#123): the #86 reference validator run
// over one draft prompt. Mirrors internal/server/skills_refs.go
// promptRefCheckResponse / promptRefRow. from/to are UTF-16 offsets.
export const PromptRefRowSchema = z.object({
  kind: z.string(),
  name: z.string(),
  from: z.number(),
  to: z.number(),
  status: z.string(), // "ok" | "missing" | "outside_repo"; unknown values are treated as ok
  severity: z.string().optional(),
  issueId: z.string().optional(),
  message: z.string().optional(),
});

export const PromptRefCheckSchema = z.object({
  backend: z.string(),
  sshHosts: z.array(z.string()).nullable().optional(),
  refs: z.array(PromptRefRowSchema).nullable().optional(),
});

// GET /api/v1/skills/profile-backends (#123).
export const ProfileBackendsSchema = z.object({
  default: z.string(),
  profiles: z.record(z.string(), z.string()),
});

export type PromptRefRow = z.infer<typeof PromptRefRowSchema>;
export type PromptRefCheck = z.infer<typeof PromptRefCheckSchema>;
export type ProfileBackends = z.infer<typeof ProfileBackendsSchema>;
export type CodexPrompt = z.infer<typeof PromptSchema>;
export type Skill = z.infer<typeof SkillSchema>;
export type Subagent = z.infer<typeof SubagentSchema>;
export type SlashCommand = z.infer<typeof SlashCommandSchema>;
export type CustomTool = z.infer<typeof CustomToolSchema>;
export type OmpExtension = z.infer<typeof ExtensionSchema>;
export type RuleFile = z.infer<typeof RuleFileSchema>;
export type InstructionDocEntry = z.infer<typeof InstructionDocSchema>;
export type HookEntry = z.infer<typeof HookEntrySchema>;
export type MCPServer = z.infer<typeof MCPServerSchema>;
export type SkillsPlugin = z.infer<typeof PluginSchema>;
export type InventoryIssue = z.infer<typeof InventoryIssueSchema>;
export type InventoryFix = z.infer<typeof InventoryFixSchema>;
export type SkillsInventory = z.infer<typeof InventorySchema>;

// --- Skills analytics (T-100..T-104) ---

export const CapabilityStatSchema = z.object({
  CapabilityID: z.string(),
  Uses: z.number().optional(),
  RuntimeLoads: z.number().optional(),
  ApproxTokens: z.number().optional(),
  LastSeenAt: z.string().nullable().optional(),
  Configured: z.boolean().optional(),
  RuntimeVerified: z.boolean().optional(),
});

export const ProfileCostSchema = z.object({
  ProfileName: z.string(),
  TotalApproxTokens: z.number().optional(),
  InstructionTokens: z.number().optional(),
  SkillTokens: z.number().optional(),
  HookTokens: z.number().optional(),
  MCPToolSchemaTokens: z.number().optional(),
  WorkflowTemplateTokens: z.number().optional(),
});

export const RecommendationSchema = z.object({
  ID: z.string(),
  Severity: z.string(),
  Category: z.string().optional(),
  Title: z.string(),
  Description: z.string(),
  Affected: z.array(z.string()).nullable().optional(),
});

export const AnalyticsSnapshotSchema = z.object({
  GeneratedAt: z.string(),
  HasRuntimeEvidence: z.boolean().optional(),
  SkillStats: z.array(CapabilityStatSchema).nullable().optional(),
  HookStats: z.array(CapabilityStatSchema).nullable().optional(),
  ProfileCosts: z.array(ProfileCostSchema).nullable().optional(),
  Recommendations: z.array(RecommendationSchema).nullable().optional(),
});

export type CapabilityStat = z.infer<typeof CapabilityStatSchema>;
export type ProfileCost = z.infer<typeof ProfileCostSchema>;
export type Recommendation = z.infer<typeof RecommendationSchema>;
export type AnalyticsSnapshotData = z.infer<typeof AnalyticsSnapshotSchema>;

// ─── Sessions panel (#178) ────────────────────────────────────────────────────
// GET /api/v1/sessions — internal/server/sessions.go SessionRow. A session
// is an agent CLI session keyed by the CLI's own session id (`id`); until
// the CLI reports one, `runId` addresses it.

export const SessionMessageRowSchema = z.object({
  id: z.string(),
  text: z.string(),
  status: z.enum(['queued', 'delivered', 'dropped']),
  // "tmux": pasted into the session's tmux pane (#178 tmux control).
  delivery: z.enum(['live', 'resume', 'tmux']).optional(),
  reason: z.string().optional(),
  queuedAt: z.string(),
  deliveredAt: z.string().optional(),
});

export const SessionRowSchema = z.object({
  id: z.string(),
  runId: z.string().optional(),
  // "itervox": this daemon started it and may write to it. "external":
  // started by hand, read-only.
  owner: z.string(),
  identifier: z.string(),
  title: z.string().optional(),
  profile: z.string().optional(),
  backend: z.string().optional(),
  workerHost: z.string().optional(),
  kind: z.string().optional(),
  // "running" | "input_required" | "pending_input_resume"; "exited" for a
  // hand-started session whose CLI has exited.
  status: z.string(),
  startedAt: z.string().optional(),
  queuedAt: z.string().optional(),
  turnCount: z.number().optional(),
  lastEvent: z.string().optional(),
  inputContext: z.string().optional(),
  steering: z.enum(['live', 'resume']).optional(),
  messages: z.array(SessionMessageRowSchema).optional(),
  // #178 step 3 — hand-started sessions (no identifier).
  cwd: z.string().optional(),
  updatedAt: z.string().optional(),
  // Why a hand-started session counts as still running.
  inUseReason: z.string().optional(),
  // #178 tmux — the pane the session runs in (null: none); whether the
  // panel may show its screen and type into it; for a session itervox
  // started in tmux ("New session", kind "tmux"), how to attach to it.
  tmuxPane: z.object({ id: z.string(), label: z.string() }).nullable().optional(),
  controllable: z.boolean().optional(),
  attachCommand: z.string().optional(),
  // The CLI process of a running hand-started session, when known.
  pid: z.number().optional(),
  // A tmux session itervox started in a previous daemon process and
  // re-adopted after the restart; guardrailsStale: its guardrails were
  // prepared by that previous process (pushes it must report are refused).
  adopted: z.boolean().optional(),
  guardrailsStale: z.boolean().optional(),
});

// POST /api/v1/sessions/{id}/stop — internal/server SessionStopResult.
// "stopped": the CLI quit on its interrupt; "killed": tmux kill-session
// (forced, or after the wait); "interrupted": the keys reached a
// hand-started session that is still running; "interrupt_sent": Esc was
// sent to omp, which may or may not have stopped its turn.
export const SessionStopResultSchema = z.object({
  id: z.string(),
  outcome: z.string(),
});

// Top-level "tmux" of GET /api/v1/sessions: re-detected every discovery
// pass, so installing tmux lifts the warning without a restart.
export const TmuxStatusSchema = z.object({
  available: z.boolean(),
  version: z.string().optional(),
  installHint: z.string(),
  // sessions.tmux_control: hand-started sessions in tmux may be controlled.
  control: z.boolean(),
  // #298: the daemon's platform runs the live terminal (absent: older
  // daemons, which have none).
  terminal: z.boolean().optional(),
  // #298 sessions.terminal_write: an admin may type into the live terminal.
  terminalWrite: z.boolean().optional(),
});

export const NewSessionOptionsSchema = z.object({
  projectRoot: z.string(),
  folders: z.array(z.string()),
  profiles: z.array(z.string()),
  max: z.number(),
});

export const SessionsResponseSchema = z.object({
  generatedAt: z.string(),
  sessions: z.array(SessionRowSchema),
  // Absent from daemons before tmux control.
  tmux: TmuxStatusSchema.optional(),
  newSession: NewSessionOptionsSchema.optional(),
});

// POST /api/v1/sessions/{id}/terminal/ticket — internal/server/terminal.go
// (#298): a single-use, 30-second ticket for the live terminal's socket.
export const TerminalTicketSchema = z.object({
  ticket: z.string(),
  mode: z.enum(['read', 'write']),
  expiresAt: z.string(),
  // The socket's path and query, `/api/v1/sessions/{id}/terminal?ticket=…`.
  url: z.string(),
});

// GET /api/v1/sessions/{id}/screen — internal/server/sessions_tmux.go.
export const SessionScreenSchema = z.object({
  id: z.string(),
  pane: z.string(),
  label: z.string(),
  text: z.string(),
  lines: z.number(),
  capturedAt: z.string(),
});

// GET /api/v1/sessions/{id}/transcript — internal/server/sessions_external.go.
export const TranscriptEntrySchema = z.object({
  role: z.string(), // "user" | "assistant"
  kind: z.string(), // "text" | "tool" | "tool_result"
  text: z.string(),
  at: z.string().optional(),
  truncated: z.boolean().optional(),
});

export const SessionTranscriptSchema = z.object({
  id: z.string(),
  backend: z.string().optional(),
  entries: z.array(TranscriptEntrySchema),
  // Cursor of the next older page; present only when hasMore.
  before: z.number().optional(),
  hasMore: z.boolean(),
  // The daemon stopped reading at its byte bound: history older than this
  // page is not shown (omp transcripts only).
  truncated: z.boolean().optional(),
  size: z.number(),
});

export type TranscriptEntry = z.infer<typeof TranscriptEntrySchema>;
export type SessionTranscript = z.infer<typeof SessionTranscriptSchema>;
export type SessionMessageRow = z.infer<typeof SessionMessageRowSchema>;
export type TmuxStatus = z.infer<typeof TmuxStatusSchema>;
export type NewSessionOptions = z.infer<typeof NewSessionOptionsSchema>;
export type SessionScreen = z.infer<typeof SessionScreenSchema>;
export type TerminalTicket = z.infer<typeof TerminalTicketSchema>;
export type SessionsResponse = z.infer<typeof SessionsResponseSchema>;
export type SessionRow = z.infer<typeof SessionRowSchema>;
// ─── Rules (#157) ────────────────────────────────────────────────────────────
// Mirrors internal/rules (Go) and the published JSON Schema
// site/public/schema/rules.schema.json; a test keeps the three in step.

export const RULE_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const nonBlank = z.string().regex(/\S/, 'must not be empty');

export const RuleScopeSchema = z
  .object({
    projects: z.array(nonBlank).optional(),
    profiles: z.array(nonBlank).optional(),
    backends: z.array(nonBlank).optional(),
  })
  .strict();

export const RuleSchema = z
  .object({
    id: z.string().regex(RULE_ID_PATTERN, 'letters, digits, ".", "_" and "-" (64 at most)'),
    severity: z.enum(['must', 'should']),
    text: nonBlank,
    description: z.string().optional(),
    scope: RuleScopeSchema.optional(),
  })
  .strict();

/** A whole rules file, as the JSON view validates it before saving. */
export const RulesFileSchema = z
  .object({
    $schema: z.string().optional(),
    rules: z.array(RuleSchema).optional(),
  })
  .strict()
  .superRefine((file, ctx) => {
    const seen = new Map<string, number>();
    (file.rules ?? []).forEach((rule, i) => {
      const key = rule.id.toLowerCase();
      const prev = seen.get(key);
      if (prev !== undefined) {
        ctx.addIssue({
          code: 'custom',
          path: ['rules', i, 'id'],
          message: `"${rule.id}" is already used by rules[${String(prev)}]`,
        });
      }
      seen.set(key, i);
    });
  });

export const RULES_LAYER_NAMES = ['user', 'project', 'local'] as const;

export const RulesLayerSchema = z.object({
  name: z.string(),
  path: z.string(),
  writable: z.boolean(),
  exists: z.boolean(),
  raw: z.string(),
  version: z.string(),
  rules: z
    .array(RuleSchema)
    .nullable()
    .transform((v) => v ?? []),
  error: z.string().optional(),
});

export const RulesViewSchema = z.object({
  schemaUrl: z.string(),
  layers: z.array(RulesLayerSchema),
});

export const EffectiveRuleSchema = RuleSchema.extend({
  layer: z.string(),
  overrides: z.string().optional(),
});

export const RulesPreviewSchema = z.object({
  profile: z.string(),
  backend: z.string(),
  identifier: z.string().optional(),
  projects: z.array(z.string()),
  rules: z.array(EffectiveRuleSchema),
  conflicts: z.array(
    z.object({ id: z.string(), layer: z.string(), keptLayer: z.string(), message: z.string() }),
  ),
  errors: z.array(z.object({ layer: z.string(), path: z.string(), message: z.string() })),
  block: z.string(),
  hash: z.string(),
  ids: z.array(z.string()).nullable(),
  templatePlacesRules: z.boolean(),
});

export type Rule = z.infer<typeof RuleSchema>;
export type RulesLayer = z.infer<typeof RulesLayerSchema>;
export type RulesView = z.infer<typeof RulesViewSchema>;
export type RulesPreview = z.infer<typeof RulesPreviewSchema>;
export type RulesLayerName = (typeof RULES_LAYER_NAMES)[number];

// ─── Memory (#202) ───────────────────────────────────────────────────────────
// Mirrors internal/memory (Go) and internal/server/memory.go; the published
// JSON Schema is site/public/schema/memory.schema.json.

export const MEMORY_TYPES = ['preference', 'fact', 'decision', 'lesson'] as const;
export const MEMORY_STATUSES = ['active', 'proposed', 'archived'] as const;
export const MEMORY_SCOPES = ['private', 'project'] as const;
/** Byte cap on an entry's text (memory.MaxTextBytes). */
export const MEMORY_MAX_TEXT_BYTES = 2000;

const optionalList = z
  .array(z.string())
  .nullish()
  .transform((v) => v ?? []);

export const MemorySourceSchema = z.object({
  kind: z.string().optional(),
  issue: z.string().optional(),
  runIds: z.array(z.string()).optional(),
  links: z.array(z.string()).optional(),
});

export const MemoryRunRefSchema = z.object({
  runId: z.string().optional(),
  identifier: z.string(),
  status: z.string(),
  finishedAt: z.string(),
});

// #203 — a lesson's review record (memory.Lesson); #217 adds three triggers.
export const LESSON_TRIGGERS = [
  'input_reply',
  'steering',
  'failed_then_succeeded',
  'reviewer_ask',
  'reverted_pr',
  'recipe',
  'repeated_answer',
  'manager_fact',
] as const;

// #217 — the enforcement Itervox suggests for a lesson seen enough times.
export const ENFORCEMENT_KINDS = ['lint', 'type', 'test', 'docs', 'rule'] as const;
export const ENFORCEMENT_STATUSES = ['suggested', 'accepted', 'dismissed'] as const;

export const LessonEnforcementSchema = z.object({
  kind: tolerantEnum('memory.lesson.enforcement.kind', ENFORCEMENT_KINDS, 'rule'),
  status: tolerantEnum('memory.lesson.enforcement.status', ENFORCEMENT_STATUSES, 'dismissed'),
  title: z.string().optional(),
  draft: z.string(),
  draftedBy: z.string().optional(),
  suggestedAt: z.string().optional(),
  decidedAt: z.string().optional(),
  issue: z.string().optional(),
  issueUrl: z.string().optional(),
});

// #217 — where a lesson promoted to a rule went.
export const LessonRuleLinkSchema = z.object({
  layer: z.string(),
  id: z.string(),
  at: z.string().optional(),
});

// #217 — how runs used a lesson.
export const LessonAnalyticsSchema = z.object({
  applied: z.number(),
  runs: z.number(),
  succeeded: z.number(),
  failed: z.number(),
});

export const MemoryLessonSchema = z.object({
  trigger: tolerantEnum('memory.lesson.trigger', LESSON_TRIGGERS, 'input_reply'),
  situation: z.string().optional(),
  wentWrong: z.string().optional(),
  worked: z.string().optional(),
  correction: z.string().optional(),
  confidence: z.number().optional(),
  evidence: z.number().optional(),
  draftedBy: z.string().optional(),
  approvedAt: z.string().optional(),
  verification: z.string().optional(),
  rule: LessonRuleLinkSchema.optional(),
  enforcement: LessonEnforcementSchema.optional(),
});

export const MemoryEntrySchema = z.object({
  id: z.string(),
  type: tolerantEnum('memory.type', MEMORY_TYPES, 'fact'),
  text: z.string(),
  scope: tolerantEnum('memory.scope', MEMORY_SCOPES, 'private'),
  profiles: optionalList,
  tags: optionalList,
  pinned: z.boolean().optional().default(false),
  status: tolerantEnum('memory.status', MEMORY_STATUSES, 'archived'),
  source: MemorySourceSchema.optional(),
  created: z.string(),
  updated: z.string(),
  lastUsed: z.string().optional(),
  useCount: z.number().optional().default(0),
  path: z.string(),
  runs: z
    .array(MemoryRunRefSchema)
    .nullish()
    .transform((v) => v ?? []),
  // #203 — lessons: the review record and the "not helping" flag.
  lesson: MemoryLessonSchema.optional(),
  notHelping: z.enum(['unused', 'failing', 'enforced']).optional(),
  notHelpingReason: z.string().optional(),
  // #217 — lessons: how runs used it.
  analytics: LessonAnalyticsSchema.optional(),
});

export const MemoryFileSchema = z.object({
  scope: tolerantEnum('memory.file.scope', MEMORY_SCOPES, 'private'),
  path: z.string(),
  exists: z.boolean(),
  writable: z.boolean(),
  error: z.string().optional(),
});

// #203 — memory.lessons as the Lessons tab explains it.
export const MemoryLessonsViewSchema = z.object({
  enabled: z.boolean(),
  drafter: z.string(),
  scope: tolerantEnum('memory.lessons.scope', MEMORY_SCOPES, 'private'),
  autoApprovePrivate: z.boolean(),
  autoApproveProject: z.boolean(),
  maxPerIssue: z.number(),
  rateWindowHours: z.number(),
  staleAfterRuns: z.number(),
  rejected: z.number(),
  enforceThreshold: z.number().optional(), // #217
});

export const MemoryViewSchema = z.object({
  enabled: z.boolean(),
  tokenBudget: z.number(),
  promptShareTokens: z.number(),
  schemaUrl: z.string(),
  files: z.array(MemoryFileSchema),
  entries: z.array(MemoryEntrySchema),
  lessons: MemoryLessonsViewSchema.optional(),
});

export const MemoryPromoteResultSchema = z.object({
  entry: MemoryEntrySchema,
  path: z.string(),
  diff: z.string(),
  diffNote: z.string().optional(),
});

// #217 — POST /api/v1/memory/{id}/promote-to-rule.
export const LessonRuleResultSchema = z.object({
  entry: MemoryEntrySchema,
  layer: z.string(),
  path: z.string(),
  rule: z.object({ id: z.string(), severity: z.string(), text: z.string() }),
});

// #217 — POST /api/v1/memory/{id}/enforcement/accept.
export const LessonEnforceResultSchema = z.object({
  entry: MemoryEntrySchema,
  issue: z.object({ identifier: z.string(), title: z.string(), url: z.string().optional() }),
});

export type MemoryType = (typeof MEMORY_TYPES)[number];
export type MemoryStatus = (typeof MEMORY_STATUSES)[number];
export type MemoryScope = (typeof MEMORY_SCOPES)[number];
export type MemoryEntry = z.infer<typeof MemoryEntrySchema>;
export type MemoryView = z.infer<typeof MemoryViewSchema>;
export type MemoryPromoteResult = z.infer<typeof MemoryPromoteResultSchema>;
export type MemoryLessonsView = z.infer<typeof MemoryLessonsViewSchema>;
export type LessonEnforcement = z.infer<typeof LessonEnforcementSchema>;
export type LessonAnalytics = z.infer<typeof LessonAnalyticsSchema>;
export type LessonRuleResult = z.infer<typeof LessonRuleResultSchema>;
export type LessonEnforceResult = z.infer<typeof LessonEnforceResultSchema>;

// ─── Settings layers and schema (#158) ───────────────────────────────────────
// Mirrors internal/server/settings_layers.go and the JSON Schema published at
// site/public/schema/settings.schema.json (generated from the Go config
// registry). The Settings page renders its fields from that schema.

export const SETTINGS_LAYER_NAMES = ['user', 'project', 'local'] as const;
export type SettingsLayerName = (typeof SETTINGS_LAYER_NAMES)[number];

const stringList = z
  .array(z.string())
  .nullable()
  .transform((v) => v ?? []);

export const SettingsLayerSchema = z.object({
  name: z.string(),
  path: z.string(),
  writable: z.boolean(),
  exists: z.boolean(),
  raw: z.string(),
  version: z.string(),
  values: z
    .record(z.string(), z.unknown())
    .nullable()
    .transform((v) => v ?? {}),
  unknown: stringList,
  error: z.string().optional(),
});

export const SettingsEffectiveSchema = z.object({
  key: z.string(),
  value: z.unknown(),
  layer: z.string(),
  path: z.string().optional(),
});

export const SettingsLayersViewSchema = z.object({
  schemaUrl: z.string(),
  layers: z.array(SettingsLayerSchema),
  effective: z
    .array(SettingsEffectiveSchema)
    .nullable()
    .transform((v) => v ?? []),
});

export const SettingsSaveResultSchema = SettingsLayersViewSchema.extend({
  layer: z.string(),
  applied: stringList,
  restartRequired: stringList,
  shadowed: z
    .record(z.string(), z.string())
    .nullable()
    .transform((v) => v ?? {}),
});

/** One node of the settings JSON Schema: a section, a nested object or a field. */
export interface SettingsSchemaNode {
  type?: string;
  title?: string;
  description?: string;
  default?: unknown;
  enum?: string[];
  minimum?: number;
  items?: { type?: string };
  additionalProperties?: boolean | { type?: string };
  properties?: Record<string, SettingsSchemaNode>;
  deprecated?: boolean;
  'x-itervox-group'?: string;
  'x-itervox-live'?: boolean;
  'x-itervox-editor'?: string;
  'x-itervox-replaced-by'?: string;
}

export const SettingsSchemaNodeSchema: z.ZodType<SettingsSchemaNode> = z.lazy(() =>
  z.object({
    type: z.string().optional(),
    title: z.string().optional(),
    description: z.string().optional(),
    default: z.unknown().optional(),
    enum: z.array(z.string()).optional(),
    minimum: z.number().optional(),
    items: z.object({ type: z.string().optional() }).optional(),
    additionalProperties: z
      .union([z.boolean(), z.object({ type: z.string().optional() })])
      .optional(),
    properties: z.record(z.string(), SettingsSchemaNodeSchema).optional(),
    deprecated: z.boolean().optional(),
    'x-itervox-group': z.string().optional(),
    'x-itervox-live': z.boolean().optional(),
    'x-itervox-editor': z.string().optional(),
    'x-itervox-replaced-by': z.string().optional(),
  }),
);

export const SettingsSchemaDocSchema = z.object({
  $id: z.string(),
  properties: z.record(z.string(), SettingsSchemaNodeSchema),
});

export type SettingsLayer = z.infer<typeof SettingsLayerSchema>;
export type SettingsEffective = z.infer<typeof SettingsEffectiveSchema>;
export type SettingsLayersView = z.infer<typeof SettingsLayersViewSchema>;
export type SettingsSaveResult = z.infer<typeof SettingsSaveResultSchema>;
export type SettingsSchemaDoc = z.infer<typeof SettingsSchemaDocSchema>;

// ─── Repo Analysis (#200) ─────────────────────────────────────────────────────

// GET /api/v1/history/prompt-versions — internal/server/history.go
// PromptVersionRow: run counts and outcomes per prompt digest (#186, #200).
export const PromptVersionRowSchema = z.object({
  promptDigest: z.string(),
  runs: z.number(),
  statuses: z.record(z.string(), z.number()).nullable().optional(),
  successRate: z.number(),
  firstSeenAt: z.string(),
  lastSeenAt: z.string(),
  avgDurationMs: z.number().optional(),
  profiles: z.array(z.string()).nullable().optional(),
});

export const PromptVersionsResponseSchema = z.object({
  versions: z.array(PromptVersionRowSchema).nullable(),
  unversionedRuns: z.number().optional(),
});

// GET /api/v1/outcomes?window= — internal/server/outcomes.go OutcomesResponse.
export const OutcomeGroupRowSchema = z.object({
  name: z.string(),
  runs: z.number(),
  finished: z.number(),
  succeeded: z.number(),
  successRate: z.number(),
  retries: z.number(),
  retryRate: z.number(),
  prs: z.number(),
  prsMerged: z.number(),
  prsClosed: z.number(),
  prsReverted: z.number(),
  prsOpen: z.number(),
  medianElapsedMs: z.number(),
  medianTokens: z.number(),
  totalTokens: z.number(),
  cacheReadTokens: z.number(),
});

export const OutcomesResponseSchema = z.object({
  window: z.string(),
  windowStart: z.string(),
  generatedAt: z.string(),
  historyRuns: z.number(),
  earliestRunAt: z.string().optional(),
  total: OutcomeGroupRowSchema,
  profiles: z.array(OutcomeGroupRowSchema).nullable(),
  playbooks: z.array(OutcomeGroupRowSchema).nullable(),
});

export type OutcomeGroupRow = z.infer<typeof OutcomeGroupRowSchema>;
export type OutcomesResponse = z.infer<typeof OutcomesResponseSchema>;
export type IssueOutcome = NonNullable<z.infer<typeof TrackerIssueSchema>['outcome']>;

// GET /api/v1/history[?prompt=] — internal/server/history.go HistoryResponse.
export const HistoryResponseSchema = z.object({
  history: z.array(HistoryRowSchema).nullable(),
});

// GET /api/v1/repo/readiness — internal/server/repo_readiness.go. Unknown
// statuses fall back to 'warn': never shown as a pass.
export const RepoReadinessCheckSchema = z.object({
  id: z.string(),
  title: z.string(),
  status: tolerantEnum('readiness.status', ['pass', 'warn', 'fail'], 'warn'),
  detail: z.string().optional(),
  fix: z.string().optional(),
});

export const RepoReadinessResponseSchema = z.object({
  workflow: z.string().optional(),
  generatedAt: z.string().optional(),
  checks: z.array(RepoReadinessCheckSchema).nullable(),
});

// GET /api/v1/repo/evals — internal/server/repo_evals.go (#201). The latest
// persisted eval result per profile/scenario, read-only.
export const RepoEvalCaseSchema = z.object({
  profile: z.string(),
  scenario: z.string(),
  pass: z.boolean(),
  failures: z.array(z.string()).nullable().optional(),
  error: z.string().optional(),
  stale: z.boolean().optional(),
  promptDigest: z.string().optional(),
  digestSource: z.string().optional(),
  ranAt: z.string(),
  mode: z.string(),
  file: z.string(),
  regression: z.boolean().optional(),
  previousDigest: z.string().optional(),
  previousAt: z.string().nullable().optional(),
  results: z.number(),
});

export const RepoEvalReportSchema = z.object({
  file: z.string(),
  mode: z.string(),
  finishedAt: z.string(),
  pass: z.number(),
  total: z.number(),
});

export const RepoEvalsResponseSchema = z.object({
  dir: z.string().optional(),
  reports: z.array(RepoEvalReportSchema).nullable(),
  cases: z.array(RepoEvalCaseSchema).nullable(),
  skipped: z.number().optional(),
  error: z.string().optional(),
});

// GET /api/v1/repo/hotspots — internal/server/repo_hotspots.go (#201).
// Unknown signals are dropped, never shown as a known one.
export const RepoHotspotRunSchema = z.object({
  runId: z.string().optional(),
  identifier: z.string(),
  status: z.string(),
  kind: z.string().optional(),
  profile: z.string().optional(),
  finishedAt: z.string(),
  prUrl: z.string().optional(),
  signals: tolerantEnumList('hotspot.signals', [
    'failed',
    'stalled',
    'change_request',
    'input_request',
    'reverted',
  ]),
});

export const RepoHotspotRowSchema = z.object({
  path: z.string(),
  failed: z.number(),
  stalled: z.number(),
  changeRequests: z.number(),
  inputRequests: z.number(),
  reverted: z.number(),
  total: z.number(),
  issues: z.array(z.string()).nullable(),
  runs: z.array(RepoHotspotRunSchema).nullable(),
});

export const RepoHotspotsResponseSchema = z.object({
  generatedAt: z.string().nullable().optional(),
  refreshing: z.boolean(),
  repo: z.string().optional(),
  baseRef: z.string().optional(),
  runsConsidered: z.number(),
  runsWithSignals: z.number(),
  runsAttributed: z.number(),
  runsUnattributed: z.number(),
  runsPending: z.number().optional(),
  files: z.array(RepoHotspotRowSchema).nullable(),
  directories: z.array(RepoHotspotRowSchema).nullable(),
  notes: z.array(z.string()).nullable().optional(),
});

export type PromptVersionRow = z.infer<typeof PromptVersionRowSchema>;
export type PromptVersionsResponse = z.infer<typeof PromptVersionsResponseSchema>;
export type RepoReadinessCheck = z.infer<typeof RepoReadinessCheckSchema>;
export type RepoReadinessResponse = z.infer<typeof RepoReadinessResponseSchema>;
export type RepoEvalCase = z.infer<typeof RepoEvalCaseSchema>;
export type RepoEvalReport = z.infer<typeof RepoEvalReportSchema>;
export type RepoEvalsResponse = z.infer<typeof RepoEvalsResponseSchema>;
export type RepoHotspotRun = z.infer<typeof RepoHotspotRunSchema>;
export type RepoHotspotRow = z.infer<typeof RepoHotspotRowSchema>;
export type RepoHotspotsResponse = z.infer<typeof RepoHotspotsResponseSchema>;

// #214 — stored API tokens (Settings → Access). The API never returns a
// hash; a secret appears only in the create and rotate answers.
export const ApiTokenSchema = z.object({
  id: z.string(),
  name: z.string(),
  scope: z.string(),
  created: z.string(),
  lastUsed: z.string().optional(),
  expires: z.string().optional(),
  expired: z.boolean().optional(),
});
export type ApiToken = z.infer<typeof ApiTokenSchema>;

export const ApiTokenListSchema = z.object({ tokens: z.array(ApiTokenSchema) });

export const ApiTokenSecretSchema = z.object({ token: ApiTokenSchema, secret: z.string() });
export type ApiTokenSecret = z.infer<typeof ApiTokenSecretSchema>;

// #215 — the run context (GET /api/v1/issues/{identifier}/context) and the
// worktree diff (GET /api/v1/issues/{identifier}/diff). Every text field is
// redacted server-side; the run context never carries tool output.
export const DiffFileSchema = z.object({
  path: z.string(),
  status: z.string(),
  additions: z.number(),
  deletions: z.number(),
  binary: z.boolean().optional(),
});
export type DiffFile = z.infer<typeof DiffFileSchema>;

export const RunContextRunSchema = z.object({
  runId: z.string(),
  live: z.boolean(),
  kind: z.string().optional(),
  profile: z.string().optional(),
  backend: z.string().optional(),
  startedAt: z.string().optional(),
  finishedAt: z.string().optional(),
  outcome: z.string().optional(),
  updatedAt: z.string().optional(),
  baseBranch: z.string().optional(),
  currentStep: z.string().optional(),
  lastToolCall: z
    .object({ name: z.string(), target: z.string().optional(), at: z.string().optional() })
    .optional(),
  toolCalls: z.number().default(0),
  turnCount: z.number().default(0),
  inputTokens: z.number().default(0),
  outputTokens: z.number().default(0),
  totalTokens: z.number().default(0),
  pendingInput: z.string().optional(),
  pendingApproval: z.boolean().optional(),
  // guardrails.lanes — why a held push needs a person, one line each.
  pendingReasons: z.array(z.string()).optional(),
  // The waiting question's drafted answer (suggest_input).
  suggestion: InputSuggestionSchema.optional(),
  queuedSteers: z.number().default(0),
  steers: z
    .array(z.object({ text: z.string(), at: z.string(), delivery: z.string().optional() }))
    .nullish()
    .transform((v) => v ?? []),
  guardrailBlocks: z.number().default(0),
  lastGuardrailKind: z.string().optional(),
  playbook: z.string().optional(), // #218
  resources: RunUsageSchema.optional(), // system visibility
});
export type RunContextRun = z.infer<typeof RunContextRunSchema>;

export const RunContextResponseSchema = z.object({
  identifier: z.string(),
  run: RunContextRunSchema.nullable(),
  port: z.number().optional(), // #250: the workspace's ITERVOX_PORT
  changedFiles: z
    .array(DiffFileSchema)
    .nullish()
    .transform((v) => v ?? []),
  changedFilesError: z.string().optional(),
  handoffs: z
    .array(z.object({ title: z.string(), path: z.string(), partial: z.boolean().optional() }))
    .nullish()
    .transform((v) => v ?? []),
});
export type RunContextResponse = z.infer<typeof RunContextResponseSchema>;

// GET /api/v1/run-activity — what every running run did last, for crew
// mode: its latest tool call's name, when that call and its context last
// changed, and how many sub-agents it has running (backends whose streams
// carry tool-use ids). Names, counts and times only: never a tool's target,
// step text or output.
export const RunActivityRowSchema = z.object({
  identifier: z.string(),
  runId: z.string(),
  kind: z.string().optional(),
  lastTool: z.string().optional(),
  lastToolAt: z.string().optional(),
  updatedAt: z.string().optional(),
  subagents: z.number().optional(),
});
export type RunActivityRow = z.infer<typeof RunActivityRowSchema>;

export const RunActivityResponseSchema = z.object({
  runs: z
    .array(RunActivityRowSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type RunActivityResponse = z.infer<typeof RunActivityResponseSchema>;

export const DiffResponseSchema = z.object({
  identifier: z.string(),
  base: z.string(),
  mergeBase: z.string(),
  files: z.array(DiffFileSchema),
  truncated: z.boolean().optional(),
  hunksAllowed: z.boolean(),
  // #238 — what was diffed ("worktree" | "pr"), what ?source= may ask for,
  // the PR, why the PR's files could not be read, and the worktree's path
  // on the daemon's host (open-in-editor links).
  source: z.string().optional(),
  sources: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  prUrl: z.string().optional(),
  headSha: z.string().optional(),
  prError: z.string().optional(),
  worktreePath: z.string().optional(),
});
export type DiffResponse = z.infer<typeof DiffResponseSchema>;

export const FileDiffResponseSchema = z.object({
  identifier: z.string(),
  base: z.string(),
  file: DiffFileSchema,
  patch: z.string(),
  truncated: z.boolean().optional(),
  bytes: z.number(),
  maxBytes: z.number(),
  source: z.string().optional(), // #238
});
export type FileDiffResponse = z.infer<typeof FileDiffResponseSchema>;

// guardrails.lanes — GET /api/v1/issues/{identifier}/lanes: the worktree's
// files in their lanes (with the pattern that put each there), the audit
// findings per file (a finding's `text` only for operator and above), why
// the change needs a person, and the stack split decision.
export const LaneFileSchema = DiffFileSchema.extend({
  lane: z.string(),
  rule: z.string().optional(),
  findings: z
    .array(LaneReasonSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type LaneFile = z.infer<typeof LaneFileSchema>;

export const StackSplitSchema = z.object({
  order: z.string(), // code_first | pipeline_first | combined
  reason: z.string().optional(),
  codeFiles: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  codeFilesTotal: z.number().default(0),
  pipelineFiles: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  pipelineFilesTotal: z.number().default(0),
  codeLane: z.string().optional(),
  lowerBranch: z.string().optional(),
  upperBranch: z.string().optional(),
  lowerPr: z.number().optional(),
  lowerPrUrl: z.string().optional(),
  upperPrUrl: z.string().optional(),
  decidedAt: z.string().optional(),
});
export type StackSplit = z.infer<typeof StackSplitSchema>;

export const IssueLanesResponseSchema = z.object({
  identifier: z.string(),
  base: z.string(),
  mergeBase: z.string(),
  enforced: z.boolean(),
  lane: z.string(),
  files: z
    .array(LaneFileSchema)
    .nullish()
    .transform((v) => v ?? []),
  truncated: z.boolean().optional(),
  findingsTruncated: z.boolean().optional(),
  reasons: z
    .array(LaneReasonSchema)
    .nullish()
    .transform((v) => v ?? []),
  reasonsTotal: z.number().default(0),
  split: StackSplitSchema.optional(),
  recordedLane: z.string().optional(),
  approvalPending: z.boolean().optional(),
  textAllowed: z.boolean().default(false),
});
export type IssueLanesResponse = z.infer<typeof IssueLanesResponseSchema>;

// #238 — change review: a line comment sent to the running agent or posted
// on the PR, and an operator's PR review (one GitHub review, never a merge).
export const ReviewCommentResultSchema = z.object({
  destination: z.enum(['agent', 'pr']),
  runId: z.string().optional(),
  prUrl: z.string().optional(),
  url: z.string().optional(),
});
export type ReviewCommentResult = z.infer<typeof ReviewCommentResultSchema>;

export const PrReviewResultSchema = z.object({
  prUrl: z.string(),
  id: z.number(),
  url: z.string().optional(),
  event: z.string(),
  comments: z.number(),
  merged: z.boolean(),
  mergePolicy: z.object({
    mergesFromHere: z.boolean(),
    blockLabels: z
      .array(z.string())
      .nullish()
      .transform((v) => v ?? []),
    quorum: ReviewOutcomeSchema.nullish(),
  }),
});
export type PrReviewResult = z.infer<typeof PrReviewResultSchema>;

// Review and continue — POST /api/v1/issues/{identifier}/review-continue:
// the draft review steered into the live run, or queued for the next run;
// and, when asked, the PR review outcome (reported, never undoing the agent
// delivery).
export const ReviewContinueResultSchema = z.object({
  agent: z.object({
    delivery: tolerantEnum('reviewContinue.delivery', ['steered', 'queued'], 'queued'),
    runId: z.string().optional(),
    messages: z.number().optional(),
    queuedAt: z.string().optional(),
    movedTo: z.string().optional(),
    resumed: z.boolean().optional(),
  }),
  pr: z
    .object({
      posted: z.boolean(),
      prUrl: z.string().optional(),
      url: z.string().optional(),
      comments: z.number().optional(),
      error: z.string().optional(),
      message: z.string().optional(),
    })
    .optional(),
});
export type ReviewContinueResult = z.infer<typeof ReviewContinueResultSchema>;

// #218 — task-type playbooks, decision logs, steering phrases and the
// verify-skill issue. Fetched on demand, never on the SSE frame.
export const PlaybookRowSchema = z.object({
  name: z.string(),
  description: z.string().optional(),
  keywords: stringList,
  requireEvidence: stringList,
});
export type PlaybookRow = z.infer<typeof PlaybookRowSchema>;

export const PlaybooksResponseSchema = z.object({
  enabled: z.boolean().default(true),
  playbooks: z
    .array(PlaybookRowSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type PlaybooksResponse = z.infer<typeof PlaybooksResponseSchema>;

// Project brief — GET /api/v1/knowledge. Brief and proposal text is tracker
// text the daemon redacted before writing it.
const knowledgeKeyList = z
  .array(z.string())
  .nullish()
  .transform((v) => v ?? []);

// What a brief section cites: a tracker source, or an answer from the
// answers log (the section of answers the manager keeps using,
// docs/design/manager.md §5).
export const KNOWLEDGE_CITATION_KINDS = [
  'project',
  'initiative',
  'document',
  'milestone',
  'answer',
] as const;

// Why a proposal was drafted: no approved brief yet, changed tracker
// sources, or only answers the manager keeps using to add.
export const KNOWLEDGE_PROPOSAL_REASONS = ['new', 'stale', 'facts'] as const;

export const KnowledgeCitationSchema = z.object({
  kind: tolerantEnum('knowledge.citation.kind', KNOWLEDGE_CITATION_KINDS, 'document'),
  id: z.string(),
  title: z.string().optional(),
  url: z.string().optional(),
  updatedAt: z.string().optional(),
});
export type KnowledgeCitation = z.infer<typeof KnowledgeCitationSchema>;

export const KnowledgeStalenessSchema = z.object({
  stale: knowledgeKeyList,
  removed: knowledgeKeyList,
  new: knowledgeKeyList,
});
export type KnowledgeStaleness = z.infer<typeof KnowledgeStalenessSchema>;

export const KnowledgeProposalSchema = z.object({
  slug: z.string(),
  projectName: z.string().optional(),
  createdAt: z.string(),
  draftedBy: z.string(),
  fingerprint: z.string(),
  reason: tolerantEnum('knowledge.proposal.reason', KNOWLEDGE_PROPOSAL_REASONS, 'new'),
  brief: z.string(),
  sources: z
    .array(KnowledgeCitationSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type KnowledgeProposal = z.infer<typeof KnowledgeProposalSchema>;

export const KnowledgeProjectSchema = z.object({
  slug: z.string(),
  brief: z.string().optional(),
  briefPath: z.string(),
  citations: z
    .array(KnowledgeCitationSchema)
    .nullish()
    .transform((v) => v ?? []),
  status: z.object({
    slug: z.string(),
    checkedAt: z.string().optional(),
    fingerprint: z.string().optional(),
    staleness: KnowledgeStalenessSchema.optional(),
    rejected: z.string().optional(),
    error: z.string().optional(),
  }),
  proposal: KnowledgeProposalSchema.optional(),
  // The answers the proposal adds to the approved brief.
  addedAnswers: z
    .array(KnowledgeCitationSchema)
    .nullish()
    .transform((v) => v ?? []),
  error: z.string().optional(),
});
export type KnowledgeProject = z.infer<typeof KnowledgeProjectSchema>;

export const KnowledgeResponseSchema = z.object({
  enabled: z.boolean(),
  supported: z.boolean(),
  projects: z
    .array(KnowledgeProjectSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type KnowledgeResponse = z.infer<typeof KnowledgeResponseSchema>;

export const DecisionRowSchema = z.object({
  time: z.string().optional(),
  at: z.string().optional(),
  decision: z.string(),
  why: z.string().optional(),
  alternative: z.string().optional(),
});
export type DecisionRow = z.infer<typeof DecisionRowSchema>;

export const DecisionRunSchema = z.object({
  path: z.string(),
  runTimestamp: z.string().optional(),
  role: z.string().optional(),
  decisions: z
    .array(DecisionRowSchema)
    .nullish()
    .transform((v) => v ?? []),
  truncated: z.boolean().optional(),
  skipped: z.number().optional(),
});
export type DecisionRun = z.infer<typeof DecisionRunSchema>;

export const DecisionsResponseSchema = z.object({
  identifier: z.string(),
  runs: z
    .array(DecisionRunSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type DecisionsResponse = z.infer<typeof DecisionsResponseSchema>;

// Related work (docs/design/manager.md §3) — GET
// /api/v1/issues/{identifier}/related (internal/server/related.go): the
// issues a run of this issue gets in its `## Related work` block, titles and
// links only. `kind` is the signal that picked one (unknown → 'text', the
// weakest); `reason` says why in a few words.
export const RelatedItemSchema = z.object({
  identifier: z.string(),
  title: z.string(),
  state: z.string(),
  url: z.string().optional(),
  prUrl: z.string().optional(),
  prState: z.string().optional(),
  live: z.boolean().optional(),
  kind: tolerantEnum('related.kind', ['declared', 'files', 'answer', 'text'], 'text'),
  reason: z.string(),
});
export type RelatedItem = z.infer<typeof RelatedItemSchema>;

export const RelatedResponseSchema = z.object({
  identifier: z.string(),
  enabled: z.boolean(),
  ready: z.boolean(),
  // Set when the tracker did not answer for the issue: `items` then hold
  // only the links known locally, so the list may be incomplete.
  unavailable: z.boolean().optional(),
  items: z
    .array(RelatedItemSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type RelatedResponse = z.infer<typeof RelatedResponseSchema>;

// Signed checks (agent.profiles.<name>.verify, 0.3.3) — GET
// /api/v1/issues/{identifier}/attestations (internal/server/attestations.go).
// `verified`: signature valid for the daemon's key and the record's tree is
// the run's final tree (its seal); `reason` says why not.
export const AttestationRecordSchema = z.object({
  kind: z.string(),
  name: z.string().optional(),
  command: z.string().optional(),
  pipefail: z.boolean().optional(),
  exitCode: z.number(),
  timedOut: z.boolean().optional(),
  error: z.string().optional(),
  startedAt: z.string().optional(),
  durationMs: z.number().default(0),
  outputSha256: z.string().optional(),
  outputTail: z.string().optional(),
  treeHash: z.string().optional(),
  head: z.string().optional(),
  keyId: z.string().optional(),
  verified: z.boolean(),
  reason: z.string().optional(),
});
export type AttestationRecord = z.infer<typeof AttestationRecordSchema>;

export const AttestationRunSchema = z.object({
  runId: z.string(),
  profile: z.string().optional(),
  finalTree: z.string().optional(),
  records: z
    .array(AttestationRecordSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type AttestationRun = z.infer<typeof AttestationRunSchema>;

export const AttestationsResponseSchema = z.object({
  identifier: z.string(),
  keyId: z.string().optional(),
  runs: z
    .array(AttestationRunSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type AttestationsResponse = z.infer<typeof AttestationsResponseSchema>;

// Evidence report — GET /api/v1/issues/{identifier}/evidence: what ran,
// what was checked, who approved. Hashes, ids, names, counts and outcomes
// only; the daemon redacts it for the caller's scope (internal/server/
// evidence.go). Every list may arrive null from an older shape: [] here.
const evidenceList = <T extends z.ZodType>(item: T) =>
  z
    .array(item)
    .nullish()
    .transform((v) => v ?? []);

export const EvidenceGateSchema = z.object({
  required: evidenceList(z.string()),
  failed: evidenceList(z.string()),
  passed: z.boolean(),
  checkedAt: z.string(),
  attestRunId: z.string().optional(),
});
export type EvidenceGate = z.infer<typeof EvidenceGateSchema>;

export const EvidenceRunSchema = z.object({
  runId: z.string().optional(),
  kind: z.string(),
  profile: z.string().optional(),
  backend: z.string().optional(),
  profileModel: z.string().optional(),
  workerHost: z.string().optional(),
  status: z.string(),
  live: z.boolean().optional(),
  startedAt: z.string(),
  finishedAt: z.string().optional(),
  elapsedMs: z.number().default(0),
  turnCount: z.number().default(0),
  retryAttempt: z.number().optional(),
  automationId: z.string().optional(),
  triggerType: z.string().optional(),
  promptDigest: z.string().optional(),
  promptParts: PromptPartsSchema.optional(),
  rulesHash: z.string().optional(),
  ruleIds: evidenceList(z.string()),
  memoryIds: evidenceList(z.string()),
  playbook: z.string().optional(),
  steers: evidenceList(
    z.object({ at: z.string(), delivery: z.string(), text: z.string().optional() }),
  ),
  steersDropped: z.number().optional(),
  branchName: z.string().optional(),
  prUrl: z.string().optional(),
  reviewVerdict: z.string().optional(),
  // #390 — the run's fault class and cause when it failed.
  faultClass: z.string().optional(),
  faultCause: z.string().optional(),
  checks: z
    .object({ evidence: EvidenceGateSchema.optional(), signed: EvidenceGateSchema.optional() })
    .optional(),
});
export type EvidenceRun = z.infer<typeof EvidenceRunSchema>;

export const EvidenceApprovalSchema = z.object({
  at: z.string(),
  kind: z.string(),
  decision: z.string(),
  via: z.string().optional(),
  runId: z.string().optional(),
  push: z.boolean().optional(),
  pathsTotal: z.number().optional(),
  actor: z.string().optional(),
  actorName: z.string().optional(),
});
export type EvidenceApproval = z.infer<typeof EvidenceApprovalSchema>;

export const EvidenceReportSchema = z.object({
  identifier: z.string(),
  title: z.string().optional(),
  generatedAt: z.string(),
  scope: z.string(),
  runs: evidenceList(EvidenceRunSchema),
  retry: z.object({ attempt: z.number(), dueAt: z.string() }).optional(),
  reviews: z
    .object({
      verdicts: evidenceList(
        z.object({
          profile: z.string(),
          verdict: z.string(),
          backend: z.string().optional(),
          recordedAt: z.string(),
          reasons: z.number(),
          comments: z.number(),
        }),
      ),
      outcome: z
        .object({
          blocked: z.boolean(),
          approvals: z.number(),
          blocks: z.number(),
          quorum: z.string().optional(),
        })
        .optional(),
    })
    .default({ verdicts: [] }),
  signedChecks: evidenceList(
    z.object({
      attestRunId: z.string(),
      profile: z.string().optional(),
      checks: evidenceList(
        z.object({
          name: z.string(),
          passed: z.boolean(),
          exitCode: z.number(),
          timedOut: z.boolean().optional(),
          verified: z.boolean(),
          startedAt: z.string(),
          durationMs: z.number().default(0),
        }),
      ),
      sealed: z.boolean(),
      verified: z.boolean(),
    }),
  ),
  guardrailBlocks: evidenceList(z.object({ at: z.string(), kind: z.string() })),
  pushLane: z
    .object({
      lane: z.string(),
      pathsTotal: z.number(),
      pathsKept: z.number(),
      truncated: z.boolean(),
      writerBackends: evidenceList(z.string()),
      runId: z.string().optional(),
      updatedAt: z.string(),
    })
    .optional(),
  approvals: evidenceList(EvidenceApprovalSchema),
  // #368: the label edits the daemon made itself (tracker.label_transitions).
  labelTransitions: evidenceList(
    z.object({
      at: z.string(),
      state: z.string(),
      outcome: z.string(),
      added: evidenceList(z.string()),
      removed: evidenceList(z.string()),
    }),
  ),
  pullRequests: evidenceList(
    z.object({
      url: z.string(),
      branch: z.string().optional(),
      state: z.string(),
      recordedAt: z.string().optional(),
      mergedAt: z.string().optional(),
    }),
  ),
  limits: z
    .object({
      feedSince: z.string().optional(),
      feedMaxAgeHours: z.number(),
      historyRuns: z.number(),
      reviewsSessionOnly: z.boolean(),
    })
    .optional(),
});
export type EvidenceReport = z.infer<typeof EvidenceReportSchema>;

export const SteeringPhraseSchema = z.object({ label: z.string(), message: z.string() });
export type SteeringPhrase = z.infer<typeof SteeringPhraseSchema>;

export const SteeringPhrasesResponseSchema = z.object({
  phrases: z
    .array(SteeringPhraseSchema)
    .nullish()
    .transform((v) => v ?? []),
});

export const VerifySkillIssueResultSchema = z.object({
  identifier: z.string().optional(),
  url: z.string().optional(),
});
export type VerifySkillIssueResult = z.infer<typeof VerifySkillIssueResultSchema>;

// #228 — GET /hub/api/v1/projects (internal/hub api.go ProjectsResponse).
// `summary` is the member's own GET /api/v1/summary, passed through.
export const HubMemberSummarySchema = z.object({
  projectName: z.string().optional(),
  paused: z.boolean().optional(),
  // #375 — the pause is a halt (every agent was stopped; only a resume ends
  // it), and the pause's reason. Absent on members predating them.
  halted: z.boolean().optional(),
  pauseReason: z.string().optional(),
  counts: z
    .object({
      running: z.number().optional(),
      retrying: z.number().optional(),
      paused: z.number().optional(),
      inputRequired: z.number().optional(),
      recentFailures: z.number().optional(), // #231 the phone's attention list
    })
    .optional(),
});
export type HubMemberSummary = z.infer<typeof HubMemberSummarySchema>;

export const HubProjectSchema = z.object({
  name: z.string(),
  workflow: z.string(),
  projectDir: z.string(),
  pid: z.number(),
  url: z.string(),
  version: z.string(),
  startedAt: z.string(),
  health: z.string(),
  error: z.string().optional(),
  proxied: z.boolean(),
  proxyError: z.string().optional(),
  capabilities: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
  summary: HubMemberSummarySchema.nullish(),
});
export type HubProject = z.infer<typeof HubProjectSchema>;

export const HubProjectsResponseSchema = z.object({
  hub: z.object({
    version: z.string(),
    pid: z.number(),
    url: z.string(),
    startedAt: z.string(),
    headSeq: z.number(),
  }),
  projects: z
    .array(HubProjectSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type HubProjectsResponse = z.infer<typeof HubProjectsResponseSchema>;

// #375 — GET /hub/api/v1/whoami (internal/hub api.go handleWhoami): the hub
// token's principal. The phone reads its scope to offer a project's Halt to
// operator and admin hub tokens only (the hub and the member enforce it).
export const HubWhoamiSchema = z.object({
  principal: z
    .object({
      scope: z.string(),
      tokenId: z.string().optional(),
      name: z.string().optional(),
    })
    .optional(),
  hub: z.boolean().optional(),
});
export type HubWhoami = z.infer<typeof HubWhoamiSchema>;

// #229 — GET/PUT /hub/api/v1/notifications (internal/hub notify_api.go
// NotificationsResponse; the settings are notifications.json, schema at
// site/public/schema/notifications.schema.json).
const HubChannelRoutesSchema = z.record(z.string(), z.array(z.string()));
export const HubNotificationSettingsSchema = z.object({
  $schema: z.string().optional(),
  version: z.number(),
  digest_interval_minutes: z.number(),
  channels: z.record(z.string(), z.object({ enabled: z.boolean() })),
  defaults: HubChannelRoutesSchema,
  projects: z.record(
    z.string(),
    z.object({
      routes: HubChannelRoutesSchema.optional(),
      snooze_until: z.string().optional(),
    }),
  ),
});
export type HubNotificationSettings = z.infer<typeof HubNotificationSettingsSchema>;

export const HubNotificationsResponseSchema = z.object({
  settings: HubNotificationSettingsSchema,
  kinds: z.array(z.object({ name: z.string(), urgent: z.boolean() })),
  channels: z.array(z.object({ name: z.string(), available: z.boolean() })),
  projects: z
    .array(z.string())
    .nullish()
    .transform((v) => v ?? []),
});
export type HubNotificationsResponse = z.infer<typeof HubNotificationsResponseSchema>;

// #231 — phones: push devices (GET /hub/api/v1/push/devices, internal/hub
// push.go PushDeviceRow), paired devices (GET /hub/api/v1/devices,
// pairing.go DeviceRow), a pairing code and its exchange.
export const HubPushDeviceSchema = z.object({
  id: z.string(),
  name: z.string(),
  service: z.string(),
  tokenId: z.string(),
  created: z.string(),
});
export type HubPushDevice = z.infer<typeof HubPushDeviceSchema>;
export const HubPushDevicesResponseSchema = z.object({
  devices: z
    .array(HubPushDeviceSchema)
    .nullish()
    .transform((v) => v ?? []),
});

export const HubDeviceSchema = z.object({
  id: z.string(),
  name: z.string(),
  created: z.string(),
  lastUsed: z.string().optional(),
  pushDevices: z.number().default(0),
});
export type HubDevice = z.infer<typeof HubDeviceSchema>;
export const HubDevicesResponseSchema = z.object({
  devices: z
    .array(HubDeviceSchema)
    .nullish()
    .transform((v) => v ?? []),
});

export const HubPairingSchema = z.object({
  code: z.string(),
  expiresAt: z.string(),
  path: z.string(),
});
export type HubPairing = z.infer<typeof HubPairingSchema>;

export const HubPairingExchangeSchema = z.object({
  token: z.string().min(1),
  device: HubDeviceSchema,
});

// The slice of a member's GET /api/v1/state the phone's needs-attention
// list reads through the hub proxy (the rest of the snapshot is ignored).
export const HubAttentionStateSchema = z.object({
  inputRequired: z
    .array(InputRequiredEntrySchema)
    .nullish()
    .transform((v) => v ?? []),
  recentFailures: z
    .array(FailureRowSchema)
    .nullish()
    .transform((v) => v ?? []),
});
export type HubAttentionState = z.infer<typeof HubAttentionStateSchema>;

// #251 — New task and saved task templates. Fetched on demand.
export const TaskTemplateSchema = z.object({
  name: z.string(),
  title: z.string(),
  description: z.string().optional(),
  instructions: z.string().optional(),
  profile: z.string().optional(),
  playbook: z.string().optional(),
  backend: z.string().optional(),
  baseBranch: z.string().optional(),
  // "Create and plan" is the template's main action.
  plan: z.boolean().optional(),
  vars: stringList,
});
export type TaskTemplate = z.infer<typeof TaskTemplateSchema>;

export const TaskTemplatesResponseSchema = z.object({
  localTasks: z.boolean().default(false),
  // A planner is configured ("Create and plan" can draft), and
  // agent.new_task_plan_first makes it New task's main action.
  planner: z.boolean().default(false),
  planFirst: z.boolean().default(false),
  templates: z
    .array(TaskTemplateSchema)
    .nullish()
    .transform((v) => v ?? []),
  problems: z
    .array(z.object({ path: z.string(), message: z.string() }))
    .nullish()
    .transform((v) => v ?? []),
});
export type TaskTemplatesResponse = z.infer<typeof TaskTemplatesResponseSchema>;

/** The body of POST /api/v1/tasks. */
export const TaskCreateRequestSchema = z.object({
  title: z.string(),
  instructions: z.string(),
  profile: z.string().optional(),
  backend: z.string().optional(),
  playbook: z.string().optional(),
  baseBranch: z.string().optional(),
  where: z.enum(['local', 'tracker']),
  start: z.boolean(),
  // "Create and plan": the task waits for an approved plan (in the first
  // backlog state when there is one); drafting starts now.
  plan: z.boolean().optional(),
  // Ids of files uploaded with POST /api/v1/attachments.
  attachments: z.array(z.string()).optional(),
});
export type TaskCreateRequest = z.infer<typeof TaskCreateRequestSchema>;

export const TaskCreateResultSchema = z.object({
  identifier: z.string(),
  title: z.string(),
  state: z.string(),
  url: z.string().optional(),
  local: z.boolean(),
  started: z.boolean(),
  // "Create and plan": the draft started, or why it did not.
  planning: z.boolean().optional(),
  planError: z.string().optional(),
  attachments: z.number().optional(),
  // A write after the create failed (a project board's status): the task
  // exists, but it is not dispatched until that is fixed.
  warning: z.string().optional(),
});
export type TaskCreateResult = z.infer<typeof TaskCreateResultSchema>;

/**
 * A file attached to a task or a plan round (internal/attachments):
 * POST /api/v1/attachments answers one; GET .../issues/{id}/attachments
 * lists an issue's. `file` is set once claimed into an issue.
 */
export const AttachmentSchema = z.object({
  id: z.string(),
  name: z.string(),
  file: z.string().optional(),
  type: z.string(),
  size: z.number(),
  sha256: z.string().optional(),
  createdAt: z.string().optional(),
});
export type Attachment = z.infer<typeof AttachmentSchema>;

export const AttachmentsResponseSchema = z.object({
  attachments: z
    .array(AttachmentSchema)
    .nullish()
    .transform((v) => v ?? []),
});

// Plan & review companion — GET /api/v1/issues/{identifier}/plan: the
// issue's plan (drafting | draft | failed | approved; an unknown status is
// kept as a string). Optional lists become [] so views never null-check.
const planList = <T extends z.ZodType>(item: T) =>
  z
    .array(item)
    .nullish()
    .transform((v) => v ?? []);

/**
 * A failure-hotspot row (GET /api/v1/repo/hotspots) that a plan step's
 * files fall on: the file's own row, else its folder's row (a path ending
 * in "/"), never a folder further up, with that row's counts and issues.
 * `files` are the step's files on the row.
 */
export const PlanHotspotMatchSchema = z.object({
  path: z.string(),
  files: planList(z.string()),
  failed: z.number(),
  stalled: z.number(),
  changeRequests: z.number(),
  inputRequests: z.number(),
  reverted: z.number(),
  total: z.number(),
  issues: planList(z.string()),
});
export type PlanHotspotMatch = z.infer<typeof PlanHotspotMatchSchema>;

export const PlanStepSchema = z.object({
  id: z.string(),
  title: z.string(),
  detail: z.string().optional(),
  files: planList(z.string()),
  size: z.string().optional(), // S | M | L
  shared: z.boolean().optional(),
  dependsOn: planList(z.string()), // earlier steps that must land first
  hotspots: planList(PlanHotspotMatchSchema), // [] when the step matches none
});
export type PlanStep = z.infer<typeof PlanStepSchema>;

/** The sub-issue a step became when the plan was split. */
export const PlanChildSchema = z.object({
  stepId: z.string(),
  issueId: z.string().optional(),
  identifier: z.string(),
  url: z.string().optional(),
});
export type PlanChild = z.infer<typeof PlanChildSchema>;

export const PlanFlowNodeSchema = z.object({
  id: z.string(),
  label: z.string(),
  status: z.string().optional(), // new | changed | unchanged | external
});
export type PlanFlowNode = z.infer<typeof PlanFlowNodeSchema>;

export const PlanFlowEdgeSchema = z.object({
  from: z.string(),
  to: z.string(),
  label: z.string().optional(),
  new: z.boolean().optional(),
});
export type PlanFlowEdge = z.infer<typeof PlanFlowEdgeSchema>;

export const PlanQuestionSchema = z.object({
  id: z.string(),
  text: z.string(),
  options: planList(z.string()),
  recommended: z.number().int().nonnegative().optional(),
});
export type PlanQuestion = z.infer<typeof PlanQuestionSchema>;

/** A file the operator attached in the planning conversation. */
export const PlanAttachmentRefSchema = z.object({
  id: z.string(),
  name: z.string(),
  file: z.string(),
  type: z.string(),
  size: z.number(),
});
export type PlanAttachmentRef = z.infer<typeof PlanAttachmentRefSchema>;

/**
 * One exchange of the planning conversation: what the planner said and
 * asked in a revision, and how the operator answered before the next.
 */
export const PlanRoundSchema = z.object({
  revision: z.number(),
  reply: z.string().optional(),
  summary: z.string().optional(),
  questions: planList(PlanQuestionSchema),
  answers: z.record(z.string(), z.string()).optional(),
  message: z.string().optional(),
  attachments: planList(PlanAttachmentRefSchema),
  at: z.string().optional(),
  // Where the operator answered (#409): "slack" or "tracker"; absent for
  // the dashboard, the CLI and the API.
  via: z.string().optional(),
});
export type PlanRound = z.infer<typeof PlanRoundSchema>;

export const PlanSchema = z.object({
  version: z.number().optional(),
  identifier: z.string(),
  status: z.string(), // drafting | draft | failed | approved | split
  revision: z.number().optional(),
  createdAt: z.string().optional(),
  updatedAt: z.string().optional(),
  draftedBy: z.string().optional(),
  baseCommit: z.string().optional(),
  grounded: z.boolean().optional(),
  note: z.string().optional(),
  // Files attached with the first draft's guidance; the conversation's
  // earlier rounds; what the planner said to the latest one.
  attachments: planList(PlanAttachmentRefSchema),
  rounds: planList(PlanRoundSchema),
  reply: z.string().optional(),
  summary: z.string().optional(),
  steps: planList(PlanStepSchema),
  flow: z
    .object({ nodes: planList(PlanFlowNodeSchema), edges: planList(PlanFlowEdgeSchema) })
    .optional(),
  questions: planList(PlanQuestionSchema),
  assumptions: planList(z.string()),
  risks: planList(z.string()),
  checks: planList(z.string()),
  answers: z.record(z.string(), z.string()).optional(),
  approvedAt: z.string().optional(),
  children: planList(PlanChildSchema),
  error: z.string().optional(),
  tokens: z.object({ input: z.number().optional(), output: z.number().optional() }).optional(),
  // The failure-hotspots result the steps were matched against: "ready", or
  // "pending" before the first result (no step has matches then). Absent
  // when the daemon serves no hotspots (or predates them).
  hotspots: z.object({ status: z.string(), generatedAt: z.string().optional() }).optional(),
});
export type Plan = z.infer<typeof PlanSchema>;

// POST /api/v1/issues/{identifier}/plan/approve
export const PlanApproveResultSchema = z.object({
  plan: PlanSchema,
  queuedAt: z.string().optional(),
  movedTo: z.string().optional(),
});
export type PlanApproveResult = z.infer<typeof PlanApproveResultSchema>;

// POST /api/v1/issues/{identifier}/plan/split
export const PlanSplitResultSchema = z.object({ plan: PlanSchema });

// #213 — GET /api/v1/feed?since=: the event feed. Crew mode's Floor reads it
// to animate what happened (choreographer.ts). Payloads are small, structured
// and never carry agent output, a question or a reply; unknown kinds and
// fields pass through untouched so a newer daemon does not fail the parse.
// #375 — the fields read by name are typed; a malformed one is dropped, never
// a failed page. `identifiers` lists the issues a halt stopped (halted).
export const FeedPayloadSchema = z.looseObject({
  identifiers: z.array(z.string()).optional().catch(undefined),
});
export type FeedPayload = z.infer<typeof FeedPayloadSchema>;

export const FeedEventSchema = z.object({
  seq: z.number(),
  ts: z.string(),
  kind: z.string(),
  identifier: z.string().optional().default(''),
  payload: FeedPayloadSchema.nullish().transform((v): FeedPayload => v ?? {}),
});
export type FeedEvent = z.infer<typeof FeedEventSchema>;

export const FeedPageSchema = z.object({
  events: z
    .array(FeedEventSchema)
    .nullish()
    .transform((v) => v ?? []),
  nextSeq: z.number(),
  headSeq: z.number(),
  oldestSeq: z.number().optional(),
  truncated: z.boolean().optional().default(false),
  hasMore: z.boolean().optional().default(false),
});
export type FeedPage = z.infer<typeof FeedPageSchema>;
