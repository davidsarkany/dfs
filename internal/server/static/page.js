// What all pages have in common: loading, messages, and actions of the User.

import { actFor, call } from "./http.js";

const main = document.querySelector("main");
const heading = main.querySelector("h1");
const nav = document.getElementById("nav"); // not on the sign-in page
const warning = document.getElementById("warning");
const loading = document.getElementById("loading");
const content = document.getElementById("content");
const notice = document.getElementById("notice");
export const alertPlace = document.getElementById("alert");

// Failure means that the page cannot be shown without what it has asked for.
class Failure extends Error {
  constructor({ code, message }) {
    super(message);
    this.code = code;
  }
}

// The User is signing out, see signOut. Nothing else may change or leave the page after that.
let isGivenUp = false;

// unlessGivenUp returns result, or never if the page has been given up. So nothing goes on
// that waits for a late answer.
function unlessGivenUp(result) {
  return isGivenUp ? new Promise(() => {}) : result;
}

// ask sends a request that is no action of the User.
export async function ask(method, path, options) {
  return unlessGivenUp(await call(method, path, options));
}

// get asks for something that the page needs before it can be shown.
export async function get(path, options) {
  const { answer, error } = await ask("GET", path, options);
  if (error) {
    throw new Failure(error);
  }
  return answer;
}

const isCard = main.classList.contains("card"); // like all messages that are shown instead of a page

// openPage shows the page, after show has got the data and filled it in. While there is an
// error, the User can try again. So show must get everything before it changes the page. It can
// return a function for what is only possible once the page is visible.
export async function openPage(show) {
  let whenVisible;
  try {
    whenVisible = await show();
    if (whenVisible === "leaving") {
      return;
    }
  } catch (failure) {
    if (failure.code === "signed-out") {
      location.replace("/-/sign-in");
    } else if (failure.code === "not-available") {
      showInstead("missing", failure.message);
    } else {
      if (!failure.code) {
        console.error(failure); // a mistake in the script
      }
      const page = showInstead("failure", failure.code && failure.message);
      page.querySelector("button").addEventListener("click", async () => {
        page.remove();
        main.classList.toggle("card", isCard);
        setTitle(heading);
        heading.hidden = loading.hidden = false;
        heading.tabIndex = -1;
        heading.focus(); // the button has disappeared
        await openPage(show);
      });
    }
    return;
  }
  loading.hidden = true;
  content.hidden = false;
  showNoticeOfAddress();
  whenVisible?.();
}

// getSession says who is signed in. The page is for them from now on.
export async function getSession() {
  const session = await get("session");
  actFor(session.user.id);
  document.getElementById("signed-in-as").textContent = session.user.username;
  document.getElementById("to-users").hidden = !session.user.is_admin;
  nav.hidden = false;
  showMessage(warning, session.warning, "error");
  return session;
}

// showInstead shows a template in place of the page.
export function showInstead(id, message) {
  for (const element of [nav, heading, loading, content]) {
    element?.toggleAttribute("hidden", true);
  }
  showMessage(warning);
  clearMessages();
  const page = document.createElement("div");
  page.append(document.getElementById(id).content.cloneNode(true));
  if (message) {
    page.querySelector("p").textContent = message;
  }
  main.append(page);
  const title = page.querySelector("h1");
  setTitle(title);
  title.tabIndex = -1;
  title.focus();
  main.classList.add("card");
  return page;
}

function setTitle(heading) {
  document.title = `${heading.textContent} – DFS`;
}

function showMessage(place, message, className) {
  place.replaceChildren();
  if (message) {
    const paragraph = document.createElement("p");
    paragraph.className = className;
    paragraph.textContent = message;
    place.append(paragraph);
  }
}

function clearMessages() {
  notice.classList.remove("floating");
  showMessage(notice);
  showMessage(alertPlace);
}

// showNotice shows one of the notices of the page, and brings the User there: what they have
// clicked may have disappeared.
export function showNotice(name) {
  clearMessages();
  showMessage(notice, noticeText(name), "notice");
  notice.focus();
}

// flashNotice shows a notice above the page for a while, wherever the User is, and leaves the
// focus alone.
export function flashNotice(name) {
  clearMessages();
  showMessage(notice, noticeText(name), "notice");
  notice.classList.add("floating");
  const shown = notice.firstChild;
  setTimeout(() => {
    if (shown.isConnected) {
      clearMessages();
    }
  }, 10_000);
}

function noticeText(name) {
  return document.getElementById("notices")?.content.querySelector(`[data-notice="${CSS.escape(name)}"]`)?.textContent;
}

// showNoticeOfAddress shows the notice that the page before has put into the address, but not
// again after a reload.
function showNoticeOfAddress() {
  const address = new URL(location.href);
  const name = [...address.searchParams.keys()].find(noticeText);
  if (name) {
    showMessage(notice, noticeText(name), "notice");
    address.searchParams.delete(name);
    history.replaceState(history.state, "", address);
  }
}

// showError shows what has gone wrong with an action. The User goes on at the field that has
// to be corrected, or else at the message.
export function showError(message, field) {
  clearMessages();
  showMessage(alertPlace, message, "error");
  if (field) {
    field.focus();
  } else {
    alertPlace.focus();
  }
}

// How many actions are running or waiting for their turn, and the end of the last of them.
let actions = 0;
let lastAction = Promise.resolve();
const disabled = new Set(); // the buttons that must be usable again after that

// showBusy disables the buttons for all actions while there is one, except for signing out.
// It must be called when new ones have come.
export function showBusy() {
  if (actions > 0) {
    main.querySelectorAll("form button:not([type=button]), [data-change], .delete").forEach(disable);
  }
}

function disable(button) {
  if (!button.disabled) {
    button.disabled = true;
    disabled.add(button);
  }
}

// act does something for the User, who has clicked button. If something else is still being
// done, it waits for the end of that, so nothing that they have clicked is lost. If it does
// not succeed, act says why, and brings them to the field that fieldFor returns for the
// error, if it does. With report, that gets the error instead. If they are signed out, it
// leaves the page, unless stays is true. If somebody else has signed in, see endForOther.
export async function act(button, method, path, { fieldFor, stays, report, ...options } = {}) {
  const before = lastAction;
  let end;
  lastAction = new Promise((resolve) => {
    end = resolve;
  });
  actions++;
  disable(button);
  showBusy();
  await before;
  if (isGivenUp) {
    end();
    return unlessGivenUp();
  }
  const result = await call(method, path, options);
  actions--;
  if (actions === 0) {
    for (const button of disabled) {
      button.disabled = false;
    }
    disabled.clear();
  }
  end();
  const { error } = await unlessGivenUp(result);
  if (error?.code === "signed-out" && !stays) {
    leaveSignedOut();
  } else if (error?.code === "other-user") {
    endForOther(error.message, true);
  } else if (error && report) {
    report(error);
  } else if (error) {
    showError(error.message, fieldFor?.(error));
  }
  return result;
}

// What only the start page knows: whether signing out would lose something. It replaces these.
export const pageUploads = {
  confirmSignOut: () => true, // asks the User, if necessary
  keepSignedOut: () => false, // stays on the page with them, if there are any
  end: () => {}, // stops them for good, and the page can be left without a question
  giveUp: (message) => { // stops them because somebody else has signed in, and says so if nothing does
    if (!alertPlace.hasChildNodes()) {
      showMessage(alertPlace, message, "error");
    }
  },
  fileGone: () => {}, // must be called with the ID of a File that has been deleted
};

// What only pages with a panel for the settings of a File know. It replaces this.
export const pagePanel = {
  // stays on the page if something has been entered there, and says why; also if the page
  // stays anyway
  keepSignedOut: () => false,
  end: () => false, // closes the panel for good, and reports whether it was open
};

// Somebody else has signed in, and the page says so. That explains all later failures too,
// until something can be loaded again.
let isForOther = false;

// endForOther must be called whenever the server says that somebody else has signed in.
// Nothing that has been entered on this page is for them, and nothing can go on. The User is
// brought to the message only if that is about something that they have just been doing.
export function endForOther(message, isAction = false) {
  isForOther = true;
  if (pagePanel.end() || isAction) {
    showError(message);
  }
  pageUploads.giveUp(message);
}

// leaveSignedOut must be called whenever the server says that the User is signed out. It leads
// them to the sign-in page, but does not throw away Uploads that could go on after that, or
// what they have entered in the panel.
export function leaveSignedOut() {
  const keepsUploads = pageUploads.keepSignedOut();
  if (!pagePanel.keepSignedOut(keepsUploads) && !keepsUploads) {
    location.assign("/-/sign-in");
  }
}

// signOut gives the page up: somebody may leave the computer after clicking, so nothing of
// it stays, and nothing can come before the sign-out or undo it. It only waits for an action
// that is running, because the answer to a change of the password signs the browser in.
export async function signOut() {
  if (!pageUploads.confirmSignOut()) {
    return;
  }
  isGivenUp = true;
  pageUploads.end();
  nav.remove();
  document.querySelector(".brand").removeAttribute("href");
  const templates = main.querySelectorAll(":scope > template");
  // The templates stay, everything else goes.
  const showOnly = (id) => {
    main.classList.add("card");
    main.replaceChildren(...templates, document.getElementById(id).content.cloneNode(true));
    const first = main.querySelector(":scope > :not(template)");
    setTitle(first);
    first.tabIndex = -1;
    first.focus();
  };
  const request = async () => {
    showOnly("signing-out");
    await lastAction;
    window.stop(); // the page may just be about to be left, which would cut the request
    const { error } = await call("DELETE", "session");
    if (!error) {
      location.assign("/-/sign-in");
      return;
    }
    showOnly("sign-out-failed");
    main.querySelector(".why").textContent = error.message;
    main.querySelector("button").addEventListener("click", request);
  };
  await request();
}

// All calls of all refreshers are numbered in their order.
let refreshes = 0;
let lastSuccess = 0; // the newest call that has got what it wanted

// refresher returns a function that loads something again and shows it. Answers can overtake
// each other, so only that to the newest call is shown: an older one could undo on the page
// what has been done since. Call it at once after every change. If it cannot be loaded, what
// the page shows stays, and failed gets the reason, unless a newer call of any refresher has
// succeeded: then the reason is no longer true. Once isOver, no answer counts any more, except
// that somebody else has signed in.
//
// The function always returns the reason of the newest call too, for an action of the User
// that needs what is loaded. If isSaid, the page says it already.
export function refresher(load, show, failed = () => {}, isOver = () => false) {
  let newest = 0;
  let outcome;
  const run = async () => {
    const mine = newest = ++refreshes;
    let fresh;
    let failure;
    try {
      fresh = await load();
      lastSuccess = Math.max(lastSuccess, mine);
      isForOther = false;
    } catch (reason) {
      failure = reason;
      failure.isSaid = isForOther;
    }
    if (mine !== newest) {
      return newest === 0 ? undefined : outcome;
    }
    if (!failure) {
      if (!isOver()) {
        show(fresh);
      }
    } else if (mine > lastSuccess && failure.code === "other-user") {
      failure.isSaid = true;
      endForOther(failure.message);
      failed(failure); // the page can show something else that is not for them
    } else if (mine > lastSuccess && !isOver()) {
      if (failure.code === "signed-out") {
        failure.isSaid = true;
        leaveSignedOut();
      } else {
        failed(failure);
      }
    }
    return failure;
  };
  const refresh = () => outcome = run();
  // forget drops the answer to a call that is still running.
  refresh.forget = () => {
    newest = 0;
  };
  return refresh;
}

// onSubmit calls handle with the button of a form when that is submitted. The browser itself
// never sends a form.
export function onSubmit(form, handle) {
  form.addEventListener("submit", (event) => {
    event.preventDefault();
    handle(event.submitter ?? form.querySelector("button:not([type=button]):not([hidden])"));
  });
}
