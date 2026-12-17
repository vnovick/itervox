// Video for site/src/content/docs/guides/local-issues.mdx: with the local
// tracker, New task writes an issue file (ITX-8) that lands on the board,
// and a comment posted from the dashboard goes into the file.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { Live, ago, json } from './fixtures/studio';
import { localMocks, localScenario } from '../guide-shots/fixtures/trackers';
import { makeIssue } from '../../src/test/fixtures/issues';

const ID = 'ITX-8';
const TITLE = 'Add a --since flag to the log command';
const BODY = 'Only show entries newer than the given date, e.g. --since 2026-12-01.';
const COMMENT = 'Accept relative dates too: --since 7d.';

const live = new Live(localScenario);
let comments: { author: string; body: string; createdAt: string }[] = [];

function created() {
  return makeIssue({
    identifier: ID,
    title: TITLE,
    state: 'Todo',
    url: '',
    labels: [],
    description: BODY,
    comments,
  });
}

defineGuideVideo('local-issues', {
  slug: 'create-a-local-issue',
  title: 'Create a local issue',
  caption:
    'With the local tracker, New task writes an issue file in .itervox/issues/: it shows on the board at once, and a comment posted from the dashboard is written to the file.',
  targetGuide: 'site/src/content/docs/guides/local-issues.mdx',
  targetSection: 'Working with the files',
  readme: false,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    live.install(api);
    localMocks(api);
    api.override(/\/api\/v1\/tasks$/, async (route: Route) => {
      live.update((s) => ({ ...s, issues: [...s.issues, created()] }));
      await route.fulfill(
        json({ identifier: ID, title: TITLE, state: 'Todo', local: true, started: false }),
      );
    });
    api.override(new RegExp(`/api/v1/issues/${ID}/comment$`), async (route: Route) => {
      comments = [{ author: 'dev', body: COMMENT, createdAt: ago(0) }];
      live.update((s) => ({
        ...s,
        issues: s.issues.map((i) => (i.identifier === ID ? created() : i)),
      }));
      await route.fulfill(json({ ok: true }));
    });
  },
  ready: (p) => expect(p.getByRole('region', { name: 'Issues' }).getByText('ITX-4')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    const board = p.getByRole('region', { name: 'Issues' });
    await v.say('A board of issue files', 'Each card is a Markdown file in .itervox/issues/', {
      numbered: false,
      hold: 600,
    });
    await v.reveal(board);
    await v.hold(1600);

    await v.say('Open New task');
    await v.click(p.getByRole('button', { name: /New task/ }).first(), { after: 800 });
    const form = p.getByRole('form', { name: 'New task' });
    await v.say('Say what you want done');
    await v.type(form.getByRole('textbox').first(), TITLE);
    await v.type(form.locator('textarea').first(), BODY, { delay: 26 });
    await v.say('Create it as a local issue', 'No tracker account needed');
    await v.highlight(form.getByRole('radio', { name: /Local issue/ }).locator('..'), 1400);

    await v.click(form.getByRole('button', { name: 'Create', exact: true }), { after: 600 });
    const card = board.getByRole('button', { name: TITLE });
    await expect(card).toBeVisible();
    await v.say('It is on the board', `.itervox/issues/${ID}.md, in Todo`);
    await v.reveal(card);
    await v.highlight(
      board.locator('.issue-card').filter({ has: p.getByRole('button', { name: TITLE }) }),
      2200,
    );

    await v.say('Comment from the dashboard', 'Written under the file’s ## Comments');
    await v.click(card, { after: 1200 });
    const panel = p.getByRole('dialog', { name: ID });
    const box = panel.getByRole('textbox', { name: 'Post a comment' });
    await v.reveal(box);
    await v.type(box, COMMENT);
    await v.click(panel.getByRole('button', { name: 'Post comment' }), { after: 400 });
    await expect(panel.getByText(COMMENT).first()).toBeVisible();
    await v.highlight(panel.getByText(COMMENT).first(), 2000);
    v.poster();
    await v.hold(1200);
  },
});
