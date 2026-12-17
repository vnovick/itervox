import { defineConfig, devices } from '@playwright/test';

/**
 * Product videos (site). Not a test lane: `make guide-videos` (or
 * `pnpm guide-videos`) runs the specs under `e2e/guide-videos/` against Vite's
 * dev server with every `/api/v1/*` call route-mocked (the Lane-2 fixtures),
 * and writes each video to `site/public/videos/<slug>.mp4` with a
 * `<slug>-poster.webp` (README.md in that directory).
 * No other config matches `guide-videos/`, so CI never runs these.
 *
 * PW_CHROMIUM_PATH points Playwright at a Chromium other than the one its
 * pinned version downloads (e.g. a preinstalled browser).
 */
const executablePath = process.env.PW_CHROMIUM_PATH || undefined;

export default defineConfig({
  testDir: './e2e/guide-videos',
  testMatch: '*.spec.ts',
  timeout: 60_000,
  expect: { timeout: 10_000 },
  fullyParallel: true,
  // One at a time: an encode beside a recording slows the recording, and
  // videos keep real time.
  workers: 1,
  retries: 0,
  reporter: 'list',
  webServer: {
    command: 'pnpm dev --port 5174 --strictPort',
    port: 5174,
    reuseExistingServer: true,
    timeout: 60_000,
  },
  use: {
    baseURL: 'http://localhost:5174',
    actionTimeout: 10_000,
    trace: 'retain-on-failure',
    launchOptions: executablePath ? { executablePath } : {},
  },
  projects: [
    {
      name: 'videos',
      use: {
        ...devices['Desktop Chrome'],
        // record.ts sets the window and zooms the page (see VIEWPORT there).
        viewport: { width: 1920, height: 1200 },
        deviceScaleFactor: 1,
      },
    },
  ],
});
