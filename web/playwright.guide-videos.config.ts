import { defineConfig, devices } from '@playwright/test';

/**
 * Guide videos (docs and README). Not a test lane: `make guide-videos` (or
 * `pnpm guide-videos`) runs the specs under `e2e/guide-videos/` against
 * Vite's dev server with every `/api/v1/*` call route-mocked (the Lane-2
 * fixtures, like guide-shots), records each scripted flow in the dark theme
 * and writes `site/public/videos/<guide>/<slug>.{mp4,webp,gif}`.
 * No other config matches `guide-videos/`, so CI never runs these.
 *
 * One worker: frame timing is steadier when nothing else is rendering.
 * PW_CHROMIUM_PATH points Playwright at a Chromium other than the one its
 * pinned version downloads.
 */
const executablePath = process.env.PW_CHROMIUM_PATH || undefined;

export default defineConfig({
  testDir: './e2e/guide-videos',
  testMatch: '*.spec.ts',
  timeout: 240_000,
  expect: { timeout: 10_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: 'list',
  outputDir: './test-results/guide-videos',
  webServer: {
    command: 'pnpm dev --port 5176 --strictPort',
    port: 5176,
    reuseExistingServer: true,
    timeout: 60_000,
  },
  use: {
    baseURL: 'http://localhost:5176',
    actionTimeout: 10_000,
    trace: 'off',
    launchOptions: executablePath ? { executablePath } : {},
  },
  projects: [
    {
      name: 'videos',
      use: {
        ...devices['Desktop Chrome'],
        viewport: { width: 1440, height: 900 },
        deviceScaleFactor: 2,
      },
    },
  ],
});
