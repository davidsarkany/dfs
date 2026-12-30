// Sending one file to the server.

import { endpoint, request } from "./http.js";

// Refusal is an error that does not go away by trying again. If it is hopeless,
// the User cannot do anything about it either. If it is gone, there is no such
// Upload on the server any more. If it needs a choice, it goes on only if the User
// chooses the file again.
export class Refusal extends Error {
  constructor(message, { isHopeless = false, isGone = false, needsChoice = false } = {}) {
    super(message);
    this.isHopeless = isHopeless;
    this.isGone = isGone;
    this.needsChoice = needsChoice;
  }
}

// WrongUser means that somebody else has signed in.
export class WrongUser extends Refusal {}

// SignedOut means that the User is signed out, so nothing can be sent before they sign in.
export class SignedOut extends Refusal {}

// meaning sorts the answers to a step of sendFile that did not succeed:
//
//   "other-user"   Somebody else has signed in. No upload of this page can go on.
//   "ended"        Trying again would not help. The next file has its turn.
//   "unreachable"  There is no answer, or a proxy says that it cannot get one. If
//                  that is true, nothing else could be sent either, so this is
//                  repeated without limit. But see chunkLost in sendFile.
//   "failed"       Anything else. It uses up one of maxAttempts.
function meaning(step, status, error) {
  if (status === 412 && error) {
    return "other-user";
  }
  if ([401, 403, 404, 410, 413, 423, 507].includes(status) || step === "start" && [400, 422].includes(status)) {
    return "ended";
  }
  return [0, 429, 502, 503, 504].includes(status) ? "unreachable" : "failed";
}

// How many attempts in a row may fail without any progress.
const maxAttempts = 8;

// sendFile sends upload.file in chunks, one after another, and returns what the
// server says about the File. After a failure it asks the server where to go on.
// It keeps what the server says about the Upload in upload, so that it can be called
// again. It fails soon after signal is aborted, and after that sends nothing more
// and leaves upload as it is. If the answer to "start" comes only then, page.startedLate
// gets it.
export async function sendFile(upload, chunkSize, signal, page) {
  const { file } = upload;
  // Repeating "start" after a lost answer must not bring back an Upload that has
  // been discarded meanwhile, or a choice that has been replaced. By this, the
  // server recognises the repetition, also if the User continues only later.
  upload.attempt ||= toHex(crypto.getRandomValues(new Uint8Array(16)));
  // First "start" the Upload, which also claims it if it was started before. Then
  // "send" chunks. After a failure, "ask" what has arrived.
  let step = "start";
  let claim = "";
  let received = 0;
  let failures = 0; // in a row, without any progress
  let attempts = 0; // the failures among them that count towards maxAttempts
  // The last chunk got no answer from the server. If the server then answers the
  // question where to go on, it was not unreachable: something stops the chunks
  // of this file, for example a proxy. So the attempt counts after all.
  let chunkLost = false;
  let problem = ""; // the last failure, in case it is the final one
  for (;;) {
    signal.throwIfAborted();
    // After the computer has slept, connections can be dead without an error. A
    // small request is answered soon or never. But on a slow connection, the end of
    // a chunk can just take long, so that gets more time after each failure.
    const patience = step === "send" ? 120_000 * 2 ** Math.min(failures, 5) : 30_000;
    let reply;
    if (step === "start") {
      // Not aborted, because the server could start the Upload nevertheless.
      reply = await request("POST", endpoint("uploads"), patience, {
        body: JSON.stringify({
          name: file.name,
          size: file.size,
          modified: file.lastModified,
          previous: upload.id, // another window may have finished it
          limits: upload.limits,
          keep_limits: upload.isChoiceKnown, // another window may have chosen others since
          password: upload.password,
          keep_password: upload.keepPassword,
          attempt: upload.attempt,
        }),
      });
    } else if (step === "ask") {
      reply = await request("GET", endpoint(`uploads/${upload.id}`), patience, { signal });
    } else {
      let chunk, hash;
      try {
        // Send exactly the bytes that were hashed, not the file as it is later.
        chunk = await file.slice(received, received + chunkSize).arrayBuffer();
        hash = await crypto.subtle.digest("SHA-256", chunk);
      } catch {
        throw page.unreadable();
      }
      if (chunk.byteLength !== Math.min(chunkSize, file.size - received)) {
        throw page.unreadable();
      }
      signal.throwIfAborted();
      reply = await request("PUT", endpoint(`uploads/${upload.id}`, { offset: received, sha256: toHex(hash), claim }), patience,
        { body: chunk, signal, onProgress: (sent) => page.sent(received + sent) });
    }

    // A proxy may answer in place of the server, so nothing is taken for granted.
    const { status, answer } = reply;
    const error = messageOf(answer);
    const isOffset = Number.isInteger(answer.received) && answer.received >= 0 && answer.received <= file.size;
    const isAnswer = status === 200 && typeof answer.id === "string" && isOffset;
    if (signal.aborted && isAnswer && step === "start") {
      page.startedLate(answer);
    }
    signal.throwIfAborted();
    if (isAnswer && step === "start") {
      upload.isChoiceKnown = true;
    }
    if (isAnswer && typeof answer.file?.link === "string") {
      return answer.file;
    }
    const isStarted = isAnswer && step === "start" && typeof answer.claim === "string";
    if (isStarted) {
      claim = answer.claim;
      upload.attempt = ""; // its result is known
    }
    if (isStarted || isAnswer && step !== "start") {
      Object.assign(upload, { id: answer.id, received: answer.received, removeAt: answer.remove_at, limits: limitsFrom(answer.limits), keepPassword: answer.has_password === true });
      page.known();
    }
    if (isStarted) {
      page.started();
    }
    if (isStarted || isAnswer && step === "ask" || isAnswer && step === "send" && answer.received > received) {
      if (answer.received > received) {
        failures = attempts = 0;
      } else if (chunkLost && ++attempts >= maxAttempts) {
        throw new Refusal(problem);
      }
      chunkLost = false;
      received = answer.received;
      step = "send";
      page.sent(received);
      continue;
    }

    problem = error || page.failed(status);
    const kind = meaning(step, status, error);
    if (kind === "other-user") {
      throw new WrongUser(problem);
    }
    if (isSignedOut(answer)) {
      throw new SignedOut(problem);
    }
    if (kind === "ended") {
      const isHopeless = step === "start" && [413, 422].includes(status);
      const isGone = [404, 410].includes(status) && error !== "";
      throw new Refusal(problem, { isHopeless, isGone, needsChoice: answer.needs_choice === true });
    }
    if (kind === "failed" && ++attempts >= maxAttempts) {
      throw new Refusal(problem);
    }
    if (step === "send") {
      chunkLost = kind === "unreachable";
    }
    await page.wait(Math.min(2 ** failures, 30), kind === "unreachable" ? "" : error || `HTTP ${status}`);
    failures++;
    step = step === "start" ? "start" : "ask";
  }
}

// isSignedOut reports whether the server, and not a proxy, says that the User is signed out.
export function isSignedOut(answer) {
  return answer.error?.code === "signed-out";
}

// messageOf returns what the server says about an error in an answer, or nothing.
export function messageOf(answer) {
  return typeof answer.error?.message === "string" ? answer.error.message : "";
}

// limitsFrom returns File Limits as they would be entered, from an answer of the server.
export function limitsFrom(limits) {
  return { expiry_days: String(limits?.expiry_days || ""), max_downloads: String(limits?.max_downloads || "") };
}

function toHex(buffer) {
  return Array.from(new Uint8Array(buffer), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

// waitUntilWoken waits some seconds, or until the button is clicked, the network
// is back or signal is aborted. It calls tick with the seconds left.
export function waitUntilWoken(seconds, button, signal, tick) {
  return new Promise((resolve) => {
    // By the clock, because timers stand still while the computer sleeps.
    const end = Date.now() + seconds * 1000;
    const check = () => {
      const left = Math.ceil((end - Date.now()) / 1000);
      if (left <= 0) {
        wake();
      } else {
        tick(left);
      }
    };
    const timer = setInterval(check, 1000);
    const wake = () => {
      clearInterval(timer);
      button.removeEventListener("click", wake);
      window.removeEventListener("online", wake);
      signal.removeEventListener("abort", wake);
      resolve();
    };
    button.addEventListener("click", wake);
    window.addEventListener("online", wake);
    signal.addEventListener("abort", wake);
    check();
  });
}
