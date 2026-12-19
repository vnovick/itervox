// The single-file build (dist/itervox-floor.js): a page that loads it with
// <script type="module" src=".../itervox-floor.js"> gets <itervox-floor>,
// registered on load, with everything it needs in the one file.

import { defineFloorElement } from './element';

defineFloorElement();

export { FLOOR_ELEMENT_TAG, defineFloorElement, parseFloorInput } from './element';
export type { FloorElement } from './element';
