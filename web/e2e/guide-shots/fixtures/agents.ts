// Shared data for the agent and backend guides (backends, local-models,
// backend-health, agent-permissions, claude-vs-codex-debate): the acme/shop
// project of the guide videos with one profile per backend, and the routes
// the Agents page and the issue detail read.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { makeProfileDef, type MakeSnapshotOverrides } from '../../../src/test/fixtures/snapshots';
import { fixed, quietIssuePanels } from './common';
import { INVENTORY } from './repo';

function profile(
  name: string,
  command: string,
  backend: string,
  instructions: string,
  over: Record<string, unknown> = {},
) {
  return makeProfileDef({
    command,
    backend,
    prompt: instructions,
    instructions,
    soulFile: `.itervox/agents/${name}/SOUL.md`,
    instructionsFile: `.itervox/agents/${name}/INSTRUCTIONS.md`,
    allowedActions: ['comment', 'move_state'],
    ...over,
  });
}

/** One profile per backend. */
export const BACKEND_PROFILES = {
  coder: profile(
    'coder',
    'claude --model claude-sonnet-4-6',
    'claude',
    'Implement the issue. Keep the change small and tested.',
  ),
  'coder-cursor': profile(
    'coder-cursor',
    'cursor-agent --model gpt-5',
    'cursor',
    'Implement the issue with the Cursor CLI.',
  ),
  'coder-mine': profile(
    'coder-mine',
    './scripts/my-agent.sh',
    'custom',
    'Our own agent loop, speaking the itervox agent protocol.',
  ),
  'coder-omp': profile(
    'coder-omp',
    'omp --model anthropic/claude-sonnet-4-5',
    'omp',
    'Implement the issue with Oh My Pi.',
  ),
  'coder-opencode': profile(
    'coder-opencode',
    'opencode --model anthropic/claude-sonnet-4-5',
    'opencode',
    'Implement the issue with OpenCode.',
  ),
  reviewer: profile(
    'reviewer',
    'codex',
    'codex',
    'Review the pull request; comment on bugs and missing tests.',
    { allowedActions: ['comment'] },
  ),
};

export function agentsSnapshot(over: MakeSnapshotOverrides = {}) {
  return studioSnapshot({
    availableProfiles: Object.keys(BACKEND_PROFILES),
    profileDefs: BACKEND_PROFILES,
    availableModels: {
      claude: [
        { id: 'claude-opus-4-6', label: 'Opus 4.6 - Most capable' },
        { id: 'claude-sonnet-4-6', label: 'Sonnet 4.6 - Balanced' },
      ],
      codex: [
        { id: 'gpt-5.3-codex', label: 'GPT-5.3 Codex' },
        { id: 'gpt-5.4', label: 'GPT-5.4' },
      ],
      opencode: [{ id: 'anthropic/claude-sonnet-4-5', label: 'anthropic/claude-sonnet-4-5' }],
    },
    ...over,
  });
}

export const agentsScenario: Scenario = { snapshot: agentsSnapshot(), issues: ISSUES, logs: {} };

/** The routes the Agents page and the issue detail read. */
export function agentsMocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  fixed(api, /\/api\/v1\/skills\/profile-backends$/, {
    default: 'claude',
    profiles: Object.fromEntries(
      Object.entries(BACKEND_PROFILES).map(([name, def]) => [name, def.backend]),
    ),
  });
  fixed(api, /\/api\/v1\/task-templates$/, { localTasks: false, templates: [] });
  fixed(api, /\/api\/v1\/skills\/inventory$/, INVENTORY);
}

/**
 * Hide the sticky top bar, so a region scrolled to the top of the window is
 * not covered by it (the route-mocked event stream closes, so it would also
 * read "Reconnecting…").
 */
export async function hideTopBar(p: import('@playwright/test').Page): Promise<void> {
  await p.addStyleTag({ content: 'header.glass-bar{display:none!important}' });
}
