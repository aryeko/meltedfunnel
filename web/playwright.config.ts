import { defineConfig } from '@playwright/test';

/** Set CHROME to the path of an installed Chrome to use it. Needs a running server with DEMO_DATA=1 and this ADMIN_PASSWORD. The tests add projects and boards, and leave the projects behind. */
export const password = process.env.ADMIN_PASSWORD ?? 'melted-funnel';

export default defineConfig({
  testDir: 'e2e',
  workers: 3,
  timeout: 20_000,
  use: {
    baseURL: process.env.SERVER ?? 'http://localhost:8000',
    reducedMotion: 'reduce',
    launchOptions: { executablePath: process.env.CHROME },
    screenshot: 'only-on-failure',
  },
  projects: [
    { name: 'login', testMatch: 'login.ts' },
    { name: 'dashboard', dependencies: ['login'], use: { storageState: 'test-results/session.json' } },
  ],
});
