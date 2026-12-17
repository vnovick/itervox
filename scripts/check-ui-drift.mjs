#!/usr/bin/env node
// check-ui-drift.mjs — one design package. The Itervox look (design tokens,
// surface classes, the Tailwind theme and the Starlight colour map) lives in
// @itervox/ui (web/packages/ui); the dashboard (web/src), the site (site/src)
// and the desktop app's own pages (desktop/dist) read it. This fails when:
//
//   - a surface defines a custom property the package owns (any `--name:`
//     declared in the package's CSS), in a stylesheet, a <style> block, a
//     style attribute, a Tailwind arbitrary property (`[--name:…]`) or a
//     script (`'--name': …`, `setProperty('--name', …)`). Only the desktop's
//     copy of the package (desktop/dist/ui/) and its translucency override
//     file (desktop/dist/theme-overrides.css) may;
//   - tokens.css's system-setting light block (for pages that set no
//     data-theme) differs from its [data-theme='light'] block;
//   - a committed copy of a package file differs from it: the desktop's
//     tokens (`make desktop-ui` refreshes them), the favicons and the app icon.
//
// Usage: node scripts/check-ui-drift.mjs [--root <dir>]
// Run via `make ui-drift` (part of `make verify`), after its test,
// scripts/check-ui-drift_test.mjs. Exits 0 when clean, 1 otherwise.

import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, extname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

export const PACKAGE = 'web/packages/ui';

/** The surfaces that read the package. */
export const SURFACES = ['web/src', 'site/src', 'desktop/dist'];

/** Paths (prefixes) under a surface that may define package tokens. */
export const ALLOWED = ['desktop/dist/ui/', 'desktop/dist/theme-overrides.css'];

/** Committed copies of package files: [copy, package file, how to refresh]. */
export const COPIES = [
  ['desktop/dist/ui/tokens.css', 'tokens.css', 'run `make desktop-ui`'],
  ['web/public/favicon.svg', 'brand/mark.svg', 'copy the package file over it'],
  ['site/public/favicon.svg', 'brand/mark.svg', 'copy the package file over it'],
  ['site/public/logo/visor-hex-app-icon.svg', 'brand/app-icon.svg', 'copy the package file over it'],
];

const STYLE_EXT = new Set(['.css', '.html', '.astro', '.vue', '.svelte']);
const SCRIPT_EXT = new Set(['.ts', '.tsx', '.js', '.jsx', '.mjs', '.cjs', '.mts', '.cts']);

function walk(dir) {
  if (!existsSync(dir)) return [];
  return readdirSync(dir).flatMap((name) => {
    if (name === 'node_modules') return [];
    const path = join(dir, name);
    return statSync(path).isDirectory() ? walk(path) : [path];
  });
}

/** Tests read and quote CSS; they define nothing a page renders. */
function isTest(rel) {
  return /(^|\/)__tests__\//.test(rel) || /\.(test|spec)\.[cm]?[jt]sx?$/.test(rel) || rel.startsWith('web/src/test/');
}

/** Comments out, line structure kept (so reported line numbers stay right). */
function stripComments(text, script) {
  const blank = (m) => m.replace(/[^\n]/g, ' ');
  let out = text.replace(/\/\*[\s\S]*?\*\//g, blank).replace(/<!--[\s\S]*?-->/g, blank);
  if (script) out = out.replace(/(^|[^:'"`\\])\/\/.*$/gm, (m, p) => p + ' '.repeat(m.length - p.length));
  return out;
}

/** Every custom property a file defines, with its line: [name, line]. */
export function definitions(text, script) {
  const code = stripComments(text, script);
  const found = [];
  const patterns = [
    /(?<![\w-])(--[A-Za-z0-9_-]+)\s*:/g, // CSS declarations, style attributes, [--x:…] classes
    /['"`](--[A-Za-z0-9_-]+)['"`]\s*:/g, // script object keys: { '--x': … }
    /setProperty\(\s*['"`](--[A-Za-z0-9_-]+)['"`]/g, // style.setProperty('--x', …)
  ];
  for (const re of patterns) {
    for (const m of code.matchAll(re)) {
      found.push([m[1], code.slice(0, m.index).split('\n').length]);
    }
  }
  return found;
}

/** The package's tokens: name -> the package file that declares it. */
export function ownedTokens(root) {
  const owned = new Map();
  for (const file of walk(join(root, PACKAGE)).filter((f) => extname(f) === '.css').sort()) {
    for (const [name] of definitions(readFileSync(file, 'utf8'), false)) {
      if (!owned.has(name)) owned.set(name, relative(join(root, PACKAGE), file));
    }
  }
  return owned;
}

function block(css, selector) {
  const at = css.indexOf(selector);
  if (at < 0) return null;
  const open = css.indexOf('{', at);
  return css.slice(open + 1, css.indexOf('}', open));
}

function tokenMap(body) {
  const out = {};
  for (const m of body.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) out[m[1]] = m[2].replace(/\s+/g, ' ').trim();
  return out;
}

/** tokens.css: the system-setting light block must equal the light block. */
export function systemBlockProblems(root) {
  const css = stripComments(readFileSync(join(root, PACKAGE, 'tokens.css'), 'utf8'), false);
  const light = block(css, "[data-theme='light'] {");
  const mediaAt = css.indexOf('@media (prefers-color-scheme: light)');
  const system = mediaAt < 0 ? null : block(css.slice(mediaAt), ':root:not([data-theme]) {');
  if (!light || !system) {
    return [`${PACKAGE}/tokens.css: needs a [data-theme='light'] block and a prefers-color-scheme: light block for :root:not([data-theme])`];
  }
  const a = tokenMap(light);
  const b = tokenMap(system);
  const names = [...new Set([...Object.keys(a), ...Object.keys(b)])].sort();
  const differ = names.filter((n) => a[n] !== b[n]);
  return differ.length === 0
    ? []
    : [`${PACKAGE}/tokens.css: the system-setting light block differs from the [data-theme='light'] block on ${differ.join(', ')}; make it a copy`];
}

export function copyProblems(root) {
  const problems = [];
  for (const [copy, file, fix] of COPIES) {
    const src = join(root, PACKAGE, file);
    const dst = join(root, copy);
    if (!existsSync(dst)) problems.push(`${copy}: missing; it is a copy of ${PACKAGE}/${file} (${fix})`);
    else if (!readFileSync(src).equals(readFileSync(dst))) {
      problems.push(`${copy}: differs from ${PACKAGE}/${file}, which it copies; edit the package and ${fix}`);
    }
  }
  return problems;
}

export function redefinitionProblems(root) {
  const owned = ownedTokens(root);
  const problems = [];
  let files = 0;
  for (const surface of SURFACES) {
    for (const file of walk(join(root, surface)).sort()) {
      const rel = relative(root, file).split('\\').join('/');
      const ext = extname(file);
      if (!STYLE_EXT.has(ext) && !SCRIPT_EXT.has(ext)) continue;
      if (isTest(rel) || ALLOWED.some((a) => rel === a || (a.endsWith('/') && rel.startsWith(a)))) continue;
      files++;
      for (const [name, line] of definitions(readFileSync(file, 'utf8'), SCRIPT_EXT.has(ext))) {
        if (owned.has(name)) {
          problems.push(`${rel}:${line}: defines ${name}, a token of ${PACKAGE}/${owned.get(name)}; use the package's value (desktop translucency overrides go in desktop/dist/theme-overrides.css)`);
        }
      }
    }
  }
  return { problems, owned: owned.size, files };
}

export function check(root) {
  const { problems, owned, files } = redefinitionProblems(root);
  return { problems: [...problems, ...systemBlockProblems(root), ...copyProblems(root)], owned, files };
}

const self = fileURLToPath(import.meta.url);
if (process.argv[1] && resolve(process.argv[1]) === self) {
  const at = process.argv.indexOf('--root');
  const root = at > 0 ? resolve(process.argv[at + 1]) : resolve(dirname(self), '..');
  const { problems, owned, files } = check(root);
  if (problems.length > 0) {
    console.error(`ui-drift: ${problems.length} problem(s)`);
    for (const p of problems) console.error(`  ${p}`);
    process.exit(1);
  }
  console.log(`ui-drift: clean (${owned} tokens owned by ${PACKAGE}; ${files} files in ${SURFACES.join(', ')} define none; copies match)`);
}
