// Automations guide (site/src/content/docs/guides/automations.mdx): the
// acme/shop project of the guide videos with four rules (a cron QA sweep, an
// input-required helper and two PR-event fixers) and a week of their runs.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES, PROFILES, ago, studioSnapshot } from '../../guide-videos/fixtures/studio';
import {
  makeAutomation,
  makeHistoryRow,
  makeProfileDef,
} from '../../../src/test/fixtures/snapshots';
import { quietIssuePanels } from './common';

const RULES = [
  makeAutomation({
    id: 'qa-sweep',
    profile: 'qa',
    trigger: { type: 'cron', cron: '0 */2 * * 1-5', timezone: 'UTC' },
    instructions: 'Run the QA routine for this issue. Comment a pass/fail report.',
    filter: { matchMode: 'all', states: ['Ready for QA'], limit: 5 },
  }),
  makeAutomation({
    id: 'answer-questions',
    profile: 'input-responder',
    trigger: { type: 'input_required' },
    instructions: 'Answer narrow, low-risk questions so the run can go on.',
    filter: { matchMode: 'all', states: [], inputContextRegex: 'branch|continue|test command' },
    policy: { autoResume: true },
  }),
  makeAutomation({
    id: 'red-checks',
    profile: 'pr-fixer',
    trigger: { type: 'pr_check_completed' },
    instructions:
      '{{ trigger.check_name }} finished {{ trigger.check_conclusion }} on {{ trigger.pr_url }}.\nRead the check log, fix the cause on {{ trigger.pr_branch }} and push. Do not disable or skip the check.',
    filter: {
      matchMode: 'all',
      states: [],
      checkNames: ['CI'],
      conclusions: ['failure', 'timed_out'],
    },
  }),
  makeAutomation({
    id: 'review-findings',
    profile: 'pr-fixer',
    trigger: { type: 'pr_review_submitted' },
    instructions: 'Read the review on {{ trigger.pr_url }}, fix the valid findings and push.',
    filter: { matchMode: 'all', states: [], reviewAuthors: ['greptile-apps[bot]'] },
  }),
];

/** One finished run of `automationId` on `identifier`, `hours` ago. */
function run(
  automationId: string,
  triggerType: string,
  identifier: string,
  hours: number,
  minutes: number,
  status: 'succeeded' | 'failed' = 'succeeded',
) {
  return makeHistoryRow({
    identifier,
    title: ISSUES.find((i) => i.identifier === identifier)?.title ?? 'Order search',
    automationId,
    triggerType,
    status,
    backend: 'claude',
    kind: 'automation',
    sessionId: `sess-${automationId}-${identifier}-${String(hours)}`,
    startedAt: ago(hours * 60 + minutes),
    finishedAt: ago(hours * 60),
    elapsedMs: minutes * 60_000,
  });
}

const HISTORY = [
  run('qa-sweep', 'cron', 'DEMO-9', 2, 4),
  run('qa-sweep', 'cron', 'DEMO-12', 4, 6),
  run('qa-sweep', 'cron', 'DEMO-9', 26, 5, 'failed'),
  run('qa-sweep', 'cron', 'DEMO-15', 50, 3),
  run('qa-sweep', 'cron', 'DEMO-12', 74, 4),
  run('qa-sweep', 'cron', 'DEMO-9', 98, 5),
  run('answer-questions', 'input_required', 'DEMO-12', 1, 1),
  run('answer-questions', 'input_required', 'DEMO-15', 30, 2),
  run('answer-questions', 'input_required', 'DEMO-7', 75, 1),
  run('red-checks', 'pr_check_completed', 'DEMO-7', 3, 9),
  run('red-checks', 'pr_check_completed', 'DEMO-7', 52, 12, 'failed'),
  run('review-findings', 'pr_review_submitted', 'DEMO-15', 6, 8),
];

export const automationsScenario: Scenario = {
  snapshot: studioSnapshot({
    automations: RULES,
    availableProfiles: [...PROFILES.availableProfiles, 'pr-fixer'],
    profileDefs: {
      ...PROFILES.profileDefs,
      'pr-fixer': makeProfileDef({
        command: 'claude',
        backend: 'claude',
        prompt: 'Fix what the check or the review found, on the pull request branch.',
        instructions: 'Fix what the check or the review found, on the pull request branch.',
        soulFile: '.itervox/agents/pr-fixer/SOUL.md',
        instructionsFile: '.itervox/agents/pr-fixer/INSTRUCTIONS.md',
        allowedActions: ['comment', 'comment_pr'],
      }),
    },
    history: HISTORY,
  }),
  issues: ISSUES,
  logs: {},
};

export function automationsMocks(api: MockApiHandle): void {
  quietIssuePanels(api);
}
