# Extension playground bundle

This folder runs extension-generator and extension-adapter in a web browser. It is built from
the `extension-generator` folder of the runtimeconditions/rc-demos repository with
`wasm/build.sh <out-dir>`, into a new or empty folder.

## Files

| File | What it is |
|---|---|
| `extension-playground.wasm` | extension-generator and extension-adapter, built with Go for WebAssembly |
| `wasm_exec.js` | The Go support file for WebAssembly, from the same Go version |
| `playground.js` | The JavaScript API, an ES module |
| `worker.js` | Runs the WebAssembly module in a Web Worker |
| `examples.json` | The examples: id, title, input file and generate options |
| `redis.yaml`, `xrd-redis-cache.yaml` | The example inputs: a Kratix Promise and a Crossplane XRD |

Keep the files together. `playground.js` finds the other files next to itself, so the folder works
from any address, also from another origin. A server should send `.wasm` files with the type
`application/wasm`; with another type it still works, but loads a little slower.

To load the bundle from another origin:

- The server must send CORS headers (`Access-Control-Allow-Origin`) for the bundle files,
  because the page and the worker fetch them.
- `playground.js` then starts the worker from a `blob:` URL, so a Content Security Policy of the
  page must allow `blob:` workers (`worker-src blob:`). Otherwise serve the bundle from the
  page's own origin.

## What the browser build does not check

The browser build leaves out the code of the Kubernetes API server, to stay small. It still checks
each Condition against the JSON Schema of its extension: types, enum values, required fields,
lengths, bounds, patterns and unknown fields. It also checks each resource as Kubernetes does for
formats (`format`) and for items with the same keys in lists of type map
(`x-kubernetes-list-map-keys`), after it fills in defaults. It does not check a format inside
`anyOf`, `oneOf` or `not`, and adds a note for each one. It does not run the other checks that
only the Kubernetes API server does, such as CEL rules (`x-kubernetes-validations`). The exact
list is in `skippedChecks`. The `extension-generator` and `extension-adapter` commands run all of
them.

## JavaScript API

```js
import { createWorkerPlayground } from "https://example.com/extension-playground/playground.js";

const playground = createWorkerPlayground();
const { version, skippedChecks } = await playground.ready;

const [example] = await playground.examples();
const generated = await playground.generate([{ name: example.file, data: example.data }], example.options);
if (generated.error) throw new Error(generated.error);

const extension = generated.extensions[0];
const adapted = await playground.adapt(extension.starterProfile, generated.files, { namespace: "demo" });
if (adapted.error) throw new Error(adapted.error);
console.log(adapted.resources);
```

`createWorkerPlayground()` starts the worker and returns:

- `ready`: resolves with `{version, skippedChecks}` once the module is loaded.
- `generate(inputs, options)`: runs extension-generator.
  - `inputs`: `[{name, data}]`, where `data` is the text of a Promise, XRD or CRD file.
  - `options`: `{idPrefix, kind?, version?, renames?}`, the same as the flags `--id-prefix`,
    `--kind`, `--version` and `--rename` (such as `["type=networkType"]`).
  - Resolves with `{extensions, files, warnings}`. `files` maps each path that
    extension-generator would write below `--out` to its text. Each item of `extensions` is
    `{id, kind, version, interfaceTypes, files, starterProfile, links}`. `links` has the source
    links of each file, by the same paths as `files` (see Source links below). `starterProfile` is a small
    Profile with one Condition of that kind and its first interface type, with the required
    fields filled in, that `adapt` accepts as it is. The optional fields under `interface` are
    comments, each with an example value and a short hint, such as
    `# size: medium  # one of small, medium, large; the platform's default is small`. Remove the
    `# ` in front of one line to add that field; `adapt` accepts the Profile with any one of them,
    with the checks that the same build runs. The browser build runs no CEL rules
    (`x-kubernetes-validations`), so it leaves out a field that has its own rules. A rule that
    compares two fields, such as `minReplicas <= maxReplicas`, can still reject a value on a real
    cluster.
- `adapt(profile, files, options)`: runs extension-adapter.
  - `profile`: the Profile YAML. `files`: the `files` that `generate` returned. `options`:
    `{namespace?}`.
  - Resolves with `{resources, written, skipped, notes, links}`. `resources` is the YAML of the
    platform resources. Each item of `written` is `{condition, apiVersion, kind, name}`. `links`
    are the source links of `resources`, into the Profile and into each `adapter.yaml`.
  - A problem with the Profile resolves with `{error, problems}`. `error` is the message.
    Each item of `problems` is `{condition, field, to}`, in the order of the message:
    `condition` is the Condition as the message names it (its name, or `conditions[<index>]`),
    or `""` for a problem with the whole Profile or with several Conditions; `field` is the field
    that the problem names first, such as `interface.size`, or `""`; `to` are the lines the
    problem is about, as targets (see below).
- `examples()`: resolves with `[{id, title, file, data, options}]`.
- `terminate()`: stops the worker.

Any problem with the input comes back as `{error}` (or `{error, problems}` from `adapt`);
`generate` and `adapt` never throw for it.
Messages name the options as the playground page does, such as Extension ID prefix for
`idPrefix`, Version for `version` and Namespace for `namespace`.
They reject only when the worker cannot run the call, such as after `terminate()`.

The module itself registers the global object `runtimeConditionsExtensionPlayground` with
`version`, `skippedChecks`, and synchronous `generate` and `adapt` functions that take the same
arguments and return the same results.

## Source links

A source link says which lines of a written file came from which lines of the text that the user
typed, so that a page can show where a line comes from. Lines count from 1 over the whole text,
also when it holds several YAML documents, and a range holds both ends.

```js
// A link
{ from: { start, end }, to: [target], options?: ["idPrefix" | "version" | "kind" | "rename" | "namespace"] }
// A target
{ source: "input" | "profile" | "adapter", input?: 0, path?: "group/kind/version/adapter.yaml", start, end }
```

- `from` are lines of the written file. `to` are lines of the input of `generate` (`input` is its
  index in `inputs`), of the Profile, or of an `adapter.yaml` (`path` is its key in `files`).
- `options` name the options that the lines also come from. A link may have no `to` when the
  lines come only from options.
- Links with the same `from` are joined, and the list is sorted by `from.start`, the larger link
  first. For a line, use the smallest link that holds it; on a tie, the first one.
- A line without a link was written by the tool itself.
