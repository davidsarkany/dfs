// A real DFS: the program itself, with a data directory and a port of its own.

import { execFile, spawn } from "node:child_process";
import { once } from "node:events";
import { setTimeout as sleep } from "node:timers/promises";
import { promisify } from "node:util";

const program = process.env.DFS_PROGRAM;

// How much of a file is sent at once. Small, so that small files have several chunks.
export const CHUNK = 64 * 1024;

export class Server {
  #process;
  #settings;
  log = "";

  constructor(directory, port, settings = {}) {
    this.directory = directory;
    this.url = `http://localhost:${port}`;
    this.#settings = {
      DFS_BASE_URL: this.url,
      DFS_LISTEN: `:${port}`,
      DFS_DATA_DIR: directory,
      DFS_CHUNK_SIZE: `${CHUNK}B`,
      DFS_MIN_FREE_SPACE: "1MB",
      ...settings,
    };
  }

  async start() {
    const process = spawn(program, { env: this.#settings, stdio: ["ignore", "pipe", "pipe"] });
    this.#process = process;
    for (const stream of [process.stdout, process.stderr]) {
      stream.on("data", (text) => {
        this.log += text;
      });
    }
    let error;
    process.on("error", (reason) => {
      error = reason;
    });
    while (!await this.#answers()) {
      if (error || process.exitCode !== null) {
        throw new Error(`The server did not start. ${error ?? ""}\n${this.log}`);
      }
      await sleep(10);
    }
  }

  async #answers() {
    try {
      return (await fetch(`${this.url}/-/health`)).ok;
    } catch {
      return false;
    }
  }

  // stop ends the server in an orderly way, and kill like a power failure would.
  stop = () => this.#end("SIGTERM");
  kill = () => this.#end("SIGKILL");

  async #end(signal) {
    const process = this.#process;
    if (process && process.exitCode === null && process.signalCode === null) {
      const ended = once(process, "exit");
      process.kill(signal);
      await ended;
    }
  }
}

// createAdmin creates the first Admin in an empty data directory.
export async function createAdmin(directory, username, password) {
  const command = promisify(execFile)(program, ["create-admin", username], { env: { DFS_DATA_DIR: directory } });
  command.child.stdin.end(password);
  await command;
}
