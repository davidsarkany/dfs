import { readdir, unlink } from "node:fs/promises";
import { join } from "node:path";
import { answerQuestion, button, chooseFiles, expectUploaded, fileNames, fileRow, loaded, open, openChoice, openPanel, save, stopClock, upload, uploadState } from "../support/pages.js";
import { anyChunk, chunk, cut, hold, loseAnswer, record, recordOffsets, refuse, request } from "../support/network.js";
import { contentOf } from "../support/client.js";
import { expect, people, test } from "../support/test.js";
import { CHUNK } from "../support/server.js";

const start = request("POST", "uploads");

async function expectContent(client, name, size, password = "") {
  const { direct_link: link } = await client.file(name);
  const content = Buffer.from(await (await fetch(link, { headers: { Authorization: `Basic ${btoa(`:${password}`)}` } })).arrayBuffer());
  expect(content.equals(contentOf(name, size)), `the content of ${name}`).toBe(true);
}

// drop lets files fall on the page, like somebody who drags them there.
async function drop(page, ...names) {
  const dataTransfer = await page.evaluateHandle((names) => {
    const data = new DataTransfer();
    for (const name of names) {
      data.items.add(new File([name], name));
    }
    return data;
  }, names);
  await page.locator("body").dispatchEvent("drop", { dataTransfer });
}

test("several files are sent one after another, and all links can be copied at once", async ({ page, eve, onDisk }) => {
  await page.addInitScript(() => {
    const clipboard = { writeText: async (text) => { window.copied = text; } };
    Object.defineProperty(navigator, "clipboard", { value: clipboard });
  });
  await stopClock(page);
  await open(page, "/-/");
  const first = await hold(page, chunk(1));
  const size = 2 * CHUNK + 1000;
  await chooseFiles(page, await onDisk("one.bin", size), await onDisk("two.bin", size));
  await first.arrived;
  await expect(uploadState(page, "one.bin")).toHaveText("Uploading");
  await expect(uploadState(page, "two.bin")).toHaveText("Waiting");
  first.release();
  await expectUploaded(page, "one.bin");
  await expectUploaded(page, "two.bin");
  await expect(fileNames(page)).toHaveText(["two.bin", "one.bin"]);
  await expectContent(eve, "one.bin", size);
  await expectContent(eve, "two.bin", size);

  await button(page, "Copy all links").click();
  await expect(button(page, "✓ Copy all links")).toBeVisible();
  const links = [(await eve.file("one.bin")).link, (await eve.file("two.bin")).link];
  expect(await page.evaluate(() => window.copied)).toBe(links.join("\n"));
});

test("files can be dropped anywhere on the page", async ({ page }) => {
  await open(page, "/-/");
  await drop(page, "dropped 1.txt", "dropped 2.txt");
  await expectUploaded(page, "dropped 1.txt");
  await expectUploaded(page, "dropped 2.txt");
  await expect(fileNames(page)).toHaveText(["dropped 2.txt", "dropped 1.txt"]);
});

test.describe("an interrupted Upload", () => {
  const size = 4 * CHUNK;

  test("goes on by itself where it was after the connection was broken", async ({ page, eve, onDisk }) => {
    await open(page, "/-/");
    const offsets = recordOffsets(page);
    const repair = await cut(page, chunk(2));
    await chooseFiles(page, await onDisk("film.mp4", size));
    await expect(uploadState(page, "film.mp4")).toHaveText("The server cannot be reached. The upload continues by itself as soon as possible.");
    await repair();
    await expectUploaded(page, "film.mp4");
    expect(offsets.filter((offset) => offset === 0), "times that it began at the beginning").toHaveLength(1);
    await expectContent(eve, "film.mp4", size);
  });

  test("goes on after the answer to a chunk was lost, without sending it again", async ({ page, eve, onDisk }) => {
    await stopClock(page); // or it would try again by itself, maybe before the click
    await open(page, "/-/");
    const offsets = recordOffsets(page);
    const repair = await loseAnswer(page, chunk(1));
    await chooseFiles(page, await onDisk("film.mp4", size));
    await button(upload(page, "film.mp4"), "Try now").click();
    await repair();
    await expectUploaded(page, "film.mp4");
    expect(offsets).toEqual([0, 1, 2, 3].map((number) => number * CHUNK));
    await expectContent(eve, "film.mp4", size);
  });

  test("goes on after the server was killed and started again", async ({ page, server, eve, onDisk }) => {
    await open(page, "/-/");
    const offsets = recordOffsets(page);
    const third = await hold(page, chunk(2));
    await chooseFiles(page, await onDisk("film.mp4", size));
    await third.arrived;
    await server.kill();
    third.release();
    await expect(uploadState(page, "film.mp4")).toContainText("The server cannot be reached.");
    await server.start();
    await expectUploaded(page, "film.mp4");
    expect(offsets.filter((offset) => offset < 2 * CHUNK), "chunks that had arrived before").toEqual([0, CHUNK]);
    await expectContent(eve, "film.mp4", size);
  });

  test("goes on where it was when the same file is chosen after a reload", async ({ page, eve, onDisk }) => {
    const film = await onDisk("film.mp4", size);
    await open(page, "/-/");
    const third = await hold(page, chunk(2));
    await chooseFiles(page, film);
    await third.arrived;
    await page.reload();
    await loaded(page);
    await expect(upload(page, "film.mp4")).toContainText("128 KB of 256 KB has arrived.");
    await expect(upload(page, "film.mp4")).toContainText("choose the same file again");

    const offsets = recordOffsets(page);
    third.release();
    await chooseFiles(page, film);
    await expectUploaded(page, "film.mp4");
    expect(offsets).toEqual([2 * CHUNK, 3 * CHUNK]);
    await expect(upload(page, "film.mp4")).toHaveCount(1);
    await expectContent(eve, "film.mp4", size);
  });

  test("stays on the page of a User who is signed out, and goes on after signing in", async ({ page, context, eve, onDisk }) => {
    await open(page, "/-/");
    const second = await hold(page, chunk(1));
    await chooseFiles(page, await onDisk("film.mp4", size), await onDisk("next.txt"));
    await second.arrived;
    expect((await page.request.delete("/api/v1/session", { params: { user: people.eve.id } })).status()).toBe(204); // in another window
    second.release();
    await expect(page.getByText("You are signed out. Please sign in again.").filter({ visible: true })).toBeVisible();
    await expect(uploadState(page, "film.mp4")).toHaveText("Stopped");
    await expect(uploadState(page, "next.txt")).toHaveText("Stopped");

    const opened = context.waitForEvent("page");
    await page.getByRole("link", { name: "Sign in in another window" }).click();
    const other = await opened;
    await other.getByLabel("Username").fill("eve");
    await other.getByLabel("Password").fill(people.eve.password);
    await button(other, "Sign in").click();
    await expect(other).toHaveURL("/-/");
    await button(upload(page, "film.mp4"), "Continue").click();
    await expectUploaded(page, "film.mp4");
    await button(upload(page, "next.txt"), "Continue").click();
    await expectUploaded(page, "next.txt");
    await expect(page.getByText("You are signed out.").filter({ visible: true })).toHaveCount(0);
    await expectContent(eve, "film.mp4", size);
  });

  test("is not continued without its Download Password if its content is lost", async ({ page, server, eve, onDisk }) => {
    const film = await onDisk("film.mp4", size);
    await eve.startUpload("film.mp4", { size, arrived: CHUNK, password: "open sesame" });
    const directory = join(server.directory, "content");
    for (const content of await readdir(directory)) {
      await unlink(join(directory, content));
    }
    await open(page, "/-/");
    await chooseFiles(page, film);
    await expect(uploadState(page, "film.mp4")).toContainText("This upload no longer exists.");
    await button(upload(page, "film.mp4"), "Continue").click();
    await expect(uploadState(page, "film.mp4")).toContainText("This upload no longer exists with its Download Password.");
    await expect(button(upload(page, "film.mp4"), "Continue")).toBeHidden();
    expect(await eve.files()).toEqual([]);

    await openChoice(page);
    await page.getByLabel("New Download Password").first().fill("open sesame");
    await chooseFiles(page, film);
    await expectUploaded(page, "film.mp4");
    expect((await eve.file("film.mp4")).has_password).toBe(true);
    await expectContent(eve, "film.mp4", size, "open sesame");
  });
});

test("the panel and the list can be used without interrupting an Upload", async ({ page, eve }) => {
  await eve.upload("small.txt", { size: 10 });
  await eve.upload("smaller.txt", { size: 5 });
  await open(page, "/-/");
  const second = await hold(page, chunk(1));
  await chooseFiles(page, { name: "film.mp4", mimeType: "video/mp4", buffer: Buffer.alloc(3 * CHUNK) });
  await second.arrived;
  const panel = await openPanel(page, "small.txt");
  await panel.getByLabel("Maximum number of Downloads").fill("4");
  await save(panel);
  await expect(fileRow(page, "small.txt")).toContainText("0 of 4");
  await page.getByRole("link", { name: "Size" }).click();
  await expect(fileNames(page)).toHaveText(["small.txt", "smaller.txt"]);
  await expect(uploadState(page, "film.mp4")).toHaveText("Uploading");

  second.release();
  await expectUploaded(page, "film.mp4");
  await expect(fileNames(page)).toHaveText(["film.mp4", "small.txt", "smaller.txt"]); // still by size
});

test.describe("discarding", () => {
  test("ends a running Upload after a question, and the next file has its turn", async ({ page, eve }) => {
    await open(page, "/-/");
    const offsets = recordOffsets(page);
    const second = await hold(page, chunk(1));
    await chooseFiles(page,
      { name: "wrong.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(3 * CHUNK) },
      { name: "right.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(100) });
    await second.arrived;
    const discard = button(upload(page, "wrong.bin"), "Discard wrong.bin");
    let question = answerQuestion(page, false);
    await discard.click();
    expect(await question).toBe("Discard the upload of “wrong.bin”? What has arrived will be deleted.");
    await expect(uploadState(page, "wrong.bin")).toHaveText("Uploading");

    question = answerQuestion(page, true);
    await discard.click();
    await question;
    await expect(uploadState(page, "wrong.bin")).toHaveText("Discarded");
    await expect(uploadState(page, "wrong.bin")).toBeFocused();
    second.release();
    await second.ended;
    await expectUploaded(page, "right.bin");
    expect(offsets, "two chunks of wrong.bin and the one of right.bin").toEqual([0, CHUNK, 0]);
    await expect(uploadState(page, "wrong.bin")).toHaveText("Discarded");
    expect(await eve.uploads()).toEqual([]);
    expect((await eve.files()).map(({ name }) => name)).toEqual(["right.bin"]);
  });

  test("removes an unfinished Upload from the list", async ({ page, eve }) => {
    await eve.startUpload("old.bin", { size: 3000, arrived: 1000 });
    await eve.startUpload("other.bin", { size: 3000 });
    await open(page, "/-/");
    const question = answerQuestion(page, true);
    await button(upload(page, "old.bin"), "Discard old.bin").click();
    await question;
    await expect(page.getByText("Discarded: old.bin")).toBeFocused();
    await expect(upload(page, "old.bin")).toHaveCount(0);
    await expect(upload(page, "other.bin")).toBeVisible();
    expect((await eve.uploads()).map(({ name }) => name)).toEqual(["other.bin"]);
  });

  test("in another window stops an Upload until the User continues it", async ({ page, eve, onDisk }) => {
    await open(page, "/-/");
    const second = await hold(page, chunk(1));
    await chooseFiles(page, await onDisk("film.mp4", 3 * CHUNK));
    await second.arrived;
    const [{ id }] = await eve.uploads();
    await eve.call("DELETE", `uploads/${id}`);
    second.release();
    await expect(uploadState(page, "film.mp4")).toContainText("This upload no longer exists. It may have been discarded in another window.");
    expect(await eve.uploads()).toEqual([]);
    await button(upload(page, "film.mp4"), "Continue").click();
    await expectUploaded(page, "film.mp4");
    await expectContent(eve, "film.mp4", 3 * CHUNK);
  });
});

test("a file that is refused does not stop the next one", async ({ page, admin, eve }) => {
  await admin.limitUser(people.eve.id, { max_file_size: "1KB" });
  await open(page, "/-/");
  await expect(page.getByText("At most 1 KB each.")).toBeVisible();
  await chooseFiles(page,
    { name: "large.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(1025) },
    { name: "small.bin", mimeType: "application/octet-stream", buffer: Buffer.alloc(1024) });
  await expect(uploadState(page, "large.bin")).toHaveText("The file is too large. Your User Limits allow at most 1 KB for a file.");
  await expect(button(upload(page, "large.bin"), "Continue")).toBeHidden();
  await expectUploaded(page, "small.bin");
  expect((await eve.files()).map(({ name }) => name)).toEqual(["small.bin"]);
});

test("the same file is not sent twice at the same time", async ({ page, eve, onDisk }) => {
  await open(page, "/-/");
  const film = await onDisk("film.mp4", 3 * CHUNK);
  const second = await hold(page, chunk(1));
  await chooseFiles(page, film);
  await second.arrived;
  await chooseFiles(page, film);
  await expect(page.getByRole("alert").filter({ hasText: "Already in the list of uploads: film.mp4" })).toBeVisible();
  second.release();
  await expectUploaded(page, "film.mp4");
  await expect(upload(page, "film.mp4")).toHaveCount(1);
  expect(await eve.files()).toHaveLength(1);
});

test("messages show filenames as they are, also with several spaces", async ({ page, eve, onDisk }) => {
  // A test cannot drop a real folder, so the page is told that everything dropped is one.
  await page.addInitScript(() => {
    DataTransferItem.prototype.webkitGetAsEntry = () => ({ isDirectory: true });
  });
  await eve.startUpload("old  one.bin", { size: 3000 });
  await open(page, "/-/");
  // toHaveText would take several spaces for one. innerText has only those that can be seen.
  const expectMessage = async (start, name) => {
    const message = page.getByText(start);
    await expect(message).toBeVisible();
    expect(await message.innerText()).toBe(`${start} ${name}`);
  };
  const question = answerQuestion(page, true);
  await page.locator("#uploads .discard").click();
  await question;
  await expectMessage("Discarded:", "old  one.bin");
  await drop(page, "my  folder");
  await expectMessage("Folders cannot be uploaded:", "my  folder");

  const film = await onDisk("my  film.mp4", 1000);
  const days = page.locator("#expiry-days");
  await openChoice(page);
  await days.fill("0");
  await chooseFiles(page, film);
  await expectMessage("These files wait until you start them:", "my  film.mp4");
  await days.fill("5");
  const started = await hold(page, start);
  await button(page, "Upload the waiting files").click();
  await started.arrived;
  expect(await page.locator("#uploads .own .name").innerText()).toBe("my  film.mp4");
  await chooseFiles(page, film);
  await expectMessage("Already in the list of uploads:", "my  film.mp4");
  started.release();
  await expectUploaded(page, "my  film.mp4");
});

test("a server error stops an Upload with its reason, and it can be continued", async ({ page, onDisk }) => {
  await open(page, "/-/");
  const accept = await refuse(page, anyChunk, 507, "disk-full", "The server's disk is full.");
  await chooseFiles(page, await onDisk("film.mp4", CHUNK));
  await expect(uploadState(page, "film.mp4")).toHaveText("The server's disk is full.");
  await accept();
  await button(upload(page, "film.mp4"), "Continue").click();
  await expectUploaded(page, "film.mp4");
});

test("the Upload of a File that is deleted then offers its link no more", async ({ page }) => {
  await open(page, "/-/");
  await chooseFiles(page, { name: "note.txt", mimeType: "text/plain", buffer: Buffer.from("note") });
  await expectUploaded(page, "note.txt");
  await expect(upload(page, "note.txt").getByRole("link")).toBeVisible();
  const panel = await openPanel(page, "note.txt");
  await button(panel, "Delete File").click();
  await button(panel, "Delete for good").click();
  await expect(uploadState(page, "note.txt")).toHaveText("This File is no longer available. It may have been deleted meanwhile.");
  await expect(upload(page, "note.txt").getByRole("link")).toHaveCount(0);
});

test.describe("what is chosen for new files", () => {
  const expiry = (page) => page.locator("#choice").getByLabel("Days until expiry");
  const maximum = (page) => page.locator("#choice").getByLabel("Maximum number of Downloads");
  const password = (page) => page.locator("#choice").getByLabel("New Download Password");
  const note = (name) => ({ name, mimeType: "text/plain", buffer: Buffer.from(name) });

  test("applies to them, and one line says what it is", async ({ page, eve }) => {
    await open(page, "/-/");
    const line = page.getByText("For new files:");
    await expect(line).toContainText("Expiry: never · Downloads: no maximum · Download Password: no");
    await openChoice(page);
    await expiry(page).fill("7");
    await maximum(page).fill("3");
    await password(page).fill("open sesame");
    await expect(line).toContainText("Expiry: 7 days · Downloads: at most 3 · Download Password: yes");
    await chooseFiles(page, note("note.txt"));
    await expectUploaded(page, "note.txt");
    await expect(fileRow(page, "note.txt")).toContainText("7 days left");
    await expect(fileRow(page, "note.txt")).toContainText("0 of 3");
    expect(await eve.file("note.txt")).toMatchObject({ max_downloads: 3, has_password: true });
  });

  test("must be right first: files wait until the User starts them", async ({ page, eve }) => {
    await open(page, "/-/");
    const sent = record(page);
    await openChoice(page);
    await expiry(page).fill("0");
    await maximum(page).fill("4");
    await chooseFiles(page, note("a.txt"));
    await chooseFiles(page, note("b.txt"));
    await expect(page.getByRole("alert").filter({ hasText: "The number of days must be a whole number from 1 to 36500." })).toBeVisible();
    await expect(expiry(page)).toBeFocused();
    await expect(page.getByText("These files wait until you start them: a.txt, b.txt")).toBeVisible();

    // The User may be about to enter more, so the correction alone starts nothing.
    await expiry(page).fill("5");
    await password(page).fill("open sesame");
    await password(page).blur();
    await expect(page.getByText("The number of days must be")).toBeHidden();
    await expect(maximum(page)).toHaveValue("4");
    expect(sent).toEqual([]);
    await button(page, "Upload the waiting files").click();
    for (const name of ["a.txt", "b.txt"]) {
      await expectUploaded(page, name);
      expect(await eve.file(name)).toMatchObject({ max_downloads: 4, has_password: true });
      await expect(fileRow(page, name)).toContainText("5 days left");
    }
    await expect(page.getByText("These files wait")).toBeHidden();
  });

  test("never silently loses a Download Password that was entered for waiting files", async ({ page, eve }) => {
    await open(page, "/-/");
    await openChoice(page);
    await password(page).fill("short");
    await chooseFiles(page, note("a.txt"));
    await expect(page.getByRole("alert").filter({ hasText: "The Download Password must have 8 to 128 characters." })).toBeVisible();
    await expect(password(page)).toBeFocused();
    await password(page).fill("");
    await expect(button(page, "Upload the waiting files")).toBeHidden();
    await chooseFiles(page, note("b.txt"));
    await expect(page.getByRole("alert").filter({ hasText: "A Download Password was entered while the files waited" })).toBeVisible();
    expect(await eve.files()).toEqual([]);
    await button(page, "Upload without password").click();
    await expectUploaded(page, "a.txt");
    await expectUploaded(page, "b.txt");
    expect((await eve.file("a.txt")).has_password).toBeUndefined();
  });

  test("applies to a running Upload if its file is chosen again", async ({ page, eve, onDisk }) => {
    const film = await onDisk("film.mp4", 3 * CHUNK);
    await open(page, "/-/");
    const offsets = recordOffsets(page);
    const second = await hold(page, chunk(1));
    await chooseFiles(page, film);
    await second.arrived;
    await openChoice(page);
    await maximum(page).fill("2");
    const again = await hold(page, start);
    await chooseFiles(page, film);
    await again.arrived;
    again.release();
    second.release();
    await expectUploaded(page, "film.mp4");
    expect((await eve.file("film.mp4")).max_downloads).toBe(2);
    expect(offsets.filter((offset) => offset === 0), "times that it began at the beginning").toHaveLength(1);
    await expectContent(eve, "film.mp4", 3 * CHUNK);
  });
});
