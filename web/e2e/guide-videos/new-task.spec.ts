// Video for site/src/content/docs/guides/new-task.mdx: create a task from the
// dashboard, start it, and follow the run in the issue's Now panel and its
// Changes tab.

import { expect, type Route } from '@playwright/test';
import { defineGuideVideo } from './record';
import { ISSUES, Live, ago, json, runningRows, studioSnapshot } from './fixtures/studio';
import { installIssueData, patch, runContext, type ChangedFile } from './fixtures/issue';
import { makeRunningIssue } from '../../src/test/fixtures/issues';
import { makeRunningRow } from '../../src/test/fixtures/snapshots';

const ID = 'DEMO-20';
const TITLE = 'Add a wishlist button to product pages';

const live = new Live({ snapshot: studioSnapshot(), issues: ISSUES, logs: {} });

// What the run is doing; the video moves it on while it records.
let stage = 0;
const STEPS: { step: string; tool: [string, string]; files: ChangedFile[] }[] = [
  {
    step: 'Reading the product page and the wishlist API.',
    tool: ['Read', 'src/pages/ProductPage.tsx'],
    files: [],
  },
  {
    step: 'Adding the wishlist button to the product page.',
    tool: ['Edit', 'src/pages/ProductPage.tsx'],
    files: [{ path: 'src/pages/ProductPage.tsx', status: 'M', additions: 14, deletions: 2 }],
  },
  {
    step: 'Writing a test for the button, then running the tests.',
    tool: ['Bash', 'pnpm test ProductPage'],
    files: [
      { path: 'src/pages/ProductPage.tsx', status: 'M', additions: 14, deletions: 2 },
      { path: 'src/components/WishlistButton.tsx', status: 'A', additions: 31, deletions: 0 },
      { path: 'src/pages/ProductPage.test.tsx', status: 'M', additions: 18, deletions: 0 },
    ],
  },
];

const PATCHES: Record<string, string> = {
  'src/pages/ProductPage.tsx': patch(
    'src/pages/ProductPage.tsx',
    '@@ -12,9 +12,21 @@ export function ProductPage({ product }: Props) {',
    [
      '   return (',
      '     <main className="product">',
      '       <h1>{product.name}</h1>',
      '-      <AddToCart product={product} />',
      '-      <Price value={product.price} />',
      '+      <div className="product-actions">',
      '+        <AddToCart product={product} />',
      '+        <WishlistButton',
      '+          productId={product.id}',
      '+          saved={wishlist.has(product.id)}',
      '+          onToggle={toggleWishlist}',
      '+        />',
      '+      </div>',
      '+      <Price value={product.price} />',
      '       <Stock level={product.stock} />',
      '     </main>',
      '   );',
    ],
  ),
  'src/components/WishlistButton.tsx': patch(
    'src/components/WishlistButton.tsx',
    '@@ -0,0 +1,12 @@',
    [
      "+import { Heart } from './icons';",
      '+',
      '+export function WishlistButton({ productId, saved, onToggle }: Props) {',
      '+  return (',
      '+    <button aria-pressed={saved} onClick={() => onToggle(productId)}>',
      '+      <Heart filled={saved} />',
      "+      {saved ? 'Saved' : 'Save for later'}",
      '+    </button>',
      '+  );',
      '+}',
    ],
  ),
  'src/pages/ProductPage.test.tsx': patch('src/pages/ProductPage.test.tsx', '@@ -40,3 +40,9 @@', [
    "+it('saves the product to the wishlist', async () => {",
    '+  render(<ProductPage product={shoe} />);',
    "+  await user.click(screen.getByRole('button', { name: 'Save for later' }));",
    "+  expect(screen.getByRole('button', { name: 'Saved' })).toBeVisible();",
    '+});',
  ]),
};

function context() {
  const s = STEPS[stage];
  return runContext(
    ID,
    {
      currentStep: s.step,
      lastToolCall: { name: s.tool[0], target: s.tool[1], at: new Date().toISOString() },
      toolCalls: 4 + stage * 6,
      turnCount: 1 + stage,
      totalTokens: 8_200 + stage * 11_400,
    },
    s.files,
  );
}

function started() {
  live.update((sc) => ({
    ...sc,
    issues: [
      makeRunningIssue({
        identifier: ID,
        title: TITLE,
        state: 'In Progress',
        agentProfile: 'coder',
        agentBackend: 'claude',
        url: 'https://example.com/acme/shop/issues/20',
        description: 'Shoppers can save a product for later from its page.',
        lastMessage: STEPS[0].step,
      }),
      ...sc.issues,
    ],
  }));
  live.snapshot({
    running: [
      makeRunningRow({
        identifier: ID,
        state: 'In Progress',
        backend: 'claude',
        sessionId: 'sess-demo-20',
        lastEvent: 'tool_use:Read',
        lastEventAt: ago(0.05),
        startedAt: ago(0.1),
        elapsedMs: 5_000,
        turnCount: 1,
        tokens: 8_200,
      }),
      ...runningRows(),
    ],
  });
}

defineGuideVideo('new-task', {
  slug: 'create-a-task-and-watch-it-run',
  title: 'Create a task and watch it run',
  caption:
    'Create a task from the dashboard, start it, and follow the agent in the Now panel and the Changes tab.',
  targetGuide: 'site/src/content/docs/guides/new-task.mdx',
  targetSection: 'Start a task',
  readme: true,
  crew: true,
  scenario: live.scenario,
  route: '/',
  mocks: (api) => {
    stage = 0;
    live.restart();
    live.install(api);
    installIssueData(api, {
      [ID]: {
        context,
        diff: () => ({ files: STEPS[stage].files, patches: PATCHES }),
      },
    });
    api.override(/\/api\/v1\/tasks$/, async (route: Route) => {
      started();
      await route.fulfill(
        json({ identifier: ID, title: TITLE, state: 'In Progress', local: false, started: true }),
      );
    });
  },
  ready: (p) => expect(p.getByText('Running Sessions')).toBeVisible(),
  play: async (v) => {
    const p = v.page;
    await v.say('Give an agent a task from the dashboard', '', { numbered: false, hold: 1200 });
    await v.say('Open New task');
    await v.click(p.getByRole('button', { name: /New task/ }).first(), { after: 900 });
    const form = p.getByRole('form', { name: 'New task' });

    await v.say('Say what you want done');
    await v.type(form.getByRole('textbox').first(), TITLE);
    await v.type(
      form.locator('textarea').first(),
      'Put it next to Add to cart. Logged-out shoppers get the sign-in prompt.',
      { delay: 28 },
    );

    await v.say('Pick the agent profile', 'coder implements the issue and opens a pull request');
    await v.select(form.getByRole('combobox', { name: 'Profile' }), 'coder');

    await v.say('Create and start', 'The task goes to your tracker and is dispatched now');
    await v.click(form.getByRole('button', { name: 'Create and start' }), { after: 400 });
    const row = v.session(ID);
    await expect(row).toBeVisible();
    if (v.crew) {
      await v.say('A new agent takes a desk', 'Crew mode: every run is a person on the Floor');
      await v.reveal(v.sessions());
      await v.hold(1800);
    }
    await v.highlight(row, 1600);

    await v.say(
      'Open it to see what the agent is doing now',
      'The Now panel: current step, last tool call',
    );
    await v.click(v.sessionOpener(ID), { after: 1600 });
    const panel = p.getByRole('dialog');
    stage = 1;
    await v.hold(2400);
    stage = 2;
    await v.hold(2600);
    v.poster();

    await v.say(
      'See every change in the Changes tab',
      'Every file the agent touched, with its diff',
    );
    await v.click(panel.getByRole('tab', { name: 'Changes' }), { after: 1500 });
    await v.click(panel.getByText('src/components/WishlistButton.tsx').first(), { after: 2600 });
    await v.click(panel.getByText('src/pages/ProductPage.tsx').first(), { after: 2800 });
  },
});
