// What each page shows and does. The server sends only the frame of a page; everything in it
// comes from the endpoints.

import { act, alertPlace, ask, get, getSession, leaveSignedOut, onSubmit, openPage, refresher, showBusy, showError, showInstead, showNotice, signOut } from "./page.js";
import { clearPasswords, requirePassword, setUpPassword } from "./password.js";
import { setUpFiles, showFiles, sortOfAddress } from "./files.js";
import { setUpPanel } from "./panel.js";
import { setUpUnfinished, setUpUploads } from "./uploads.js";
import { exactSize, fill, fillElement, formatSize, fromTemplate, showIf, showShare, showTime } from "./text.js";

const byID = (id) => document.getElementById(id);

// idOfAddress is the ID of the File or User that the page is about.
const idOfAddress = encodeURIComponent(location.pathname.split("/")[3] ?? "");

// isGone reports whether an error says that the User of the page is not the one who is signed
// in any more.
const isGone = (error) => error?.code === "signed-out" || error?.code === "other-user";

// The functions for the pages, by the name in the frame. They must get all data before they
// change anything, see openPage.
const pages = {
  "sign-in": async () => {
    const { error } = await ask("GET", "session");
    if (!error) {
      location.replace("/-/");
      return "leaving";
    }
    if (error.code !== "signed-out") {
      throw error;
    }
    onSubmit(byID("sign-in"), async (button) => {
      const { username, password } = byID("sign-in").elements;
      const result = await act(button, "POST", "session", {
        body: { username: username.value, password: password.value },
        fieldFor: () => password,
      });
      if (!result.error) {
        location.replace("/-/");
      } else if (result.error.code !== "unreachable") { // or nobody has got the password
        password.value = "";
      }
    });
    return undefined;
  },

  home: async () => {
    const { settings } = await getSession();
    // finished are the Uploads that the page knows to be Files when it asks for the lists.
    const getLists = async (finished = []) => {
      const [{ uploads }, files] = await Promise.all([get("uploads"), get("files", { query: { sort: sortOfAddress() } })]);
      return { uploads, files, finished };
    };
    const getAllowance = () => get("allowance");
    const [lists, allowance] = await Promise.all([getLists(), getAllowance()]);

    const { default_limits: limits } = allowance;
    byID("expiry-days").value = limits.expiry_days ?? "";
    Object.assign(byID("max-downloads"), { max: settings.max_download_limit, value: limits.max_downloads ?? "" });
    setUpPassword(byID("download-password"), settings.download_password_min_length, settings.password_max_length);
    fillElement(byID("download-password-rule"), settings.download_password_min_length);

    const show = ({ uploads, files, finished }) => {
      unfinished.show(uploads);
      showFiles(files);
      unfinished.page.compare(finished, files.files);
    };
    const refresherOfPage = (load, showFresh) => refresher(load, showFresh, undefined, () => unfinished.isOutdated);
    // refreshAllowance brings what the User is allowed and has used up to date. It has a
    // request of its own, also as a part of refreshLists: so there is only one order of its
    // answers, and none can undo a newer one.
    const refreshAllowance = refresherOfPage(getAllowance, (fresh) => {
      if (showAllowance(fresh, settings)) {
        unfinished.page.recheckChoice();
      }
    });
    const refreshOnlyLists = refresherOfPage(() => getLists(unfinished.page.finished()), show);
    // refreshLists brings the lists and an open panel up to date too, without leaving the page,
    // if that is possible. The links are on the page in any case. It returns the reason if there
    // is no new list.
    const refreshLists = () => {
      const lists = refreshOnlyLists();
      refreshAllowance();
      panel.refresh();
      return lists;
    };
    refreshLists.forget = () => {
      refreshOnlyLists.forget();
      refreshAllowance.forget();
      panel.forget();
    };
    const panel = setUpPanel(settings, refreshLists);
    const unfinished = setUpUnfinished(refreshLists, refreshAllowance);
    // Browsers offer the hash function only over HTTPS or on localhost.
    if (globalThis.crypto?.subtle) {
      setUpUploads(byID("upload"), unfinished, settings.chunk_size);
    } else {
      byID("needs-https").hidden = false;
    }
    setUpFiles(refreshLists);
    show(lists);
    showAllowance(allowance, settings);
    unfinished.page.showChoice();
    return panel.openFromHistory;
  },

  "files-of-user": async () => {
    const { user, settings } = await getSession();
    if (user.is_admin && idOfAddress === String(user.id)) { // for others there is no such page
      location.replace(`/-/${location.search}`);
      return "leaving";
    }
    const getFiles = () => get(`users/${idOfAddress}/files`, { query: { sort: sortOfAddress() } });
    const [owner, files] = await Promise.all([get(`users/${idOfAddress}`), getFiles()]);
    byID("owner").textContent = owner.username;
    byID("owner").href = `/-/users/${owner.id}`;
    const refreshFiles = refresher(getFiles, showFiles);
    const refresh = () => {
      const list = refreshFiles();
      panel.refresh();
      return list;
    };
    const panel = setUpPanel(settings, refresh);
    setUpFiles(refresh);
    showFiles(files);
    return panel.openFromHistory;
  },

  password: async () => {
    const { user, settings } = await getSession();
    const form = byID("change");
    const { username, current, new: chosen, repeat } = form.elements;
    username.value = user.username;
    setUpPassword(chosen, settings.password_min_length, settings.password_max_length);
    requirePassword(chosen);
    onSubmit(form, async (button) => {
      const result = await act(button, "PUT", "password", {
        body: { current: current.value, new: chosen.value, repeat: repeat.value },
        fieldFor: () => current,
      });
      if (result.error) {
        forget(result.error, current, chosen, repeat);
      } else {
        location.assign("/-/?password-changed");
      }
    });
  },

  keys: async () => {
    await getSession();
    const list = byID("keys");
    const show = ({ keys }) => {
      list.replaceChildren(...keys.map((key) => {
        const row = fromTemplate("key-row");
        row.dataset.id = key.id;
        for (const place of row.querySelectorAll(".key-name")) {
          place.textContent = key.name;
        }
        showTime(row.querySelector(".created-at"), key.created_at);
        if (key.last_used_at) {
          showTime(row.querySelector(".last-used"), key.last_used_at);
        }
        showIf(row, { used: key.last_used_at, unused: !key.last_used_at });
        return row;
      }));
      list.closest("table").hidden = keys.length === 0;
      byID("no-keys").hidden = keys.length > 0;
      showBusy();
    };
    show(await get("keys"));
    const created = byID("created");
    // showCreated shows a new key for the only time. Without one, it hides the last one.
    const showCreated = ({ id = "", name = "", key = "" } = {}) => {
      created.dataset.id = id;
      created.querySelector(".key-name").textContent = name;
      byID("key").textContent = key;
      created.hidden = !key;
    };
    // If this fails, the change was made nevertheless.
    const refresh = refresher(() => get("keys"), show, (failure) => {
      if (isGone(failure)) {
        showCreated();
        showError(failure.message);
      }
    });
    const form = byID("create");
    const { name } = form.elements;
    onSubmit(form, async (button) => {
      const { answer, error } = await act(button, "POST", "keys", { body: { name: name.value }, fieldFor: () => name });
      if (error) {
        if (isGone(error)) {
          showCreated();
        }
        return;
      }
      // While the answer was on its way, somebody else may have come to this computer. They must
      // not see the key. If nobody knows, it is shown, because that is not possible later.
      const check = await act(button, "GET", "keys", { stays: true });
      if (isGone(check.error)) {
        showCreated();
        return;
      }
      form.reset();
      showCreated(answer);
      showNotice("key-created");
      refresh();
    });
    list.addEventListener("click", async (event) => {
      const button = event.target.closest(".delete");
      const row = button?.closest("tr");
      if (!row || !window.confirm(fill(button.dataset.confirm, row.querySelector(".key-name").textContent))) {
        return;
      }
      const { error } = await act(button, "DELETE", `keys/${row.dataset.id}`);
      if (isGone(error)) {
        showCreated();
        return;
      }
      if (!error) {
        if (created.dataset.id === row.dataset.id) {
          showCreated();
        }
        showNotice("key-revoked");
        // Whether the list can be refreshed or not. It may be a newer one by now.
        list.querySelector(`tr[data-id="${row.dataset.id}"]`)?.remove();
      }
      refresh();
    });
  },

  users: async () => {
    const { settings } = await getSession();
    const show = ({ users }) => byID("users").replaceChildren(...users.map((user) => {
      const row = fromTemplate("user-row");
      showUser(row, user);
      if (user.is_admin) {
        showIf(row, { "storage-limited": false }); // it does not apply
      }
      return row;
    }));
    show(await get("users"));
    const refresh = refresher(() => get("users"), show); // if it fails, the change was made nevertheless
    const form = byID("create");
    const { username, password, admin } = form.elements;
    setUpUserPassword(settings);
    form.before(alertPlace); // the list can be long
    onSubmit(form, async (button) => {
      const result = await act(button, "POST", "users", {
        body: { username: username.value, password: password.value, is_admin: admin.checked },
        fieldFor: ({ code }) => ({ "bad-username": username, "username-taken": username, "password-length": password })[code],
      });
      if (result.error) {
        forget(result.error, password);
      } else {
        form.reset();
        showNotice("user-created");
        refresh();
      }
    });
  },

  user: async () => {
    const { user: admin, settings } = await getSession();
    const getUser = () => get(`users/${idOfAddress}`);
    const show = (user) => {
      byID("username").textContent = user.username;
      byID("to-files").href = user.id === admin.id ? "/-/" : `/-/users/${user.id}/files`;
      byID("to-password").href = `/-/users/${user.id}/password`;
      byID("to-delete").href = `/-/users/${user.id}/delete`;
      byID("to-limits").href = `/-/users/${user.id}/limits`;
      showUser(byID("content"), user);
      showUserLimits(user.limits, settings.max_file_size);
      showIf(byID("content"), { oneself: user.id === admin.id, other: user.id !== admin.id });
    };
    let user = await getUser();
    show(user);
    const refresh = refresher(getUser, (fresh) => show(user = fresh)); // Files can have come since
    const changes = {
      enable: { body: { is_disabled: false }, notice: "user-is-enabled" },
      disable: { body: { is_disabled: true }, notice: "user-is-disabled" },
      "make-admin": { body: { is_admin: true }, notice: "user-is-admin" },
      "make-user": { body: { is_admin: false }, notice: "user-is-no-admin" },
    };
    for (const button of document.querySelectorAll("[data-change]")) {
      button.addEventListener("click", async () => {
        const { body, notice } = changes[button.dataset.change];
        const { error } = await act(button, "PATCH", `users/${user.id}`, { body });
        if (error) {
          return;
        }
        user = { ...user, ...body };
        show(user);
        showNotice(notice);
        refresh();
      });
    }
  },

  "user-password": () => aboutOther(async (user, settings) => {
    const field = setUpUserPassword(settings);
    onSubmit(byID("change"), async (button) => {
      const result = await act(button, "PUT", `users/${user.id}/password`, { body: { password: field.value }, fieldFor: () => field });
      forget(result.error, field);
      if (!result.error) {
        location.assign(`/-/users/${user.id}?user-password-set`);
      }
    });
  }),

  "user-limits": () => aboutOther(async (user, settings) => {
    const { limits } = user;
    const { max_storage: storage, max_file_size: fileSize, max_expiry_days: days } = byID("change").elements;
    storage.value = limits.max_storage ? exactSize(limits.max_storage) : "";
    fileSize.value = limits.max_file_size ? exactSize(limits.max_file_size) : "";
    days.value = limits.max_expiry_days ?? "";
    fillElement(byID("max-file-size-rule"), exactSize(settings.max_file_size));
    onSubmit(byID("change"), async (button) => {
      const { error } = await act(button, "PUT", `users/${user.id}/limits`, {
        body: { max_storage: storage.value, max_file_size: fileSize.value, max_expiry_days: days.value },
        fieldFor: ({ code }) => ({ "bad-max-storage": storage, "bad-max-file-size": fileSize, "bad-max-expiry-days": days })[code],
      });
      if (!error) {
        location.assign(`/-/users/${user.id}?user-limits-set`);
      }
    });
  }),

  "delete-user": () => aboutOther(async (user) => {
    let { files } = user;
    let button;
    let changed; // the error that says so
    const reload = byID("reload");
    // The next click is for the number that the Admin can then see. So there must be none
    // before that.
    // showNumber reports whether that has succeeded.
    const showNumber = async () => {
      button.disabled = true;
      const { answer, error } = await ask("GET", `users/${user.id}`);
      reload.hidden = !error;
      if (error?.code === "signed-out") {
        leaveSignedOut();
      } else if (error?.code === "not-available") {
        showInstead("missing", error.message);
      } else if (error) {
        showError(error.message);
      } else {
        ({ files } = answer);
        showUser(byID("content"), answer);
        button.disabled = false;
      }
      return !error;
    };
    reload.querySelector("button").addEventListener("click", async (event) => {
      event.target.disabled = true;
      if (await showNumber()) {
        showError(changed.message);
      }
      event.target.disabled = false;
    });
    onSubmit(byID("delete"), async (submitter) => {
      button = submitter;
      const { error } = await act(button, "DELETE", `users/${user.id}`, { query: { files } });
      if (error?.code === "delete-user-files-changed") {
        changed = error;
        await showNumber();
      } else if (!error) {
        location.assign("/-/users?user-deleted");
      }
    });
  }),
};

// aboutOther is for pages about what Admins cannot do to themselves.
async function aboutOther(show) {
  const { user: admin, settings } = await getSession();
  const user = await get(`users/${idOfAddress}`);
  if (user.id === admin.id) {
    showInstead("refused");
    return "leaving";
  }
  showUser(byID("content"), user);
  await show(user, settings);
  return undefined;
}

// showUser shows a User in a row of the list, or on a page about them. Not every page has
// a place for the numbers.
function showUser(root, user) {
  for (const link of root.querySelectorAll(".to-user")) {
    link.textContent = user.username;
    link.href = `/-/users/${user.id}`;
  }
  for (const [selector, count, size] of [
    [".files-of-user", user.files, user.files_size],
    [".uploads-of-user", user.uploads, user.reserved_size],
  ]) {
    root.querySelector(selector)?.replaceChildren(`${count} (${formatSize(size)})`);
  }
  const { max_storage: storage } = user.limits;
  const place = root.querySelector(".storage");
  if (place && storage) { // counted like the server does when an Upload starts
    fillElement(place, formatSize(user.files_size + user.reserved_size), formatSize(storage));
  }
  showIf(root, { "storage-limited": storage, "storage-unlimited": !storage });
  showIf(root, { admin: user.is_admin, user: !user.is_admin, disabled: user.is_disabled, active: !user.is_disabled });
}

// showUserLimits shows the largest File and the longest expiry on the page of a User.
function showUserLimits({ max_file_size: fileSize, max_expiry_days: days }, serverMax) {
  const root = byID("content");
  root.querySelector(".max-file-size").textContent = formatSize(fileSize ?? 0);
  root.querySelector(".max-expiry-days").textContent = days ?? "";
  fillElement(root.querySelector(".server-max-file-size"), formatSize(serverMax));
  showIf(root, {
    "size-limited": fileSize,
    "size-unlimited": !fileSize,
    "size-above": fileSize > serverMax,
    "expiry-limited": days,
    "expiry-unlimited": !days,
  });
}

// showAllowance shows on the start page how much the User has used and what they are allowed,
// and prepares the fields for that. It can have changed since the last time. Then it returns
// true if what has been entered can be right now, or wrong.
function showAllowance(allowance, settings) {
  const { max_storage: storage, max_file_size: fileSize, max_expiry_days: days, used, reserved_size: reserved } = allowance;
  fillElement(byID("file-rule"), formatSize(fileSize));
  const root = byID("allowance");
  if (storage) {
    fillElement(root.querySelector(".storage"), formatSize(used), formatSize(storage), formatSize(reserved));
  }
  fillElement(root.querySelector(".no-storage"), formatSize(used), formatSize(reserved));
  fillElement(root.querySelector(".max-file-size"), formatSize(fileSize));
  fillElement(root.querySelector(".max-expiry-days"), days ?? "");
  showShare(root.querySelector(".storage-share"), storage ? used / storage : 0);
  showIf(root, {
    "storage-limited": storage,
    "storage-unlimited": !storage,
    "size-limited": fileSize < settings.max_file_size, // more than for everybody
    "expiry-limited": days,
  });

  const field = byID("expiry-days");
  const most = String(days ?? settings.max_expiry_days);
  if (field.max === most && field.required === Boolean(days)) {
    return false;
  }
  Object.assign(field, { max: most, required: Boolean(days) });
  field.dataset.error = fill(field.dataset.problem, most);
  fillElement(byID("expiry-needed-rule"), most);
  byID("expiry-needed-rule").hidden = !days;
  showIf(byID("limits-rule"), { "expiry-optional": !days });
  return true;
}

function setUpUserPassword(settings) {
  const field = byID("user-password");
  setUpPassword(field, settings.password_min_length, settings.password_max_length);
  requirePassword(field);
  return field;
}

// forget empties fields for passwords after an error, unless nobody has got them.
function forget(error, ...fields) {
  if (error && error.code !== "unreachable") {
    clearPasswords(...fields);
  }
}

byID("sign-out")?.addEventListener("submit", (event) => {
  event.preventDefault();
  signOut();
});

// The browser can bring back a page as it was left. Then somebody else may be signed in, and
// the data may be old.
window.addEventListener("pageshow", (event) => {
  if (event.persisted) {
    location.reload();
  }
});

openPage(pages[document.body.dataset.page]);
