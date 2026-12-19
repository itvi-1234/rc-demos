// Tests the module of the browser bundle in this process, through the global that it registers.
//
//   RC_PLAYGROUND_BUNDLE=<folder from wasm/build.sh> node --test wasm/test/*.test.mjs
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import path from "node:path";
import { before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { bundleDir, loadInProcess, readExamples } from "./helpers.mjs";

// The platform kind that each example becomes, and its demo file in this repository.
const expected = {
  "kratix-redis": { kind: "Redis", source: "kratix/manifests/promises/redis.yaml" },
  "crossplane-redis-cache": { kind: "RedisCache", source: "crossplane/manifests/platform/xrd-redis-cache.yaml" },
};
const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");

let playground;
let examples;

before(async () => {
  playground = await loadInProcess();
  examples = await readExamples();
});

function generateExample(id) {
  const example = examples.find((item) => item.id === id);
  assert.ok(example, `example ${id} is in examples.json`);
  return playground.generate([{ name: example.file, data: example.data }], example.options);
}

test("the module registers its API", () => {
  assert.equal(typeof playground, "object");
  assert.equal(typeof playground.generate, "function");
  assert.equal(typeof playground.adapt, "function");
  assert.equal(typeof playground.version, "string");
  assert.notEqual(playground.version, "");
  assert.notEqual(playground.version, "dev", "build.sh sets the version");
  if (process.env.RC_EXPECT_VERSION) {
    assert.equal(playground.version, process.env.RC_EXPECT_VERSION);
  }
  assert.ok(Array.isArray(playground.skippedChecks));
  assert.ok(playground.skippedChecks.includes("CEL rules (x-kubernetes-validations)"), playground.skippedChecks.join("; "));
  // The browser build checks formats and the keys of lists of type map itself.
  for (const check of playground.skippedChecks) {
    assert.doesNotMatch(check, /format|list-map-keys|default/, check);
  }
});

test("examples.json lists the demo inputs, copied as they are", async () => {
  assert.deepEqual(examples.map((example) => example.id).sort(), Object.keys(expected).sort());
  for (const example of examples) {
    assert.equal(typeof example.title, "string");
    assert.equal(path.basename(example.file), example.file, "the bundle is flat");
    assert.equal(example.data, await readFile(path.join(repoRoot, expected[example.id].source), "utf8"));
  }
});

for (const [id, want] of Object.entries(expected)) {
  test(`generate and adapt the example ${id}`, () => {
    const result = generateExample(id);
    assert.equal(result.error, undefined, result.error);
    assert.equal(result.extensions.length, 1);
    assert.ok(Array.isArray(result.warnings));
    const extension = result.extensions[0];
    assert.match(extension.id, /^https:\/\/platform\.example\.com\/extensions\/.+\/runtimeconditions\.extension\.yaml$/);
    assert.equal(extension.version, "0.1.0");
    assert.deepEqual(extension.interfaceTypes, ["v1alpha1"]);
    const base = extension.id.slice("https://platform.example.com/extensions/".length, -"runtimeconditions.extension.yaml".length);
    assert.deepEqual(Object.keys(extension.files).sort(), ["adapter.yaml", "kubernetes-schema.yaml", "runtimeconditions.extension.yaml"].map((file) => base + file));
    assert.deepEqual(result.files, extension.files);

    const adapted = playground.adapt(extension.starterProfile, result.files, { namespace: "demo" });
    assert.equal(adapted.error, undefined, adapted.error);
    assert.equal(adapted.written.length, 1);
    assert.equal(adapted.written[0].kind, want.kind);
    assert.equal(adapted.written[0].apiVersion.endsWith("/v1alpha1"), true);
    assert.match(adapted.resources, new RegExp(`^kind: ${want.kind}$`, "m"));
    assert.match(adapted.resources, /^ {2}namespace: demo$/m);
    assert.deepEqual(adapted.skipped, []);
    assert.ok(Array.isArray(adapted.notes));
  });
}

test("adapt returns an error for a wrong enum value and for an unknown field", () => {
  const result = generateExample("crossplane-redis-cache");
  const starter = result.extensions[0].starterProfile;
  for (const [field, want] of [
    ["size: huge", /interface does not match the schema.*size/],
    ["colour: red", /interface does not match the schema.*colour/],
  ]) {
    const profile = starter.replace("type: v1alpha1", `type: v1alpha1\n      ${field}`);
    assert.notEqual(profile, starter);
    const adapted = playground.adapt(profile, result.files);
    assert.equal(typeof adapted.error, "string");
    assert.match(adapted.error, want);
  }
});

test("generate returns an error for invalid YAML", () => {
  const result = playground.generate([{ name: "broken.yaml", data: "kind: [unclosed" }], { idPrefix: "https://platform.example.com/extensions" });
  assert.equal(typeof result.error, "string");
  assert.match(result.error, /broken\.yaml/);
});

test("bad arguments give an error and never throw", () => {
  const calls = [
    () => playground.generate(),
    () => playground.generate(5, null),
    () => playground.generate([5], {}),
    () => playground.generate([{ name: 1, data: "x" }], {}),
    () => playground.generate([{ name: "a.yaml" }], {}),
    () => playground.generate([], { idPrefix: 5 }),
    () => playground.generate([], { idPrefix: "https://platform.example.com/extensions", renames: "type=x" }),
    () => playground.generate([], { idPrefix: "https://platform.example.com/extensions", renames: [5] }),
    () => playground.adapt(),
    () => playground.adapt(1, 2, 3),
    () => playground.adapt("kind: x", []),
    () => playground.adapt("kind: x", { "a/adapter.yaml": 5 }),
    () => playground.adapt("kind: x", {}, "demo"),
    () => playground.adapt("kind: x", {}, { namespace: 5 }),
    () => playground.adapt("kind: x", { "../adapter.yaml": "" }),
    // A getter that throws makes the Go code panic; the panic must come back as {error}.
    () => playground.generate([{ name: "a.yaml", get data() { throw new Error("boom"); } }], {}),
    () => playground.adapt("kind: x", new Proxy({}, { ownKeys() { throw new Error("boom"); } })),
  ];
  for (const call of calls) {
    let result;
    assert.doesNotThrow(() => {
      result = call();
    }, String(call));
    assert.equal(typeof result.error, "string", `${call}: ${JSON.stringify(result)}`);
  }
  // The module still works afterwards.
  assert.equal(generateExample("kratix-redis").error, undefined);
});

// widgetCRD has a field with a format and a list of type map, which the browser build checks.
const widgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.checks.example.com
spec:
  group: checks.example.com
  scope: Namespaced
  names: {kind: Widget, plural: widgets, singular: widget, listKind: WidgetList}
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                start: {type: string, format: date-time}
                ports:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys: [port]
                  items:
                    type: object
                    required: [port]
                    properties:
                      port: {type: integer}
                      name: {type: string}
`;

test("adapt returns an error for a bad date-time and for two items with the same map key", () => {
  const result = playground.generate([{ name: "widget.yaml", data: widgetCRD }], { idPrefix: "https://platform.example.com/extensions", version: "0.1.0" });
  assert.equal(result.error, undefined, result.error);
  const starter = result.extensions[0].starterProfile;
  for (const [field, want] of [
    ["start: '2026-01-01T10:00:00Z'", null],
    ["ports: [{port: 80}, {port: 443}]", null],
    ["start: tomorrow", /at '\/interface\/start': 'tomorrow' is not valid date-time/],
    ["ports: [{port: 80, name: a}, {port: 80, name: b}]", /interface\.ports\[1\]: Duplicate value: \{"port":80\}/],
  ]) {
    const profile = starter.replace("      type: v1\n", `      type: v1\n      ${field}\n`);
    assert.notEqual(profile, starter);
    const adapted = playground.adapt(profile, result.files);
    if (want === null) {
      assert.equal(adapted.error, undefined, `${field}: ${adapted.error}`);
    } else {
      assert.equal(typeof adapted.error, "string", `${field}: ${JSON.stringify(adapted)}`);
      assert.match(adapted.error, want);
    }
  }
});

test("each optional field of the starter Profile can be uncommented", () => {
  const result = generateExample("crossplane-redis-cache");
  const starter = result.extensions[0].starterProfile;
  assert.match(starter, /^ {6}# size: medium {2}# one of small, medium, large; the platform's default is small$/m);
  const hints = starter.split("\n").filter((line) => /^ {6}# [A-Za-z]+: /.test(line));
  assert.ok(hints.length >= 2, starter);
  for (const hint of hints) {
    const adapted = playground.adapt(starter.replace(hint, hint.replace("# ", "")), result.files);
    assert.equal(adapted.error, undefined, `${hint}: ${adapted.error}`);
    const [name, value] = hint.replace(/^ *# /, "").split("  #")[0].split(": ");
    assert.match(adapted.resources, new RegExp(`^ {2}${name}: ${value}$`, "m"));
  }
});

// checkLinks checks that each link has numeric ranges inside the written text and its targets.
function checkLinks(links, outputText, texts) {
  assert.ok(Array.isArray(links));
  const outputLines = outputText.split("\n").length;
  for (const link of links) {
    assert.ok(Number.isInteger(link.from.start) && Number.isInteger(link.from.end), JSON.stringify(link));
    assert.ok(link.from.start >= 1 && link.from.start <= link.from.end && link.from.end <= outputLines, JSON.stringify(link));
    assert.ok(link.to.length > 0 || link.options?.length > 0, JSON.stringify(link));
    for (const target of link.to) {
      const text = texts(target);
      assert.equal(typeof text, "string", JSON.stringify(target));
      assert.ok(target.start >= 1 && target.start <= target.end && target.end <= text.split("\n").length, JSON.stringify(target));
    }
  }
}

test("generate and adapt return source links", () => {
  for (const example of examples) {
    const result = generateExample(example.id);
    assert.equal(result.error, undefined, result.error);
    for (const extension of result.extensions) {
      assert.deepEqual(Object.keys(extension.links).sort(), Object.keys(extension.files).sort());
      for (const [file, links] of Object.entries(extension.links)) {
        assert.ok(links.length > 0, `${file} has links`);
        checkLinks(links, extension.files[file], (target) => {
          assert.equal(target.source, "input");
          assert.equal(target.input, 0);
          assert.equal(target.path, undefined);
          return example.data;
        });
      }
      const adapted = playground.adapt(extension.starterProfile, result.files);
      assert.equal(adapted.error, undefined, adapted.error);
      assert.ok(adapted.links.length > 0);
      checkLinks(adapted.links, adapted.resources, (target) => {
        assert.equal(target.input, undefined);
        return target.source === "profile" ? extension.starterProfile : result.files[target.path];
      });
      // The kind line of the resource points to resource.kind in adapter.yaml.
      const kindLine = adapted.resources.split("\n").findIndex((line) => line.startsWith("kind: ")) + 1;
      const kindLink = adapted.links.find((link) => link.from.start === kindLine && link.from.end === kindLine);
      assert.equal(kindLink.to.length, 1);
      assert.equal(kindLink.to[0].source, "adapter");
      assert.match(result.files[kindLink.to[0].path].split("\n")[kindLink.to[0].start - 1], /^ {2}kind: /);
    }
  }
});

test("adapt returns the problems of a broken Profile and the line of each", () => {
  const result = generateExample("crossplane-redis-cache");
  const starter = result.extensions[0].starterProfile;
  const profile = starter.replace("type: v1alpha1", "type: v1alpha1\n      size: huge");
  const adapted = playground.adapt(profile, result.files);
  assert.match(adapted.error, /^profile: condition [^:]+: interface does not match the schema .*at '\/interface\/size': value must be one of/);
  assert.equal(adapted.problems.length, 1);
  const [problem] = adapted.problems;
  assert.equal(problem.field, "interface.size");
  assert.match(adapted.error, new RegExp(`condition ${problem.condition}: `));
  const line = profile.split("\n").findIndex((text) => text.includes("size: huge")) + 1;
  assert.deepEqual(problem.to, [{ source: "profile", start: line, end: line }]);
  // A YAML syntax error names the same line, counted from 1, that its problem points at.
  const broken = starter.replace("type: v1alpha1", "type: [v1alpha1");
  const syntax = playground.adapt(broken, result.files);
  const brokenLine = broken.split("\n").findIndex((text) => text.includes("type: [v1alpha1")) + 1;
  assert.match(syntax.error, new RegExp(`yaml: line ${brokenLine}: `));
  assert.deepEqual(syntax.problems[0].to, [{ source: "profile", start: brokenLine, end: brokenLine }]);
  // An option problem has no lines.
  const option = playground.adapt(starter, result.files, { namespace: "Bad_Name" });
  assert.match(option.error, /Namespace/);
  assert.deepEqual(option.problems, []);
});
