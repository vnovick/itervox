// Cross-review guide (site/src/content/docs/guides/cross-review.mdx): the
// profiles the cross-review preset writes (an implementer on Claude, a
// reviewer on each backend) with reviewer-codex as the reviewer profile and
// auto-review on, as the Agents page's Code Review Agent card shows them.

import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES } from '../../guide-videos/fixtures/studio';
import { makeProfileDef } from '../../../src/test/fixtures/snapshots';
import { agentsSnapshot } from './agents';

function profile(name: string, command: string, backend: string, instructions: string) {
  return makeProfileDef({
    command,
    backend,
    prompt: instructions,
    instructions,
    soulFile: `.itervox/agents/${name}/SOUL.md`,
    instructionsFile: `.itervox/agents/${name}/INSTRUCTIONS.md`,
    allowedActions: ['comment', 'comment_pr'],
  });
}

const PROFILES = {
  implementer: profile(
    'implementer',
    'claude',
    'claude',
    'Implement the issue. Keep the change small and tested.',
  ),
  reviewer: profile(
    'reviewer',
    'claude',
    'claude',
    'Review the change read-only and write your verdict.',
  ),
  'reviewer-codex': profile(
    'reviewer-codex',
    'codex',
    'codex',
    'Review the change read-only and write your verdict.',
  ),
};

export const crossReviewAgentsScenario: Scenario = {
  snapshot: agentsSnapshot({
    availableProfiles: Object.keys(PROFILES),
    profileDefs: PROFILES,
    reviewerProfile: 'reviewer-codex',
    autoReview: true,
  }),
  issues: ISSUES,
  logs: {},
};
