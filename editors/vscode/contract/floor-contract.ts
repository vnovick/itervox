// Fails the build (scripts/build.mjs) when what the extension sends stops
// fitting what <itervox-floor> takes: the package's own types, from its
// dist/ build (cd web && pnpm build:pixel-crew).

import type {
  FloorCue as PackageCue,
  FloorInput as PackageInput,
} from '../../../web/packages/pixel-crew/dist/index.js';
import type { FloorCue, FloorInput } from '../src/floor';

export const input = (x: FloorInput): PackageInput => x;
export const cue = (x: FloorCue): PackageCue => x;
