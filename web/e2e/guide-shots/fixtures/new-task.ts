// The new-task guide: acme/shop on GitHub with one saved task template
// (`upgrade`, two placeholders) and a local task, TASK-3, whose custom
// instructions are still editable (it has not started).

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { makeIssue } from '../../../src/test/fixtures/issues';
import { ISSUES, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { installIssueData } from '../../guide-videos/fixtures/issue';
import { fixed } from './common';

export const TASK = 'TASK-3';

const INSTRUCTIONS = [
  'Upgrade lodash to 4.17.21. Run the full test suite and fix',
  'every failure the upgrade causes. Do not change unrelated code.',
].join('\n');

const task = makeIssue({
  identifier: TASK,
  title: 'Upgrade lodash to 4.17.21',
  state: 'Todo',
  description: '', // a local task starts with an empty description
  url: '',
  labels: [],
  task: { instructions: INSTRUCTIONS, baseBranch: 'main', local: true, started: false },
});

export const scenario: Scenario = {
  snapshot: studioSnapshot({}),
  issues: [...ISSUES, task],
  logs: {},
};

/** The saved template and the issue detail's panels. */
export function mocks(api: MockApiHandle): void {
  // Before installIssueData: the first matching override answers.
  fixed(api, /\/api\/v1\/task-templates$/, {
    localTasks: true,
    templates: [
      {
        name: 'upgrade',
        title: 'Upgrade {{package}} to {{version}}',
        description: 'Bump one dependency and fix what breaks.',
        instructions: [
          'Upgrade {{package}} to {{version}}. Run the full test suite and fix',
          'every failure the upgrade causes. Do not change unrelated code.',
        ].join('\n'),
        profile: 'coder',
        backend: 'claude',
        baseBranch: 'main',
        vars: ['package', 'version'],
      },
    ],
  });
  installIssueData(api, {});
}
