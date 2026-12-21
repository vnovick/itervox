// Shots for site/src/content/docs/guides/phone.mdx: the phone web app
// (Projects, an issue with a question, an approval, This phone),
// the hub's Phones page with the pairing QR code, and the phone's Pair
// screen. Phone shots use a 390×844 viewport.

import { expect } from '@playwright/test';
import { defineGuideShots } from './shoot';
import { PAIRING_CODE, QUESTION, hubMocks, shopScenario } from './fixtures/hub';

const PHONE = { width: 390, height: 844 };
const common = { scenario: shopScenario, mocks: hubMocks, viewport: PHONE };

defineGuideShots('phone', [
  {
    ...common,
    slug: '02-projects',
    route: '/hub/m',
    ready: async (p) => {
      await p.getByRole('tab', { name: 'Projects' }).click();
      await expect(p.getByRole('list', { name: 'Projects' }).getByText('acme-docs', { exact: true })).toBeVisible();
    },
  },
  {
    ...common,
    slug: '03-answer-a-question',
    route: '/hub/p/acme-shop/m/DEMO-21',
    ready: async (p) => {
      await expect(p.getByText(QUESTION).first()).toBeVisible();
    },
  },
  {
    ...common,
    slug: '04-approve-a-pipeline-change',
    route: '/hub/p/acme-api/m/DEMO-31',
    ready: async (p) => {
      await expect(p.getByRole('button', { name: /Approve/ }).first()).toBeVisible();
    },
  },
  {
    ...common,
    slug: '05-this-phone',
    route: '/hub/m',
    ready: async (p) => {
      await p.getByRole('tab', { name: 'This phone' }).click();
      await expect(p.getByText(/Notify this device/).first()).toBeVisible();
    },
  },
  {
    ...common,
    slug: '06-phones-pairing',
    route: '/hub/?view=phones',
    viewport: { width: 1280, height: 720 },
    ready: async (p) => {
      await p.getByLabel('Hub address on the phone').fill('https://hub.example.com');
      await p.getByRole('button', { name: /Show pairing QR code/ }).click();
      await expect(p.getByText(PAIRING_CODE).first()).toBeVisible();
    },
  },
  {
    ...common,
    slug: '07-pair-this-device',
    route: `/hub/pair#code=${PAIRING_CODE}`,
    ready: (p) => expect(p.getByRole('heading', { name: 'Pair this device with the hub' })).toBeVisible(),
  },
]);
