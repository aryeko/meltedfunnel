import { defineConfig, devices } from '@playwright/test';

/** Set CHROME to the path of an installed Chrome to use it, with --project=chromium. */
export default defineConfig({
  testDir: 'e2e',
  timeout: 30_000,
  fullyParallel: true,
  projects: [
    // The usual name of each browser, because the SDK ignores the headless ones.
    { name: 'chromium', use: { ...devices['Desktop Chrome'], launchOptions: { executablePath: process.env.CHROME } } },
    { name: 'firefox', use: devices['Desktop Firefox'] },
    { name: 'webkit', use: devices['Desktop Safari'] },
  ],
});
