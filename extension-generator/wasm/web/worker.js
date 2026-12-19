// Runs extension-playground.wasm in a Web Worker, so that the page stays responsive while it
// works. playground.js starts this worker and talks to it with messages:
//
//   to the worker:   {id, type: "init", execURL, wasmURL}
//                    {id, type: "generate" | "adapt", args}
//   from the worker: {id, type: "ready", version, skippedChecks}
//                    {id, type: "result", result}  the result as the Go function returned it,
//                                                   with its links and problems
//                    {id, type: "failed", message}  when loading or a call failed
//
// The URLs come in the init message, because a worker started from a blob: URL cannot resolve
// paths next to this file.
"use strict";

let loading = null;

async function load(execURL, wasmURL) {
  importScripts(execURL);
  const go = new Go();
  let instance;
  try {
    ({ instance } = await WebAssembly.instantiateStreaming(fetch(wasmURL), go.importObject));
  } catch (streamingError) {
    // Streaming needs the content type application/wasm. Some servers send another one, so
    // read the whole file instead.
    const response = await fetch(wasmURL);
    if (!response.ok) {
      throw new Error(`could not load ${wasmURL}: HTTP ${response.status}`);
    }
    ({ instance } = await WebAssembly.instantiate(await response.arrayBuffer(), go.importObject));
  }
  // The Go program registers its functions and then waits for calls, so do not await it.
  go.run(instance);
  const playground = self.runtimeConditionsExtensionPlayground;
  if (!playground) {
    throw new Error("the WebAssembly module did not register runtimeConditionsExtensionPlayground");
  }
  return playground;
}

function message(error) {
  return error && error.message ? error.message : String(error);
}

self.onmessage = async (event) => {
  const { id, type } = event.data || {};
  if (type === "init") {
    loading ??= load(event.data.execURL, event.data.wasmURL);
    try {
      const playground = await loading;
      self.postMessage({ id, type: "ready", version: playground.version, skippedChecks: Array.from(playground.skippedChecks) });
    } catch (error) {
      self.postMessage({ id, type: "failed", message: `could not load the playground: ${message(error)}` });
    }
    return;
  }
  if (type !== "generate" && type !== "adapt") {
    self.postMessage({ id, type: "failed", message: `unknown message type ${type}` });
    return;
  }
  try {
    if (!loading) {
      throw new Error("the playground is not loaded");
    }
    const playground = await loading;
    // The Go functions never throw, but they do once the Go program has stopped.
    const result = playground[type](...(event.data.args || []));
    self.postMessage({ id, type: "result", result });
  } catch (error) {
    self.postMessage({ id, type: "failed", message: message(error) });
  }
};
