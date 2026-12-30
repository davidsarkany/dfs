import { readdir, rename } from "node:fs/promises";
import { join } from "node:path";
import { button, expectNotice, fileNames, fileRow, open, openPanel, save, settingsButton, stopClock } from "../support/pages.js";
import { changeAnswer, request } from "../support/network.js";
import { expect, test } from "../support/test.js";

test("the newest File is the first, and the list can be sorted", async ({ page, eve }) => {
  await eve.upload("first, medium.txt", { size: 2000 });
  await eve.upload("second, large.txt", { size: 3000 });
  await eve.upload("third, small.txt", { size: 1000 });
  const byAge = ["first, medium.txt", "second, large.txt", "third, small.txt"];
  const bySize = ["third, small.txt", "first, medium.txt", "second, large.txt"];
  // The time of an upload is only known to the second. The server must still know the order.
  await open(page, "/-/");
  await expect(fileNames(page)).toHaveText([...byAge].reverse());

  const size = page.getByRole("link", { name: "Size" });
  const uploaded = page.getByRole("link", { name: "Uploaded" });
  await size.click();
  await expect(fileNames(page)).toHaveText([...bySize].reverse());
  await expect(page.getByRole("columnheader", { name: "Size" })).toHaveAttribute("aria-sort", "descending");
  await size.click();
  await expect(fileNames(page)).toHaveText(bySize);
  await expect(page.getByRole("columnheader", { name: "Size" })).toHaveAttribute("aria-sort", "ascending");
  await uploaded.click();
  await expect(fileNames(page)).toHaveText([...byAge].reverse());

  await page.goBack();
  await expect(fileNames(page)).toHaveText(bySize);
  await page.reload();
  await expect(fileNames(page)).toHaveText(bySize);
});

test("a File says how large it is and what limits it", async ({ page, eve }) => {
  await eve.upload("report.pdf", { size: 1536, expiry_days: 30, max_downloads: 5, password: "open sesame" });
  await eve.upload("song.mp3");
  await open(page, "/-/");
  const report = fileRow(page, "report.pdf");
  await expect(report).toContainText("1.5 KB");
  await expect(report).toContainText("30 days left");
  await expect(report).toContainText("0 of 5");
  await expect(report.getByText("Password", { exact: true })).toBeVisible();
  const song = fileRow(page, "song.mp3");
  await expect(song.getByText("Never", { exact: true })).toBeVisible();
  await expect(song.getByText("Password", { exact: true })).toBeHidden();
  await expect(page.getByText(/^Your Files use 2\.5 KB\. .+ is free on the server\.$/)).toBeVisible();
});

test("a filename is shown as it is, whatever is in it", async ({ page, eve }) => {
  const name = "a  <b>bold &amp; “%s” $& name.txt";
  const { link } = await eve.upload(name);
  await open(page, "/-/");
  await expect(fileNames(page)).toHaveCount(1);
  // toHaveText would take several spaces for one. innerText has only those that can be seen.
  expect(await fileNames(page).innerText()).toBe(name);
  const panel = await openPanel(page, name.replaceAll("  ", " "));
  expect(await panel.getByRole("heading").first().innerText()).toBe(name);
  await button(panel, "Delete File").click();
  const question = panel.getByText(/^Delete “/);
  await expect(question).toBeVisible();
  expect(await question.innerText()).toBe(`Delete “${name}” for good? Its links will stop working.`);
  await expect(page.locator("main b")).toHaveCount(0);

  await page.goto(link);
  expect(await page.getByRole("heading").innerText()).toBe(name);
});

test("the link can be copied, and leads to the Download Page", async ({ page, eve }) => {
  const { link } = await eve.upload("report.pdf");
  await page.addInitScript(() => {
    const clipboard = { writeText: async (text) => { window.copied = text; } };
    Object.defineProperty(navigator, "clipboard", { value: clipboard });
  });
  await stopClock(page);
  await open(page, "/-/");
  await button(page, "Copy link report.pdf").click();
  await expect(button(page, "✓ Copy link report.pdf")).toBeVisible();
  expect(await page.evaluate(() => window.copied)).toBe(link);
  await page.clock.runFor(1500);
  await expect(button(page, "Copy link report.pdf")).toBeEnabled();

  await page.getByRole("link", { name: "report.pdf" }).click();
  await expect(page).toHaveURL(link);
  await expect(page.getByRole("heading", { name: "report.pdf" })).toBeVisible();
});

test("a File that expires while the page is open is marked by itself", async ({ page, eve }) => {
  await eve.upload("report.pdf", { expiry_days: 1 });
  let isOver = false;
  const inSeconds = (seconds) => new Date(Date.now() + seconds * 1000).toISOString();
  await changeAnswer(page, request("GET", "files"), ({ files }) => {
    Object.assign(files[0], isOver ? { expired_at: inSeconds(-5), remove_at: inSeconds(3600) } : { expires_at: inSeconds(10) });
  });
  await page.clock.install();
  await open(page, "/-/");
  await expect(fileRow(page, "report.pdf")).toContainText("Less than a minute left");
  await settingsButton(page, "report.pdf").focus();

  isOver = true;
  await page.clock.runFor(30_000);
  await expect(fileRow(page, "report.pdf").getByText("Expired", { exact: true })).toBeVisible();
  await expect(settingsButton(page, "report.pdf")).toBeFocused();
});

test("an Expired File can be revived by other File Limits", async ({ page, eve, openBrowserAs }) => {
  const { link } = await eve.upload("report.pdf", { max_downloads: 1 });
  const recipient = await openBrowserAs(null);
  await recipient.goto(link);
  const download = recipient.waitForEvent("download");
  await button(recipient, "Download").click();
  await (await download).path();

  await stopClock(page);
  await open(page, "/-/");
  await expect(fileRow(page, "report.pdf").getByText("Expired", { exact: true })).toBeVisible();
  await expect(fileRow(page, "report.pdf")).toContainText("1 of 1");
  const panel = await openPanel(page, "report.pdf");
  await expect(panel.getByText("Expired", { exact: true })).toBeVisible();
  await panel.getByLabel("Maximum number of Downloads").fill("2");
  await save(panel);
  await expectNotice(page, "The changes have been saved.");
  await expect(fileRow(page, "report.pdf").getByText("Expired", { exact: true })).toBeHidden();
  await expect(fileRow(page, "report.pdf")).toContainText("1 of 2");
});

test("a Missing File is marked until its content is back", async ({ page, server, eve }) => {
  const { link } = await eve.upload("lost.zip");
  const directory = join(server.directory, "content");
  const [content] = await readdir(directory);
  await rename(join(directory, content), join(server.directory, "aside"));
  await eve.upload("there.zip");

  await open(page, "/-/");
  await expect(fileRow(page, "lost.zip").getByText("Content missing")).toBeVisible();
  await expect(fileRow(page, "there.zip").getByText("Content missing")).toBeHidden();
  const panel = await openPanel(page, "lost.zip");
  await expect(panel.getByText("The content of this File is not on the server")).toBeVisible();
  await page.goto(link);
  await expect(page.getByRole("heading", { name: "Not available" })).toBeVisible();

  await rename(join(server.directory, "aside"), join(directory, content));
  await open(page, "/-/");
  await expect(fileRow(page, "lost.zip")).toBeVisible();
  await expect(fileRow(page, "lost.zip").getByText("Content missing")).toBeHidden();
  await page.goto(link);
  await expect(button(page, "Download")).toBeVisible();
});
