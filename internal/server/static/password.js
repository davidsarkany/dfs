// Fields for a new password, and the buttons that copy something.

import { fill } from "./text.js";

const marked = new Map(); // the buttons that say "copied", with what ends that

// unmarkCopied must be called before the buttons in root are for something else.
export function unmarkCopied(root) {
  for (const [button, unmark] of marked) {
    if (root.contains(button)) {
      unmark();
    }
  }
}

document.addEventListener("click", async (event) => {
  const button = event.target.closest("[data-copy]");
  if (!button) {
    return;
  }
  const field = document.getElementById(button.dataset.copyFrom);
  if (field?.value === "") {
    field.focus();
    return;
  }
  const toCopy = () => field ? field.value : button.dataset.copy;
  const copied = toCopy();
  // If the answer comes late, the User may have signed out or closed the panel, or the button is
  // for another File.
  const isStillFor = () => button.getClientRects().length > 0 && toCopy() === copied;
  const place = button.querySelector(".copy-text") ?? button; // beside it can be a picture
  const label = place.textContent;
  const name = button.ariaLabel; // more than the label, for screen readers
  try {
    await navigator.clipboard.writeText(copied);
  } catch {
    // Browsers may refuse, for example without HTTPS.
    if (isStillFor()) {
      window.prompt(name ?? label, copied.replaceAll("\n", " "));
    }
    return;
  }
  if (!isStillFor() || marked.has(button)) {
    return;
  }
  place.textContent = "✓ " + label;
  button.ariaLabel = name && "✓ " + name;
  button.disabled = true;
  const unmark = () => {
    clearTimeout(timer);
    marked.delete(button);
    place.textContent = label;
    button.ariaLabel = name;
    button.disabled = false;
  };
  const timer = setTimeout(unmark, 1500);
  marked.set(button, unmark);
});

// setUpPassword prepares a field for a new password, with the lengths that the server accepts.
export function setUpPassword(field, minLength, maxLength) {
  const { dataset } = field;
  Object.assign(dataset, { minLength, maxLength, error: fill(dataset.error, minLength) });
  field.parentElement.querySelector(".generate")?.addEventListener("click", () => {
    field.value = newPassword(Math.max(16, minLength));
    field.dispatchEvent(new Event("change"));
  });
}

// requirePassword makes the browser refuse to submit the form of a field if the server would
// refuse the password: that would be lost. The browser shows why.
export function requirePassword(field) {
  const check = () => field.setCustomValidity(hasGoodLength(field) ? "" : field.dataset.error);
  field.addEventListener("input", check);
  field.addEventListener("change", check); // also after "generate"
  field.form.addEventListener("reset", () => setTimeout(check));
  check();
}

// clearPasswords empties fields after the server has had what was in them.
export function clearPasswords(...fields) {
  for (const field of fields) {
    field.value = "";
    field.dispatchEvent(new Event("change"));
  }
}

// newPassword returns random letters and digits, each equally likely, but none that are
// easily mistaken for another.
function newPassword(length) {
  const characters = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789";
  const fair = 256 - 256 % characters.length;
  let password = "";
  while (password.length < length) {
    const [random] = crypto.getRandomValues(new Uint8Array(1));
    if (random < fair) {
      password += characters[random % characters.length];
    }
  }
  return password;
}

// hasGoodLength reports whether a new password of this length can be set. Like the
// server, it counts characters.
export function hasGoodLength(field) {
  const { length } = [...field.value];
  return length >= Number(field.dataset.minLength) && length <= Number(field.dataset.maxLength);
}
