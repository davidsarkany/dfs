// How Admins manage Users and the Files of others.

import { button, expectNotice, fileNames, fileRow, loaded, open, openPanel, save, settingsButton, stopClock } from "../support/pages.js";
import { cut, record, request } from "../support/network.js";
import { expect, people, test } from "../support/test.js";

test.use({ signedInAs: "admin" });

const userRow = (page, name) => page.locator("#users").getByRole("row").filter({ hasText: name });
const pageOf = (name) => `/-/users/${people[name].id}`;

test("only Admins get to the Users", async ({ page, openBrowserAs }) => {
  await open(page, "/-/");
  await page.getByRole("link", { name: "Users" }).click();
  await expect(userRow(page, "eve")).toBeVisible();

  const user = await openBrowserAs("eve");
  await open(user, "/-/");
  await expect(user.getByRole("link", { name: "API Keys" })).toBeVisible();
  await expect(user.getByRole("link", { name: "Users" })).toBeHidden();
  await user.goto("/-/users");
  await expect(user.getByRole("heading", { name: "Not available" })).toBeVisible();
  await expect(user.locator("body")).not.toContainText("admin");
});

test("the list says who everybody is and what they use", async ({ page, admin, eve }) => {
  const dave = await admin.createUser("dave", "the password of dave", {});
  await admin.call("PATCH", `users/${dave.id}`, { data: { is_disabled: true } });
  await admin.limitUser(people.eve.id, { max_storage: "10KB" });
  await eve.upload("report.pdf", { size: 2048 });
  await eve.startUpload("film.mp4", { size: 1024 });
  await open(page, "/-/users");
  await expect(page.locator("#users .to-user")).toHaveText(["admin", "dave", "eve"]);
  await expect(userRow(page, "eve").getByRole("cell")).toHaveText(
    ["eve", /User$/, /Active$/, /1 \(2 KB\)$/, /1 \(1 KB\)$/, /3 KB of 10 KB$/], { useInnerText: true });
  await expect(userRow(page, "dave").getByText("Disabled")).toBeVisible();
  await expect(page.locator("#users").getByRole("row").first().getByText("Admin", { exact: true })).toBeVisible();
});

test("a new User can sign in, and a mistake loses nothing but the password", async ({ page, openBrowserAs }) => {
  await open(page, "/-/users");
  await page.getByLabel("Username").fill("eve");
  await page.getByLabel("New password").fill("a first password");
  await page.getByLabel("Admin: can manage every File").check();
  await button(page, "Create User").click();
  await expect(page.getByRole("alert")).toHaveText("There already is a User with this username.");
  await expect(page.getByLabel("Username")).toBeFocused();
  await expect(page.getByLabel("Username")).toHaveValue("eve");
  await expect(page.getByLabel("New password")).toHaveValue("");
  await expect(page.getByLabel("Admin: can manage every File")).toBeChecked();

  await page.getByLabel("Username").fill("frank");
  await button(page, "Generate password").click();
  const password = await page.getByLabel("New password").inputValue();
  await button(page, "Create User").click();
  await expectNotice(page, "The User has been created.");
  await expect(userRow(page, "frank").getByText("Admin", { exact: true })).toBeVisible();
  await expect(page.getByLabel("Username")).toHaveValue("");

  const frank = await openBrowserAs(null);
  await open(frank, "/-/sign-in");
  await frank.getByLabel("Username").fill("frank");
  await frank.getByLabel("Password").fill(password);
  await button(frank, "Sign in").click();
  await expect(frank.getByRole("link", { name: "Users" })).toBeVisible();
});

test("a User can be disabled and enabled again", async ({ page, openBrowserAs }) => {
  const user = await openBrowserAs("eve");
  await open(user, "/-/");
  await open(page, pageOf("eve"));
  await button(page, "Disable User").click();
  await expectNotice(page, "The User is disabled.");
  await expect(page.locator("#notice")).toBeFocused();
  await expect(page.getByText("Disabled", { exact: true })).toBeVisible();
  await user.reload();
  await expect(user).toHaveURL("/-/sign-in");

  await button(page, "Enable User").click();
  await expectNotice(page, "The User is enabled.");
  await expect(button(page, "Disable User")).toBeVisible();
  await expect(page.getByText("Disabled", { exact: true })).toBeHidden();
});

test("a User can be made an Admin and the reverse", async ({ page }) => {
  await open(page, pageOf("eve"));
  await button(page, "Make an Admin").click();
  await expectNotice(page, "The User is an Admin now.");
  await expect(page.getByText("the User Limits are kept but do not apply")).toBeVisible();
  await button(page, "Make an ordinary User").click();
  await expectNotice(page, "The User is no longer an Admin.");
  await expect(button(page, "Make an Admin")).toBeVisible();
});

test("Admins cannot do to themselves what only another Admin may do", async ({ page }) => {
  await open(page, pageOf("admin"));
  await expect(page.getByText("You cannot disable or delete yourself")).toBeVisible();
  await expect(page.getByRole("main").getByRole("button")).toHaveCount(0);
  await expect(page.getByRole("link", { name: "Delete User" })).toBeHidden();
  await page.goto(`${pageOf("admin")}/delete`);
  await expect(page.getByRole("heading", { name: "Request refused" })).toBeVisible();
});

test("User Limits are kept in the form after a mistake, and shown after they are set", async ({ page }) => {
  await open(page, pageOf("eve"));
  await page.getByRole("link", { name: "Change User Limits" }).click();
  await page.getByLabel("Total storage").fill("20GB");
  await page.getByLabel("Largest File").fill("1.5GB");
  await page.getByLabel("Longest expiry, in days").fill("30");
  await button(page, "Change User Limits").click();
  await expect(page.getByRole("alert")).toContainText("The largest File must be a whole number with a unit");
  await expect(page.getByLabel("Largest File")).toBeFocused();
  await expect(page.getByLabel("Largest File")).toHaveValue("1.5GB");
  await expect(page.getByLabel("Total storage")).toHaveValue("20GB");
  await expect(page.getByLabel("Longest expiry, in days")).toHaveValue("30");

  await page.getByLabel("Largest File").fill("1536MB");
  await button(page, "Change User Limits").click();
  await expect(page).toHaveURL(pageOf("eve"));
  await expectNotice(page, "The User Limits are set.");
  const box = page.locator("section").filter({ has: page.getByRole("heading", { name: "User Limits" }) });
  await expect(box).toContainText("Total storage: 0 B of 20 GB");
  await expect(box).toContainText("Largest File: 1.5 GB");
  await expect(box).toContainText("Longest expiry, in days: 30");
  await page.reload();
  await loaded(page);
  await expect(page.locator("#notice")).toBeEmpty(); // it is not said again
});

test("a new password signs a User out", async ({ page, openBrowserAs }) => {
  const user = await openBrowserAs("eve");
  await open(user, "/-/");
  await open(page, pageOf("eve"));
  await page.getByRole("link", { name: "Set new password" }).click();
  await page.getByLabel("New password").fill("another long password");
  await button(page, "Set new password").click();
  await expect(page).toHaveURL(pageOf("eve"));
  await expectNotice(page, "The new password is set. The User is signed out on all devices.");
  await user.reload();
  await expect(user).toHaveURL("/-/sign-in");
});

test("deleting a User asks again if the number of their Files has changed", async ({ page, admin, eve }) => {
  await eve.upload("one.txt", { size: 1024 });
  await open(page, `${pageOf("eve")}/delete`);
  await expect(page.getByRole("main")).toContainText("User: eve");
  await expect(page.getByRole("main")).toContainText("Files: 1 (1 KB)");
  await eve.upload("two.txt", { size: 1024 });
  const remove = button(page, "Delete User and Files");
  await remove.click();
  await expect(page.getByRole("alert")).toHaveText("The number of Files has changed meanwhile, so nothing has been deleted. Please check it again.");
  await expect(page.getByRole("main")).toContainText("Files: 2 (2 KB)");
  expect((await admin.call("GET", "users")).users).toHaveLength(2);

  await remove.click();
  await expect(page).toHaveURL("/-/users");
  await expectNotice(page, "The User has been deleted.");
  await expect(userRow(page, "eve")).toHaveCount(0);
  await expect(userRow(page, "admin")).toBeVisible();
});

test("a User cannot be deleted as long as the new number of their Files is not known", async ({ page, eve }) => {
  await open(page, `${pageOf("eve")}/delete`);
  await eve.upload("one.txt");
  const repair = await cut(page, request("GET", "users/2"));
  const remove = button(page, "Delete User and Files");
  await remove.click();
  await expect(page.getByRole("alert")).toHaveText("The server cannot be reached. Please try again.");
  await expect(remove).toBeDisabled();
  await repair();
  await button(page, "Try again").click();
  await expect(page.getByRole("main")).toContainText("Files: 1 (1000 B)");
  await expect(page.getByRole("alert")).toContainText("The number of Files has changed meanwhile");
  await expect(remove).toBeEnabled();
});

test("an Admin manages the Files of a User and stays in their list", async ({ page, admin, eve }) => {
  await admin.limitUser(people.eve.id, { max_expiry_days: 5 });
  await eve.upload("large.txt", { size: 3000, expiry_days: 5 });
  await eve.upload("small.txt", { size: 1000, expiry_days: 5 });
  await eve.upload("medium.txt", { size: 2000, expiry_days: 5 });
  await admin.upload("of the admin.txt");
  const sent = record(page);
  await stopClock(page);
  await open(page, pageOf("eve"));
  await page.getByRole("link", { name: "Files" }).click();
  await expect(fileNames(page)).toHaveText(["medium.txt", "small.txt", "large.txt"]);
  await page.getByRole("link", { name: "Size" }).click();
  await expect(fileNames(page)).toHaveText(["large.txt", "medium.txt", "small.txt"]);

  // The User Limits do not apply to an Admin.
  let panel = await openPanel(page, "medium.txt");
  await panel.getByLabel("Days until expiry").fill("100");
  await save(panel);
  await expect(fileRow(page, "medium.txt")).toContainText("100 days left");
  panel = await openPanel(page, "medium.txt");
  await button(panel, "Delete File").click();
  await button(panel, "Delete for good").click();
  await expectNotice(page, "The File has been deleted.");
  await expect(fileNames(page)).toHaveText(["large.txt", "small.txt"]);
  await expect(settingsButton(page, "small.txt")).toBeFocused();
  await expect(page).toHaveURL(`${pageOf("eve")}/files?sort=-size`);
  expect(sent).toEqual(["PUT files/…/limits", "DELETE files/…"]);
  await page.getByRole("link", { name: "eve" }).click();
  await expect(page).toHaveURL(pageOf("eve"));
  await expect(page.getByRole("main")).toContainText("Files: 2 (3.9 KB)");
});
