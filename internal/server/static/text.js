// How the pages show data. The texts are all in the HTML, with places like %s for the data.
// Data only ever gets into the page as text or as the value of an attribute, never as HTML.

const language = document.documentElement.lang;
const unfilled = new WeakMap(); // the texts of elements before fillElement

// fill puts values into the places of a text, one after another.
export function fill(text, ...values) {
  return text.replace(/%[sd]/g, () => values.shift());
}

// fillElement does the same with the text of an element, also if it was filled before.
export function fillElement(element, ...values) {
  if (!unfilled.has(element)) {
    unfilled.set(element, element.textContent);
  }
  element.textContent = fill(unfilled.get(element), ...values);
}

// showTime shows a time from the server in the time zone of the browser.
export function showTime(element, time) {
  element.dateTime = time;
  element.textContent = formatTime(time);
}

export function formatTime(time) {
  return new Date(time).toLocaleString(language, { dateStyle: "medium", timeStyle: "short" });
}

// formatUnits writes a number with a unit, like "5 days".
export function formatUnits(number, unit) {
  return number.toLocaleString(language, { style: "unit", unit, unitDisplay: "long" });
}

// formatDuration writes milliseconds, more than none, in the unit that says enough.
export function formatDuration(duration) {
  const minutes = Math.ceil(duration / 60_000);
  const hours = Math.round(minutes / 60);
  if (minutes < 90) {
    return formatUnits(minutes, "minute");
  }
  return hours < 48 ? formatUnits(hours, "hour") : formatUnits(Math.round(hours / 24), "day");
}

// formatSize writes a size like the server does.
export function formatSize(size) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let unit = 0;
  for (; size >= 1023.95 && unit < units.length - 1; unit++) { // it would be shown as 1024
    size /= 1024;
  }
  return `${size.toLocaleString(language, { maximumFractionDigits: 1, useGrouping: false, roundingMode: "halfEven" })} ${units[unit]}`;
}

// exactSize writes a size as it can be entered, without rounding.
export function exactSize(size) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let unit = 0;
  for (; size > 0 && size % 1024 === 0 && unit < units.length - 1; unit++) {
    size /= 1024;
  }
  return `${size}${units[unit]}`;
}

export function formatShare(share) {
  return share.toLocaleString(language, { style: "percent", maximumFractionDigits: 0 });
}

// showShare makes a bar as long as a share of all, from 0 to 1. It is only for those who can
// see it, so there must be a text too.
export function showShare(meter, share) {
  meter.classList.toggle("low", share < 0.15 && meter.matches(".time, .count"));
  meter.firstElementChild.style.width = `${Math.min(Math.max(share, 0), 1) * 100}%`;
}

// fromTemplate returns a copy of the only element in a template.
export function fromTemplate(id) {
  return document.getElementById(id).content.cloneNode(true).firstElementChild;
}

// showIf shows the elements with the class "if-…" for which the condition of that name is
// true, and hides the others.
export function showIf(root, conditions) {
  for (const [name, isTrue] of Object.entries(conditions)) {
    for (const element of root.querySelectorAll(`.if-${name}`)) {
      element.hidden = !isTrue;
    }
  }
}
