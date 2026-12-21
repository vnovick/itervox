#!/usr/bin/env node
// Builds the extension (run from editors/vscode: `pnpm build`):
//
//   1. the Floor element must be built: web/packages/pixel-crew/dist
//      (cd web && pnpm install --frozen-lockfile && pnpm build:pixel-crew)
//   2. src/ compiles to out/ (tsc)
//   3. contract/: what the extension sends still fits <itervox-floor>'s
//      types (tsc --noEmit against the package's dist/ types)
//   4. dist/itervox-floor.js is copied to media/, where the panel loads it

import { spawnSync } from 'node:child_process';
import { copyFileSync, existsSync, statSync } from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, join, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const ext = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const repo = resolve(ext, '../..');
const bundle = join(repo, 'web/packages/pixel-crew/dist/itervox-floor.js');
const types = join(repo, 'web/packages/pixel-crew/dist/index.d.ts');
const require = createRequire(import.meta.url);

// 1.
for (const file of [bundle, types]) {
  if (!existsSync(file)) {
    console.error(
      `itervox-crew build: ${relative(repo, file)} is missing. Build the Floor element first:\n` +
        '  cd web && pnpm install --frozen-lockfile && pnpm build:pixel-crew',
    );
    process.exit(1);
  }
}

// 2. and 3.
const tsc = require.resolve('typescript/bin/tsc');
for (const project of ['tsconfig.json', 'tsconfig.contract.json']) {
  const run = spawnSync(process.execPath, [tsc, '-p', join(ext, project)], { stdio: 'inherit' });
  if (run.status !== 0) {
    console.error(`itervox-crew build: tsc -p ${project} failed`);
    process.exit(run.status ?? 1);
  }
}

// 4.
const media = join(ext, 'media/itervox-floor.js');
copyFileSync(bundle, media);
const kib = (statSync(media).size / 1024).toFixed(1);
console.log(
  `itervox-crew build: out/ compiled, types match <itervox-floor>, media/itervox-floor.js copied (${kib} KiB)`,
);
