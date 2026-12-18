// Shots for site/src/content/docs/guides/memory.mdx: the Memory page with
// an entry open (its provenance and the runs that used it), a proposed
// lesson in the review queue, and an approved lesson with its analytics,
// enforcement suggestion and promotion to a rule.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { memoryMocks as mocks, memoryScenario as scenario } from './fixtures/memory';

defineGuideShots('memory', [
  {
    slug: '01-memory-page',
    scenario,
    mocks,
    route: '/memory',
    live: true,
    ready: async (p) => {
      await p.getByText('Checkout totals round once', { exact: false }).first().click();
      await expect(
        p.getByRole('complementary', { name: 'Memory entry' }).getByText('Runs that used it'),
      ).toBeVisible();
    },
  },
  {
    slug: '02-lesson-review',
    scenario,
    mocks,
    route: '/memory',
    ready: async (p) => {
      await p.getByRole('tab', { name: /Lessons/ }).click();
      await expect(p.getByTestId('lesson-l-12')).toBeVisible();
    },
    crop: (p) => p.getByTestId('lesson-l-12'),
    pad: 16,
  },
  {
    slug: '03-approved-lesson',
    scenario,
    mocks,
    route: '/memory',
    ready: async (p) => {
      await p.getByRole('tab', { name: /Lessons/ }).click();
      await p.getByRole('button', { name: /^Approved/ }).click();
      await expect(p.getByTestId('enforcement-m-9')).toBeVisible();
    },
    crop: (p) => p.getByTestId('approved-lesson-m-9'),
    pad: 16,
  },
]);
