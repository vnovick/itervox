// Tests for scripts/check-ui-drift.mjs. Run: `make ui-drift` (or
// `node --test scripts/check-ui-drift_test.mjs`). Each case copies the real
// package and surfaces to a temporary root, breaks them in one way and runs
// the check there; the unmodified copy must pass.
//
// Proves:
//   - the committed tree passes;
//   - a package token defined in each surface fails, wherever it is written:
//     the dashboard's stylesheet, a TSX inline style or Tailwind arbitrary
//     property, a site component's <style> block, a desktop page's <style>
//     block or the desktop's theme.css;
//   - the desktop's translucency override file and its copy of the package
//     may define package tokens;
//   - using a token, mentioning one in a comment, a test file quoting one and
//     a token the package does not own all pass;
//   - the copied desktop tokens, the favicons and the app icon must match
//     the package byte for byte;
//   - tokens.css's system-setting light block must match its light block.

import assert from 'node:assert/strict';
import { appendFileSync, cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { after, before, beforeEach, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { check, definitions } from './check-ui-drift.mjs';

const REPO = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const TREES = ['web/packages/ui', 'web/src', 'site/src', 'desktop/dist'];
const FILES = ['web/public/favicon.svg', 'site/public/favicon.svg', 'site/public/logo/visor-hex-app-icon.svg'];

let root;
function fresh() {
  rmSync(root, { recursive: true, force: true });
  for (const p of [...TREES, ...FILES]) cpSync(join(REPO, p), join(root, p), { recursive: true });
}
const problems = () => check(root).problems;
const append = (path, text) => appendFileSync(join(root, path), text);
const write = (path, text) => writeFileSync(join(root, path), text);
const read = (path) => readFileSync(join(root, path), 'utf8');

function expectFailure(pattern) {
  const found = problems();
  assert.ok(
    found.some((p) => pattern.test(p)),
    `expected a problem matching ${pattern}, got:\n${found.join('\n') || '(none)'}`,
  );
}

describe('check-ui-drift', () => {
  before(() => {
    root = mkdtempSync(join(tmpdir(), 'ui-drift-'));
  });
  after(() => rmSync(root, { recursive: true, force: true }));
  beforeEach(fresh);

  it('passes on the committed tree', () => {
    assert.deepEqual(problems(), []);
  });

  it('fails on a package token in the dashboard stylesheet', () => {
    append('web/src/index.css', "\n[data-theme='dark'] .board { --accent: #7ea2ff; }\n");
    expectFailure(/^web\/src\/index\.css:\d+: defines --accent, a token of web\/packages\/ui\/tokens\.css/);
  });

  it('fails on a package token set from TSX, inline or as a Tailwind arbitrary property', () => {
    write('web/src/components/Drift.tsx', "export const A = () => <div style={{ '--glass': 'red' }} />;\n");
    expectFailure(/^web\/src\/components\/Drift\.tsx:1: defines --glass/);
    write('web/src/components/Drift.tsx', 'export const B = () => <div className="[--card:red] p-2" />;\n');
    expectFailure(/^web\/src\/components\/Drift\.tsx:1: defines --card/);
    write('web/src/components/Drift.tsx', "document.body.style.setProperty('--text', 'red');\n");
    expectFailure(/^web\/src\/components\/Drift\.tsx:1: defines --text/);
  });

  it("fails on a Tailwind theme name the package's adapter owns", () => {
    append('web/src/index.css', '\n@theme {\n  --color-theme-text: #000;\n}\n');
    expectFailure(/defines --color-theme-text, a token of web\/packages\/ui\/adapters\/tailwind\.css/);
  });

  it("fails on a package token in a site component's <style> block and in the docs' Starlight colours", () => {
    append('site/src/components/landing/Hero.astro', '\n<style>\n  :root { --glow-blue: rgba(96, 140, 255, 0.42); }\n</style>\n');
    expectFailure(/^site\/src\/components\/landing\/Hero\.astro:\d+: defines --glow-blue/);
    fresh();
    append('site/src/styles/custom.css', '\n:root { --sl-color-accent: #3b6cf0; }\n');
    expectFailure(/^site\/src\/styles\/custom\.css:\d+: defines --sl-color-accent, a token of web\/packages\/ui\/adapters\/starlight\.css/);
  });

  it("fails on a package token in a desktop page or the desktop's theme.css", () => {
    write('desktop/dist/welcome.html', read('desktop/dist/welcome.html').replace('<style>', '<style>\n  :root { --muted: #97a3b8; }'));
    expectFailure(/^desktop\/dist\/welcome\.html:\d+: defines --muted/);
    fresh();
    append('desktop/dist/theme.css', '\n@media (prefers-color-scheme: dark) { :root { --accent: #7ea2ff; } }\n');
    expectFailure(/^desktop\/dist\/theme\.css:\d+: defines --accent/);
  });

  it("allows the desktop's override file and its copy of the package", () => {
    append('desktop/dist/theme-overrides.css', '\n:root:not([data-theme]) { --glass: rgba(255, 255, 255, 0.42); }\n');
    assert.deepEqual(problems(), []);
  });

  it('passes on uses, comments, tests and tokens the package does not own', () => {
    append('web/src/index.css', '\n/* --accent: #fff would be a redefinition */\n.x { color: var(--accent); --own-token: 1px; }\n');
    write('web/src/components/Uses.tsx', "// '--accent': red is not set here\nexport const u = 'var(--accent)';\n");
    write('web/src/__tests__/quote.test.ts', "export const css = ':root { --accent: red; }';\n");
    append('site/src/styles/glass.css', '\n:root { --site-only: 1; }\n');
    assert.deepEqual(problems(), []);
  });

  it('fails when a copy of a package file differs from it', () => {
    append('desktop/dist/ui/tokens.css', '\n:root { --accent: #7ea2ff; }\n');
    expectFailure(/^desktop\/dist\/ui\/tokens\.css: differs from web\/packages\/ui\/tokens\.css.*make desktop-ui/);
    fresh();
    rmSync(join(root, 'desktop/dist/ui/tokens.css'));
    expectFailure(/^desktop\/dist\/ui\/tokens\.css: missing/);
    fresh();
    append('site/public/favicon.svg', '\n');
    expectFailure(/^site\/public\/favicon\.svg: differs from web\/packages\/ui\/brand\/mark\.svg/);
  });

  it("fails when the system-setting light block drifts from the light block", () => {
    const tokens = read('web/packages/ui/tokens.css');
    const at = tokens.indexOf(':root:not([data-theme]) {');
    write('web/packages/ui/tokens.css', tokens.slice(0, at) + tokens.slice(at).replace('--bg: #e9edf5;', '--bg: #ffffff;'));
    expectFailure(/system-setting light block differs from the \[data-theme='light'\] block on --bg/);
  });

  it('reads definitions, not uses, from each syntax', () => {
    const names = (text, script) => definitions(text, script).map(([n]) => n);
    assert.deepEqual(names('a { --x: 1; color: var(--y); }', false), ['--x']);
    assert.deepEqual(names('<p style="--x:1; color: var(--y)">', false), ['--x']);
    assert.deepEqual(names("const s = { '--x': 1, color: 'var(--y)' }; el.style.setProperty('--z', '1');", true), ['--x', '--z']);
    assert.deepEqual(names('/* --x: 1 */ // --y: 2\nconst u = "https://example.com";', true), []);
  });
});
