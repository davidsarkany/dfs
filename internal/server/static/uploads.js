// The Uploads of this page, and the list of the unfinished ones from the server.

import { endpoint, request } from "./http.js";
import { alertPlace, endForOther, leaveSignedOut, pageUploads } from "./page.js";
import { hasGoodLength } from "./password.js";
import { isSignedOut, limitsFrom, messageOf, Refusal, sendFile, SignedOut, waitUntilWoken, WrongUser } from "./send-file.js";
import { fill, fillElement, formatShare, formatSize, formatUnits, fromTemplate, showTime } from "./text.js";

// All Uploads are in one list: those of this page, and after them the unfinished ones that
// only the server knows. showList must be called whenever it may have become empty, or not.
const list = document.getElementById("uploads");

function showList() {
  document.getElementById("sending").hidden = [...list.children].every((item) => item.hidden);
}

function nameProgress(bar, filename) {
  bar.ariaLabel = fill(bar.ariaLabel, filename);
}

// setUpUnfinished lets the User discard the Uploads in the list from the server.
// Those of which this page has an entry are only shown by setUpUploads, which provides page.
// After a change, refreshLists must bring all lists up to date, and refreshAllowance only how
// much of their storage the User has used. That leaves the lists alone, so it can be called
// while the User is at one of them.
export function setUpUnfinished(refreshLists, refreshAllowance) {
  const notice = document.getElementById("discard-notice");
  const text = notice.dataset;
  const signedOut = document.getElementById("signed-out"); // says so while files stay here because of that
  const discarded = new Set(); // an older copy of the list may still have them
  const items = new Map(); // the list from the server: the element of each Upload
  const unfinished = {
    text,
    refreshLists,
    refreshAllowance,
    signedOut,
    // Somebody else has signed in, so this page must not change anything any more, and
    // no late answer may change the page.
    isOutdated: false,
    page: {
      find: () => undefined, // the entry with the ID of an Upload
      learn: () => {}, // tells the entry what the list says
      giveUp: () => {}, // stops all entries for good
      finished: () => [], // the entries that have become Files
      compare: () => {}, // tells some of these what a list of Files says that was asked for later
      showChoice: () => {}, // must be called if the fields for new files have changed
      recheckChoice: () => {}, // must be called if other File Limits are allowed now
    },

    // forgetSignedOut must be called when the User has signed in again, or may have. If they
    // have not, the server says so again.
    forgetSignedOut() {
      if (!signedOut.hidden) {
        signedOut.hidden = true;
        refreshLists.forget(); // it can still say so, but from before
      }
    },

    // discard asks the server to discard an Upload and returns how that went.
    async discard(id) {
      const { status, answer } = await request("DELETE", endpoint(`uploads/${id}`), 30_000);
      const error = messageOf(answer);
      if (status === 200 && answer.discarded === true || status === 404 && error) {
        discarded.add(id);
        unfinished.forgetSignedOut();
        return { isGone: true, message: text.discarded };
      }
      if (status === 409 && typeof answer.file?.link === "string") {
        unfinished.forgetSignedOut();
        return { file: answer.file, message: text.finished };
      }
      return { isOtherUser: status === 412 && error !== "", isSignedOut: isSignedOut(answer), message: error || text.failed };
    },

    // show shows the list that has just come from the server.
    show(uploads) {
      signedOut.hidden = true;
      const focused = document.activeElement.closest("#uploads > .unfinished")?.dataset.id;
      for (const item of items.values()) {
        item.remove();
      }
      items.clear();
      for (const upload of uploads) {
        items.set(upload, newItem(upload));
      }
      list.append(...items.values());
      unfinished.update(true);
      if (focused) {
        list.querySelector(`.unfinished[data-id="${CSS.escape(focused)}"] .discard`)?.focus();
      }
    },

    // update hides what does not belong into the list. It must be called whenever
    // that may have changed. The list is fresh if it has just come from the server.
    update(isFresh = false) {
      for (const [listed, item] of items) {
        const upload = unfinished.page.find(listed.id);
        if (upload) {
          unfinished.page.learn(upload, listed, isFresh);
        }
        item.hidden = Boolean(upload) || discarded.has(listed.id);
      }
      showList();
    },

    // giveUp is only for endForOther.
    giveUp(message) {
      if (unfinished.isOutdated) {
        return;
      }
      unfinished.isOutdated = true;
      for (const button of list.querySelectorAll(".unfinished .discard")) {
        button.hidden = true;
      }
      if (!alertPlace.hasChildNodes()) { // or the message is there already
        say(message, "", true);
      }
      unfinished.page.giveUp(message);
    },
  };
  pageUploads.giveUp = unfinished.giveUp;

  function newItem(upload) {
    const item = fromTemplate("unfinished-entry");
    const find = (selector) => item.querySelector(selector);
    item.dataset.id = upload.id;
    for (const name of item.querySelectorAll("bdi")) {
      name.textContent = upload.name;
    }
    fillElement(find(".arrived"), formatSize(upload.received), formatSize(upload.size));
    nameProgress(find("progress"), upload.name);
    find("progress").value = upload.size ? upload.received / upload.size : 0;
    find(".limits").textContent = describeLimits(limitsFrom(upload.limits)).join(" · ");
    find(".limits").hidden = find(".limits").textContent === "";
    find(".if-protected").hidden = !upload.has_password;
    showTime(find("time"), upload.remove_at);
    return item;
  }

  function say(message, name, isError) {
    const bdi = document.createElement("bdi");
    bdi.className = "name";
    bdi.textContent = name;
    notice.replaceChildren(`${message} `, bdi);
    notice.classList.toggle("error", isError);
  }

  document.addEventListener("click", async (event) => {
    const button = event.target.closest("#uploads > .unfinished .discard");
    const item = button?.closest("li");
    const name = item?.querySelector(".name").textContent;
    if (!button || !window.confirm(fill(text.question, name))) {
      return;
    }
    notice.focus(); // the button is about to disappear
    button.disabled = true;
    say(`${text.discarding}:`, name, false);
    const { isGone, file, isOtherUser, isSignedOut, message } = await unfinished.discard(item.dataset.id);
    if (unfinished.isOutdated) {
      return;
    }
    if (isOtherUser) {
      endForOther(message);
      return;
    }
    button.disabled = false;
    if (isSignedOut) {
      notice.replaceChildren();
      leaveSignedOut();
      return;
    }
    say(isGone ? `${message}:` : message, name, !isGone && !file);
    unfinished.update();
    refreshLists();
  });

  return unfinished;
}

// The fields for File Limits, by the names that the server uses.
const limitInputs = { expiry_days: document.getElementById("expiry-days"), max_downloads: document.getElementById("max-downloads") };

// describeLimits returns File Limits for people, one text for each that there is.
function describeLimits(limits) {
  return Object.entries(limitInputs).filter(([name]) => (limits[name] ?? "") !== "")
    .map(([name, field]) => `${field.labels[0].textContent}: ${limits[name]}`);
}

// setUpUploads fills a list of uploads. They run one after another; one that
// stops makes way for the next, and can be continued later.
export function setUpUploads(form, unfinished, chunkSize) {
  const input = document.getElementById("file");
  const passwordInput = document.getElementById("download-password");
  const choiceInputs = [...Object.values(limitInputs), passwordInput];
  // Files that were chosen while one of these could not be used. They never start by themselves,
  // because the User may be about to enter more. As long as there are any, one of the two
  // buttons is there to start them.
  let waitingForChoice = [];
  const choice = document.getElementById("choice"); // what the fields are in
  const badLimits = document.getElementById("bad-limits");
  const startWaiting = document.getElementById("start-waiting");
  const withoutPassword = document.getElementById("without-password");
  // There was something in the password field while files have waited. If it is empty now, they
  // start without a password only if the User says so.
  let needsPassword = false;
  const isWaitingForChoice = (upload) => waitingForChoice.some((file) => isSameFile(file, upload.file));
  const copyAll = document.getElementById("copy-all");
  const text = list.dataset;
  // Their state is "waiting", "running", "stopped", "done", "discarding", "discarded", or
  // "gone" if there was a File that has been deleted.
  const uploads = [];
  const isOver = (upload) => ["done", "discarded", "gone"].includes(upload.state);
  let running = false;
  const { signedOut } = unfinished;

  Object.assign(pageUploads, {
    confirmSignOut: () => !running || window.confirm(text.confirmSignOut),

    // The User can sign in in another window and then continue here. Until then, trying the
    // other files would be useless.
    keepSignedOut() {
      if (waitingForChoice.length === 0 && uploads.every(isOver)) {
        return false;
      }
      for (const upload of uploads.filter((u) => ["waiting", "running"].includes(u.state))) {
        upload.stopper?.abort();
        stop(upload, text.stopped, true);
      }
      unfinished.refreshLists.forget(); // it could show that they are signed in, but from before
      signedOut.hidden = false;
      return true;
    },

    end() {
      unfinished.isOutdated = true;
      running = false;
      for (const upload of uploads) {
        upload.stopper?.abort();
        upload.state = "stopped";
      }
    },

    fileGone: (id) => uploads.filter((u) => u.state === "done" && u.fileID === id).forEach(showGone),
  });

  // add uploads files, and those that wait, with the File Limits and the Download Password that
  // are entered at this moment. If one of these cannot be used, they all wait. An entry of the
  // same file stops then, or it would go on without them. It continues when the file starts.
  function add(files, isWithoutPassword = false) {
    if (unfinished.isOutdated) {
      return;
    }
    // If a file waits already, the browser may no longer be able to read the old one.
    waitingForChoice = [...waitingForChoice.filter((old) => !files.some((file) => isSameFile(old, file))), ...files];
    if (!checkChoice(true, isWithoutPassword)) {
      for (const upload of uploads.filter((u) => ["waiting", "running", "stopped"].includes(u.state) && isWaitingForChoice(u))) {
        upload.stopper?.abort();
        stop(upload, text.stopped, true);
      }
      showWaiting();
      return;
    }
    // Only when a discard has ended is it clear what a new choice can apply to.
    const isDiscarding = (file) => uploads.some((upload) => upload.state === "discarding" && isSameFile(upload.file, file));
    files = waitingForChoice.filter((file) => !isDiscarding(file));
    waitingForChoice = waitingForChoice.filter(isDiscarding);
    showWaiting();
    offerStart();
    const limits = Object.fromEntries(Object.entries(limitInputs)
      .map(([name, field]) => [name, field.value && String(field.valueAsNumber)])); // it can be written as 1e3
    const password = passwordInput.value;
    const alreadyThere = waitingForChoice.map((file) => file.name);
    unfinished.forgetSignedOut();
    for (const file of files) {
      const same = uploads.find((other) => !isOver(other) && isSameFile(other.file, file));
      if (!same) {
        uploads.push(newUpload(file, limits, password));
      } else if (same.state === "stopped") {
        same.file = file; // the browser may no longer be able to read the old one
        choose(same, limits, password);
        proceed(same);
      } else if (Object.keys(limits).some((name) => limits[name] !== same.limits[name]) || password !== "" && password !== same.password ||
          same.state === "waiting" && (same.isChoiceKnown || same.attempt)) { // another window may have chosen others since
        choose(same, limits, password);
        if (same.state === "running") {
          proceed(same); // it starts again to tell the server, and goes on where it was
          same.stopper.abort();
        }
      } else {
        alreadyThere.push(file.name);
      }
    }
    notice("upload-twice", alreadyThere);
    unfinished.update();
    run();
  }

  // checkChoice explains what is wrong with the File Limits or the Download Password, if
  // anything is, and reports whether all can be used. It never starts files.
  function checkChoice(mustFocus, isWithoutPassword = false) {
    offerStart();
    const isBad = passwordInput.value === "" ? needsPassword && !isWithoutPassword : !hasGoodLength(passwordInput);
    const problem = passwordInput.value === "" ? badLimits.dataset.passwordMissing : passwordInput.dataset.error;
    passwordInput.setCustomValidity(isBad ? problem : "");
    const bad = choiceInputs.filter((field) => !field.validity.valid);
    for (const field of choiceInputs) {
      field.setAttribute("aria-invalid", bad.includes(field));
    }
    const message = bad.map((field) => field === passwordInput ? problem : field.dataset.error).join(" ");
    if (badLimits.textContent !== message) { // screen readers would repeat it
      badLimits.textContent = message;
    }
    badLimits.hidden = bad.length === 0;
    choice.open ||= bad.length > 0;
    if (mustFocus) {
      bad[0]?.focus();
    }
    return bad.length === 0;
  }

  // showChoice says in one line what applies to the files that are chosen next.
  function showChoice() {
    const { expiry_days: days, max_downloads: downloads } = limitInputs;
    const words = choice.dataset;
    const part = (field, filled, empty) => {
      if (field === passwordInput ? field.value !== "" && !hasGoodLength(field) : !field.validity.valid) {
        return `${field.labels[0].textContent}: ${words.bad}`;
      }
      return field.value === "" ? empty : filled();
    };
    const chosen = [
      part(days, () => fill(words.expiryDays, formatUnits(days.valueAsNumber, "day")), words.noExpiry),
      part(downloads, () => fill(words.maxDownloads, downloads.valueAsNumber), words.noMaxDownloads),
      part(passwordInput, () => words.password, words.noPassword),
    ].join(" · ");
    document.getElementById("chosen").textContent = chosen;
  }

  // offerStart shows the button that fits the files that wait and the password field.
  function offerStart() {
    showChoice();
    const isWaiting = waitingForChoice.length > 0;
    needsPassword = isWaiting && (needsPassword || passwordInput.value !== "");
    const mustAsk = needsPassword && passwordInput.value === "";
    const focused = document.activeElement.closest("#start-waiting, #without-password");
    startWaiting.hidden = !isWaiting || mustAsk;
    withoutPassword.hidden = !mustAsk;
    if (focused?.hidden) {
      input.focus();
    }
  }

  function showWaiting() {
    const names = waitingForChoice.map((file) => file.name);
    if (document.querySelector("#waiting .name").textContent !== names.join(", ")) { // screen readers would repeat it
      notice("waiting", names);
    }
  }

  // choose is for what the User has just chosen, so the server must be told. After that,
  // its answers count: another window can have chosen something else.
  //
  // Without a new password, the one that the Upload has stays. The page can know it from
  // before, as password. keepPassword means that the server has said that there is one. The
  // server then refuses to go on without any.
  function choose(upload, limits, password) {
    Object.assign(upload, { limits, isChoiceKnown: false, attempt: "" });
    if (password !== "") {
      Object.assign(upload, { password, keepPassword: false });
    }
    showLimits(upload);
  }

  // showLimits shows upload.limits and whether there is a Download Password, or that of the
  // File that it has become. What the server has said last counts, unless there is a choice
  // that it has not been told yet.
  function showLimits(upload, file) {
    const element = upload.find(".limits");
    const limits = file ? { max_downloads: file.max_downloads ?? "" } : upload.limits;
    const parts = describeLimits(limits);
    if (file ? file.has_password : upload.keepPassword || !upload.isChoiceKnown && upload.password !== "") {
      parts.push(text.hasPassword);
    }
    element.textContent = parts.join(" · ");
    if (file?.expires_at) {
      const time = document.createElement("time");
      showTime(time, file.expires_at);
      element.prepend(`${text.expires}: `, time, parts.length > 0 ? " · " : "");
    }
    element.hidden = element.textContent === "";
  }

  // notice shows a message about some files, if there are any.
  function notice(id, names) {
    const element = document.getElementById(id);
    element.hidden = names.length === 0;
    element.querySelector(".name").textContent = names.join(", ");
  }

  function newUpload(file, limits, password) {
    const item = fromTemplate("upload-entry");
    const find = (selector) => item.querySelector(selector);
    // Only the server's answers to its own requests tell an entry its ID.
    const upload = { file, state: "waiting", find, id: "", received: 0, removeAt: "", password, keepPassword: false };
    find(".name").textContent = file.name;
    nameProgress(find("progress"), file.name);
    choose(upload, limits, password);
    find(".size").textContent = formatSize(file.size);
    find(".state").textContent = text.waiting;
    find(".continue").addEventListener("click", () => {
      proceed(upload);
      unfinished.update();
      run();
    });
    find(".discard bdi").textContent = file.name;
    find(".discard").addEventListener("click", () => discard(upload));
    list.insertBefore(item, list.querySelector(":scope > .unfinished"));
    showList();
    return upload;
  }

  function show(upload, message, isError) {
    const state = upload.find(".state");
    if (state.textContent !== message) { // screen readers would repeat it
      state.textContent = message;
    }
    state.classList.toggle("error", isError);
  }

  function showSent(upload, sent) {
    // Not 100% before the server has confirmed it.
    const share = upload.state === "done" ? 1 : upload.file.size ? Math.min(sent / upload.file.size, 0.99) : 0;
    upload.find("progress").value = share;
    upload.find("output").textContent = formatShare(share);
  }

  function canDiscard(upload) {
    return upload.id !== "" && !unfinished.isOutdated && ["waiting", "running", "stopped"].includes(upload.state);
  }

  // showUpload shows what can be said and done about the Upload on the server, if
  // it is known that there is one.
  function showUpload(upload) {
    const isThere = canDiscard(upload);
    upload.find(".discard").hidden = !isThere;
    const removal = upload.find(".removal");
    removal.hidden = !isThere || upload.removeAt === "";
    if (!removal.hidden) {
      showTime(removal.querySelector("time"), upload.removeAt);
    }
  }

  unfinished.page = {
    showChoice,
    recheckChoice: () => checkChoice(false),
    find: (id) => uploads.find((upload) => upload.id === id),

    // Another window can have sent more, or chosen other File Limits. The first two
    // values only ever grow, so for them it does not matter whether the list is older.
    learn(upload, listed, isFresh) {
      if (!canDiscard(upload) || upload.state === "running") {
        return;
      }
      upload.removeAt = listed.remove_at > upload.removeAt ? listed.remove_at : upload.removeAt;
      upload.received = Math.max(upload.received, listed.received);
      if (isFresh && upload.isChoiceKnown) { // or the User has chosen others since
        upload.keepPassword = listed.has_password === true;
        upload.limits = limitsFrom(listed.limits);
        showLimits(upload);
      }
      showSent(upload, upload.received);
      showUpload(upload);
    },

    finished: () => uploads.filter((upload) => upload.state === "done" && upload.fileID),

    compare(finished, files) {
      for (const upload of finished.filter((u) => u.state === "done")) {
        const file = files.find(({ id }) => id === upload.fileID);
        if (file) {
          showLimits(upload, file);
        } else {
          showGone(upload);
        }
      }
    },

    giveUp(message) {
      for (const upload of uploads.filter((u) => !isOver(u))) {
        upload.stopper?.abort();
        stop(upload, message, false);
      }
      form.hidden = true;
      offerAllLinks();
    },
  };

  async function discard(upload) {
    if (!window.confirm(fill(unfinished.text.question, upload.file.name)) || !canDiscard(upload)) {
      return;
    }
    const { id } = upload;
    const waited = waitingForChoice.find((file) => isSameFile(file, upload.file)); // not if it is chosen again later
    upload.state = "discarding";
    upload.find(".state").focus(); // the button is about to disappear
    upload.find(".continue").hidden = true;
    showSent(upload, upload.received);
    showUpload(upload);
    show(upload, unfinished.text.discarding, false);
    upload.discarding = (async () => {
      upload.stopper?.abort();
      await upload.sending; // or a "start" on its way could bring a new Upload after the discard
      if (unfinished.isOutdated) {
        return;
      }
      const { isGone, file, isOtherUser, isSignedOut, message } = await unfinished.discard(id);
      if (unfinished.isOutdated) {
        return;
      }
      if (waited && (isGone || file)) {
        waitingForChoice = waitingForChoice.filter((other) => other !== waited);
        showWaiting();
        checkChoice(false);
      }
      if (file && isWaitingForChoice(upload)) {
        stop(upload, message, true); // what is chosen for the file that waits will apply to the File
      } else if (file) {
        finish(upload, file);
        show(upload, message, false);
      } else if (isGone) {
        upload.state = "discarded";
        upload.find("progress").hidden = true;
        upload.find("output").textContent = "";
        show(upload, message, false);
      } else if (isOtherUser) {
        endForOther(message);
      } else if (isSignedOut) {
        stop(upload, text.stopped, true);
        leaveSignedOut();
      } else {
        stop(upload, message, true);
      }
    })();
    await upload.discarding;
    if (!unfinished.isOutdated && signedOut.hidden) {
      unfinished.update();
      unfinished.refreshLists();
      if (!running) {
        offerAllLinks(); // it can have turned out to be a File
      }
    }
  }

  // stop shows why an upload does not go on, and how much the server has confirmed. While the
  // same file waits, only the button for that continues it.
  function stop(upload, message, canContinue) {
    upload.state = "stopped";
    const waits = canContinue && isWaitingForChoice(upload);
    upload.find(".continue").hidden = !canContinue || waits;
    showSent(upload, upload.received);
    show(upload, waits ? `${message} · ${text.sameFileWaits}` : message, true);
    showUpload(upload);
  }

  function proceed(upload) {
    unfinished.forgetSignedOut();
    upload.state = "waiting";
    upload.find(".continue").hidden = true;
    show(upload, text.waiting, false);
  }

  function finish(upload, file) {
    const { id, link } = file;
    Object.assign(upload, { state: "done", fileID: id, link });
    showSent(upload, upload.file.size);
    showUpload(upload);
    showLimits(upload, file);
    show(upload, text.done, false);
    const a = upload.find("a");
    a.href = a.textContent = link;
    const copy = upload.find(".copy-link");
    copy.dataset.copy = link;
    a.hidden = copy.hidden = false;
  }

  // showGone is for an Upload whose File has been deleted. Nothing leads there any more.
  function showGone(upload) {
    const state = upload.find(".state");
    if (state.closest("li").contains(document.activeElement)) {
      state.focus(); // the link and the button disappear
    }
    upload.state = "gone";
    upload.find("a").removeAttribute("href");
    upload.find(".copy-link").dataset.copy = "";
    for (const selector of ["a", ".copy-link", ".limits", "progress"]) {
      upload.find(selector).hidden = true;
    }
    upload.find("output").textContent = "";
    show(upload, text.gone, false);
    if (!running) {
      offerAllLinks();
    }
  }

  async function run() {
    if (running) {
      return;
    }
    running = true;
    hideCopyAll();
    for (let upload; (upload = uploads.find((u) => u.state === "waiting"));) {
      upload.state = "running";
      show(upload, text.running, false);
      upload.stopper = new AbortController();
      const sending = send(upload);
      upload.sending = sending.catch(() => {});
      try {
        finish(upload, await sending);
        unfinished.refreshAllowance();
      } catch (reason) {
        // Otherwise it was aborted, and what comes next is already decided.
        if (upload.state === "running" && reason instanceof WrongUser) {
          endForOther(reason.message);
        } else if (upload.state === "running" && reason instanceof SignedOut) {
          leaveSignedOut();
        } else if (upload.state === "running") {
          if (reason instanceof Refusal && reason.isGone) {
            // "Continue" starts anew, but is no new choice of File Limits or a password.
            Object.assign(upload, { id: "", received: 0, removeAt: "", attempt: "", isChoiceKnown: true, keepPassword: upload.keepPassword || upload.password !== "" });
          }
          if (reason.needsChoice) {
            // The User has been told, so an empty field means none if they choose the file again.
            Object.assign(upload, { password: "", keepPassword: false });
            showLimits(upload);
          }
          stop(upload, reason instanceof Refusal ? reason.message : text.failed, !reason.isHopeless && !reason.needsChoice);
          unfinished.refreshLists(); // another window can have sent more
        }
      }
      // The next file may need the space of this one.
      await upload.discarding;
    }
    running = false;
    if (!unfinished.isOutdated) {
      offerAllLinks();
      if (signedOut.hidden) { // or it would only say that again
        unfinished.refreshLists();
      }
    }
  }

  function offerAllLinks() {
    const links = uploads.filter((u) => u.state === "done").map((u) => u.link);
    copyAll.dataset.copy = links.join("\n");
    if (links.length < 2) {
      hideCopyAll();
    } else {
      copyAll.hidden = false;
    }
  }

  function hideCopyAll() {
    if (document.activeElement === copyAll) {
      uploads.at(-1).find(".state").focus();
    }
    copyAll.hidden = true;
  }

  function send(upload) {
    const retry = upload.find(".retry");
    return sendFile(upload, chunkSize, upload.stopper.signal, {
      started: () => unfinished.refreshAllowance(), // the full size counts from now on
      // This must not undo what the User may have chosen since.
      startedLate(answer) {
        // A discard is only for the Upload that the User has seen. This can be another one.
        if (unfinished.isOutdated || upload.state === "discarding") {
          return;
        }
        Object.assign(upload, { id: answer.id, received: answer.received, removeAt: answer.remove_at ?? "" }); // a File has none
        if (upload.password === "" && (answer.file ?? answer).has_password) {
          upload.keepPassword = true; // or it could start again without one
        }
        showSent(upload, upload.received);
        showUpload(upload);
        showLimits(upload);
        unfinished.update();
      },
      known() {
        showUpload(upload);
        showLimits(upload);
        unfinished.update();
      },
      sent(bytes) {
        show(upload, text.running, false);
        showSent(upload, bytes);
      },
      unreadable: () => new Refusal(text.unreadable),
      failed: (status) => status ? `${text.failed} (HTTP ${status})` : text.failed,
      async wait(seconds, error) {
        const output = upload.find("output");
        const share = output.textContent;
        show(upload, error ? `${text.retrying} ${error}` : text.offline, true);
        retry.hidden = false;
        await waitUntilWoken(seconds, retry, upload.stopper.signal, (left) => {
          output.textContent = `${share} · ${fill(text.seconds, left)}`;
        });
        retry.hidden = true;
        if (upload.state === "running") {
          output.textContent = share;
        }
      },
    });
  }

  // addChosen is for what the User has chosen or dropped. If there is no file among it, those
  // that wait must not start either.
  function addChosen(files) {
    if (files.length > 0) {
      add(files);
    }
  }

  input.addEventListener("change", () => {
    addChosen([...input.files]);
    input.value = ""; // so that the same file can be chosen again
  });

  form.addEventListener("submit", (event) => event.preventDefault());
  for (const field of choiceInputs) {
    field.addEventListener("change", () => checkChoice(false));
    // Browsers report no change if what was there before is typed again. And the button without
    // a password must not come without its reason.
    field.addEventListener("input", () => {
      offerStart();
      if (!badLimits.hidden || !withoutPassword.hidden) {
        checkChoice(false);
      }
    });
  }

  // Not beside the buttons: the paragraphs are as wide as the page.
  for (const paragraph of [startWaiting, withoutPassword]) {
    paragraph.querySelector("button").addEventListener("click", (event) => {
      event.target.focus(); // Safari does not do that; offerStart moves the focus on
      add([], paragraph === withoutPassword);
    });
  }

  // A file can be dropped anywhere. If the browser handled a drop next to the
  // target itself, it would leave the page.
  const hasFiles = (event) => event.dataTransfer.types.includes("Files");
  window.addEventListener("dragover", (event) => {
    if (hasFiles(event)) {
      event.preventDefault();
      event.dataTransfer.dropEffect = "copy";
      form.classList.add("dragging");
    }
  });
  window.addEventListener("dragleave", (event) => {
    if (!event.relatedTarget) {
      form.classList.remove("dragging");
    }
  });
  window.addEventListener("drop", (event) => {
    form.classList.remove("dragging");
    if (hasFiles(event)) {
      event.preventDefault();
      if (unfinished.isOutdated) {
        return;
      }
      // Some browsers present a folder as an empty file.
      const items = [...event.dataTransfer.items].filter((item) => item.kind === "file")
        .map((item) => ({ file: item.getAsFile(), isFolder: Boolean(item.webkitGetAsEntry?.()?.isDirectory) }))
        .filter((item) => item.file);
      notice("upload-folders", items.filter((item) => item.isFolder).map((item) => item.file.name));
      addChosen(items.filter((item) => !item.isFolder).map((item) => item.file));
    }
  });

  window.addEventListener("beforeunload", (event) => {
    if (running) {
      event.preventDefault();
    }
  });

  form.hidden = false;
}

function isSameFile(a, b) {
  return a.name === b.name && a.size === b.size && a.lastModified === b.lastModified;
}
