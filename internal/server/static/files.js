// The list of the Files of an Owner.

import { now } from "./http.js";
import { showBusy, showError } from "./page.js";
import { fillElement, formatDuration, formatSize, fromTemplate, showIf, showShare, showTime } from "./text.js";

const element = document.getElementById("files");
let files = []; // as they are shown
let lists = 0; // how many the server has sent

// sortOfAddress is the order that the address of the page asks for.
export function sortOfAddress() {
  return new URLSearchParams(location.search).get("sort") ?? "";
}

// showFiles shows a list from the server, also in place of an earlier one.
export function showFiles({ files: fresh, sort, used, free }) {
  files = fresh;
  lists++;
  fillElement(document.querySelector(".space"), formatSize(used), formatSize(free));
  for (const column of element.querySelectorAll("[data-column]")) {
    const name = column.dataset.column;
    // The first click on a title sorts descending.
    column.querySelector("a").href = `?sort=${sort === `-${name}` ? "" : "-"}${name}`;
    if (sort === name || sort === `-${name}`) {
      column.ariaSort = sort === name ? "ascending" : "descending";
    } else {
      column.removeAttribute("aria-sort");
    }
  }
  const body = element.querySelector("tbody");
  // The User may just be at one of the buttons and links.
  const focused = body.contains(document.activeElement) ? document.activeElement : null;
  const focusedRow = focused?.closest("tr");
  const position = focusedRow && controls(focusedRow).indexOf(focused);
  body.replaceChildren(...files.map(newRow));
  showTimeLeft();
  showBusy();
  if (focusedRow) {
    const row = rowOf(focusedRow.dataset.id);
    controls(row ?? body)[row ? position : 0]?.focus();
  }
  showEmpty();
}

function showEmpty() {
  element.querySelector("table").hidden = files.length === 0;
  element.querySelector(".no-files").hidden = files.length > 0;
}

const controls = (root) => [...root.querySelectorAll("a, button")];

const rowOf = (id) => element.querySelector(`tbody tr[data-id="${CSS.escape(id)}"]`);

// fileOf returns what the list says about a File, or nothing if it is not there.
export function fileOf(id) {
  return files.find((file) => file.id === id);
}

function newRow(file) {
  const row = fromTemplate("file-row");
  const find = (selector) => row.querySelector(selector);
  row.dataset.id = file.id;
  for (const name of row.querySelectorAll("bdi")) {
    name.textContent = file.name;
  }
  find("a").href = file.link;
  showFacts(row, file);
  if (file.max_downloads) {
    showShare(find(".count"), 1 - file.downloads / file.max_downloads);
  }
  showIf(row, { "limited-now": file.max_downloads && !file.expired_at });
  for (const hidden of row.querySelectorAll("[hidden]")) {
    hidden.remove();
  }
  const copy = find(".copy-link");
  copy.dataset.copy = file.link;
  copy.ariaLabel += ` ${file.name}`;
  return row;
}

// showFacts shows what a row of the list and the panel both say about a File.
export function showFacts(root, file) {
  root.querySelector(".size").textContent = formatSize(file.size);
  for (const [selector, time] of Object.entries({
    ".uploaded-at": file.uploaded_at,
    ".expired-at": file.expired_at,
    ".remove-at": file.remove_at,
    ".expires-at": file.expires_at,
    ".last-download": file.last_download_at,
  })) {
    const place = root.querySelector(selector);
    if (time && place) {
      showTime(place, time);
    }
  }
  if (file.max_downloads) {
    fillElement(root.querySelector(".if-limited"), file.downloads, file.max_downloads);
  }
  root.querySelector(".if-unlimited").textContent = file.downloads;
  showIf(root, {
    missing: file.content_missing,
    expired: file.expired_at,
    protected: file.has_password,
    expires: file.expires_at && !file.expired_at,
    endless: !file.expires_at && !file.expired_at,
    limited: file.max_downloads,
    unlimited: !file.max_downloads,
    downloaded: file.last_download_at,
  });
}

// showTimeLeft must be called again and again. It changes only what is not right any more.
function showTimeLeft() {
  for (const file of files) {
    const row = rowOf(file.id);
    const left = Date.parse(file.expires_at) - now();
    const place = row?.querySelector(".left"); // an Expired File has none
    if (!place) {
      continue;
    }
    const { dataset } = element;
    const text = left >= 60_000 ? dataset.left.replace("%s", formatDuration(left)) : dataset.moment;
    if (place.textContent !== text) {
      place.textContent = text;
    }
    showShare(row.querySelector(".time"), left / (Date.parse(file.expires_at) - Date.parse(file.uploaded_at)));
  }
}

// setUpFiles lets the User sort the list without leaving the page, and keeps the times in it
// right. refresh must bring the list up to date, in the order of the address.
export function setUpFiles(refresh) {
  let asked = sortOfAddress();
  const sort = async () => {
    asked = sortOfAddress();
    const failure = await refresh();
    if (failure && !failure.isSaid) {
      showError(failure.message);
    }
  };
  element.querySelector("thead").addEventListener("click", (event) => {
    const link = event.target.closest("a");
    if (!link || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) {
      return; // or it is for another tab or window
    }
    event.preventDefault();
    if (link.href !== location.href) {
      history.pushState(null, "", link.href);
    }
    sort();
  });
  window.addEventListener("popstate", () => {
    if (sortOfAddress() !== asked) {
      sort();
    }
  });

  // Only the server decides whether a File has expired. It is asked until it has answered once
  // for each time.
  const answered = new Set();
  let isAsking = false;
  let refusedAt; // the value of lists when the User was not signed in any more; only a new list changes that
  const check = async () => {
    showTimeLeft();
    const passed = files.filter((file) => !file.expired_at && Date.parse(file.expires_at) + 1000 < now())
      .map((file) => `${file.id} ${file.expires_at}`).filter((key) => !answered.has(key));
    if (passed.length === 0 || isAsking || refusedAt === lists) {
      return;
    }
    isAsking = true;
    const before = lists;
    const failure = await refresh();
    isAsking = false;
    if (lists > before) { // no list that was asked for earlier can have come since
      passed.forEach((key) => answered.add(key));
    } else if (failure?.isSaid) {
      refusedAt = lists;
    }
  };
  setInterval(check, 15_000);
  document.addEventListener("visibilitychange", check); // timers can stand still while nobody looks
}

// focusFile brings the User back to the settings of a File in the list. If it is not there
// any more, they go on at the one that is at its place now.
export function focusFile(id, position = 0) {
  const rows = element.querySelectorAll("tbody tr");
  const row = rowOf(id) ?? rows[Math.min(position, rows.length - 1)];
  (row?.querySelector(".to-settings") ?? document.querySelector("#files-title, #owner")).focus();
}

// removeFile takes a File that has been deleted out of the list, whether that can be
// refreshed or not. It returns the position that the File had.
export function removeFile(id) {
  const position = files.findIndex((file) => file.id === id);
  files = files.filter((file) => file.id !== id);
  rowOf(id)?.remove();
  showEmpty();
  return Math.max(position, 0);
}
