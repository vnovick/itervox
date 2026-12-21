// Video for site/src/content/docs/guides/github-issues.mdx and the landing
// page's See it work: Itervox works from the tracker you already have. The
// dashboard names the source (GitHub, acme/shop), the board's columns are
// the tracker's own states, an issue in Todo (an active state) is picked
// up and moves on, its detail links back to the tracker, and when the run
// is done the issue sits in In Review with its pull request. Generic data
// only (fixtures/studio.ts); nothing talks to GitHub.

import { expect } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData, runContext } from './fixtures/issue';
import { makeIssue, makeRunningIssue } from '../../src/test/fixtures/issues';
import { makeHistoryRow, makeRunningRow } from '../../src/test/fixtures/snapshots';

const ID = 'DEMO-17';
const TITLE = 'Email receipt after payment';
const URL = 'https://example.com/acme/shop/issues/17';
const PR = 'https://example.com/acme/shop/pull/41';

const live = new Live({ snapshot: studioSnapshot(), issues: ISSUES, logs: {} });

/** The tracker's issue with `over` applied, in place in the issue list. */
function setIssue(make: () => ReturnType<typeof makeIssue>) {
  live.update((sc) => ({
    ...sc,
    issues: sc.issues.map((i) => (i.identifier === ID ? make() : i)),
  }));
}

function pickedUp() {
  setIssue(() =>
    makeRunningIssue({
      identifier: ID,
      title: TITLE,
      state: 'In Progress',
      agentProfile: 'coder',
      agentBackend: 'claude',
      labels: ['payments'],
      url: URL,
      description: 'Send the receipt by email once the payment succeeds.',
      lastMessage: 'Reading the payment webhook handler.',
    }),
  );
  live.snapshot({
    running: [
      ...runningRows(),
      makeRunningRow({
        identifier: ID,
        state: 'In Progress',
        backend: 'claude',
        sessionId: 'sess-demo-17',
        lastEvent: 'tool_use:Read',
        lastEventAt: ago(0.05),
        startedAt: ago(0.1),
        elapsedMs: 4_000,
        turnCount: 1,
        tokens: 6_100,
      }),
    ],
  });
}

function done() {
  setIssue(() =>
    makeIssue({
      identifier: ID,
      title: TITLE,
      state: 'In Review',
      labels: ['payments'],
      url: URL,
      description: 'Send the receipt by email once the payment succeeds.',
    }),
  );
  live.snapshot({
    running: runningRows(),
    history: [
      ...(live.scenario.snapshot.history ?? []),
      makeHistoryRow({
        identifier: ID,
        title: TITLE,
        status: 'succeeded',
        backend: 'claude',
        sessionId: 'sess-demo-17',
        startedAt: ago(14),
        finishedAt: ago(0.1),
        elapsedMs: 14 * 60_000,
        prUrl: PR,
      }),
    ],
  });
}

defineGuideVideo('github-issues', {
  slug: 'your-tracker-as-it-is',
  title: 'Your tracker, as it is',
  caption:
    'Itervox reads the issues in your tracker’s active states, runs an agent on one, and moves it to In Review with its pull request.',
  targetGuide: 'site/src/content/docs/guides/github-issues.mdx',
  targetSection: 'Run Itervox and hand it an issue',
  crew: true,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    live.restart();
    live.install(api);
    installIssueData(api, {
      [ID]: {
        context: () =>
          runContext(ID, {
            currentStep: 'Reading the payment webhook handler.',
            lastToolCall: { name: 'Read', target: 'src/payments/webhook.ts', at: ago(0) },
            toolCalls: 3,
            turnCount: 1,
            totalTokens: 6_100,
          }),
      },
    });
  },
  ready: (p) => expect(p.getByTestId('project-selector')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const source = p.getByTestId('project-selector');
    const board = p.getByRole('region', { name: 'Issues' });
    const card = board.getByText(TITLE).first();

    await v.say(
      'Itervox works from the tracker you have',
      'GitHub Issues here; Linear and Markdown files work the same way',
      {
        numbered: false,
      },
    );
    await v.zoom(source, { max: 1.8 });
    await v.hold(2600);
    await v.unzoom();

    await v.say(
      'Your issues, in your tracker’s own states',
      'Nothing to import: it reads them where they are',
    );
    await v.reveal(board);
    await v.highlight(board, 2400);

    await v.say(
      'An issue in Todo is picked up',
      'Todo is an active state, so an agent starts on it',
    );
    await v.highlight(card, 1400);
    pickedUp();
    await v.hold(1600);
    if (v.crew) {
      await v.say('A new agent takes a desk', 'Crew mode: every run is a person on the Floor');
      await v.reveal(v.sessions());
      await v.hold(2600);
      await v.reveal(board);
    }
    await v.highlight(board.getByText(TITLE).first(), 1800);
    v.poster();

    await v.say('It is your tracker’s issue', 'View in tracker opens it on GitHub');
    await v.click(board.getByText(TITLE).first(), { after: 1200 });
    const panel = p.getByRole('dialog');
    await v.highlight(panel.getByText('View in tracker →'), 2200);
    await v.click(panel.getByRole('button', { name: 'Close' }).first(), { after: 700 });

    await v.say('Done: the issue moves to In Review', 'with the pull request the agent opened');
    done();
    await v.hold(1400);
    await v.reveal(board);
    await v.highlight(board.getByText(TITLE).first(), 2600);
    await v.say('Your tracker stays the source of truth', '', { numbered: false, hold: 1800 });
  },
});
