// A User without the pages: for what a test needs before it begins, for what happens in another
// window meanwhile, and to see what has really reached the server.

import { createHash } from "node:crypto";

export class Client {
  #request;

  // request belongs to a browser or a script that is signed in as user.
  constructor(request, user) {
    this.#request = request;
    this.user = user;
  }

  // call returns the answer of an endpoint, and fails if that is an error.
  async call(method, path, { query, data, headers } = {}) {
    const response = await this.#request.fetch(`/api/v1/${path}`, {
      method, data, headers, params: { user: this.user.id, ...query },
    });
    const text = await response.text();
    if (!response.ok()) {
      throw new Error(`${method} ${path}: ${response.status()} ${text}`);
    }
    return text === "" ? undefined : JSON.parse(text);
  }

  // upload returns the new File.
  upload(name, { size = 1000, content = contentOf(name, size), password, ...limits } = {}) {
    return this.call("PUT", `upload/${encodeURIComponent(name)}`, {
      query: limits,
      data: content,
      headers: { "Content-Type": "application/octet-stream", ...(password && { "Download-Password": password }) },
    });
  }

  // startUpload leaves an Upload unfinished, after the first bytes have arrived.
  async startUpload(name, { size, arrived = 0, modified = MODIFIED, ...choice }) {
    const { id, claim } = await this.call("POST", "uploads", { data: { name, size, modified, ...choice } });
    if (arrived > 0) {
      const chunk = contentOf(name, size).subarray(0, arrived);
      const sha256 = createHash("sha256").update(chunk).digest("hex");
      await this.call("PUT", `uploads/${id}`, { query: { offset: 0, sha256, claim }, data: chunk, headers: { "Content-Type": "application/octet-stream" } });
    }
    return id;
  }

  files = async () => (await this.call("GET", "files")).files;
  uploads = async () => (await this.call("GET", "uploads")).uploads;

  // file returns what the server says about the File with a name. There must be exactly one.
  async file(name) {
    const found = (await this.files()).filter((file) => file.name === name);
    if (found.length !== 1) {
      throw new Error(`There are ${found.length} Files with the name ${name}.`);
    }
    return this.call("GET", `files/${found[0].id}`);
  }

  // Only for an Admin.
  createUser = (username, password, limits) => this.call("POST", "users", { data: { username, password } }).then(async (user) => {
    if (limits) {
      await this.limitUser(user.id, limits);
    }
    return { ...user, username, password };
  });
  limitUser = (id, limits) => this.call("PUT", `users/${id}/limits`, { data: limits });

  signOut = () => this.call("DELETE", "session");
  signIn = (user) => this.#request.post("/api/v1/session", { data: { username: user.username, password: user.password } });
}

// When the files on the computer of the User were changed.
export const MODIFIED = Date.UTC(2026, 0, 2, 3, 4, 5);

// contentOf is different at every place of a file, so nothing can be mixed up unnoticed.
export function contentOf(name, size) {
  const parts = [];
  for (let length = 0, i = 0; length < size; i++, length += 32) {
    parts.push(createHash("sha256").update(`${name} ${i}`).digest());
  }
  return Buffer.concat(parts).subarray(0, size);
}
