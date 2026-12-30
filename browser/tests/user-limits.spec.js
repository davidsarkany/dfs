import { button, chooseFiles, expectUploaded, fileRow, open, openPanel, save, upload } from "../support/pages.js";
import { expect, people, test } from "../support/test.js";

const allowance = (page) => page.locator("#allowance");
const note = (name, size) => ({ name, mimeType: "text/plain", buffer: Buffer.alloc(size) });

test("a User sees what is allowed and what is used", async ({ page, admin }) => {
  await admin.limitUser(people.eve.id, { max_storage: "10KB", max_file_size: "4KB", max_expiry_days: 14 });
  await open(page, "/-/");
  await expect(allowance(page)).toContainText("You have used 0 B of your storage of 10 KB.");
  await expect(allowance(page)).toContainText("Largest File: 4 KB.");
  await expect(allowance(page)).toContainText("Longest expiry, in days after the upload: 14.");
  await page.getByText("For new files:").click();
  await expect(page.getByLabel("Days until expiry").first()).toHaveValue("14");
  await chooseFiles(page, note("note.txt", 2048));
  await expectUploaded(page, "note.txt");
  await expect(allowance(page)).toContainText("You have used 2 KB of your storage of 10 KB.");
  await expect(fileRow(page, "note.txt")).toContainText("14 days left");
});

test("an Upload without room can be continued after a File was deleted", async ({ page, admin, eve }) => {
  await admin.limitUser(people.eve.id, { max_storage: "10KB" });
  await eve.upload("old.txt", { size: 8192 });
  await open(page, "/-/");
  await chooseFiles(page, note("new.txt", 4096));
  await expect(upload(page, "new.txt")).toContainText("There is not enough room for this file in your storage: 2 KB is left.");
  const panel = await openPanel(page, "old.txt");
  await button(panel, "Delete File").click();
  await button(panel, "Delete for good").click();
  await expect(fileRow(page, "old.txt")).toHaveCount(0);
  await button(upload(page, "new.txt"), "Continue").click();
  await expectUploaded(page, "new.txt");
  await expect(allowance(page)).toContainText("You have used 4 KB of your storage of 10 KB.");
});

test("the panel offers a User only what the longest expiry allows", async ({ page, admin, eve }) => {
  await admin.limitUser(people.eve.id, { max_expiry_days: 10 });
  await eve.upload("report.pdf", { expiry_days: 3 });
  await open(page, "/-/");
  let panel = await openPanel(page, "report.pdf");
  await expect(panel.getByRole("radio", { name: /^Keep/ })).toBeChecked();
  await expect(panel.getByRole("radio", { name: "Never" })).toBeHidden();
  await panel.getByLabel("Days until expiry").fill("11");
  await save(panel);
  await expect(panel.getByRole("alert").first()).toContainText("Your User Limits do not allow this expiry. This File can expire at");
  await expect(panel.getByLabel("Days until expiry")).toBeFocused();
  await panel.getByRole("radio", { name: /^The longest that you can choose/ }).check();
  await expect(panel.getByLabel("Days until expiry")).toHaveValue("");
  await save(panel);
  await expect(panel).toBeHidden();
  await expect(fileRow(page, "report.pdf")).toContainText("10 days left");

  await admin.limitUser(people.eve.id, {});
  panel = await openPanel(page, "report.pdf");
  await panel.getByRole("radio", { name: "Never" }).check();
  await save(panel);
  await expect(fileRow(page, "report.pdf").getByText("Never", { exact: true })).toBeVisible();
});
