// Claude vs Codex debate guide
// (site/src/content/docs/guides/claude-vs-codex-debate.mdx): the three
// comment-only profiles the Agents page's templates create (Planner Claude,
// Planner Codex, Debate Moderator), no automations yet, and an issue that
// carries the planning label.

import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { makeProfileDef } from '../../../src/test/fixtures/snapshots';
import { makeIssue } from '../../../src/test/fixtures/issues';

function planner(name: string, command: string, backend: string, instructions: string) {
  return makeProfileDef({
    command,
    backend,
    prompt: instructions,
    instructions,
    soulFile: `.itervox/agents/${name}/SOUL.md`,
    instructionsFile: `.itervox/agents/${name}/INSTRUCTIONS.md`,
    allowedActions: ['comment'],
  });
}

const PROFILES = {
  'planner-claude': planner(
    'planner-claude',
    'claude --model claude-sonnet-4-6',
    'claude',
    'Comment one plan that starts with ITERVOX PLAN CLAUDE. Do not edit files.',
  ),
  'planner-codex': planner(
    'planner-codex',
    'codex --model gpt-5.3-codex',
    'codex',
    'Comment one plan that starts with ITERVOX PLAN CODEX. Do not edit files.',
  ),
  'debate-moderator': planner(
    'debate-moderator',
    'claude --model claude-opus-4-6',
    'claude',
    'Compare the two marked plans and comment the decision.',
  ),
};

export const debateTemplatesScenario: Scenario = {
  snapshot: studioSnapshot({
    automations: [],
    availableProfiles: Object.keys(PROFILES),
    profileDefs: PROFILES,
  }),
  issues: [
    ...ISSUES,
    makeIssue({
      identifier: 'DEMO-27',
      title: 'Move order totals to integer cents',
      state: 'Todo',
      labels: ['planning'],
      url: 'https://example.com/acme/shop/issues/27',
    }),
  ],
  logs: {},
};
