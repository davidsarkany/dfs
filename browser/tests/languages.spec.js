// The texts in Hungarian and English. What the pages do is tested in English only, elsewhere.

import { changeAnswer, hold, chunk, request } from "../support/network.js";
import { loaded, open } from "../support/pages.js";
import { expect, people, test } from "../support/test.js";
import { CHUNK } from "../support/server.js";

const S = "[\\s\\u00a0\\u202f]"; // browsers have several spaces for times and numbers

const languages = {
  "en-GB": {
    lang: "en",
    title: "Start page – DFS",
    settings: "Settings report.pdf",
    file: ["1.5 MB", "Password", "2 of 5", "30 days left"],
    uploadedAt: new RegExp(`Mar 5, 2026, 2:07${S}PM`),
    hours: `5${"\u0020"}hours left`,
    expired: ["Expired", "Removed for good after"],
    never: "Never",
    unfinished: "1.2 KB of 2.4 KB has arrived.",
    space: /^Your Files use 1\.5 MB\. 12\.3 GB is free on the server\.$/,
    choice: "For new files: Expiry: never · Downloads: no maximum · Download Password: no",
    allowance: "You have used 1.5 MB of your storage of 20 GB.",
    question: "Delete “report.pdf” for good? Its links will stop working.",
    askDelete: "Delete File",
    maximum: "Maximum number of Downloads",
    save: "Save changes",
    badMaximum: "The maximum number of Downloads must be a whole number from 1 to 1000000000, or empty.",
    choose: "Choose files",
    uploading: "Uploading",
    uploaded: "Uploaded",
    signIn: ["Username", "Password", "Sign in"],
    wrong: "Wrong username or password.",
    download: ["Download Password", "Download", "Wrong Download Password."],
    notAvailable: ["Not available", "This page does not exist or is no longer available."],
    user: ["Total storage: 1.5 KB of 20 GB", "Largest File: 1.5 GB", "Longest expiry, in days: 30"],
  },
  "hu-HU": {
    lang: "hu",
    title: "Kezdőlap – DFS",
    settings: "Beállítások report.pdf",
    file: ["1,5 MB", "Jelszóval védett", "2 / 5", "még 30 nap"],
    uploadedAt: new RegExp(`2026\\. márc\\. 5\\.${S}14:07`),
    hours: "még 5 óra",
    expired: ["Lejárt", "Végleges törlés ezután"],
    never: "Soha",
    unfinished: "1,2 KB / 2,4 KB érkezett meg.",
    space: /^Az Ön fájljai 1,5 MB helyet foglalnak\. A kiszolgálón 12,3 GB szabad\.$/,
    choice: "Az új fájlokra érvényes: Lejárat: soha · Letöltések: nincs korlát · Letöltési jelszó: nincs",
    allowance: "A tárhelyéből 1,5 MB foglalt, összesen 20 GB áll rendelkezésére.",
    question: "Végleg törli ezt: „report.pdf”? A hivatkozásai nem fognak működni.",
    askDelete: "Fájl törlése",
    maximum: "Letöltések legnagyobb száma",
    save: "Módosítások mentése",
    badMaximum: "A letöltések legnagyobb száma csak 1 és 1000000000 közötti egész szám lehet, vagy üres.",
    choose: "Fájlok kiválasztása",
    uploading: "Feltöltés",
    uploaded: "Feltöltve",
    signIn: ["Felhasználónév", "Jelszó", "Bejelentkezés"],
    wrong: "Hibás felhasználónév vagy jelszó.",
    download: ["Letöltési jelszó", "Letöltés", "Hibás letöltési jelszó."],
    notAvailable: ["Nem elérhető", "Ez az oldal nem létezik, vagy már nem elérhető."],
    user: ["Teljes tárhely: 1,5 KB / 20 GB", "Legnagyobb fájl: 1,5 GB", "Leghosszabb lejárat, napokban: 30"],
  },
};

for (const [locale, words] of Object.entries(languages)) {
  test.describe(locale, () => {
    test.use({ locale });

    test("the list has texts, numbers and times in the language of the browser", async ({ page, eve }) => {
      for (const name of ["report.pdf", "expired.txt", "soon.txt", "endless.txt"]) {
        await eve.upload(name, name === "endless.txt" ? {} : { expiry_days: 30, max_downloads: 5 });
      }
      const inHours = (hours) => new Date(Date.now() + hours * 60 * 60 * 1000).toISOString();
      await changeAnswer(page, request("GET", "files"), (answer) => {
        const byName = Object.fromEntries(answer.files.map((file) => [file.name, file]));
        Object.assign(byName["report.pdf"], { size: 1.5 * 1024 ** 2, downloads: 2, has_password: true, uploaded_at: "2026-03-05T13:07:00Z" });
        Object.assign(byName["expired.txt"], { expired_at: inHours(-1), remove_at: inHours(100) });
        byName["soon.txt"].expires_at = inHours(5);
        Object.assign(answer, { used: 1.5 * 1024 ** 2, free: 12.3 * 1024 ** 3 });
      });
      await open(page, "/-/");
      await expect(page).toHaveTitle(words.title);
      await expect(page.locator("html")).toHaveAttribute("lang", words.lang);
      const row = (name) => page.locator("#files").getByRole("row").filter({ hasText: name });
      for (const text of [...words.file, words.uploadedAt]) {
        await expect(row("report.pdf")).toContainText(text);
      }
      await expect(row("soon.txt")).toContainText(words.hours);
      for (const text of words.expired) {
        await expect(row("expired.txt")).toContainText(text);
      }
      await expect(row("endless.txt").getByText(words.never, { exact: true })).toBeVisible();
      await expect(page.getByText(words.space)).toBeVisible();
    });

    test("the start page and the panel fill their texts", async ({ page, admin, eve }) => {
      await admin.limitUser(people.eve.id, { max_storage: "20GB" });
      await eve.upload("report.pdf", { size: 1.5 * 1024 ** 2 });
      await open(page, "/-/");
      await expect(page.locator("#choice summary")).toContainText(words.choice);
      await expect(page.locator("#allowance")).toContainText(words.allowance);
      await page.getByRole("button", { name: words.settings }).click();
      const panel = page.getByRole("dialog", { name: "report.pdf" });
      await panel.getByLabel(words.maximum).fill("0");
      await panel.getByRole("button", { name: words.save }).click();
      await expect(panel.getByText(words.badMaximum)).toBeVisible();
      await panel.getByRole("button", { name: words.askDelete }).click();
      await expect(panel.getByRole("group", { name: words.question })).toBeVisible();
    });

    test("an Upload says how it goes", async ({ page, eve }) => {
      await eve.startUpload("unfinished.bin", { size: 2500, arrived: 1250 });
      await open(page, "/-/");
      await expect(page.locator("#uploads")).toContainText(words.unfinished);
      const second = await hold(page, chunk(1));
      await page.getByLabel(words.choose).setInputFiles({ name: "film.mp4", mimeType: "video/mp4", buffer: Buffer.alloc(2 * CHUNK) });
      await second.arrived;
      const state = page.getByRole("listitem").filter({ hasText: "film.mp4" }).locator(".state");
      await expect(state).toHaveText(words.uploading);
      second.release();
      await expect(state).toHaveText(words.uploaded);
    });

    test("a Recipient reads their own language", async ({ openBrowserAs, eve }) => {
      const { link } = await eve.upload("report.pdf", { password: "open sesame" });
      const page = await openBrowserAs(null, { locale });
      const [password, download, wrong] = words.download;
      await page.goto(link);
      await page.getByLabel(password).fill("a wrong one");
      await page.getByRole("button", { name: download, exact: true }).click();
      await expect(page.getByRole("alert")).toHaveText(wrong);
      await page.goto("/no-such-id");
      await expect(page.getByRole("heading", { name: words.notAvailable[0] })).toBeVisible();
      await expect(page.getByRole("main")).toContainText(words.notAvailable[1]);
    });

    test("signing in and the page of a User speak it too", async ({ openBrowserAs, admin, eve }) => {
      await admin.limitUser(people.eve.id, { max_storage: "20GB", max_file_size: "1536MB", max_expiry_days: 30 });
      await eve.upload("report.pdf", { size: 1536, expiry_days: 1 });
      const page = await openBrowserAs(null, { locale });
      const [username, password, signIn] = words.signIn;
      await open(page, "/-/sign-in");
      await page.getByLabel(username).fill("admin");
      await page.getByLabel(password).fill("a wrong password");
      await page.getByRole("button", { name: signIn }).click();
      await expect(page.getByRole("alert")).toHaveText(words.wrong);
      await page.getByLabel(password).fill(people.admin.password);
      await page.getByRole("button", { name: signIn }).click();
      await expect(page).toHaveURL("/-/");
      await open(page, "/-/users/2");
      for (const text of words.user) {
        await expect(page.getByRole("main")).toContainText(text);
      }
    });
  });
}

test("no page in Hungarian has a text in English", async ({ openBrowserAs, admin, eve }) => {
  test.setTimeout(240_000); // it opens every page twice, and Firefox with one CPU needs more than a minute
  await admin.limitUser(people.eve.id, { max_storage: "20GB", max_file_size: "1GB", max_expiry_days: 30 });
  const { id, link } = await eve.upload("1.txt", { expiry_days: 5, max_downloads: 5, password: "open sesame" });
  await eve.startUpload("2.txt", { size: 3000, arrived: 1000 });
  await eve.call("POST", "keys", { data: { name: "3" } });
  const paths = {
    eve: ["/-/", "/-/keys", "/-/password", "/-/users"],
    admin: ["/-/", "/-/users", "/-/users/1", "/-/users/1/delete", "/-/users/2", "/-/users/2/files", "/-/users/2/limits", "/-/users/2/password", "/-/users/2/delete"],
    null: ["/-/sign-in", link, `/${id}x/1.txt`],
  };
  // Everything that is written on a page or said to screen readers, also what is hidden now.
  const textsOf = (page) => page.evaluate(() => {
    const texts = new Set([document.title]);
    const read = (root) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (node.nodeType === Node.TEXT_NODE) {
          texts.add(node.textContent);
          continue;
        }
        for (const { name, value } of node.attributes) {
          if (name === "aria-label" || name === "title" || name === "placeholder" || name.startsWith("data-") && value.includes(" ")) {
            texts.add(value);
          }
        }
        if (node instanceof HTMLTemplateElement) {
          read(node.content);
        }
      }
    };
    read(document.body);
    return [...texts].map((text) => text.replace(/\s+/g, " ").trim());
  });
  // A text without at least three letters in a row is a number, a unit or a sign.
  const isWritten = (text) => /\p{L}{3}/u.test(text);
  const data = ["DFS", "admin", "eve", "1.txt", "2.txt", "TXT", link, link.replace(`/${id}/`, `/d/${id}/`)];
  for (const [name, addresses] of Object.entries(paths)) {
    const person = name === "null" ? null : name;
    const english = await openBrowserAs(person, { locale: "en-GB" });
    const hungarian = await openBrowserAs(person, { locale: "hu-HU" });
    for (const path of addresses) {
      await Promise.all([english, hungarian].map(async (page) => {
        await page.goto(path);
        await loaded(page);
      }));
      const inEnglish = new Set(await textsOf(english));
      const inHungarian = (await textsOf(hungarian)).filter(isWritten);
      expect(inHungarian.length, `texts on ${path}`).toBeGreaterThan(2);
      expect(inHungarian.filter((text) => inEnglish.has(text) && !data.includes(text)), `texts on ${path} that are the same`).toEqual([]);
    }
  }
});
