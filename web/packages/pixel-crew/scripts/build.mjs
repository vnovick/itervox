#!/usr/bin/env node
// Builds @itervox/pixel-crew for npm into dist/ (run from web/:
// `pnpm build:pixel-crew`; it uses web/'s TypeScript and Vite):
//
//   dist/**/*.js, *.d.ts   ES modules and type definitions, one per source
//                          module (tsc), with relative imports ending in .js
//                          so Node, browsers and CDNs resolve them as well
//                          as bundlers
//   dist/itervox-floor.js  one file that registers <itervox-floor> on load
//                          (for a <script type="module"> tag)
//
// The dashboard and the site keep using the TypeScript sources through
// their path aliases; nothing here is needed for them.

import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const pkg = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = join(pkg, 'dist');
const require = createRequire(import.meta.url);

// 1. A clean dist/ (only this package's).
if (relative(pkg, dist) !== 'dist')
  throw new Error(`pixel-crew build: unexpected dist path ${dist}`);
rmSync(dist, { recursive: true, force: true });

// 2. ES modules and type definitions.
const tsc = spawnSync(
  process.execPath,
  [require.resolve('typescript/bin/tsc'), '-p', join(pkg, 'tsconfig.build.json')],
  { stdio: 'inherit' },
);
if (tsc.status !== 0) process.exit(tsc.status ?? 1);

// 3. Relative imports name their file: './floor/layout' -> './floor/layout.js',
// a directory -> its index.js.
const SPEC = /(\bfrom\s*|\bimport\s*\(\s*|\bimport\s+)(['"])(\.{1,2}\/[^'"]+)\2/g;
function files(dir) {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name);
    return statSync(p).isDirectory() ? files(p) : [p];
  });
}
let rewritten = 0;
for (const file of files(dist)) {
  if (!file.endsWith('.js') && !file.endsWith('.d.ts')) continue;
  const src = readFileSync(file, 'utf8');
  const out = src.replace(SPEC, (all, lead, q, spec) => {
    if (/\.(js|mjs|cjs|json)$/.test(spec)) return all;
    const base = join(dirname(file), spec);
    if (existsSync(`${base}.js`)) return `${lead}${q}${spec}.js${q}`;
    if (existsSync(join(base, 'index.js'))) return `${lead}${q}${spec}/index.js${q}`;
    throw new Error(
      `pixel-crew build: ${relative(pkg, file)} imports ${spec}, which is not in dist/`,
    );
  });
  if (out !== src) {
    writeFileSync(file, out);
    rewritten++;
  }
}

// 4. The single-file element.
const { build } = await import('vite');
await build({
  configFile: false,
  root: pkg,
  logLevel: 'warn',
  build: {
    outDir: dist,
    emptyOutDir: false,
    minify: true,
    sourcemap: false,
    lib: {
      entry: join(pkg, 'src/itervox-floor.ts'),
      formats: ['es'],
      fileName: () => 'itervox-floor.js',
    },
  },
});

// 5. What the package.json exports must exist.
const manifest = JSON.parse(readFileSync(join(pkg, 'package.json'), 'utf8'));
const targets = Object.values(manifest.exports).flatMap((e) =>
  typeof e === 'string' ? [e] : Object.values(e),
);
const missing = targets.filter((t) => !existsSync(join(pkg, t)));
if (missing.length > 0) {
  console.error(`pixel-crew build: exports point at missing files: ${missing.join(', ')}`);
  process.exit(1);
}
const kb = (p) => `${(statSync(join(dist, p)).size / 1024).toFixed(1)} KiB`;
console.log(
  `pixel-crew build: dist/ ready (${String(files(dist).length)} files, ${String(rewritten)} with imports made explicit; itervox-floor.js ${kb('itervox-floor.js')})`,
);
