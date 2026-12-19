// Tests playground.js and worker.js together, with a stand-in for the Web Worker of a browser.
//
//   RC_PLAYGROUND_BUNDLE=<folder from wasm/build.sh> node --test wasm/test/*.test.mjs
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { FakeWorker, bundleURL, fetchFiles } from "./helpers.mjs";

let restoreFetch;
let playground;

before(async () => {
  restoreFetch = fetchFiles();
  globalThis.Worker = FakeWorker;
  const { createWorkerPlayground } = await import(bundleURL("playground.js"));
  playground = createWorkerPlayground();
});

after(() => {
  playground?.terminate();
  restoreFetch();
});

test("ready gives the version and the skipped checks", async () => {
  const info = await playground.ready;
  assert.equal(typeof info.version, "string");
  assert.notEqual(info.version, "");
  assert.ok(info.skippedChecks.includes("CEL rules (x-kubernetes-validations)"));
  // Without a page origin, playground.js starts the worker through a blob: URL.
  assert.deepEqual(FakeWorker.scripts, ["blob"]);
});

test("examples, generate and adapt work through the worker", async () => {
  const examples = await playground.examples();
  assert.equal(examples.length, 2);
  for (const example of examples) {
    assert.ok(example.data.length > 0);
    const result = await playground.generate([{ name: example.file, data: example.data }], example.options);
    assert.equal(result.error, undefined, result.error);
    // The source links come through the worker as they are.
    const extension = result.extensions[0];
    assert.deepEqual(Object.keys(extension.links).sort(), Object.keys(extension.files).sort());
    const adapted = await playground.adapt(extension.starterProfile, result.files);
    assert.equal(adapted.error, undefined, adapted.error);
    assert.equal(adapted.written.length, 1);
    assert.ok(adapted.links.length > 0);
    const broken = await playground.adapt(extension.starterProfile.replace(/^ {4}interface:\n/m, "    interface:\n      colour: red\n"), result.files);
    assert.equal(typeof broken.error, "string");
    assert.equal(broken.problems.length, 1);
    assert.equal(broken.problems[0].to[0].source, "profile");
  }
  const broken = await playground.generate([{ name: "broken.yaml", data: "kind: [unclosed" }], examples[0].options);
  assert.match(broken.error, /broken\.yaml/);
});

test("calls after terminate are rejected", async () => {
  playground.terminate();
  await assert.rejects(playground.generate([], {}), /terminated/);
  playground = null;
});
