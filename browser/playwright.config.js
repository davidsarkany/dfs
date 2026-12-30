import { defineConfig, devices } from "@playwright/test";

const { defaultBrowserType: _, ...desktop } = devices["Desktop Chrome"];
delete desktop.userAgent; // each browser has its own

export default defineConfig({
  testDir: "tests",
  outputDir: "test-results",
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  // A test that fails now and then has to be corrected, not repeated.
  retries: 0,
  // The machines of the pipeline have 2 CPUs, of which Playwright would use one.
  workers: process.env.CI ? 2 : undefined,
  // Only a test that fails needs all this time. A computer with other work can be slow.
  timeout: 60_000,
  expect: { timeout: 15_000 },
  reporter: "list",
  use: {
    ...desktop,
    // In Hungary, and in English: so it shows if a time or a text has not followed the browser.
    locale: "en-GB",
    timezoneId: "Europe/Budapest",
    // test.js takes them itself after a failure. Those of Playwright are taken of every page before it
    // is closed, and that alone breaks the content security policy.
    screenshot: "off",
    // Without a film of the page: Firefox would need half as long again for it. Each step still has the
    // page as it was.
    trace: { mode: "retain-on-failure", screenshots: false },
  },
  projects: ["chromium", "firefox", "webkit"].map((name) => ({ name, use: { browserName: name } })),
});
