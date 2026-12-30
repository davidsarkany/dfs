// What all tests share. Every test has a server of its own with two people, whom it can change as
// it likes: the Admin "admin" and the User "eve".

import { cp, mkdtemp, rm, utimes, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { expect, test as base } from "@playwright/test";
import { Client, contentOf, MODIFIED } from "./client.js";
import { createAdmin, Server } from "./server.js";

export { expect };

export const people = {
  admin: { id: 1, username: "admin", password: "the password of admin" },
  eve: { id: 2, username: "eve", password: "the password of eve" },
};

async function useDirectory(use) {
  const directory = await mkdtemp(join(tmpdir(), "dfs-"));
  try {
    await use(directory);
  } finally {
    await rm(directory, { recursive: true });
  }
}

// Workers and servers never share a port. These are below those that Linux gives to clients.
const portOf = (workerInfo) => 10_000 + workerInfo.workerIndex;

export const test = base.extend({
  // Who is signed in in the browser at the beginning: "eve", "admin" or null.
  signedInAs: ["eve", { option: true }],
  // Settings of the server beside those in server.js.
  settings: [{}, { option: true }],

  // A data directory with both people, and with sign-ins for them. Each test gets a copy, because
  // that is faster than doing it again.
  prepared: [async ({ playwright }, use, workerInfo) => {
    await useDirectory(async (directory) => {
      await createAdmin(directory, people.admin.username, people.admin.password);
      const server = new Server(directory, portOf(workerInfo));
      await server.start();
      const signIn = async (person) => {
        const request = await playwright.request.newContext({ baseURL: server.url });
        const client = new Client(request, person);
        expect((await client.signIn(person)).status()).toBe(204);
        return { client, state: await request.storageState() };
      };
      const { client } = await signIn(people.admin);
      expect((await client.createUser(people.eve.username, people.eve.password)).id).toBe(people.eve.id);
      const signIns = {};
      for (const [name, person] of Object.entries(people)) {
        signIns[name] = { browser: (await signIn(person)).state, elsewhere: (await signIn(person)).state };
      }
      await server.stop();
      await use({ directory, signIns });
    });
  }, { scope: "worker" }],

  server: async ({ prepared, settings }, use, testInfo) => {
    await useDirectory(async (directory) => {
      await cp(prepared.directory, directory, { recursive: true });
      const server = new Server(directory, portOf(testInfo), settings);
      await server.start();
      await use(server);
      await server.kill();
      if (testInfo.status !== testInfo.expectedStatus) {
        await writeFile(testInfo.outputPath("server.log"), server.log);
      }
    });
  },

  // For the page and the context of Playwright.
  baseURL: async ({ server }, use) => use(server.url),
  storageState: async ({ prepared, signedInAs }, use) => use(signedInAs ? prepared.signIns[signedInAs].browser : undefined),
  context: async ({ context, problems }, use, testInfo) => {
    await problems.watch(context);
    await use(context);
    problems.stop();
    await takePictures([context], problems, testInfo);
  },

  // The same people somewhere else: they are signed in there separately.
  admin: async ({ playwright, prepared, server }, use) => use(await elsewhere(playwright, prepared, server, "admin")),
  eve: async ({ playwright, prepared, server }, use) => use(await elsewhere(playwright, prepared, server, "eve")),

  // openBrowserAs opens the browser of somebody else, or of nobody who is known: null.
  openBrowserAs: async ({ browser, prepared, problems }, use, testInfo) => {
    const contexts = [];
    await use(async (name, options) => {
      const context = await browser.newContext({ storageState: name ? prepared.signIns[name].browser : undefined, ...options });
      contexts.push(context);
      await problems.watch(context);
      return context.newPage();
    });
    problems.stop();
    await takePictures(contexts, problems, testInfo);
    await Promise.all(contexts.map((context) => context.close()));
  },

  // No page may cause an error in the console, break the content security policy or load anything
  // from elsewhere. This is checked at the end of every test.
  problems: [async ({ server }, use) => {
    const found = [];
    let isOver = false;
    const report = (problem) => {
      // Firefox asks for this by itself, and the policy refuses it because the pages have no icon.
      if (!isOver && !problem.includes("/favicon.ico")) {
        found.push(problem);
      }
    };
    await use({
      found,

      // stop must be called before the pictures: taking them adds a style, which the policy refuses.
      stop() {
        isOver = true;
      },

      async watch(context) {
        context.on("weberror", (error) => report(`${error.error()}`));
        context.on("console", (message) => {
          // Browsers say this about every answer with an error and every broken connection. Tests
          // cause them on purpose, and look at what the page makes of them.
          if (message.type() === "error" && !/Failed to load resource|due to access control checks/.test(message.text())) {
            report(message.text());
          }
        });
        context.on("request", (request) => {
          if (!request.url().startsWith(`${server.url}/`) && !/^(about|blob|data):/.test(request.url())) {
            report(`request to ${request.url()}`);
          }
        });
        await context.addInitScript(() => {
          document.addEventListener("securitypolicyviolation", (event) => {
            console.error(`Content security policy: ${event.effectiveDirective} refuses ${event.blockedURI}`);
          });
        });
      },
    });
    expect(found, "problems that the pages have caused").toEqual([]);
  }, { auto: true }],

  // onDisk puts a file on the computer of the User and returns its path. DFS recognises it by
  // name, size and time, which are always the same.
  onDisk: async ({}, use) => {
    await useDirectory((directory) => use(async (name, size = 1000) => {
      const path = join(directory, name);
      await writeFile(path, contentOf(name, size));
      await utimes(path, MODIFIED / 1000, MODIFIED / 1000);
      return path;
    }));
  },
});

// takePictures keeps what the pages look like after a failure. See playwright.config.js. If there
// are problems, the test only fails after this.
async function takePictures(contexts, problems, testInfo) {
  if (testInfo.status === testInfo.expectedStatus && problems.found.length === 0) {
    return;
  }
  for (const page of contexts.flatMap((context) => context.pages())) {
    const path = testInfo.outputPath(`page-${++pictures}.png`);
    await page.screenshot({ path, fullPage: true, timeout: 5000 }).catch(() => {}); // the page may hang
  }
}
let pictures = 0;

async function elsewhere(playwright, prepared, server, name) {
  const request = await playwright.request.newContext({ baseURL: server.url, storageState: prepared.signIns[name].elsewhere });
  return new Client(request, people[name]);
}
