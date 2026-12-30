import { button, chooseFiles, expectUploaded, fileNames, fileRow, loaded, open, openPanel, save } from "../support/pages.js";
import { expect, people, test } from "../support/test.js";

const LONG = `${"long".repeat(30)}-${"é".repeat(80)}.tar.gz`;

// expectFits expects that nobody has to scroll sideways, and that nothing sticks out
// of the screen, except for what is only there for screen readers.
async function expectFits(page, what) {
  const tooWide = await page.evaluate(() => {
    const root = document.querySelector("dialog[open]") ?? document.body;
    const outside = [...root.querySelectorAll("*")].filter((element) => {
      const { left, right, width } = element.getBoundingClientRect();
      return width > 0 && !element.closest(".hidden") && (left < -1 || right > innerWidth + 1);
    });
    const page = document.documentElement;
    return [...(page.scrollWidth > innerWidth ? [`the page: ${page.scrollWidth} px`] : []), ...outside.map((e) => e.outerHTML.slice(0, 80))];
  });
  expect(tooWide, `${what} is too wide`).toEqual([]);
}

for (const locale of ["en-GB", "hu-HU"]) {
  test.describe(`320 px wide, ${locale}`, () => {
    test.use({ viewport: { width: 320, height: 640 }, locale });

    test("no page is wider than the screen", async ({ page, openBrowserAs, admin, eve }) => {
      await admin.limitUser(people.eve.id, { max_storage: "20GB", max_file_size: "1GB", max_expiry_days: 30 });
      const { link } = await eve.upload(LONG, { expiry_days: 30, max_downloads: 1_000_000, password: "open sesame" });
      await eve.startUpload(`2${LONG}`, { size: 5000, arrived: 1000 });
      await eve.call("POST", "keys", { data: { name: "k".repeat(100) } });
      const adminPage = await openBrowserAs("admin");
      const visitor = await openBrowserAs(null);
      for (const [window, paths] of [
        [page, ["/-/", "/-/keys", "/-/password"]],
        [adminPage, ["/-/users", "/-/users/2", "/-/users/2/files", "/-/users/2/limits", "/-/users/2/delete"]],
        [visitor, ["/-/sign-in", link, "/no-such-id"]],
      ]) {
        for (const path of paths) {
          await window.goto(path);
          await loaded(window);
          await expectFits(window, path);
        }
      }
      await open(page, "/-/");
      await page.locator("#files .to-settings").click();
      await expect(page.locator("#panel .save")).toBeVisible();
      await page.locator("#panel").evaluate((panel) => Promise.all(panel.getAnimations().map((animation) => animation.finished)));
      await expectFits(page, "the panel");
      await page.locator("#panel .ask-delete").click();
      await expect(page.locator("#delete-question")).toBeVisible();
      await expectFits(page, "the question before deleting");
    });
  });
}

test.describe("on a phone", () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true });

  test("a file can be uploaded, sorted, changed and deleted", async ({ page, eve }) => {
    await eve.upload("large.txt", { size: 5000 });
    await open(page, "/-/");
    await chooseFiles(page, { name: "small.txt", mimeType: "text/plain", buffer: Buffer.from("small") });
    await expectUploaded(page, "small.txt");
    await page.getByRole("link", { name: "Size" }).tap();
    await expect(fileNames(page)).toHaveText(["large.txt", "small.txt"]);
    // Nothing is left out: the titles of the columns are beside the values.
    await expect(fileRow(page, "small.txt")).toContainText(/Size\s*5 B\s*Uploaded.*\s*Expiry\s*Never\s*Downloads\s*0/);

    const panel = await openPanel(page, "small.txt");
    expect((await panel.boundingBox()).width).toBeCloseTo(390); // it may still be moving
    await panel.getByLabel("Maximum number of Downloads").fill("3");
    await expect(button(panel, "Save changes")).toBeInViewport();
    await save(panel);
    await expect(fileRow(page, "small.txt")).toContainText("0 of 3");
    await openPanel(page, "small.txt");
    await button(panel, "Delete File").tap();
    await button(panel, "Delete for good").tap();
    await expect(fileNames(page)).toHaveText(["large.txt"]);
  });
});
