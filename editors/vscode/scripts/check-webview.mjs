#!/usr/bin/env node
// The panel's page in a real browser. Renders the HTML the extension makes
// (its Content-Security-Policy included) in Playwright's Chromium with a
// stub acquireVsCodeApi, serves media/ from another origin as a webview
// does, posts a status and the Floor's input (the sample snapshot through
// the extension's own mapping), and checks that:
//
//   - <itervox-floor> draws: two canvases in its shadow root, pixels on
//     both, its own styles applied, a label that counts the people; in a
//     wide panel and, turned portrait, in a narrow one
//   - the panel's colours follow VS Code's theme variables
//   - clicking a person posts { type: 'select', identifier }
//   - cues play (sparks on DEMO-1, fireworks over the city)
//   - work ready for review stands at the help desk holding its page, is
//     counted, and a click on it posts its identifier
//   - an error status shows its text and the "Set access token" button
//   - the page asked for nothing outside its own files, the CSP refused
//     nothing and nothing logged an error
//
// Needs `pnpm build` first, and Playwright's Chromium: the `playwright`
// package, or `@playwright/test` from web/'s dev dependencies.
//
// Usage: node scripts/check-webview.mjs [--screenshot <file.png>]

import { existsSync, readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, extname, join, resolve, sep } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ext = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const repo = resolve(ext, '../..');
const require = createRequire(import.meta.url);
/** Where the page is, and where its files come from (a webview's two origins). */
const PAGE = 'https://panel.invalid';
const FILES = 'https://files.invalid';
const BASE = 'http://127.0.0.1:8090';

const args = process.argv.slice(2);
const shot = args.includes('--screenshot') ? args[args.indexOf('--screenshot') + 1] : undefined;

let failed = false;
const say = (line) => console.log(`webview check: ${line}`);
const check = (cond, line) => {
  say(`${cond ? 'ok  ' : 'FAIL'} ${line}`);
  if (!cond) failed = true;
};

for (const file of ['out/webview.js', 'out/test/sample.js', 'media/itervox-floor.js']) {
  if (!existsSync(join(ext, file))) {
    console.error(`webview check: ${file} is missing; run \`pnpm build\` first`);
    process.exit(1);
  }
}

function loadPlaywright() {
  const web = pathToFileURL(join(repo, 'web/package.json')).href;
  for (const [from, name] of [
    [import.meta.url, 'playwright'],
    [web, 'playwright'],
    [web, '@playwright/test'],
  ]) {
    try {
      return createRequire(from)(name);
    } catch {
      // Try the next place.
    }
  }
  console.error(
    'webview check: Playwright is not installed (`playwright`, or `cd web && pnpm install` for @playwright/test)',
  );
  process.exit(1);
}

const { renderHtml, newNonce } = require('../out/webview.js');
const { readSnapshot } = require('../out/snapshot.js');
const { toFloorInput, headcount } = require('../out/floorInput.js');
const { newChoreographer } = require('../out/cues.js');
const { statusConnected, statusForHttp } = require('../out/status.js');
const { sampleState } = require('../out/test/sample.js');
const { computeFloorLayout } = await import(
  pathToFileURL(join(repo, 'web/packages/pixel-crew/dist/floor/layout.js')).href
);

const snap = readSnapshot(sampleState(Date.now()));
const input = toFloorInput(snap);
const n = headcount(input);
const people = n.working + n.help + n.lobby;
const nonce = newNonce();
const html = renderHtml({
  cspSource: FILES,
  nonce,
  floorScript: `${FILES}/media/itervox-floor.js`,
  mainScript: `${FILES}/media/main.js`,
  styles: `${FILES}/media/main.css`,
});
const TYPES = { '.js': 'text/javascript', '.css': 'text/css' };

/** A page showing the panel at `viewport` (first Floor: `floorInput`), with what it posts, logs and asks for. */
async function openPanel(browser, viewport, floorInput = input) {
  const page = await browser.newPage({ viewport });
  const seen = { errors: [], outside: [] };
  page.on('console', (m) => {
    if (m.type() === 'error') seen.errors.push(m.text());
  });
  page.on('pageerror', (e) => seen.errors.push(e.message));
  await page.addInitScript(() => {
    window.__posted = [];
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', (e) =>
      window.__violations.push(`${e.violatedDirective} ${e.blockedURI}`),
    );
    window.acquireVsCodeApi = () => ({
      postMessage: (m) => window.__posted.push(m),
      getState: () => undefined,
      setState: () => undefined,
    });
  });
  await page.route('**/*', (route) => {
    const url = new URL(route.request().url());
    if (url.origin === PAGE && url.pathname === '/index.html')
      return route.fulfill({ contentType: 'text/html', body: html });
    const file = resolve(ext, `.${decodeURIComponent(url.pathname)}`);
    if (url.origin === FILES && file.startsWith(join(ext, 'media') + sep) && existsSync(file))
      return route.fulfill({
        body: readFileSync(file),
        headers: {
          'content-type': TYPES[extname(file)] ?? 'application/octet-stream',
          'access-control-allow-origin': '*',
        },
      });
    if (url.pathname !== '/favicon.ico') seen.outside.push(url.href);
    return route.abort();
  });
  await page.goto(`${PAGE}/index.html`);
  await page.waitForFunction(() => window.__posted.some((m) => m.type === 'ready'));
  // What the host sends a new page: the status, then the Floor.
  await page.evaluate(
    ([status, floorInput]) => {
      window.postMessage({ type: 'status', status }, '*');
      window.postMessage({ type: 'floor', input: floorInput }, '*');
    },
    [statusConnected(BASE, floorInput), floorInput],
  );
  await page.waitForFunction(
    () =>
      document.querySelector('itervox-floor')?.shadowRoot?.querySelectorAll('canvas').length === 2,
  );
  await page.waitForTimeout(600);
  return { page, seen };
}

/** What the Floor drew. */
function inspect(page) {
  return page.evaluate(() => {
    const el = document.querySelector('itervox-floor');
    const canvases = [...el.shadowRoot.querySelectorAll('canvas')];
    const inked = (c) => {
      const d = c.getContext('2d').getImageData(0, 0, c.width, c.height).data;
      let count = 0;
      for (let i = 3; i < d.length; i += 4) if (d[i] !== 0) count++;
      return count;
    };
    const fg = canvases.find((c) => c.getAttribute('role') === 'img');
    const bg = canvases.find((c) => c !== fg);
    const r = fg.getBoundingClientRect();
    return {
      canvases: canvases.length,
      fg: { w: fg.width, h: fg.height, inked: inked(fg) },
      bg: { w: bg.width, h: bg.height, inked: inked(bg) },
      label: fg.getAttribute('aria-label'),
      orientation: fg.dataset.orientation,
      display: getComputedStyle(el).display,
      credit: el.shadowRoot.querySelector('a.credit')?.getAttribute('href') ?? null,
      rect: { left: r.left, top: r.top, width: r.width, height: r.height },
      where: document.getElementById('where').textContent,
    };
  });
}

function checkDrawn(d, width) {
  check(
    d.canvases === 2 && d.fg.w > 0 && d.fg.h > 0 && d.fg.w === d.bg.w && d.fg.h === d.bg.h,
    `${String(width)} px panel: shadow root has 2 canvases, ${String(d.fg.w)}x${String(d.fg.h)} device px, ${d.orientation}`,
  );
  check(
    d.fg.inked > 0 && d.bg.inked > 0,
    `${String(width)} px panel: pixels drawn, ${String(d.bg.inked)} on the floor canvas and ${String(d.fg.inked)} on the people canvas`,
  );
  check(d.label === `The floor: ${String(people)} agents.`, `canvas label "${d.label}"`);
}

/** Two or more full-band flashes of the people canvas's window band within 2.6 s. */
async function fireworks(page, rows) {
  const lit = () =>
    page.evaluate((r) => {
      const fg = document
        .querySelector('itervox-floor')
        .shadowRoot.querySelector('canvas[role="img"]');
      const d = fg.getContext('2d').getImageData(0, 0, fg.width, r).data;
      let count = 0;
      for (let i = 3; i < d.length; i += 4) if (d[i] !== 0) count++;
      return count / (d.length / 4);
    }, rows);
  const atRest = await lit();
  const cues = newChoreographer().fromFeed(
    [
      {
        seq: 41,
        ts: new Date().toISOString(),
        kind: 'run_failed',
        identifier: 'DEMO-1',
        payload: { runKind: 'worker' },
      },
      {
        seq: 42,
        ts: new Date().toISOString(),
        kind: 'pr_merged',
        identifier: 'DEMO-2',
        payload: {},
      },
    ],
    snap,
    Date.now(),
  );
  await page.evaluate((c) => window.postMessage({ type: 'cues', cues: c }, '*'), cues);
  const start = Date.now();
  let flashes = 0;
  let last = -Infinity;
  while (Date.now() - start < 2600) {
    if ((await lit()) > 0.98) {
      const t = Date.now() - start;
      if (t - last > 250) flashes++;
      last = t;
    }
    await page.waitForTimeout(30);
  }
  return { cues: cues.length, atRest, flashes };
}

const { chromium } = loadPlaywright();
const browser = await chromium.launch();
try {
  const wide = await openPanel(browser, { width: 1100, height: 800 });
  const page = wide.page;
  say('page loaded and posted { type: "ready" }');
  const d = await inspect(page);
  checkDrawn(d, 1100);
  check(d.display === 'block', `the element's own styles apply (display: ${d.display})`);
  check(d.credit === 'https://itervox.dev', `credit link ${String(d.credit)}`);
  check(d.where.startsWith(BASE), `header "${d.where}"`);

  // The panel around the Floor follows the editor's theme: VS Code sets its
  // colours as --vscode-* variables on the page's root element.
  const themed = await page.evaluate(() => {
    const root = document.documentElement.style;
    const before = getComputedStyle(document.body).backgroundColor;
    root.setProperty('--vscode-editor-background', 'rgb(255, 255, 254)');
    root.setProperty('--vscode-foreground', 'rgb(1, 2, 3)');
    const after = getComputedStyle(document.body);
    return { before, background: after.backgroundColor, color: after.color };
  });
  check(
    themed.background === 'rgb(255, 255, 254)' && themed.color === 'rgb(1, 2, 3)',
    `panel colours follow the theme variables (background ${themed.before} -> ${themed.background})`,
  );

  // Click DEMO-1 where the package's layout seats it (a local desk does not
  // move with the width), and the page asks the host to open it.
  const L = computeFloorLayout(input, 0, d.orientation);
  const p = L.people.find((x) => x.identifier === 'DEMO-1');
  const scale = d.rect.height / L.h;
  await page.mouse.click(d.rect.left + (p.x + 7) * scale, d.rect.top + (p.y + 9) * scale);
  await page
    .waitForFunction(() => window.__posted.some((m) => m.type === 'select'), null, {
      timeout: 3000,
    })
    .catch(() => undefined);
  const select = await page.evaluate(
    () => window.__posted.find((m) => m.type === 'select') ?? null,
  );
  check(select?.identifier === 'DEMO-1', `clicking DEMO-1 posted ${JSON.stringify(select)}`);

  // Cues: sparks on DEMO-1, and fireworks over the city. Each of the
  // fireworks' four shells flashes the whole window band on the people
  // canvas as it opens (about 140 ms, 520 ms apart); the sky's own odd
  // lightning flashes it once. Two or more flashes: the fireworks played.
  const fw = await fireworks(page, Math.round((30 * d.fg.h) / L.h));
  check(
    fw.cues === 2 && fw.atRest < 0.5 && fw.flashes >= 2,
    `${String(fw.cues)} cues played: the window band, ${String(Math.round(fw.atRest * 100))}% lit at rest, flashed ${String(fw.flashes)} times (fireworks)`,
  );
  if (shot) {
    await page.screenshot({ path: shot });
    say(`screenshot ${shot}`);
  }

  // An error: the Floor dims, the message and the token button show.
  await page.evaluate(
    (status) => window.postMessage({ type: 'status', status }, '*'),
    statusForHttp(BASE, 401, { code: 'unauthorized', message: '' }, 'none'),
  );
  await page.click('#set-token');
  const shown = await page.evaluate(() => ({
    text: document.getElementById('status-text').textContent,
    code: document.querySelector('#status-hint code')?.textContent ?? null,
    stale: document.getElementById('floor').classList.contains('stale'),
    posted: window.__posted.some((m) => m.type === 'setToken'),
  }));
  check(
    shown.text === 'The daemon needs an access token.' && shown.stale && shown.posted,
    `401 shows "${shown.text}" with \`${String(shown.code)}\`; Set access token posts { type: "setToken" }`,
  );

  // A narrow panel (beside the editor): the Floor turns portrait.
  const narrow = await openPanel(browser, { width: 420, height: 900 });
  const dn = await inspect(narrow.page);
  checkDrawn(dn, 420);
  check(dn.orientation === 'portrait', `420 px panel is ${dn.orientation}`);

  // Work that waits for your review stands at the help desk, done, holding
  // its page; a click on it posts its identifier like anyone else's.
  const withReady = toFloorInput(snap, [
    { identifier: 'DEMO-7', title: 'Add CSV export' },
    { identifier: 'DEMO-8', title: 'Fix the footer' },
  ]);
  const reviews = await openPanel(browser, { width: 1100, height: 800 }, withReady);
  const dr = await inspect(reviews.page);
  const held = withReady.help.filter((a) => a.state === 'done' && a.carry === 'page');
  check(
    held.length === 2 && dr.fg.inked > 0 && dr.label === `The floor: ${String(people + 2)} agents.`,
    `two people hold their page at the help desk: canvas label "${dr.label}"`,
  );
  check(dr.where.includes('· 1 waiting on you · 2 to review ·'), `header "${dr.where}"`);
  const LR = computeFloorLayout(withReady, 0, dr.orientation);
  const pr = LR.people.find((x) => x.identifier === 'DEMO-7');
  const sr = dr.rect.height / LR.h;
  await reviews.page.mouse.click(dr.rect.left + (pr.x + 7) * sr, dr.rect.top + (pr.y + 9) * sr);
  await reviews.page
    .waitForFunction(() => window.__posted.some((m) => m.type === 'select'), null, {
      timeout: 3000,
    })
    .catch(() => undefined);
  const picked = await reviews.page.evaluate(
    () => window.__posted.find((m) => m.type === 'select') ?? null,
  );
  check(
    picked?.identifier === 'DEMO-7',
    `clicking DEMO-7 at the help desk posted ${JSON.stringify(picked)}`,
  );

  for (const [name, { page: pg, seen }] of [
    ['wide', wide],
    ['narrow', narrow],
    ['review', reviews],
  ]) {
    const violations = await pg.evaluate(() => window.__violations);
    check(
      seen.outside.length === 0 && violations.length === 0 && seen.errors.length === 0,
      `${name} page: ${String(seen.outside.length)} requests outside the extension's files, ${String(violations.length)} CSP violations, ${String(seen.errors.length)} console errors ${[...seen.outside, ...violations, ...seen.errors].join(' | ')}`.trim(),
    );
  }
  say(
    `CSP: ${html.match(/Content-Security-Policy" content="([^"]*)"/)?.[1].replace(nonce, '<nonce>')}`,
  );
  say(failed ? 'FAILED' : 'all checks passed');
} finally {
  await browser.close();
}
process.exit(failed ? 1 : 0);
