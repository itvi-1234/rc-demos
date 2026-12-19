// The JavaScript API of the extension playground: extension-generator and extension-adapter,
// built for web browsers. It runs them in a Web Worker.
//
//   import { createWorkerPlayground } from ".../playground.js";
//   const playground = createWorkerPlayground();
//   const { version, skippedChecks } = await playground.ready;
//   const result = await playground.generate([{ name, data }], { idPrefix, version });
//   const adapted = await playground.adapt(result.extensions[0].starterProfile, result.files);
//
// generate and adapt resolve with the result of the Go function, which may be {error}, or
// {error, problems} from adapt. The results also hold source links (extensions[i].links and
// links) and adapt problems hold the lines they are about; see README.md. They reject
// only when the worker cannot run the call, for example after terminate() or when the module
// could not be loaded. All other files of the bundle are found next to this file, so the bundle
// works from any base URL, also from another origin.

const files = {
  worker: new URL("worker.js", import.meta.url).href,
  wasm: new URL("extension-playground.wasm", import.meta.url).href,
  exec: new URL("wasm_exec.js", import.meta.url).href,
  examples: new URL("examples.json", import.meta.url).href,
};

// startWorker starts worker.js. A page cannot start a worker from another origin directly, so it
// then starts one from a blob: URL that loads worker.js. A page whose Content Security Policy
// does not allow blob: workers must serve the bundle from its own origin.
function startWorker(url) {
  if (typeof location !== "undefined" && new URL(url).origin === location.origin) {
    return { worker: new Worker(url), release() {} };
  }
  const blobURL = URL.createObjectURL(new Blob([`importScripts(${JSON.stringify(url)});\n`], { type: "text/javascript" }));
  return { worker: new Worker(blobURL), release: () => URL.revokeObjectURL(blobURL) };
}

async function fetchText(url) {
  const response = await fetch(url);
  if (!response.ok) {
    throw new Error(`could not load ${url}: HTTP ${response.status}`);
  }
  return response.text();
}

let examplesLoading = null;

// loadExamples reads examples.json and the input file of each example.
function loadExamples() {
  examplesLoading ??= (async () => {
    const list = JSON.parse(await fetchText(files.examples));
    return Promise.all(
      list.map(async (example) => ({
        id: example.id,
        title: example.title,
        file: example.file,
        data: await fetchText(new URL(example.file, files.examples).href),
        options: { ...example.options },
      })),
    );
  })();
  // Try again on the next call if it failed.
  examplesLoading.catch(() => {
    examplesLoading = null;
  });
  return examplesLoading;
}

export function createWorkerPlayground() {
  const { worker, release } = startWorker(files.worker);
  const pending = new Map();
  let nextID = 0;
  let stopped = null;

  function stop(error) {
    stopped ??= error;
    for (const call of pending.values()) {
      call.reject(error);
    }
    pending.clear();
  }

  function call(type, fields) {
    if (stopped) {
      return Promise.reject(stopped);
    }
    return new Promise((resolve, reject) => {
      const id = ++nextID;
      pending.set(id, { resolve, reject });
      worker.postMessage({ id, type, ...fields });
    });
  }

  worker.onmessage = (event) => {
    const data = event.data || {};
    const waiting = pending.get(data.id);
    if (!waiting) {
      return;
    }
    pending.delete(data.id);
    if (data.type === "ready") {
      waiting.resolve({ version: data.version, skippedChecks: data.skippedChecks });
    } else if (data.type === "result") {
      waiting.resolve(data.result);
    } else {
      waiting.reject(new Error(data.message || "the playground worker failed"));
    }
  };
  worker.onerror = (event) => {
    event.preventDefault?.();
    stop(new Error(`the playground worker failed: ${event.message || "unknown error"}`));
  };

  const ready = call("init", { execURL: files.exec, wasmURL: files.wasm });
  ready.then(release, release);

  return {
    ready,
    generate: (inputs, options) => call("generate", { args: [inputs, options] }),
    adapt: (profile, generatedFiles, options) => call("adapt", { args: [profile, generatedFiles, options] }),
    examples: () => loadExamples(),
    terminate() {
      worker.terminate();
      release();
      stop(new Error("the playground was terminated"));
    },
  };
}
