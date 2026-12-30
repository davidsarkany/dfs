import { chooseFiles, button, answerQuestion, expectCenteredCard, expectUploaded, fileRow, loaded, open, upload } from "../support/pages.js";
import { chunk, cut, hold, isMeant, request } from "../support/network.js";
import { expect, people, test } from "../support/test.js";
import { CHUNK } from "../support/server.js";

test.describe("signing in", () => {
  test.use({ signedInAs: null });

  test("the sign-in card is centered in the viewport", async ({ page }) => {
    await open(page, "/-/sign-in");
    await expectCenteredCard(page);
  });

  test("every page for Users leads to signing in", async ({ page }) => {
    for (const path of ["/-/", "/-/keys", "/-/password", "/-/users", "/-/users/2/files"]) {
      await page.goto(path);
      await expect(page).toHaveURL("/-/sign-in");
      await expect(page.getByLabel("Username")).toBeVisible();
    }
  });

  test("the right password leads to the start page, and the wrong one can be corrected", async ({ page }) => {
    await open(page, "/-/sign-in");
    await page.getByLabel("Username").fill("eve");
    await page.getByLabel("Password").fill("a wrong password");
    await button(page, "Sign in").click();

    await expect(page.getByRole("alert")).toHaveText("Wrong username or password.");
    await expect(page.getByLabel("Username")).toHaveValue("eve");
    await expect(page.getByLabel("Password")).toHaveValue("");
    await expect(page.getByLabel("Password")).toBeFocused();

    await page.keyboard.type(people.eve.password);
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL("/-/");
    await expect(page.getByRole("navigation")).toContainText("Signed in as eve");
  });

  test("a password that the server has not got stays in its field", async ({ page }) => {
    await open(page, "/-/sign-in");
    await cut(page, request("POST", "session"));
    await page.getByLabel("Username").fill("eve");
    await page.getByLabel("Password").fill(people.eve.password);
    await button(page, "Sign in").click();

    await expect(page.getByRole("alert")).toHaveText("The server cannot be reached. Please try again.");
    await expect(page.getByLabel("Password")).toHaveValue(people.eve.password);
  });
});

test.describe("signing out", () => {
  test("leaves nothing behind, also after going back", async ({ page, eve }) => {
    await eve.upload("secret plans.pdf");
    await open(page, "/-/");
    await expect(fileRow(page, "secret plans.pdf")).toBeVisible();

    await button(page, "Sign out").click();
    await expect(page).toHaveURL("/-/sign-in");
    await page.goBack();
    await expect(page).toHaveURL("/-/sign-in");
    await expect(page.getByLabel("Username")).toBeVisible();
    await expect(page.locator("body")).not.toContainText("secret plans.pdf");
  });

  test("waits for a change that is under way, and shows nothing of the page meanwhile", async ({ page }) => {
    await open(page, "/-/password");
    const isChange = request("PUT", "password");
    const change = await hold(page, isChange);
    const order = [];
    const isSignOut = request("DELETE", "session");
    page.on("request", (sent) => isMeant(isSignOut, sent) && order.push("signing out"));
    page.on("response", (response) => isMeant(isChange, response.request()) && order.push(`password: ${response.status()}`));
    await page.getByLabel("Current password").fill(people.eve.password);
    await page.getByLabel("New password", { exact: true }).fill("another long password");
    await page.getByLabel("New password again").fill("another long password");
    await page.getByRole("main").getByRole("button", { name: "Change password" }).click();
    await change.arrived;

    await button(page, "Sign out").click();
    await expect(page.getByRole("main")).toHaveText("Signing out…");
    await expect(page.getByRole("main")).not.toContainText("password");
    await expect(page.getByRole("link")).toHaveCount(0);

    // The answer signs the browser in again, so signing out must come after it.
    change.release();
    await expect(page).toHaveURL("/-/sign-in");
    expect(order).toEqual(["password: 204", "signing out"]);
    expect((await page.request.get("/api/v1/session")).status()).toBe(401);
  });

  test("says so if it has failed, and can be tried again", async ({ page }) => {
    await open(page, "/-/");
    const repair = await cut(page, request("DELETE", "session"));
    await button(page, "Sign out").click();

    await expect(page.getByRole("heading", { name: "Signing out has failed" })).toBeFocused();
    await expect(page.getByRole("main")).toContainText("This browser may still be signed in. The server cannot be reached.");
    await repair();
    await button(page, "Try again").click();
    await expect(page).toHaveURL("/-/sign-in");
  });

  test("asks while an Upload is running, which goes on if the User stays", async ({ page, eve }) => {
    await open(page, "/-/");
    const second = await hold(page, chunk(1));
    await chooseFiles(page, { name: "film.mp4", mimeType: "video/mp4", buffer: Buffer.alloc(3 * CHUNK) });
    await second.arrived;

    let question = answerQuestion(page, false);
    await button(page, "Sign out").click();
    expect(await question).toContain("An upload is running. Sign out anyway?");
    second.release();
    await expectUploaded(page, "film.mp4");

    const next = await hold(page, chunk(1));
    await chooseFiles(page, { name: "second film.mp4", mimeType: "video/mp4", buffer: Buffer.alloc(3 * CHUNK) });
    await next.arrived;
    question = answerQuestion(page, true);
    await button(page, "Sign out").click();
    await question;
    await expect(page).toHaveURL("/-/sign-in");
    expect((await eve.uploads()).map(({ name }) => name)).toEqual(["second film.mp4"]);
  });
});

test("nothing is done for somebody else who has signed in meanwhile", async ({ page, eve }) => {
  await eve.upload("report.pdf");
  await open(page, "/-/");
  // In another window of the same browser.
  await page.request.post("/api/v1/session", { data: { username: "admin", password: people.admin.password } });
  await chooseFiles(page, { name: "from eve.txt", mimeType: "text/plain", buffer: Buffer.from("eve") });

  await expect(upload(page, "from eve.txt")).toContainText("Somebody else has signed in meanwhile. Please reload the page.");
  await expect(page.getByLabel("Choose files")).toBeHidden();
  await page.reload();
  await loaded(page);
  await expect(page.getByRole("navigation")).toContainText("Signed in as admin");
  await expect(page.getByText("You have no Files yet.")).toBeVisible();
});

test("a new password of one's own signs out the other devices", async ({ page, openBrowserAs }) => {
  const other = await openBrowserAs(null);
  await other.request.post("/api/v1/session", { data: { username: "eve", password: people.eve.password } });
  await open(other, "/-/");
  const newPassword = "another long password";
  const change = page.getByRole("main").getByRole("button", { name: "Change password" });

  await open(page, "/-/password");
  await page.getByLabel("Current password").fill("a wrong password");
  await page.getByLabel("New password", { exact: true }).fill(newPassword);
  await page.getByLabel("New password again").fill(newPassword);
  await change.click();
  await expect(page.getByRole("alert")).toHaveText("The current password is wrong.");
  await expect(page.getByLabel("Current password")).toBeFocused();

  await page.getByLabel("Current password").fill(people.eve.password);
  await page.getByLabel("New password", { exact: true }).fill(newPassword);
  await page.getByLabel("New password again").fill(newPassword);
  await change.click();
  await expect(page).toHaveURL("/-/");
  await expect(page.getByText("Password changed. Your other devices are signed out.")).toBeVisible();
  await other.reload();
  await expect(other).toHaveURL("/-/sign-in");
});
