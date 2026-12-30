// How the pages talk to the endpoints of the server.

import { formatTime } from "./text.js";

let user = "";
let ahead = 0; // how many milliseconds the clock of the server is ahead of the one here

// actFor must be called with the ID of the User whom the page is made for. The server refuses
// all requests of the page if somebody else has signed in meanwhile.
export function actFor(id) {
  user = String(id);
}

// endpoint returns the URL of an endpoint.
export function endpoint(path, query = {}) {
  return `/api/v1/${path}?${new URLSearchParams({ user, ...query })}`;
}

// now is the time on the server, as far as it is known. It says when a File expires.
export function now() {
  return Date.now() + ahead;
}

// call sends a request, with body as JSON if there is one. If it does not succeed, the
// result has an error with a code and a message for people. The code is "unreachable" if no
// answer has come from the server itself.
export async function call(method, path, { query, body } = {}) {
  const { status, answer } = await request(method, endpoint(path, query), 30_000, { body: body && JSON.stringify(body) });
  if (status >= 200 && status < 300 && (status === 204 || Object.keys(answer).length > 0)) {
    return { status, answer };
  }
  if (typeof answer.error?.message === "string") {
    const { error } = answer;
    if (error.latest) { // the message has it as the server writes it
      error.message = error.message.replace(error.latest, formatTime(error.latest));
    }
    return { status, answer, error };
  }
  const message = document.getElementById("unreachable").content.textContent;
  return { status, answer, error: { code: "unreachable", message: status ? `${message} (HTTP ${status})` : message } };
}

// request returns the status and the answer. The status is 0 if there is none, or
// if nothing has moved for patience milliseconds or signal is aborted. It does not
// use fetch, because that cannot report the progress of a request.
export function request(method, url, patience, { body, signal, onProgress } = {}) {
  return new Promise((resolve) => {
    const request = new XMLHttpRequest();
    let timer;
    const abort = () => request.abort();
    const end = (status, answer) => {
      clearTimeout(timer);
      signal?.removeEventListener("abort", abort);
      resolve({ status, answer: answer ?? {} });
    };
    const moved = () => {
      clearTimeout(timer);
      timer = setTimeout(abort, patience);
    };
    request.open(method, url);
    request.responseType = "json";
    if (typeof body === "string") {
      request.setRequestHeader("Content-Type", "application/json");
    }
    request.upload.onprogress = (event) => {
      moved();
      onProgress?.(event.loaded);
    };
    // The answer is empty if it does not come from the server but from a proxy.
    request.onload = () => {
      const time = Date.parse(request.getResponseHeader("Date"));
      if (time) {
        ahead = time - Date.now();
      }
      end(request.status, request.response);
    };
    request.onerror = request.onabort = () => end(0);
    signal?.addEventListener("abort", abort);
    moved();
    request.send(body);
  });
}
