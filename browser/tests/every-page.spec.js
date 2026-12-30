import { button, loaded, open } from "../support/pages.js";
import { changeAnswer, cut, hold, request } from "../support/network.js";
import { expect, test } from "../support/test.js";

test("a page that takes long says that it is loading", async ({ page }) => {
  const files = await hold(page, request("GET", "files"));
  await page.goto("/-/");
  await files.arrived;
  await expect(page.getByText("Loading…").first()).toBeVisible();
  await expect(page.getByRole("heading", { name: "Drop files here" })).toBeHidden();
  files.release();
  await loaded(page);
  await expect(page.getByRole("heading", { name: "Drop files here" })).toBeVisible();
});

test("a page that cannot be loaded can be tried again", async ({ page }) => {
  const repair = await cut(page, request("GET", "files"));
  await page.goto("/-/");
  await expect(page.getByRole("heading", { name: "Something went wrong" })).toBeFocused();
  await expect(page.getByRole("main")).toContainText("The server cannot be reached. Please try again.");
  await repair();
  await button(page, "Try again").click();
  await expect(page.getByRole("heading", { name: "Drop files here" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Something went wrong" })).toHaveCount(0);
});

test("what does not exist is not available", async ({ page }) => {
  for (const path of ["/-/users/2", "/-/users/999/files", "/no-such-id"]) {
    await page.goto(path);
    await expect(page.getByRole("heading", { name: "Not available" })).toBeVisible();
    await expect(page.getByRole("main")).toContainText("This page does not exist or is no longer available.");
  }
});

test("without HTTPS, the page says why nothing can be uploaded", async ({ page }) => {
  // Tests run on localhost, which browsers trust like HTTPS. This is what they offer elsewhere.
  await page.addInitScript(() => Object.defineProperty(crypto, "subtle", { value: undefined }));
  await open(page, "/-/");
  await expect(page.getByText("Uploading works only over HTTPS.")).toBeVisible();
  await expect(page.getByLabel("Choose files")).toBeHidden();
});

test.describe("behind a proxy that is not trusted", () => {
  test.use({ extraHTTPHeaders: { "X-Forwarded-For": "203.0.113.7" } });

  test("only Admins are warned", async ({ page, openBrowserAs }) => {
    const warning = "The addresses of visitors are not known.";
    await open(page, "/-/");
    await expect(page.locator("body")).not.toContainText(warning);
    const admin = await openBrowserAs("admin");
    await open(admin, "/-/");
    await expect(admin.getByRole("status").filter({ hasText: warning })).toBeVisible();
  });
});

test("the exact times are those of the browser, and what is left is counted by the server", async ({ page, eve }) => {
  await eve.upload("report.pdf", { expiry_days: 5 });
  // The clock of this computer is a week ahead.
  await page.clock.install({ time: Date.now() + 7 * 24 * 60 * 60 * 1000 });
  await changeAnswer(page, request("GET", "files"), ({ files }) => {
    files[0].uploaded_at = "2026-07-05T22:30:00Z";
  });
  await open(page, "/-/");
  const row = page.getByRole("row").filter({ hasText: "report.pdf" });
  await expect(row).toContainText(/Jul 6, 2026, 12:30\sAM/); // 2 hours after UTC in summer
  await expect(row).toContainText("5 days left");
});
