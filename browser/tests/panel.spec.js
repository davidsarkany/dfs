// The panel with the settings of a File.

import { button, chooseFiles, expectNotice, expectUploaded, fileNames, fileRow, loaded, open, openedPanel, openPanel, save, settingsButton, stopClock } from "../support/pages.js";
import { anyChunk, cut, hold, holdAnswer, record, refuse, request } from "../support/network.js";
import { expect, people, test } from "../support/test.js";

const limits = request("PUT", /^files\/\w+\/limits$/);
const maximum = (panel) => panel.getByLabel("Maximum number of Downloads");
const days = (panel) => panel.getByLabel("Days until expiry");
const password = (panel) => panel.getByLabel("New Download Password");
const unsaved = (panel) => panel.getByRole("group", { name: "Close without saving?" });

test("what was changed is saved, and the User is back at the File", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await stopClock(page);
  await open(page, "/-/");
  const sent = record(page);
  const panel = await openPanel(page, "report.pdf");
  await expect(panel.getByRole("heading", { name: "report.pdf" })).toBeFocused();
  await days(panel).fill("30");
  await expect(panel.getByLabel("In a number of days from now")).toBeChecked();
  await maximum(panel).fill("5");
  await save(panel);

  await expect(panel).toBeHidden();
  await expectNotice(page, "The changes have been saved.");
  await expect(settingsButton(page, "report.pdf")).toBeFocused();
  await expect(fileRow(page, "report.pdf")).toContainText("30 days left");
  await expect(fileRow(page, "report.pdf")).toContainText("0 of 5");
  expect(sent).toEqual(["PUT files/…/limits"]);
  expect((await eve.file("report.pdf")).max_downloads).toBe(5);
  await page.clock.runFor(10_000);
  await expect(page.locator("#notice")).toBeEmpty();
});

test("a generated Download Password protects the File until it is removed", async ({ page, eve }) => {
  const { direct_link: link } = await eve.upload("report.pdf");
  await open(page, "/-/");
  const status = async (chosen) => (await fetch(link, chosen && { headers: { Authorization: `Basic ${btoa(`:${chosen}`)}` } })).status;
  let panel = await openPanel(page, "report.pdf");
  await button(panel, "Generate password").click();
  await expect(password(panel)).toHaveValue(/^\w{16}$/);
  const generated = await password(panel).inputValue();
  await save(panel);
  await expect(fileRow(page, "report.pdf").getByText("Password", { exact: true })).toBeVisible();
  expect(await status()).toBe(401);
  expect(await status(generated)).toBe(200);

  panel = await openPanel(page, "report.pdf");
  await expect(password(panel)).toHaveValue("");
  await panel.getByLabel("Remove Download Password").check();
  await expect(password(panel)).toBeDisabled();
  await save(panel);
  await expect(fileRow(page, "report.pdf").getByText("Password", { exact: true })).toBeHidden();
  expect(await status()).toBe(200);
});

test("every way of closing leads back to where the User was", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/?sort=size");
  for (const close of [
    (panel) => button(panel, "Close").click(),
    () => page.keyboard.press("Escape"),
    () => page.mouse.click(20, 300), // beside the panel
    () => page.goBack(),
  ]) {
    const panel = await openPanel(page, "report.pdf");
    await close(panel);
    await expect(panel).toBeHidden();
    await expect(page).toHaveURL("/-/?sort=size");
    await expect(settingsButton(page, "report.pdf")).toBeFocused();
  }
});

test("nothing that was entered is lost without a question", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const panel = await openPanel(page, "report.pdf");
  await maximum(panel).fill("7");
  await password(panel).fill("open sesame");
  for (const close of [() => page.keyboard.press("Escape"), () => page.goBack()]) {
    await close();
    await expect(button(unsaved(panel), "Go on editing")).toBeFocused();
    await button(unsaved(panel), "Go on editing").click();
    await expect(unsaved(panel)).toBeHidden();
    await expect(maximum(panel)).toHaveValue("7");
    await expect(password(panel)).toHaveValue("open sesame");
  }
  await button(panel, "Close").click();
  await button(unsaved(panel), "Close without saving").click();
  await expect(panel).toBeHidden();

  await openPanel(page, "report.pdf");
  await expect(maximum(panel)).toHaveValue("");
  await expect(password(panel)).toHaveValue("");
  expect((await eve.file("report.pdf")).max_downloads).toBeUndefined();
});

test("a wrong value is explained at its field, and nothing is saved before it is right", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const sent = record(page);
  const panel = await openPanel(page, "report.pdf");
  await password(panel).fill("open sesame");
  await maximum(panel).fill("0");
  await save(panel);
  await expect(panel.getByRole("alert").first()).toContainText("The maximum number of Downloads must be a whole number from 1");
  await expect(maximum(panel)).toBeFocused();
  await expect(maximum(panel)).toHaveAttribute("aria-invalid", "true");
  await expect(password(panel)).toHaveValue("open sesame");
  expect(sent).toEqual([]);

  await maximum(panel).fill("3");
  await save(panel);
  await expect(panel).toBeHidden();
  expect(sent).toEqual(["PUT files/…/password", "PUT files/…/limits"]);
});

test("after something was saved only partly, the panel says so and sends only the rest", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const sent = record(page);
  const accept = await refuse(page, limits, 507, "limits-disk-full", "The disk is full.");
  const panel = await openPanel(page, "report.pdf");
  await password(panel).fill("open sesame");
  await maximum(panel).fill("3");
  await save(panel);
  await expect(panel.getByRole("alert").first())
    .toHaveText("The Download Password has been saved. The File Limits have not been changed. The disk is full.");
  await expect(maximum(panel)).toHaveValue("3");
  expect((await eve.file("report.pdf")).has_password).toBe(true);

  await accept();
  sent.length = 0;
  await save(panel);
  await expect(panel).toBeHidden();
  expect(sent).toEqual(["PUT files/…/limits"]);
  expect((await eve.file("report.pdf")).max_downloads).toBe(3);
});

test("nothing closes the panel while it is saving", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const sent = record(page);
  const saving = await hold(page, limits);
  const panel = await openPanel(page, "report.pdf");
  await maximum(panel).fill("3");
  await save(panel);
  await saving.arrived;
  await expect(panel.getByRole("status").filter({ hasText: "Saving…" })).toBeFocused();
  await expect(maximum(panel)).toBeDisabled();
  await expect(button(panel, "Save changes")).toBeDisabled();
  await page.keyboard.press("Escape");
  await button(panel, "Close").click();
  await page.goBack();
  // The panel goes forward to its place in the history. When it is there, all three have been handled.
  await expect.poll(() => page.evaluate(() => Boolean(history.state?.panel))).toBe(true);
  await expect(panel).toBeVisible();
  await expect(unsaved(panel)).toBeHidden();
  saving.release();
  await expect(panel).toBeHidden();
  expect(sent).toEqual(["PUT files/…/limits"]);
});

for (const { change, before, after } of [
  { change: "set", before: undefined, after: 1 },
  { change: "removed", before: 5, after: undefined },
]) {
  test(`a maximum that is ${change} in another window while only the expiry is being saved stays so`, async ({ page, eve }) => {
    const { id } = await eve.upload("report.pdf", before && { max_downloads: before });
    await open(page, "/-/");
    const saving = await hold(page, limits);
    const panel = await openPanel(page, "report.pdf");
    await days(panel).fill("30");
    await save(panel);
    await saving.arrived; // the panel has read the File for the last time
    await eve.call("PUT", `files/${id}/limits`, { data: { expiry: "never", max_downloads: after } });
    expect((await eve.file("report.pdf")).max_downloads).toBe(after);

    saving.release();
    await expect(panel).toBeHidden();
    const file = await eve.file("report.pdf");
    expect(file.max_downloads).toBe(after);
    expect(file.expires_at).toBeDefined();
    await expect(fileRow(page, "report.pdf")).toContainText("30 days left");
  });
}

test("a maximum is removed together with a change of the expiry", async ({ page, eve }) => {
  await eve.upload("report.pdf", { max_downloads: 5 });
  await open(page, "/-/");
  const panel = await openPanel(page, "report.pdf");
  await days(panel).fill("30");
  await maximum(panel).fill("");
  await save(panel);
  await expect(panel).toBeHidden();
  const file = await eve.file("report.pdf");
  expect(file.max_downloads).toBeUndefined();
  expect(file.expires_at).toBeDefined();
});

test("the end of an Upload brings the panel up to date without what is being entered", async ({ page, eve }) => {
  const { id } = await eve.upload("report.pdf", { max_downloads: 2 });
  await open(page, "/-/");
  const sending = await hold(page, anyChunk);
  await chooseFiles(page, { name: "new.txt", mimeType: "text/plain", buffer: Buffer.from("new") });
  await sending.arrived;
  const panel = await openPanel(page, "report.pdf");
  await password(panel).fill("open ses");
  await eve.call("PUT", `files/${id}/limits`, { data: { expiry: "never", max_downloads: 9 } }); // in another window

  sending.release();
  await expectUploaded(page, "new.txt");
  await expect(maximum(panel)).toHaveValue("9");
  await expect(password(panel)).toHaveValue("open ses");
  await expect(password(panel)).toBeFocused();
  await page.keyboard.type("ame");
  await expect(password(panel)).toHaveValue("open sesame");
});

test("deleting asks first, and goes on at the next File", async ({ page, eve }) => {
  for (const name of ["old.txt", "middle.txt", "new.txt"]) {
    await eve.upload(name);
  }
  await stopClock(page);
  await open(page, "/-/");
  const sent = record(page);
  const panel = await openPanel(page, "middle.txt");
  await button(panel, "Delete File").click();
  const question = panel.getByRole("group", { name: "Delete “middle.txt” for good? Its links will stop working." });
  await expect(button(question, "Cancel")).toBeFocused();
  await button(question, "Cancel").click();
  await expect(button(panel, "Delete File")).toBeFocused();
  expect(sent).toEqual([]);

  await button(panel, "Delete File").click();
  await button(question, "Delete for good").click();
  await expect(panel).toBeHidden();
  await expectNotice(page, "The File has been deleted.");
  await expect(fileNames(page)).toHaveText(["new.txt", "old.txt"]);
  await expect(settingsButton(page, "old.txt")).toBeFocused();
  expect((await eve.files()).map(({ name }) => name)).toEqual(["new.txt", "old.txt"]);
});

test("a File that was deleted in another window cannot be changed any more", async ({ page, eve }) => {
  const { id } = await eve.upload("report.pdf");
  await open(page, "/-/");
  const panel = await openPanel(page, "report.pdf");
  await maximum(panel).fill("3");
  await eve.call("DELETE", `files/${id}`);
  await save(panel);
  await expect(panel.getByRole("alert").first()).toHaveText("This File is no longer available. It may have been deleted meanwhile.");
  await expect(button(panel, "Save changes")).toBeHidden();
  await button(panel, "Close").click();
  await expect(panel).toBeHidden();
  await expect(page.getByText("You have no Files yet.")).toBeVisible();
});

test("whoever is signed out while entering something can sign in elsewhere and save", async ({ page, context, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const panel = await openPanel(page, "report.pdf");
  await maximum(panel).fill("3");
  await context.clearCookies();
  await save(panel);
  await expect(panel.getByText("You are signed out. Please sign in again.")).toBeVisible();
  await expect(maximum(panel)).toHaveValue("3");

  const opened = context.waitForEvent("page");
  await panel.getByRole("link", { name: "Sign in in another window" }).click();
  const other = await opened;
  await other.getByLabel("Username").fill("eve");
  await other.getByLabel("Password").fill(people.eve.password);
  await button(other, "Sign in").click();
  await expect(other).toHaveURL("/-/");
  await save(panel);
  await expect(panel).toBeHidden();
  expect((await eve.file("report.pdf")).max_downloads).toBe(3);
});

test("the panel is open again after a reload and after Forward", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const panel = await openPanel(page, "report.pdf");
  await page.reload();
  await loaded(page);
  await openedPanel(page, "report.pdf");
  await page.goBack();
  await expect(panel).toBeHidden();
  await page.goForward();
  await openedPanel(page, "report.pdf");
});

test("a late answer for one File does not get into the panel of another", async ({ page, eve }) => {
  const { id } = await eve.upload("slow.txt", { max_downloads: 7 });
  await eve.upload("other.txt", { max_downloads: 2 });
  await open(page, "/-/");
  const answer = await holdAnswer(page, request("GET", `files/${id}`));
  await settingsButton(page, "slow.txt").click();
  await answer.arrived;
  await page.keyboard.press("Escape");
  const panel = await openPanel(page, "other.txt");
  await answer.release();
  await expect(panel.getByRole("heading", { name: "other.txt" })).toBeVisible();
  await expect(maximum(panel)).toHaveValue("2");
});

test("settings that cannot be loaded can be tried again", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  const repair = await cut(page, request("GET", /^files\/\w+$/));
  await settingsButton(page, "report.pdf").click();
  const panel = page.getByRole("dialog", { name: "report.pdf" });
  await expect(panel.getByText("The server cannot be reached.")).toBeVisible();
  await expect(button(panel, "Save changes")).toBeHidden();
  await repair();
  await button(panel, "Try again").click();
  await openedPanel(page, "report.pdf");
});
