// The panel with the settings of a File. It is over the page, so Uploads go on behind it.

import { act, ask, endForOther, flashNotice, get, leaveSignedOut, onSubmit, pagePanel, pageUploads, refresher, showBusy } from "./page.js";
import { fileOf, focusFile, removeFile, showFacts } from "./files.js";
import { hasGoodLength, setUpPassword, unmarkCopied } from "./password.js";
import { fill, fillElement, formatTime, showIf, showTime } from "./text.js";

// setUpPanel lets the User open the panel for the Files in the list. refreshList must bring
// the list up to date, and call refresh of the panel then.
//
// An open panel has an entry of its own in the history of the browser, with the ID of the
// File. So "Back" closes it, "Forward" opens it again, and it is still there after a reload.
// If it is closed in another way, the page goes back too, so there is never more than one.
export function setUpPanel(settings, refreshList) {
  const dialog = document.getElementById("panel");
  const form = document.getElementById("settings");
  const words = dialog.dataset;
  const find = (selector) => form.querySelector(selector);
  const { expiry_days: days, max_downloads: downloads, password, remove } = form.elements;
  const choices = Object.fromEntries([...form.querySelectorAll("[name=expiry]")].map((choice) => [choice.value, choice]));
  const save = find(".save");
  const settingsOfFile = find(".settings");

  setUpPassword(password, settings.download_password_min_length, settings.password_max_length);
  fillElement(document.getElementById("file-password-rule"), settings.download_password_min_length);
  days.dataset.error = fill(days.dataset.error, settings.max_expiry_days);

  // What the panel is open for:
  //
  //   id             of the File
  //   file           what the server has said about it last; nothing before that
  //   savedPassword  what is in the field and already saved; it can still be copied
  //   refresh        see newRefresh
  //   isBusy         something is being saved or deleted, see lock
  //   isGone         there is no such File any more
  let current = null;
  let traversal = Promise.resolve(); // the end of the last step in the history
  let isReturning = false; // that step goes to the entry of the panel, and is still under way
  let closedID; // the File whose panel must not open again because somebody else has signed in

  const chosenExpiry = () => form.querySelector("[name=expiry]:checked").value;
  const unchangedExpiry = (file) => file.expires_at || file.longest_expiry ? "keep" : "never";
  const isExpiryChanged = (file) => days.value.trim() !== "" ||
    chosenExpiry() !== unchangedExpiry(file) && (chosenExpiry() !== "never" || Boolean(file.expires_at));
  const unchangedDownloads = (file) => String(file.max_downloads ?? "");

  // entered returns what has been changed or entered and is not saved, or null.
  function entered() {
    if (!current?.file || current.isGone) {
      return null;
    }
    const { file, savedPassword } = current;
    const change = {
      expiry: isExpiryChanged(file),
      downloads: downloads.value.trim() !== unchangedDownloads(file),
      remove: remove.checked,
      password: !remove.checked && password.value !== "" && password.value !== savedPassword,
    };
    return Object.values(change).some(Boolean) ? change : null;
  }

  function show(selector, isShown) {
    find(selector).hidden = !isShown;
  }

  // say shows a message in the panel. The User goes on at the field that has to be corrected,
  // or else at the message.
  function say(message, field) {
    const problem = find(".problem");
    problem.replaceChildren();
    show(".signed-out", false);
    for (const input of [days, downloads, password]) {
      input.setAttribute("aria-invalid", input === field);
    }
    if (message) {
      const paragraph = document.createElement("p");
      paragraph.className = "error";
      paragraph.textContent = message;
      problem.append(paragraph);
      (field?.getClientRects().length > 0 ? field : problem).focus();
    }
  }

  // saySignedOut leaves the message of say, which can be about what has been saved.
  function saySignedOut() {
    show(".signed-out", true);
    find(".signed-out").focus();
  }

  function showData(file) {
    for (const name of dialog.querySelectorAll("h2 bdi")) {
      name.textContent = file.name;
    }
    showFacts(find(".known"), file);
    for (const [name, link] of [["link", file.link], ["direct-link", file.direct_link]]) {
      find(`.${name}-text`).textContent = link;
      find(`.copy-${name}`).dataset.copy = link;
    }
    fillElement(document.getElementById("delete-question"), file.name);
  }

  // showChoices shows what can be chosen as the expiry. User Limits can limit it. Then "never"
  // is not possible, and when the latest time has passed, only "keep". What is chosen stays, so
  // that the User can see it: the server says why it is not possible any more.
  function showChoices() {
    const { file } = current;
    const { longest_expiry: longest } = file;
    const canExtend = !longest?.is_over;
    const isPossible = {
      keep: file.expires_at || longest,
      never: !longest,
      longest: longest && canExtend,
      days: canExtend && longest?.days !== 0,
    };
    for (const [name, choice] of Object.entries(choices)) {
      const isShown = Boolean(isPossible[name]) || choice.checked;
      choice.closest("label").hidden = !isShown;
      choice.disabled = !isShown; // or the keyboard could choose it
      find(`.of-${name}`)?.toggleAttribute("hidden", !isShown);
    }
    showIf(settingsOfFile, {
      expires: file.expires_at,
      endless: !file.expires_at,
      over: !canExtend,
      set: file.has_password,
      unset: !file.has_password,
    });
    if (file.expires_at) {
      showTime(settingsOfFile.querySelector(".expires-at"), file.expires_at);
    }
    if (longest) {
      showTime(find("time.latest"), longest.at);
      fillElement(find(".over"), formatTime(longest.at));
    }
    show(".at-most", longest?.days > 0);
    fillElement(find(".at-most"), longest?.days);
    fillElement(document.getElementById("new-max-downloads-rule"), file.downloads);
    show("#remove-rule", remove.checked);
    password.disabled = remove.checked;
    for (const button of password.parentElement.querySelectorAll(".actions button")) {
      button.disabled = remove.checked;
    }
  }

  // update shows what the server says now. What the User has changed or entered stays.
  function update(file) {
    const { file: before } = current;
    const isExpiryUnchanged = !before || !isExpiryChanged(before);
    const areDownloadsUnchanged = !before || downloads.value.trim() === unchangedDownloads(before);
    current.file = file;
    if (isExpiryUnchanged) {
      choices[unchangedExpiry(file)].disabled = false;
      choices[unchangedExpiry(file)].checked = true;
    }
    if (areDownloadsUnchanged && downloads.value !== unchangedDownloads(file)) {
      downloads.value = unchangedDownloads(file);
    }
    if (!file.has_password) {
      current.savedPassword = ""; // if somebody has removed it since, it has to be saved again
      if (remove.checked) { // what was entered before that was not wanted any more
        remove.checked = false;
        password.value = "";
      }
    }
    showData(file);
    showChoices();
  }

  const showGone = () => {
    const hadFocus = find(".body").contains(document.activeElement) || find(".foot").contains(document.activeElement);
    current.isGone = true;
    password.value = "";
    for (const selector of [".known", ".loading", ".settings", ".retry", ".unsaved", ".save"]) {
      show(selector, false);
    }
    say(words.gone);
    if (!hadFocus) {
      find("h2").focus();
    }
  };

  // newRefresh returns a refresher for the File that the panel is open for now. A failure does
  // not matter, except if the File has disappeared.
  function newRefresh() {
    const mine = current;
    return refresher(() => get(`files/${mine.id}`), update, ({ code }) => {
      if (code === "not-available") {
        showGone();
      }
    }, () => current !== mine || mine.isGone || mine.isBusy);
  }

  // load gets what the list does not say: what User Limits allow.
  async function load() {
    const mine = current;
    say();
    show(".loading", true);
    show(".retry", false);
    const { answer, error } = await ask("GET", `files/${mine.id}`);
    if (current !== mine) {
      return;
    }
    show(".loading", false);
    if (error?.code === "not-available") {
      showGone();
      refreshList();
    } else if (error?.code === "other-user") {
      endForOther(error.message);
    } else if (error) {
      show(".retry", true);
      if (error.code === "signed-out") {
        leaveSignedOut();
      } else {
        say(error.message);
      }
    } else {
      update(answer);
      show(".settings", true);
      show(".save", true);
    }
  }

  // open shows the panel. It must have its entry in the history already.
  function open(file) {
    current = { id: file.id, savedPassword: "" };
    current.refresh = newRefresh();
    form.reset();
    unlock();
    for (const selector of [".settings", ".save", ".unsaved", ".deletion .question"]) {
      show(selector, false);
    }
    show(".known", true);
    show(".ask-delete", true);
    showData(file);
    dialog.showModal();
    find(".body").scrollTop = 0;
    find("h2").focus();
    showBusy();
    load();
  }

  // hide closes the panel without a question. Nothing of it stays, also no password.
  function hide(position) {
    const { id } = current;
    current = null;
    unmarkCopied(dialog);
    form.reset();
    say();
    dialog.close();
    focusFile(id, position);
  }

  // travel goes one step in the history. The browser takes its time, and another step before
  // the end of that could lead to the wrong entry.
  function travel(direction) {
    traversal = new Promise((resolve) => {
      window.addEventListener("popstate", resolve, { once: true });
      setTimeout(resolve, 1000);
    });
    history[direction]();
  }

  function stepBack() {
    if (history.state?.panel) {
      travel("back");
    }
  }

  // closeForGood closes the panel after what the User wanted is done, or cannot be done any
  // more. If a step to its entry is still under way, followHistory goes back from there.
  function closeForGood(position) {
    hide(position);
    stepBack();
  }

  // settled waits until no step of the panel in the history is under way.
  async function settled() {
    let last;
    while (last !== traversal) {
      last = traversal;
      await last;
    }
  }

  // close is for all ways of closing except "Back". While something is being saved, the panel
  // stays: if that fails, the User must see it.
  function close() {
    if (!current || current.isBusy) {
      return;
    }
    if (entered()) {
      askUnsaved();
      return;
    }
    closeForGood();
  }

  function askUnsaved() {
    show(".unsaved", true);
    show(".save", false);
    find(".go-on").focus();
  }

  function endQuestion() {
    show(".unsaved", false);
    show(".save", Boolean(current.file) && !current.isGone);
  }

  document.getElementById("files").addEventListener("click", async (event) => {
    const row = event.target.closest(".to-settings")?.closest("tr");
    if (!row) {
      return;
    }
    await settled();
    const file = fileOf(row.dataset.id);
    if (file && !current && dialog.isConnected) {
      closedID = undefined;
      isReturning = false;
      history.pushState({ panel: file.id }, "");
      open(file);
    }
  });

  // followHistory opens or closes the panel as the entry of the history says.
  function followHistory() {
    const id = history.state?.panel;
    const isLate = isReturning && !current; // the panel was closed on the way to its entry
    if (id) {
      isReturning = false;
    }
    if (!dialog.isConnected || id === current?.id) {
      return;
    }
    if (current && (current.isBusy || entered())) {
      isReturning = true;
      travel("forward"); // to the entry of the panel, which stays open
      if (!current.isBusy) {
        askUnsaved();
      }
    } else if (current) {
      hide();
    } else if (fileOf(id) && id !== closedID && !isLate) {
      open(fileOf(id));
    } else {
      stepBack(); // or the File has been deleted
    }
  }
  window.addEventListener("popstate", followHistory);

  find(".close").addEventListener("click", close);
  dialog.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && !event.isComposing) {
      event.preventDefault();
      close();
    }
  });
  dialog.addEventListener("cancel", (event) => { // phones do this for "Back"
    event.preventDefault();
    close();
  });
  dialog.addEventListener("close", () => { // some browsers do it nevertheless, if asked twice
    if (current && !dialog.open) {
      dialog.showModal();
      close();
    }
  });
  // A click beside the panel, but not the end of selecting some text in it.
  let isPressedBeside = false;
  dialog.addEventListener("pointerdown", (event) => {
    isPressedBeside = event.target === dialog;
  });
  dialog.addEventListener("click", (event) => {
    if (event.target === dialog && isPressedBeside) {
      close();
    }
  });
  find(".go-on").addEventListener("click", () => {
    endQuestion();
    save.focus();
  });
  find(".throw-away").addEventListener("click", () => closeForGood());
  find(".retry").addEventListener("click", () => {
    find("h2").focus(); // the button disappears
    load();
  });

  // A number of days belongs to the choice "in a number of days", and only to that.
  form.addEventListener("input", ({ target }) => {
    if (target === days && days.value !== "") {
      choices.days.checked = true;
    } else if (target.name === "expiry" && target.value !== "days") {
      days.value = "";
    }
    if (current?.file) {
      showChoices();
    }
  });

  // firstProblem finds what cannot be saved, before anything is. seen is the longest expiry as
  // the User has seen it. The server knows more.
  function firstProblem(change, seen) {
    const { longest_expiry: longest } = current.file;
    const expiry = change.expiry && chosenExpiry();
    const isBad = (field, most) => !/^\d+$/.test(field.value.trim()) || Number(field.value) < 1 || Number(field.value) > most;
    if (expiry === "days" && isBad(days, settings.max_expiry_days)) {
      return { message: days.dataset.error, field: days };
    }
    if (expiry === "longest" && !longest) {
      return { message: words.noLongestExpiry };
    }
    if (expiry && longest?.is_over) {
      return { message: find(".over").textContent };
    }
    if (longest && (expiry === "never" || expiry === "days" && Number(days.value) > longest.days)) {
      return { message: fill(words.expiryTooLate, formatTime(longest.at)), field: expiry === "days" ? days : undefined };
    }
    if (expiry === "longest" && longest.at !== seen) {
      return { message: fill(words.longestExpiryChanged, formatTime(longest.at)) };
    }
    if (change.downloads && downloads.value.trim() !== "" && isBad(downloads, settings.max_download_limit)) {
      return { message: downloads.dataset.error, field: downloads };
    }
    return change.password && !hasGoodLength(password) ? { message: password.dataset.error, field: password } : undefined;
  }

  // lock is for the time while something is being saved or deleted, from the click to the end.
  // The User cannot change anything then, so what they have seen is what is saved.
  function lock(message) {
    endQuestion();
    say();
    current.isBusy = settingsOfFile.disabled = true;
    find(".progress").textContent = message;
    find(".progress").focus(); // a disabled field or button would lose it
  }

  function unlock() {
    current.isBusy = settingsOfFile.disabled = false;
    find(".progress").textContent = "";
  }

  // run does something with the File, and returns the answer. The panel must be locked. If it
  // does not succeed, run unlocks the panel, returns nothing, and says why, after what noteFor
  // returns for the error: what has been saved and what has not. It also returns nothing if the
  // panel had to be closed meanwhile.
  async function run(button, method, path, { noteFor = () => "", ...options } = {}) {
    const mine = current;
    const { answer, error } = await act(button, method, `files/${mine.id}${path}`, { ...options, report: (error) => {
      const { code } = error;
      if (current !== mine) {
        return;
      }
      if (code === "not-available") {
        showGone();
        unlock();
      } else {
        unlock(); // or no field could get the focus
        const fields = { "bad-expiry-days": days, "days-not-chosen": days, "expiry-too-late": days, "bad-max-downloads": downloads, "download-password-length": password };
        say(`${noteFor(error)} ${error.message}`.trim(), fields[code]);
      }
    } });
    if (current !== mine) {
      return undefined;
    }
    if (error?.code === "signed-out") {
      unlock();
      if (!find(".signed-out").hidden) { // the page stays
        say(noteFor(error));
        saySignedOut();
      }
    } else if (error) {
      refreshList(); // the answer can have been lost, or something else has changed
    }
    return error ? undefined : answer;
  }

  onSubmit(form, async () => {
    if (!current?.file || current.isGone || current.isBusy) {
      return;
    }
    if (!entered()) {
      close();
      return;
    }
    const mine = current;
    const seen = mine.file.longest_expiry?.at;
    lock(words.saving);
    // Another window can have changed the File. What the User has not touched must stay as it is
    // now, and a Download Password that is gone must be saved again.
    const file = await run(save, "GET", "", { noteFor: () => words.nothingChanged });
    if (!file) {
      return;
    }
    update(file);
    const change = entered() ?? {};
    const wrong = firstProblem(change, seen);
    if (wrong) {
      unlock();
      say(wrong.message, wrong.field);
      return;
    }
    const hasLimits = change.expiry || change.downloads;

    // The Download Password must be the first: or the File could become available again without
    // the one that was chosen with it.
    let saved = ""; // what to say about it if the File Limits cannot be saved
    if (change.password || change.remove) {
      const body = change.remove ? undefined : { password: password.value };
      const noteFor = ({ code }) => {
        if (code !== "unreachable") {
          return words.nothingChanged;
        }
        return hasLimits ? `${words.passwordUnknown} ${words.limitsNotSaved}` : words.passwordUnknown;
      };
      if (!await run(save, body ? "PUT" : "DELETE", "/password", { body, noteFor })) {
        return;
      }
      mine.savedPassword = password.value;
      saved = change.remove ? words.passwordRemoved : words.passwordSaved;
      update({ ...file, has_password: !change.remove });
    }
    if (hasLimits) {
      const body = {
        expiry: change.expiry ? chosenExpiry() : "keep", // whatever the File has now
        latest: change.expiry && chosenExpiry() === "longest" ? file.longest_expiry.at : undefined, // the time that the User has seen
        expiry_days: days.value,
        // Without a change, whatever the File has when this is saved.
        ...(change.downloads ? { max_downloads: downloads.value } : { keep_max_downloads: true }),
      };
      const noteFor = ({ code }) => {
        if (code === "unreachable") {
          return `${saved} ${words.limitsUnknown}`;
        }
        return saved && `${saved} ${words.limitsNotSaved}`;
      };
      if (!await run(save, "PUT", "/limits", { body, noteFor })) {
        return;
      }
    }
    closeForGood();
    flashNotice("settings-saved");
    refreshList();
  });

  find(".ask-delete").addEventListener("click", () => {
    show(".ask-delete", false);
    show(".deletion .question", true);
    find(".keep-file").focus();
  });
  const endDeletion = () => {
    show(".deletion .question", false);
    show(".ask-delete", true);
  };
  find(".keep-file").addEventListener("click", () => {
    endDeletion();
    find(".ask-delete").focus();
  });
  find(".delete").addEventListener("click", async () => {
    if (current.isBusy) {
      return;
    }
    const { id } = current;
    lock(words.deleting);
    if (!await run(find(".delete"), "DELETE", "")) {
      return;
    }
    closeForGood(removeFile(id));
    pageUploads.fileGone(id);
    flashNotice("file-deleted");
    refreshList();
  });

  pagePanel.keepSignedOut = (staysAnyway) => {
    if (!current) {
      return false;
    }
    if (!entered() && !staysAnyway) {
      current.isBusy = false; // or the browser would ask before it leaves the page
      return false;
    }
    saySignedOut();
    return true;
  };

  pagePanel.end = () => {
    if (!current) {
      return false;
    }
    closedID = current.id;
    closeForGood();
    return true;
  };

  window.addEventListener("beforeunload", (event) => {
    if (current?.isBusy || entered()) {
      event.preventDefault();
    }
  });

  return {
    // refresh must be called when the list is refreshed.
    refresh() {
      if (current?.file && !current.isGone && !current.isBusy) {
        current.refresh();
      }
    },
    forget: () => current?.refresh.forget(),
    // openFromHistory must be called when the page is visible: it can have been reloaded
    // while the panel was open.
    openFromHistory: () => {
      if (history.state?.panel) {
        followHistory();
      }
    },
  };
}
