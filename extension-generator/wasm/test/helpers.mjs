// Helpers for the Node tests of the browser bundle. The tests read the bundle from the folder in
// RC_PLAYGROUND_BUNDLE, which wasm/build.sh wrote.
import { readFile } from "node:fs/promises";
import { readFileSync } from "node:fs";
import path from "node:path";
import { resolveObjectURL } from "node:buffer";
import { fileURLToPath, pathToFileURL } from "node:url";
import vm from "node:vm";

export function bundleDir() {
  const dir = process.env.RC_PLAYGROUND_BUNDLE;
  if (!dir) {
    throw new Error("set RC_PLAYGROUND_BUNDLE to the folder that wasm/build.sh wrote");
  }
  return path.resolve(dir);
}

// loadInProcess runs the module in this process, as a <script> tag and the worker would, and
// returns the global object that it registers.
export async function loadInProcess() {
  const dir = bundleDir();
  vm.runInThisContext(await readFile(path.join(dir, "wasm_exec.js"), "utf8"), { filename: "wasm_exec.js" });
  const go = new globalThis.Go();
  const { instance } = await WebAssembly.instantiate(await readFile(path.join(dir, "extension-playground.wasm")), go.importObject);
  // The Go program registers its functions and then waits for calls.
  go.run(instance);
  return globalThis.runtimeConditionsExtensionPlayground;
}

// readExamples reads examples.json and the example inputs from the bundle.
export async function readExamples() {
  const dir = bundleDir();
  const list = JSON.parse(await readFile(path.join(dir, "examples.json"), "utf8"));
  return Promise.all(list.map(async (example) => ({ ...example, data: await readFile(path.join(dir, example.file), "utf8") })));
}

// fetchFiles makes fetch read file: URLs, which Node's fetch does not do, and serves .wasm as
// application/wasm. It returns a function that undoes it.
export function fetchFiles() {
  const original = globalThis.fetch;
  globalThis.fetch = async (url, ...rest) => {
    const href = String(url);
    if (!href.startsWith("file:")) {
      return original(url, ...rest);
    }
    try {
      const data = await readFile(fileURLToPath(href));
      const type = href.endsWith(".wasm") ? "application/wasm" : "text/plain";
      return new Response(data, { status: 200, headers: { "content-type": type } });
    } catch {
      return new Response("not found", { status: 404 });
    }
  };
  return () => {
    globalThis.fetch = original;
  };
}

// FakeWorker stands in for a Web Worker in Node. It runs the worker script in this process, with
// self, importScripts and postMessage as a classic worker has them, and copies messages with
// structuredClone as a real worker does. One FakeWorker runs at a time.
export class FakeWorker {
  constructor(url) {
    this.onmessage = null;
    this.onerror = null;
    this.terminated = false;
    this.inbox = [];
    globalThis.self = globalThis;
    globalThis.importScripts = (script) => {
      vm.runInThisContext(readFileSync(fileURLToPath(script), "utf8"), { filename: script });
    };
    globalThis.postMessage = (data) => {
      const copy = structuredClone(data);
      setImmediate(() => !this.terminated && this.onmessage?.({ data: copy }));
    };
    this.started = this.start(String(url));
  }

  async start(url) {
    // playground.js starts a worker from another origin through a blob: URL.
    const code = url.startsWith("blob:") ? await resolveObjectURL(url).text() : readFileSync(fileURLToPath(url), "utf8");
    FakeWorker.scripts.push(url.startsWith("blob:") ? "blob" : "file");
    vm.runInThisContext(code, { filename: "worker" });
    for (const data of this.inbox) {
      globalThis.onmessage({ data });
    }
    this.inbox = null;
  }

  postMessage(data) {
    const copy = structuredClone(data);
    if (this.inbox) {
      this.inbox.push(copy);
    } else {
      setImmediate(() => globalThis.onmessage({ data: copy }));
    }
  }

  terminate() {
    this.terminated = true;
  }
}
FakeWorker.scripts = [];

export function bundleURL(file) {
  return pathToFileURL(path.join(bundleDir(), file)).href;
}
