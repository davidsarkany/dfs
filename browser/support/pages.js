// Where things are on the pages, for the tests in English.

import { expect } from "./test.js";

// open goes to a page and waits until its script has filled it.
export async function open(page, path) {
  await page.goto(path);
  await loaded(page);
}

// stopClock must be called before open. The time of the page stands still then, so nothing on it
// goes away by itself before the test has seen it, however slow the computer is. For the page, time
// passes only with page.clock.runFor.
export async function stopClock(page) {
  const now = Date.now();
  await page.clock.install({ time: now - 60_000 });
  await page.clock.pauseAt(now);
}

export async function loaded(page) {
  await expect(page.locator("main")).toBeVisible();
  await expect(page.locator("#loading")).toBeHidden();
}

export const button = (root, name) => root.getByRole("button", { name, exact: true });

export async function expectCenteredCard(page) {
  for (const viewport of [{ width: 1360, height: 800 }, { width: 390, height: 844 }]) {
    await page.setViewportSize(viewport);
    const card = await page.getByRole("main").boundingBox();
    expect(card.x + card.width / 2).toBeCloseTo(viewport.width / 2, 0);
    expect(card.y + card.height / 2).toBeCloseTo(viewport.height / 2, 0);
  }
}

// The list of Files.
export const fileRow = (page, name) => page.locator("#files").getByRole("row").filter({ hasText: name });
export const fileNames = (page) => page.locator("#files tbody .name").filter({ visible: true });
export const settingsButton = (page, name) => button(page, `Settings ${name}`);

// openPanel opens the settings of a File and returns the panel, when they can be changed.
export async function openPanel(page, name) {
  await settingsButton(page, name).click();
  return openedPanel(page, name);
}

export async function openedPanel(page, name) {
  const panel = page.getByRole("dialog", { name });
  await expect(button(panel, "Save changes")).toBeVisible();
  return panel;
}

export const save = (panel) => button(panel, "Save changes").click();

// The list of Uploads.
export const chooseFiles = (page, ...files) => page.getByLabel("Choose files").setInputFiles(files);
export const upload = (page, name) => page.locator("#uploads").getByRole("listitem").filter({ hasText: name });
export const uploadState = (page, name) => upload(page, name).locator(".state");
export const expectUploaded = (page, name) => expect(uploadState(page, name)).toHaveText("Uploaded");

// The fields for new files.
export const openChoice = (page) => page.getByText("For new files:").click();

// answerQuestion answers the next question that the browser asks in a window of its own, and
// returns the question.
export function answerQuestion(page, isAccepted) {
  return new Promise((resolve) => {
    page.once("dialog", async (dialog) => {
      await (isAccepted ? dialog.accept() : dialog.dismiss());
      resolve(dialog.message());
    });
  });
}

// expectNotice expects a notice that something is done.
export const expectNotice = (page, text) => expect(page.locator("#notice")).toHaveText(text);
