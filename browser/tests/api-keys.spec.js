import { answerQuestion, button, expectNotice, open } from "../support/pages.js";
import { holdAnswer, refuse, request } from "../support/network.js";
import { expect, people, test } from "../support/test.js";

const newKey = (page) => page.locator("#key");

async function create(page, name) {
  await page.getByLabel("Name").fill(name);
  await button(page, "Create API Key").click();
}

test("an API Key is shown once, works, and stops working when it is revoked", async ({ page, playwright, server }) => {
  const script = await playwright.request.newContext({ baseURL: server.url });
  const statusWith = async (key) => (await script.get("/api/v1/files", { headers: { Authorization: `Bearer ${key}` } })).status();
  await open(page, "/-/keys");
  await expect(page.getByText("You have no API Keys.")).toBeVisible();
  await create(page, "backup");
  await expectNotice(page, "The API Key has been created. Copy it now: it cannot be seen again.");
  const key = await newKey(page).textContent();
  expect(await statusWith(key)).toBe(200);

  await page.reload();
  const row = page.getByRole("row").filter({ hasText: "backup" });
  await expect(row).toBeVisible();
  await expect(newKey(page)).toBeHidden();
  await expect(page.locator("body")).not.toContainText(key);

  let question = answerQuestion(page, false);
  await button(row, "Revoke backup").click();
  expect(await question).toContain("Revoke “backup” for good?");
  await expect(row).toBeVisible();
  expect(await statusWith(key)).toBe(200);
  question = answerQuestion(page, true);
  await button(row, "Revoke backup").click();
  await question;
  await expectNotice(page, "The API Key has been revoked.");
  await expect(row).toHaveCount(0);
  await expect(page.getByText("You have no API Keys.")).toBeVisible();
  expect(await statusWith(key)).toBe(401);
});

test("the name of an API Key that was refused stays", async ({ page }) => {
  await open(page, "/-/keys");
  await refuse(page, request("POST", "keys"), 507, "keys-disk-full", "The disk is full.");
  await create(page, "backup");
  await expect(page.getByRole("alert")).toHaveText("The disk is full.");
  await expect(page.getByLabel("Name")).toHaveValue("backup");
  await expect(page.getByLabel("Name")).toBeFocused();
});

test("somebody else who has signed in meanwhile does not see the new API Key", async ({ page }) => {
  await open(page, "/-/keys");
  const answer = await holdAnswer(page, request("POST", "keys"));
  // Every key that the page could have painted, even if it is gone again before the test looks.
  await newKey(page).evaluate((key) => {
    window.shownKeys = [];
    new MutationObserver(() => window.shownKeys.push(key.textContent)).observe(key, { childList: true, characterData: true, subtree: true });
  });
  await create(page, "backup");
  await answer.arrived;
  await page.request.post("/api/v1/session", { data: { username: "admin", password: people.admin.password } });
  await answer.release();
  await expect(page.getByRole("alert")).toContainText("Somebody else has signed in meanwhile.");
  await expect(newKey(page)).toBeHidden();
  expect((await page.evaluate(() => window.shownKeys)).filter(Boolean)).toEqual([]);
});
