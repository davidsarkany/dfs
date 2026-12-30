// What happens to requests on the way. Tests do not wait for some time to pass; they stop a
// request, and let it go on when they have seen what they wanted to see.

import { CHUNK } from "./server.js";

// Requests are chosen by a function that gets their method, path and query. The path is the part
// after /api/v1/.
const describe = (request) => {
  const url = new URL(request.url());
  return { method: request.method(), path: url.pathname.replace("/api/v1/", ""), query: url.searchParams };
};

// request chooses all with a method and a path, which can be a regular expression.
export const request = (method, wanted) => ({ method: actual, path }) =>
  actual === method && (wanted instanceof RegExp ? wanted.test(path) : path === wanted);

// chunk chooses the request with a chunk of a file: 0 is the first one.
export const chunk = (number) => ({ method, query }) => method === "PUT" && query.get("offset") === String(number * CHUNK);
export const anyChunk = ({ method, query }) => method === "PUT" && query.has("offset");

// isMeant reports whether a request of a page is one of those that are chosen.
export const isMeant = (chosen, request) => chosen(describe(request));

async function intercept(page, isMeant, handle) {
  const pattern = "**/api/v1/**";
  const handler = (route) => isMeant(describe(route.request())) ? handle(route) : route.fallback();
  await page.route(pattern, handler);
  return () => page.unroute(pattern, handler);
}

function signal() {
  let give;
  const given = new Promise((resolve) => {
    give = resolve;
  });
  return [given, give];
}

// hold stops the first request that is meant before it reaches the server. Await arrived to be
// sure that the page has sent it, and ended to be sure that nothing more comes of it: it was
// answered, or the page has given it up.
export async function hold(page, isMeant) {
  const [arrived, arrive] = signal();
  const [released, release] = signal();
  const [ended, end] = signal();
  let isFirst = true;
  await intercept(page, isMeant, async (route) => {
    if (isFirst) {
      isFirst = false;
      for (const event of ["requestfinished", "requestfailed"]) {
        page.on(event, (request) => request === route.request() && end());
      }
      arrive();
      await released;
    }
    await route.fallback().catch(() => {}); // the page can have given it up
  });
  return { arrived, release, ended };
}

// holdAnswer lets the first request that is meant through, and stops the answer. Await release to
// be sure that the page has not only got it, but has also done everything with it that needs no
// other request. So a test can expect that something has not happened.
export async function holdAnswer(page, isMeant) {
  const [arrived, arrive] = signal();
  const [released, release] = signal();
  await page.evaluate(() => {
    window.heldIsProcessed = new Promise((resolve) => {
      const { send } = XMLHttpRequest.prototype;
      XMLHttpRequest.prototype.send = function (body) {
        this.addEventListener("loadend", () => {
          if (this.getResponseHeader("X-Held")) {
            // A message comes after all promises that go on now. Unlike a timer, it needs no clock.
            const { port1, port2 } = new MessageChannel();
            port1.onmessage = () => resolve();
            port2.postMessage("");
          }
        });
        send.call(this, body);
      };
    });
  });
  let isFirst = true;
  await intercept(page, isMeant, async (route) => {
    if (!isFirst) {
      return route.fallback();
    }
    isFirst = false;
    const response = await route.fetch();
    arrive();
    await released;
    await route.fulfill({ response, headers: { ...response.headers(), "X-Held": "yes" } });
  });
  return { arrived, release: async () => {
    release();
    await page.evaluate(() => window.heldIsProcessed);
  } };
}

// cut breaks the connection of all requests that are meant, until the function that it returns is
// called.
export const cut = (page, isMeant) => intercept(page, isMeant, (route) => route.abort("connectionreset"));

// loseAnswer lets all requests that are meant through, and breaks the connection before the
// answer.
export const loseAnswer = (page, isMeant) => intercept(page, isMeant, async (route) => {
  await route.fetch();
  await route.abort("connectionreset");
});

// refuse answers all requests that are meant with an error in place of the server.
export const refuse = (page, isMeant, status, code, message) => intercept(page, isMeant, (route) =>
  route.fulfill({ status, json: { error: { code, message } } }));

// changeAnswer lets change edit what the server answers.
export const changeAnswer = (page, isMeant, change) => intercept(page, isMeant, async (route) => {
  const response = await route.fetch();
  const json = await response.json();
  change(json);
  await route.fulfill({ response, json });
});

// record returns a list that grows with everything that the page sends and that can change
// something, like "PUT files/…/limits". IDs are left out.
export function record(page) {
  const sent = [];
  page.on("request", (request) => {
    const { method, path } = describe(request);
    if (method !== "GET") {
      sent.push(`${method} ${path.replace(/^(files|uploads|users|keys)\/[^/]+/, "$1/…")}`);
    }
  });
  return sent;
}

// recordOffsets returns a list of where the chunks begin that the page sends.
export function recordOffsets(page) {
  const offsets = [];
  page.on("request", (request) => {
    const description = describe(request);
    if (anyChunk(description)) {
      offsets.push(Number(description.query.get("offset")));
    }
  });
  return offsets;
}
