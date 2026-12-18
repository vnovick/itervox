import type { z } from 'zod';
import {
  BACKEND_BINARIES,
  backendForBinary,
  isAgentBackend,
  type AgentBackend,
} from '../../lib/backends';
import type { AllowedAgentActionSchema, ProfileDef } from '../../types/schemas';

export type SupportedBackend = AgentBackend;
export type AllowedAgentAction = z.infer<typeof AllowedAgentActionSchema>;

export interface AllowedAgentActionOption {
  id: AllowedAgentAction;
  label: string;
  description: string;
}

export interface ModelOption {
  id: string;
  label: string;
}

export interface ProfileCommandDraft {
  backend: SupportedBackend;
  model: string;
  command: string;
  prompt: string;
  soul: string;
  instructions: string;
  soulFile: string;
  instructionsFile: string;
  enabled: boolean;
  allowedActions: AllowedAgentAction[];
  createIssueState: string;
}

export const AGENT_ACTION_OPTIONS = [
  {
    id: 'comment',
    label: 'Comment on current issue',
    description: 'Post a tracker comment on the issue this agent is already handling.',
  },
  {
    id: 'comment_pr',
    label: 'Post structured review',
    description:
      'Post a structured review comment with file/line/severity findings on the issue. (v1: comments land on the tracker issue, not the GitHub PR — true PR-API integration is deferred.) Distinct scope from "Comment" so reviewer profiles can be granted only this without freeform-comment access.',
  },
  {
    id: 'create_issue',
    label: 'Create follow-up issue',
    description: 'Open a new issue in the profile’s configured tracker column/state.',
  },
  {
    id: 'memory_search',
    label: 'Search memory',
    description:
      'Search Itervox memory mid-run (read-only) for facts, preferences, decisions and lessons beyond the memory block in the prompt.',
  },
  {
    id: 'merge_pr',
    label: 'Merge PR',
    description:
      'Merge a pull request through the daemon-guarded gate (required checks + block labels).',
  },
  {
    id: 'move_state',
    label: 'Move current issue state',
    description: 'Transition the current issue to another tracker state through the daemon.',
  },
  {
    id: 'provide_input',
    label: 'Provide input to blocked run',
    description: 'Answer an input-required prompt and resume the blocked run through the daemon.',
  },
  {
    id: 'research',
    label: 'Research related work',
    description:
      'Search and read this project’s other issues, plans, handoffs, pull requests, memory and answered questions mid-run (read-only). Results go only to this agent, as untrusted data.',
  },
  {
    id: 'suggest_input',
    label: 'Draft an answer',
    description:
      'Attach a drafted answer to a waiting question. A person sends it, edits it or writes their own; a draft never answers or resumes anything.',
  },
] satisfies AllowedAgentActionOption[];

function supportedActionIds(supportedActions?: readonly string[] | null): AllowedAgentAction[] {
  if (!supportedActions?.length) return AGENT_ACTION_OPTIONS.map((option) => option.id);
  const requested = new Set(supportedActions.map((action) => action.trim()).filter(Boolean));
  return AGENT_ACTION_OPTIONS.filter((option) => requested.has(option.id)).map(
    (option) => option.id,
  );
}

export function agentActionOptionsFor(
  supportedActions?: readonly string[] | null,
): AllowedAgentActionOption[] {
  const supported = new Set(supportedActionIds(supportedActions));
  return AGENT_ACTION_OPTIONS.filter((option) => supported.has(option.id));
}

export const CLAUDE_MODELS = [
  { id: 'claude-haiku-4-5-20251001', label: 'Haiku 4.5 - Fast, cost-effective' },
  { id: 'claude-sonnet-4-5-20251001', label: 'Sonnet 4.5 - Previous gen balanced' },
  { id: 'claude-sonnet-4-6', label: 'Sonnet 4.6 - Balanced' },
  { id: 'claude-opus-4-5-20251001', label: 'Opus 4.5 - Previous gen powerful' },
  { id: 'claude-opus-4-6', label: 'Opus 4.6 - Most powerful' },
] satisfies ModelOption[];

export const CODEX_MODELS = [
  { id: 'gpt-5.3-codex', label: 'GPT-5.3-Codex - Frontier coding' },
  { id: 'gpt-5.2-codex', label: 'GPT-5.2-Codex - Long-horizon agentic coding' },
  { id: 'gpt-5.1-codex-max', label: 'GPT-5.1-Codex Max - Deep reasoning' },
  { id: 'gpt-5.1-codex', label: 'GPT-5.1-Codex - Balanced' },
  { id: 'gpt-5.1-codex-mini', label: 'GPT-5.1-Codex Mini - Faster, cheaper' },
  { id: 'gpt-5-codex', label: 'GPT-5-Codex - Stable baseline' },
  { id: 'codex-mini-latest', label: 'codex-mini-latest - Deprecated compatibility alias' },
] satisfies ModelOption[];

export function normalizeBackend(backend: string | undefined | null): SupportedBackend {
  return isAgentBackend(backend) ? backend : 'claude';
}

export function normalizeAllowedActions(
  actions: string[] | undefined | null,
  supportedActions?: readonly string[] | null,
): AllowedAgentAction[] {
  if (!actions?.length) return [];
  const requested = new Set(actions.map((action) => action.trim()).filter(Boolean));
  const supported = new Set(supportedActionIds(supportedActions));
  return AGENT_ACTION_OPTIONS.filter(
    (option) => supported.has(option.id) && requested.has(option.id),
  ).map((option) => option.id);
}

export function inferBackendFromCommand(cmd: string | undefined | null): SupportedBackend | null {
  return backendForBinary(baseName(executableToken(cmd)));
}

export function commandToBackend(
  cmd: string | undefined | null,
  explicitBackend?: string,
): SupportedBackend {
  if (explicitBackend) return normalizeBackend(explicitBackend);
  return inferBackendFromCommand(cmd) ?? 'claude';
}

export function modelsForBackend(
  backend: SupportedBackend,
  dynamicModels?: Record<string, ModelOption[]>,
): ModelOption[] {
  if (dynamicModels?.[backend]?.length) {
    return dynamicModels[backend];
  }
  switch (backend) {
    case 'claude':
      return CLAUDE_MODELS;
    case 'codex':
      return CODEX_MODELS;
    default:
      // OpenCode's, Cursor's and omp's catalogs depend on the user's own
      // setup (agent.available_models, `itervox models refresh --backend
      // opencode|omp`); custom commands pick their own model.
      return [];
  }
}

export function commandToModel(cmd: string | undefined | null): string {
  if (!cmd) return '';
  const match = cmd.match(/(?:^|\s)--model\s+(\S+)/);
  return match ? match[1] : '';
}

/**
 * The command for a backend's CLI with an optional --model: `opencode
 * --model provider/model`, `cursor-agent --model gpt-5`. Custom has no CLI
 * of its own, so its command is empty until the operator writes one.
 */
export function buildCanonicalCommand(backend: SupportedBackend, model: string): string {
  const binary = BACKEND_BINARIES[backend];
  if (binary === '') return '';
  const trimmed = model.trim();
  return trimmed ? `${binary} --model ${trimmed}` : binary;
}

export function normalizeCommandForSave(
  command: string | undefined | null,
  backend: SupportedBackend,
): string {
  const trimmed = command?.trim() ?? '';
  return trimmed || buildCanonicalCommand(backend, '');
}

export function isSimpleBackendCommand(
  command: string | undefined | null,
  backend: SupportedBackend,
): boolean {
  const trimmed = command?.trim() ?? '';
  if (!trimmed) return true;
  const fields = trimmed.split(/\s+/);
  if (fields.length === 1) {
    return inferBackendFromCommand(fields[0]) === backend;
  }
  if (fields.length === 3 && fields[1] === '--model') {
    return inferBackendFromCommand(fields[0]) === backend;
  }
  return false;
}

export function applyBackendSelection(
  command: string,
  currentBackend: SupportedBackend,
  nextBackend: SupportedBackend,
): { command: string; model: string } {
  const trimmed = command.trim();
  if (!trimmed || isSimpleBackendCommand(trimmed, currentBackend)) {
    return { command: buildCanonicalCommand(nextBackend, ''), model: '' };
  }
  return { command: trimmed, model: commandToModel(trimmed) };
}

export function applyModelSelection(
  command: string,
  backend: SupportedBackend,
  model: string,
): string {
  const trimmed = command.trim();
  if (!trimmed || isSimpleBackendCommand(trimmed, backend)) {
    return buildCanonicalCommand(backend, model);
  }
  return updateModelFlag(trimmed, model);
}

export function modelLabel(backend: SupportedBackend, modelId: string): string {
  return modelsForBackend(backend).find((m) => m.id === modelId)?.label ?? modelId;
}

export function draftFromProfileDef(def: ProfileDef): ProfileCommandDraft {
  const backend = commandToBackend(def.command, def.backend);
  const instructions = def.instructions ?? def.prompt ?? '';
  return {
    backend,
    model: commandToModel(def.command),
    command: normalizeCommandForSave(def.command, backend),
    prompt: instructions,
    soul: def.soul ?? '',
    instructions,
    soulFile: def.soulFile ?? '',
    instructionsFile: def.instructionsFile ?? '',
    enabled: def.enabled ?? true,
    allowedActions: normalizeAllowedActions(def.allowedActions),
    createIssueState: def.createIssueState ?? '',
  };
}

function updateModelFlag(command: string, model: string): string {
  const trimmed = model.trim();
  const pattern = /(^|\s)--model\s+\S+/;
  if (trimmed === '') {
    return command.replace(pattern, '').replace(/\s+/g, ' ').trim();
  }
  if (pattern.test(command)) {
    return command.replace(pattern, `$1--model ${trimmed}`);
  }
  return `${command} --model ${trimmed}`.trim();
}

function executableToken(cmd: string | undefined | null): string {
  const fields = (cmd ?? '').trim().split(/\s+/).filter(Boolean);
  let idx = 0;
  while (idx < fields.length && isEnvAssignment(fields[idx])) {
    idx += 1;
  }
  if (idx < fields.length && baseName(fields[idx]) === 'env') {
    idx += 1;
    while (idx < fields.length) {
      const token = fields[idx];
      if (isEnvAssignment(token) || token.startsWith('-')) {
        idx += 1;
        continue;
      }
      return token;
    }
    return '';
  }
  return fields[idx] ?? '';
}

function baseName(token: string): string {
  if (!token) return '';
  return token.split(/[\\/]/).pop() ?? token;
}

function isEnvAssignment(token: string): boolean {
  return /^[A-Za-z_][A-Za-z0-9_]*=/.test(token);
}
