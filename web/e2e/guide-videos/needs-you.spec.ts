// Video for site/src/content/docs/guides/needs-you.mdx: the Needs you lane
// on the dashboard. An agent's question is answered and a held command is
// approved; each row leaves when the daemon's next update drops it.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, json, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData } from './fixtures/issue';
import { makeInputRequiredRow } from '../../src/test/fixtures/snapshots';
import type { StateSnapshot } from '../../src/types/schemas';

const QUESTION = 'Should the discount apply before or after tax?';
const APPROVAL = 'Run `pnpm db:migrate` against the staging database?';

const waiting = {
  'DEMO-12': {
    needs: {
      kind: 'question',
      identifier: 'DEMO-12',
      title: 'Add a discount code field to checkout',
      sessionId: 'sess-demo-12',
      summary: QUESTION,
      waitingSince: ago(14),
    },
    input: makeInputRequiredRow({
      identifier: 'DEMO-12',
      sessionId: 'sess-demo-12',
      context: QUESTION,
      backend: 'claude',
      profile: 'coder',
      queuedAt: ago(14),
    }),
  },
  'DEMO-15': {
    needs: {
      kind: 'approval',
      identifier: 'DEMO-15',
      title: 'Paginate the orders list',
      sessionId: 'sess-demo-15',
      summary: APPROVAL,
      waitingSince: ago(6),
    },
    input: makeInputRequiredRow({
      identifier: 'DEMO-15',
      sessionId: 'sess-demo-15',
      context: APPROVAL,
      backend: 'codex',
      profile: 'coder',
      queuedAt: ago(6),
      guardrailApproval: true,
    }),
  },
};
type Id = keyof typeof waiting;
const WAITING: readonly Id[] = ['DEMO-12', 'DEMO-15'];
const open = new Set<Id>(WAITING);

function blocked(): Partial<StateSnapshot> {
  const ids = [...open];
  return {
    needsYou: ids.map((id) => waiting[id].needs) as StateSnapshot['needsYou'],
    inputRequired: ids.map((id) => waiting[id].input),
    running: runningRows().filter((r) => !open.has(r.identifier as Id)),
  };
}

const live = new Live({
  snapshot: studioSnapshot({ inlineInput: false, ...blocked() } as never),
  issues: ISSUES.map((i) =>
    i.identifier in waiting ? { ...i, orchestratorState: 'input_required' as const } : i,
  ),
  logs: {},
});

defineGuideVideo('needs-you', {
  slug: 'answer-and-approve',
  title: 'Needs you: answer and approve',
  caption:
    'The Needs you lane lists every agent waiting on a person; answer a question and approve a held command from the dashboard.',
  targetGuide: 'site/src/content/docs/guides/needs-you.mdx',
  targetSection: 'Approve or reject a held command or push',
  crew: true,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    // Each take starts with both agents waiting (a crew take follows the plain one).
    open.clear();
    for (const id of WAITING) open.add(id);
    live.restart();
    live.install(api);
    installIssueData(api, {});
    api.override(/\/api\/v1\/issues\/[^/]+\/provide-input$/, async (route: Route) => {
      const id = decodeURIComponent(new URL(route.request().url()).pathname.split('/')[4]) as Id;
      await route.fulfill(json({ ok: true }));
      // The daemon resumes the run; its next update drops the row.
      setTimeout(() => {
        open.delete(id);
        live.update((sc) => ({
          ...sc,
          issues: sc.issues.map((i) =>
            i.identifier === id ? { ...i, orchestratorState: 'running' as const } : i,
          ),
        }));
        live.snapshot(blocked());
      }, 900);
    });
  },
  ready: (p) => expect(p.getByTestId('needs-you-lane')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const lane = p.getByTestId('needs-you-lane');
    await v.say(
      'Needs you: agents blocked on a person',
      'Top of the dashboard, longest wait first',
      {
        numbered: false,
      },
    );
    await v.zoom(lane, { max: 1.5 });
    v.poster();
    await v.hold(2600);
    await v.unzoom();
    if (v.crew) {
      await v.say('On the Floor they wait at the help desk', 'Crew mode', { numbered: false });
      await v.reveal(v.sessions());
      await v.hold(2800);
      await v.reveal(lane);
    }

    await v.say('A question: answer it', 'The agent resumes with your reply');
    await v.click(p.getByRole('button', { name: 'Answer DEMO-12' }), { after: 700 });
    await v.type(
      p.getByRole('textbox', { name: /Reply to the agent/ }),
      'After tax. Round to the cent, and show the discount as its own line.',
      { delay: 30, after: 600 },
    );
    await v.click(p.getByRole('button', { name: 'Send reply to DEMO-12' }), { after: 400 });
    await expect(p.getByTestId('needs-you-item-DEMO-12')).toBeHidden();
    await v.hold(1200);

    await v.say('An approval: a held command', 'Approve runs it once; Reject turns it down');
    await v.highlight(p.getByTestId('needs-you-item-DEMO-15'), 1800);
    await v.click(p.getByRole('button', { name: 'Approve DEMO-15' }), { after: 400 });
    await expect(lane).toBeHidden();
    await v.say(
      'Nothing waits on you; both agents carry on',
      v.crew ? 'back from the help desk to their desks' : '',
      { numbered: false },
    );
    await v.reveal(v.crew ? v.sessions() : p.getByText('Running Sessions'));
    await v.hold(v.crew ? 3600 : 2800);
  },
});
