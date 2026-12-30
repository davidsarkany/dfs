import { readFile } from "node:fs/promises";
import { button, expectCenteredCard } from "../support/pages.js";
import { contentOf } from "../support/client.js";
import { expect, test } from "../support/test.js";

test.use({ signedInAs: null });

async function download(page) {
  const started = page.waitForEvent("download");
  await button(page, "Download").click();
  const file = await started;
  return { name: file.suggestedFilename(), content: await readFile(await file.path()) };
}

for (const javaScriptEnabled of [true, false]) {
  test.describe(javaScriptEnabled ? "with JavaScript" : "without JavaScript", () => {
    test.use({ javaScriptEnabled });

    test("a Recipient downloads a File", async ({ page, eve }) => {
      const { link } = await eve.upload("žluťoučký report.pdf", { size: 200_000 });
      await page.goto(link);
      await expect(page.getByRole("heading", { name: "žluťoučký report.pdf" })).toBeVisible();
      await expect(page.getByText("195.3 KB")).toBeVisible();
      const { name, content } = await download(page);
      expect(name).toBe("žluťoučký report.pdf");
      expect(content.equals(contentOf("žluťoučký report.pdf", 200_000))).toBe(true);
      expect((await eve.file("žluťoučký report.pdf")).downloads).toBe(1);
    });
  });
}

test("the download card is centered in the viewport", async ({ page, eve }) => {
  const { link } = await eve.upload("report.pdf");
  await page.goto(link);
  await expectCenteredCard(page);
});

test("a protected File needs the Download Password, and only once", async ({ page, eve }) => {
  const { link } = await eve.upload("report.pdf", { password: "open sesame" });
  await page.goto(link);
  await page.getByLabel("Download Password").fill("a wrong one");
  await button(page, "Download").click();
  await expect(page.getByRole("alert")).toHaveText("Wrong Download Password.");
  await page.getByLabel("Download Password").fill("open sesame");
  expect((await download(page)).content.equals(contentOf("report.pdf", 1000))).toBe(true);

  await page.goto(link);
  await expect(button(page, "Download")).toBeVisible();
  await expect(page.getByLabel("Download Password")).toHaveCount(0);
  expect((await download(page)).name).toBe("report.pdf");
});

test("the sheet shows the whole kind of a File, also with five wide letters", async ({ page, eve }) => {
  for (const kind of ["ZIP", "WWWWW", "MMMMM"]) {
    const { link } = await eve.upload(`report.${kind}`);
    await page.goto(link);
    const sheet = page.locator(".kind");
    await expect(sheet).toHaveText(kind);
    const { left, right, textLeft, textRight, width } = await sheet.evaluate((element) => {
      const text = document.createRange();
      text.selectNodeContents(element);
      const box = element.getBoundingClientRect();
      const letters = text.getBoundingClientRect();
      return { left: box.left, right: box.right, textLeft: letters.left, textRight: letters.right, width: box.width };
    });
    expect(textLeft, kind).toBeGreaterThanOrEqual(left);
    expect(textRight, kind).toBeLessThanOrEqual(right);
    if (kind === "ZIP") {
      expect(width).toBeCloseTo(60); // a short one does not change the sheet
    }
  }
});
