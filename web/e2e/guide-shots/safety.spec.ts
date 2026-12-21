// Shot for site/src/content/docs/guides/safety.mdx: a diagram of where each
// safety layer acts on a run (fixtures/safety.ts draws it with the
// dashboard's tokens over its page background, in both themes).

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { VIEWPORT, drawLayers, scenario } from './fixtures/safety';

defineGuideShots('safety', [
  {
    slug: '01-layers',
    scenario,
    viewport: VIEWPORT,
    ready: async (p) => {
      await drawLayers(p);
      await expect(p.getByTestId('safety-layers')).toBeVisible();
    },
    crop: (p) => p.getByTestId('safety-layers'),
    pad: 20,
  },
]);
