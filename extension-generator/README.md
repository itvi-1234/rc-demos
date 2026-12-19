# Extension generator

This folder has two tools that work as a pair.

What `extension-generator` does: it reads a Kratix Promise, a Crossplane v2 composite
resource definition (XRD) or a plain Kubernetes CustomResourceDefinition (CRD) and writes a
Runtime Conditions extension definition for it. With that extension, a workload can ask for
the platform API in its Profile, and `rc profile validate` checks the request against a JSON
Schema made from the schema that Kubernetes uses. A few Kubernetes rules, such as CEL rules,
can only be described in words there; see [How the mapping works](#how-the-mapping-works).
Next to each extension it also writes two files for the second tool: `adapter.yaml` and
`kubernetes-schema.yaml`.

What `extension-adapter` does: it goes the other way. It reads a Profile and turns each
Condition of a generated kind back into the platform resource: a Kratix resource request, a
Crossplane composite resource (XR) or a resource of the CRD. Before it writes a resource, it
checks it with the code of the Kubernetes API server, CEL rules included. See
[extension-adapter](#extension-adapter).

Both tools read and write local files. They do not publish anything, and they never write
into a public extension catalog. Only `extension-adapter --apply` talks to a cluster: it
applies the resources, reads their status back and writes a `RuntimeConditionsFulfillment`
for each Condition that the platform fulfilled. See [Apply and report](#apply-and-report).

## Why this matters

A platform team already describes its APIs as Kratix Promises, Crossplane XRDs or CRDs.
Writing a Runtime Conditions extension for each of them by hand would repeat that work, and
the two could drift apart. This tool makes the extension from the Promise, XRD or CRD, so an
app team can declare "my workload needs a PostgreSQL" in its Profile with the fields that the
platform really accepts.

The adapter goes the other way. The platform does not need hand-written code that reads a
Condition and makes the Kratix or Crossplane resource: `extension-adapter` does it from the
same files, so the Profile and the resource use the same field names and the same checks.

## How it fits together

```mermaid
flowchart LR
  P["Kratix Promise<br/>(spec.api is a CRD)"]
  X["Crossplane v2 XRD"]
  C["CustomResourceDefinition"]
  G["extension-generator"]
  E["runtimeconditions.extension.yaml,<br/>adapter.yaml and kubernetes-schema.yaml<br/>for each Promise, XRD or CRD"]
  R["Profile with a Condition<br/>of the generated kind"]
  V["rc profile validate --catalog &lt;out&gt;"]
  A["extension-adapter --catalog &lt;out&gt;"]
  K["Kratix resource request,<br/>Crossplane XR or custom resource (YAML)"]
  F["cluster: the resources and a<br/>RuntimeConditionsFulfillment each"]

  P --> G
  X --> G
  C --> G
  G --> E
  E --> V
  R --> V
  E --> A
  R --> A
  A --> K
  A -- "--apply" --> F
```

Read it from left to right: the Promise, XRD or CRD becomes an extension, the extension checks
the Profile, and the adapter turns the Profile's Conditions back into resources of the same
Promise, XRD or CRD.

## Usage

Build both tools with Go 1.26 or newer. Both tools use the Kubernetes API server libraries
(v0.37), so the first build downloads them: about 350 MB of Go module source. The binaries are
large too, about 50 MB for `extension-generator` and 70 MB for `extension-adapter`. The
`.gitignore` in this folder keeps both binaries and the `out` folder of the examples out of git.

```sh
cd extension-generator
go build -o extension-generator ./cmd/extension-generator
go build -o extension-adapter ./cmd/extension-adapter
```

Generate extensions for the two Kratix Promises of the [Kratix demo](../kratix/). Their
version comes from the label `kratix.io/promise-version`:

```console
$ ./extension-generator \
    --from ../kratix/manifests/promises/redis.yaml \
    --from ../kratix/manifests/promises/application-release.yaml \
    --out ./out \
    --id-prefix https://platform.example.com/extensions
wrote out/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml
  kind:    platform.demoteam.io.redis
  id:      https://platform.example.com/extensions/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml
  adapter: out/platform.demoteam.io/redis/0.1.0/adapter.yaml
wrote out/platform.demoteam.io/applicationrelease/0.1.0/runtimeconditions.extension.yaml
  kind:    platform.demoteam.io.applicationrelease
  id:      https://platform.example.com/extensions/platform.demoteam.io/applicationrelease/0.1.0/runtimeconditions.extension.yaml
  adapter: out/platform.demoteam.io/applicationrelease/0.1.0/adapter.yaml
```

An XRD has no version label, so give `--version`:

```sh
./extension-generator \
  --from ../crossplane/manifests/platform/xrd-redis-cache.yaml \
  --version 0.1.0 --out ./out --id-prefix https://platform.example.com/extensions
```

A plain CRD (`apiextensions.k8s.io/v1` `CustomResourceDefinition`) works in the same way as
the CRD in a Promise's `spec.api`. It has no version label either, so give `--version`:

```sh
./extension-generator \
  --from testdata/inputs/plain-crd.yaml \
  --version 0.3.0 --out ./out --id-prefix https://platform.example.com/extensions
```

Then a Profile can use the kind, and `rc` checks it against the generated extension:

```yaml
extensions:
  - https://platform.example.com/extensions/crossplane.demoteam.io/rediscache:0.1.0
conditions:
  - name: cache
    kind: crossplane.demoteam.io.rediscache
    interface:
      type: v1alpha1
      size: medium
```

```console
$ rc profile validate profile.yaml --catalog ./out
runtimeconditions: profile validated
```

With `size: huge` instead, `rc` reports that `huge` is not one of `small`, `medium`,
`large`.

### Generator flags

| Flag | Meaning |
| --- | --- |
| `--from <file>` | A YAML file with one or more Promises, XRDs or CRDs. Repeat it for more files. Required. |
| `--out <dir>` | Local directory for the extensions. Required. |
| `--id-prefix <url>` | The https URL under which the platform publishes its extensions. Required. |
| `--version <semver>` | Extension version, such as `0.1.0`. Without it, a Promise's `kratix.io/promise-version` label is used, without its leading `v`. An XRD or a CRD needs this flag. |
| `--kind <name>` | Kind name to use instead of `<group>.<kind>`. Only when the input holds exactly one Promise, XRD or CRD. |
| `--rename <field>=<new name>` | Give a field directly under `spec` another name in a Condition, such as `--rename type=networkType`. See [A field named type](#a-field-named-type). Repeat it for more fields. |

The tool reads every input first. It also checks the schema of each served version as the
Kubernetes API server checks a CRD, CEL rules included. If Kubernetes would reject a schema,
the tool stops and prints the message of Kubernetes. If any input has a problem, it writes
nothing. If a file already exists with other content, the tool replaces it and prints a
warning: a published release should not change, so use a new `--version` instead.

### Where the files go

Each extension goes to `<out>/<group>/<kind>/<version>/runtimeconditions.extension.yaml`,
where `<kind>` is the kind in lower case. Its id is the same path under the prefix:
`<id-prefix>/<group>/<kind>/<version>/runtimeconditions.extension.yaml`. So you can serve
the output directory at the prefix as it is. `rc profile validate --catalog <out>` finds
every extension in the directory by its id. A Profile can name the extension by its full id
or by the short form `<id-prefix>/<group>/<kind>:<version>`.

Next to each extension, the tool writes `adapter.yaml`. It says which resource a Condition
of the kind becomes:

```yaml
# Written by extension-generator. extension-adapter reads it.
extension: https://platform.example.com/extensions/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml
kind: platform.demoteam.io.redis
source: kratix-promise
resource:
  group: platform.demoteam.io
  kind: Redis
  scope: Namespaced
  versions: [v1alpha1]
```

`source` is `kratix-promise`, `crossplane-xrd` or `crd`. `scope` comes from `spec.scope` of
the CRD in the Promise, of the XRD or of the CRD. An XRD without `spec.scope` is `Namespaced`,
as in Crossplane v2. A Promise and a CRD need `spec.scope`, as Kubernetes asks. `versions` are
the served versions, in the same order as the interface types. When you use `--rename`,
`adapter.yaml` also lists the renamed fields, and the versions that have the field:

```yaml
renames:
  - interfaceField: networkType
    specField: type
    versions: [v1]
```

The tool also writes `kubernetes-schema.yaml` next to each extension. It holds the
`openAPIV3Schema` of each served version as it is in the Promise, XRD or CRD, as Kubernetes
reads it. Nothing is left out, so CEL rules and defaults are still there. `extension-adapter`
uses it to check each resource as the Kubernetes API server does. The file has no `apiVersion`,
so `kubectl apply` never creates anything from it.

`rc` reads every YAML file in a catalog directory, but it only takes files with
`kind: RuntimeConditionsExtensionDefinition`, so it skips `adapter.yaml` and
`kubernetes-schema.yaml`. The end-to-end test checks this. If you serve the output directory,
these two files are served too. That does no harm: they hold nothing that the Promise, XRD or
CRD does not show.

## How the mapping works

One Promise, XRD or CRD becomes one extension.

| Promise, XRD or CRD | Extension |
| --- | --- |
| API group and kind, such as `crossplane.demoteam.io` and `RedisCache` | kind `crossplane.demoteam.io.rediscache` (or `--kind`) |
| Each served version, such as `v1alpha1` | one interface type with that name. A version that is not served is left out. |
| Each field under `spec` of that version | one interface field of that interface type, and the same field under `interface` in the schema |
| `required` under `spec` | `required` of `interface`, after `type`. A required field that has a `default` is not required in the extension: Kubernetes fills in the default before it checks required fields, so a Condition may leave the field out. The same holds for nested objects. |
| `type`, `enum`, `pattern`, `format`, `minimum`, `maximum`, `minLength`, `maxLength`, `minItems`, `maxItems`, `uniqueItems`, `multipleOf`, `items`, nested `properties`, `additionalProperties`, `allOf`, `anyOf`, `oneOf`, `not`, `description` | the same keyword in the JSON Schema (draft 2020-12) |
| `exclusiveMinimum: true` next to `minimum: 0` (OpenAPI v3.0) | `exclusiveMinimum: 0` (JSON Schema 2020-12). The same for `maximum`. |
| An `enum` of strings | `enum` in the schema and a `fieldValues` entry, as the extensions in the extensions repository do. An enum value that does not have the type of the field, such as the number `1.30` in the enum of a string field, gives a warning: neither Kubernetes nor the extension accepts any value for it. A field whose name has a `.`, `[` or `]`, such as `app.kubernetes.io/tier`, gets no `fieldValues` entry, because `rc` reads those characters as parts of a path. The `enum` in the schema still checks the value. |
| `default` | not in the schema. The field description says "If left out, the platform uses small.", with the value as Kubernetes stores it, such as `true` for `True` and `16` for `0x10`. A Condition never holds a default: Kubernetes fills it in when the field is left out. A default on a list item or a map value gets no such sentence, because an item cannot be left out on its own. |
| `nullable: true` | `null` is added to `type`. A field with an `enum` does not take `null`, even when it is nullable, because Kubernetes rejects `null` for any field with an enum. Then the tool prints a warning, and leaves out a `null` in the enum. |
| `x-kubernetes-int-or-string: true` | `type: [integer, string]` |
| `x-kubernetes-preserve-unknown-fields: true` | the object allows any field. Without it, an object allows only the fields it lists (`additionalProperties: false`), because Kubernetes drops or rejects other fields. |
| `x-kubernetes-list-type: set` | `uniqueItems: true` |
| `x-kubernetes-embedded-resource: true` | the object also takes `apiVersion`, `kind` and `metadata`, and `apiVersion` and `kind` are required, as Kubernetes asks. The field description says it is a whole Kubernetes object. |
| `x-kubernetes-list-type: map`, `x-kubernetes-validations` (CEL rules) | JSON Schema cannot express these. They are left out of the schema, the field description says them in words, and the tool prints a warning. So `rc` accepts a Condition that breaks such a rule. `extension-adapter` checks them with the code of the Kubernetes API server, so it does not write such a resource. See [How the adapter checks a resource](#how-the-adapter-checks-a-resource). |
| A field named `type` directly under `spec` | an error, because `interface.type` holds the API version. Use `--rename type=<new name>`; see [A field named type](#a-field-named-type). |
| `$ref` | an error. Kubernetes does not allow `$ref` in the schema of a CRD, so a Promise, XRD or CRD cannot have it. |
| `x-kubernetes-map-type`, `x-kubernetes-list-type: atomic`, `example`, `externalDocs` | left out: they do not change which values are valid |
| No `spec` in the schema | `interface` holds only `type`, or any field when the root has `x-kubernetes-preserve-unknown-fields: true`. The tool prints a warning. |
| `status` | left out: it is what the platform reports back, not what a workload asks for |
| `spec.crossplane` of an XRD | left out: Crossplane owns it |
| Kratix `workflows`, `destinationSelectors`, `dependencies` | left out |

A field without a description gets a short one, such as "Value for spec.size of Redis.",
because the extensions repository asks for a description on every field.

The tool reads YAML as Kubernetes does. It follows anchors and aliases (`&name`, `*name`) and
merge keys (`<<`). Kubernetes reads YAML 1.1, so the tool reads every value that is not in
quotes with the YAML 1.1 rules too:

- `yes`, `no`, `on`, `off`, `y`, `n` and `True` are booleans. So `enum: [yes, no]` is the
  enum `[true, false]`, and no text such as `"yes"` matches it, in Kubernetes or in the
  extension. The tool warns about it. Write `enum: ["yes", "no"]` for the words.
- A key such as `y` becomes the text `true`, as in Kubernetes, and the tool prints a warning.
  If `required` lists such a word, the tool stops with an error, because Kubernetes rejects
  that schema. Two keys that become the same text are an error too.
- Numbers are written in plain decimal form, as Kubernetes stores them: `012` is `10`,
  `0x10` is `16`, `1_000` is `1000` and `1e3` is `1000`.
- A date such as `2024-01-02` stays the text `2024-01-02`, as in Kubernetes. The output puts it
  in quotes, so that YAML 1.1 readers do not take it for a date.

A quoted `"true"` for `served`, `nullable` or an `x-kubernetes-*` flag is an error, as it is
for Kubernetes. Strings such as `on`, `no` or `1:20` are quoted in the output of both tools,
so that YAML 1.1 readers do not take them for booleans or numbers.

The API group must be a DNS subdomain and the kind must start with a letter and have only
letters, digits and `-`, as Kubernetes asks. Each served version must have a schema.

### A field named type

In a Condition, `interface.type` holds the API version, such as `v1`. So a field named `type`
directly under `spec` has no place in the Condition, and the tool stops with an error. Give the
field another name with `--rename`:

```sh
./extension-generator \
  --from testdata/inputs/spec-type-xrd.yaml \
  --version 0.1.0 --rename type=networkType \
  --out ./out --id-prefix https://platform.example.com/extensions
```

Then a Condition writes `interface.networkType: public`, and `extension-adapter` writes it back
as `spec.type: public`. The field description and the extension description say the name under
`spec`.

`--rename` works only on fields directly under `spec`. The new name must start with a letter
and have only letters, digits, `_` and `-`. It cannot be `type`, and it cannot be the name of
another field under `spec` in a version that has the renamed field. Each `--rename` must match
a field of at least one input; a rename that matches nothing is an error. A rename is used for
every input and every version that has the field, and the `adapter.yaml` of each of them lists
it, with those versions. In a version without the field, nothing is renamed. So if `v1` calls
the field `networkType` and `v2` calls it `type`, `--rename type=networkType` gives both
versions the field `interface.networkType`: it is `spec.networkType` in `v1` and `spec.type` in
`v2`. The test input [`testdata/inputs/renamed-field-crd.yaml`](testdata/inputs/renamed-field-crd.yaml)
is such a CRD.

## extension-adapter

What this tool does: it reads a Profile and the output directory of `extension-generator`.
For each Condition of a generated kind, it writes the platform resource that the Condition
asks for: a Kratix resource request, a Crossplane composite resource (XR) or a resource of the
CRD. You can then apply the YAML with `kubectl apply -f`, or let the tool apply it with
`--apply`; see [Apply and report](#apply-and-report).

Check the Profile with `rc profile validate` first. The adapter checks again each Condition
that it turns into a resource, but not the rest of the Profile. It also checks each resource as
the Kubernetes API server would, so it finds problems that `rc` cannot see, such as a broken
CEL rule.

### Example: Kratix Redis

A Profile asks for a large Redis from the Kratix Promise:

```yaml
apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsProfile
metadata:
  name: shop
workload:
  uri: https://example.com/workloads/shop
extensions:
  - https://platform.example.com/extensions/platform.demoteam.io/redis:0.1.0
conditions:
  - name: cache
    kind: platform.demoteam.io.redis
    interface:
      type: v1alpha1
      size: large
```

```console
$ ./extension-adapter --profile kratix-profile.yaml --catalog ./out
apiVersion: platform.demoteam.io/v1alpha1
kind: Redis
metadata:
  name: shop-cache
  annotations:
    runtimeconditions.io/profile: shop
    runtimeconditions.io/condition: cache
    runtimeconditions.io/extension: https://platform.example.com/extensions/platform.demoteam.io/redis/0.1.0/runtimeconditions.extension.yaml
spec:
  size: large
```

This is the Kratix resource request. `kubectl apply -n shop -f -` would hand it to Kratix.

### Example: Crossplane RedisCache

This Profile also has a Condition of kind `api` from the public catalog. The adapter skips it
and says so on stderr:

```yaml
apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsProfile
metadata:
  name: shop
workload:
  uri: https://example.com/workloads/shop
extensions:
  - https://runtimeconditions.io/extensions/rc/common-integrations:v1alpha2
  - https://platform.example.com/extensions/crossplane.demoteam.io/rediscache:0.1.0
conditions:
  - name: todos
    kind: api
    interface:
      type: http
      spec:
        format: openapi
        uri: https://example.com/todos/openapi.yaml
  - name: cache
    kind: crossplane.demoteam.io.rediscache
    interface:
      type: v1alpha1
      size: medium
```

```console
$ ./extension-adapter --profile crossplane-profile.yaml --catalog ./out --namespace shop --out cache.yaml
skipped condition todos: kind api has no adapter in ./out
wrote cache.yaml
  crossplane.demoteam.io/v1alpha1 RedisCache shop-cache from condition cache
$ cat cache.yaml
apiVersion: crossplane.demoteam.io/v1alpha1
kind: RedisCache
metadata:
  name: shop-cache
  namespace: shop
  annotations:
    runtimeconditions.io/profile: shop
    runtimeconditions.io/condition: cache
    runtimeconditions.io/extension: https://platform.example.com/extensions/crossplane.demoteam.io/rediscache/0.1.0/runtimeconditions.extension.yaml
spec:
  size: medium
```

With `size: huge` instead, the adapter writes nothing:

```console
$ ./extension-adapter --profile bad.yaml --catalog ./out
error: bad.yaml: condition cache: interface does not match the schema of kind crossplane.demoteam.io.rediscache, interface type v1alpha1: at '/interface/size': value must be one of 'small', 'medium', 'large'
```

### Example: a CEL rule

The Queue XRD in [`testdata/inputs/kubernetes-rules-xrd.yaml`](testdata/inputs/kubernetes-rules-xrd.yaml)
has the CEL rule "minReplicas must not be more than maxReplicas". JSON Schema cannot say this,
so `rc` accepts a Condition with `minReplicas: 5` and `maxReplicas: 3`. The adapter does not:

```console
$ ./extension-adapter --profile queue.yaml --catalog ./out
error: queue.yaml: condition queue: the Kubernetes API server would reject the Queue resource: spec: Invalid value: minReplicas must not be more than maxReplicas.
```

The text after the colon is the message of Kubernetes itself. A Kubernetes API server (v1.35)
gave the same message for the same resource in a server-side dry run.

### Adapter flags

| Flag | Meaning |
| --- | --- |
| `--profile <file>` | The Profile to read. Required. |
| `--catalog <dir>` | The output directory of `extension-generator`. The tool reads every `adapter.yaml` in it and the extension next to it. Required. |
| `--namespace <ns>` | Put each `Namespaced` resource into this namespace. It must be a valid namespace name: lower case letters, digits and `-`, at most 63 characters. A `Cluster` resource gets no namespace. Without the flag, no resource has a namespace, so `kubectl apply -n` decides. With `--apply`, the default is the namespace of the kubeconfig context, and each `RuntimeConditionsFulfillment` goes there too. |
| `--out <file>` | Write the YAML to this file and list the resources on stdout. Without it, the YAML goes to stdout. With `--apply`, the tool writes the file only when you give this flag. It writes the file before it talks to the cluster, so the file is there even when the apply fails: it shows what the tool tried to apply. |
| `--apply` | Apply the resources to the cluster, read their status and write a `RuntimeConditionsFulfillment` for each fulfilled Condition. The YAML does not go to stdout then. See [Apply and report](#apply-and-report). |
| `--context <name>` | With `--apply`: the kubeconfig context to use. Default: the current context. |
| `--kubeconfig <file>` | With `--apply`: the kubeconfig file. Default: `$KUBECONFIG` or `~/.kube/config`, as for `kubectl`. |
| `--wait <duration>` | With `--apply`: how long to wait for the resources to be ready, such as `5m`. Default: `0`, so the tool reads the status once, right after the apply. |
| `--environment <name>` | With `--apply`: `spec.environment` of each `RuntimeConditionsFulfillment`, such as `dev` or `production`. Default: `dev`. It must have only lower case letters, digits and `-`, because it is part of the name of the `RuntimeConditionsFulfillment`. |

`--context`, `--kubeconfig`, `--wait` and `--environment` only work with `--apply`.

Exit codes:

| Exit code | When |
| --- | --- |
| 0 | The tool wrote the resources. This is also the case when no Condition has a kind from the catalog: then the output is empty. |
| 1 | Any problem with the Profile, the catalog or `--namespace`, or a resource that Kubernetes would reject. The tool writes nothing. |
| 2 | `--profile` or `--catalog` is missing, or there is an extra argument: the tool prints one `error:` line. An unknown flag also gives exit code 2, and the tool prints the usage. |

With `--apply`, the exit codes are:

| Exit code | When |
| --- | --- |
| 0 | The tool applied the resources, and no resource of a required Condition failed. Without `--wait`, a resource that is not ready yet is fine. With `--wait`, each resource of a required Condition was ready in time. The exit code is also 0 when the cluster has no `RuntimeConditionsFulfillment` CRD: then the tool prints a `warning:` line and writes no Fulfillment. |
| 1 | Any problem from the table above, a resource that the API server rejects, a resource of a required Condition that failed, or with `--wait` is not ready in time, or a `RuntimeConditionsFulfillment` that the tool could not write. A file from `--out` is still written when the problem comes from the cluster. |
| 2 | As above, and also a bad `--wait` or `--environment`, an `--apply` flag without `--apply`, or no namespace: neither `--namespace` nor the kubeconfig context gives one. |

### How a Condition becomes a resource

| Condition | Resource |
| --- | --- |
| `kind`, such as `crossplane.demoteam.io.rediscache` | finds the `adapter.yaml` with this `kind`. A Condition of a kind with no adapter is skipped, with a line on stderr: a Profile can mix kinds from many extensions. |
| `extension`, if set | picks the adapter of this extension: its full id or the short form `<id-prefix>/<group>/<kind>:<version>`. The Profile must also list it under `extensions`. If the catalog has the kind, but not this extension, it is an error. |
| the Profile's `extensions` | when the Condition has no `extension`, the adapter uses the extension of this kind that the Profile lists. The catalog may have more than one version of the kind. If the Profile lists none of them, or more than one, it is an error. `rc` also needs the extension of each kind in the list. |
| `interface.type`, such as `v1alpha1` | `apiVersion: <group>/<interface.type>`, such as `crossplane.demoteam.io/v1alpha1`. It must be one of the served versions. |
| the other `interface` fields | `spec`, with the same names, values and order. A field that `adapter.yaml` lists under `renames` for the version in `interface.type` gets its name under `spec` back, such as `networkType` to `type`. |
| the whole Condition | checked against the JSON Schema of the extension for that interface type, as `rc` does, and for formats as Kubernetes checks them. Any problem is an error. |
| the written resource | checked as the Kubernetes API server checks it; see [How the adapter checks a resource](#how-the-adapter-checks-a-resource). Any problem is an error. |
| (from `adapter.yaml`) | `kind`, such as `RedisCache`, exactly as the Promise, XRD or CRD names it |
| Profile `metadata.name` and Condition `name` | `metadata.name`: `<profile name>-<condition name>` in lower case. Each character other than `a-z`, `0-9` and `-` becomes `-`, repeated `-` become one, and `-` at the ends goes away. A Condition without a name uses the resource kind instead. The name may have at most 63 characters, because the name is used in label values. Two Conditions that give the same name are an error. |
| Profile name, Condition name, extension id | the annotations `runtimeconditions.io/profile`, `runtimeconditions.io/condition` and `runtimeconditions.io/extension`. For a Condition without a name, `runtimeconditions.io/condition` is `conditions[<index>]`, such as `conditions[0]` for the first Condition. The list on stdout uses the same text. |
| `optional: true` | the annotation `runtimeconditions.io/optional: "true"`. See [Optional Conditions](#optional-conditions). `optional` must be `true` or `false`. |
| `configuration` and other Condition fields | not used |

The YAML has one document per resource, separated by `---`, in the order of the Conditions.
If no Condition has a kind from the catalog, the output is empty and the exit code is 0. With
`--out`, the file is empty too. So you can run the tool on every Profile, or once for each
catalog. A `--catalog` directory without any `adapter.yaml` is still an error.

Besides the YAML, the tool may print lines that start with `note:` on stderr. A note says what
the tool could not check, such as a CEL rule with `oldSelf`. A note is not an error.

### How the adapter checks a resource

The adapter checks each Condition twice:

1. It checks the Condition against the JSON Schema of the extension, as `rc` does. It also
   checks each `format` as Kubernetes does (with `k8s.io/kube-openapi`), which `rc` does not.
   These messages are easy to read and name the fields of the Condition, so this check comes
   first. If it finds a problem, the adapter goes on with the next Condition, but makes no
   resource for this one.
2. It makes the resource and checks it with the code of the Kubernetes API server
   (`k8s.io/apiextensions-apiserver`), against the schema in `kubernetes-schema.yaml`. It takes
   the same steps as the API server when a resource is created: it fills in defaults, then
   checks the schema, list types, embedded objects and the CEL rules in
   `x-kubernetes-validations`. As in the API server, the CEL rules are only checked when
   nothing more basic is wrong. A field that the schema does not know is an error too, as with
   `kubectl apply`, which asks the API server for strict field checks. This also holds for
   the `metadata` of an embedded object (`x-kubernetes-embedded-resource: true`): it can hold
   only the fields of Kubernetes metadata, such as `name` and `labels`, even though the
   extension lets any field through there.

The messages of the second check name the fields of the Condition, such as
`interface.retention` for `spec.retention`, with the renames of `adapter.yaml` undone. The
adapter checks every Condition before it stops, so one run reports the problems of all of
them.

The second check works on a copy of the resource. The written resource never gets a default:
Kubernetes fills in defaults itself when the resource is applied.

A CEL rule on the whole object can check `metadata.name`. The adapter makes the name, so it
checks such a rule with the name it writes. `rc` never sees that name.

A CEL rule that uses `oldSelf` compares the new value with the old one. Kubernetes checks such a
rule only when a resource changes, not when it is created. The adapter writes new resources, so
it does not check these rules either. For each Condition with such a rule, it prints a note on
stderr, such as:

```console
note: condition queue: did not check the rule "region cannot change" (self == oldSelf) on spec.region of Queue v1beta1: it uses oldSelf, so Kubernetes checks it only when the resource changes, not when it is created
```

A rule with `optionalOldSelf: true` is checked, because Kubernetes checks it when a resource is
created too.

The Kubernetes libraries are v0.37. An older API server, such as v1.35, may not know a CEL
function that is new in v0.37. Then the adapter accepts a rule that the older server rejects.

### Optional Conditions

The [Profile spec](https://github.com/runtimeconditions/spec/blob/main/docs/sixth-draft.md#41-condition-fields)
says that a Condition without `optional` is required, the same as `optional: false`. It does
not say what `optional: true` means: each platform decides that.

This is what the adapter does with `optional: true`:

- It still writes the resource, and checks it in the same way. A Condition that is not valid
  is an error, even when it is optional.
- It adds the annotation `runtimeconditions.io/optional: "true"` to the resource. So the
  platform, and any tool that applies the resources, can tell which resources the workload can
  run without.
- With `--apply`, a resource of an optional Condition that fails, or that is not ready in
  time, does not change the exit code. The tool prints a `warning:` line instead. Like any
  Condition that is not fulfilled, it gets no `RuntimeConditionsFulfillment`. When its
  resource is ready, its `RuntimeConditionsFulfillment` also has the annotation
  `runtimeconditions.io/optional: "true"`.

A Condition with `optional: false` or without `optional` gets no such annotation.

### Apply and report

With `--apply`, the tool does what `kubectl apply` would do with the YAML, and then reports
back:

1. It sends every resource to the API server as a server-side dry run, and also each
   `RuntimeConditionsFulfillment` that it may write in step 4. If the API server rejects any of
   them, for example because the cluster does not serve the kind, the tool stops and applies
   nothing. Before that, it checks `metadata.namespace` of the Profile, if there is one: it
   goes into `spec.profileNamespace`, so it must be a valid namespace name.
2. It applies each resource with server-side apply. The field manager is
   `extension-adapter`. It does not force: if another field manager owns a field, the API
   server rejects the apply, and the tool stops with that message. Resources that it applied
   before stay.
3. It reads the status of each resource. With `--wait`, it reads it again every 2 seconds
   until each resource is ready or failed, or until the time is over.
4. For each named Condition whose resource is ready, it writes a `RuntimeConditionsFulfillment`
   with server-side apply.

The tool needs a namespace: from `--namespace`, or else from the kubeconfig context. Each
`Namespaced` resource and each `RuntimeConditionsFulfillment` goes there.

#### When a resource is ready

The tool reads the conditions under `status.conditions`, with the rules of the tool that
serves the resource:

| Source | Ready | Failed | Still working |
| --- | --- | --- | --- |
| Kratix Promise | `Ready` is `True`, or, when there is no `Ready`, `Reconciled` is `True` | `Stalled` is `True`, `ConfigureWorkflowCompleted` is `False` with reason `ConfigureWorkflowFailed`, or `WorksSucceeded` or `Reconciled` is `False` | anything else, such as a request that Kratix has not seen yet |
| Crossplane XRD | `Ready` is `True` and `Synced` is not `False` | `Synced` is `False`, such as reason `ReconcileError` | `Ready` is `False`, such as reason `Creating`. `Ready` alone never shows an error in Crossplane. `Synced` with reason `ReconcilePaused` also counts here. |
| CRD | `Ready` is `True` | `Stalled` is `True` | `Ready` is `False` or `Unknown` |

Older Kratix versions only set `ConfigureWorkflowCompleted`, `WorksSucceeded` and `Reconciled`.
Newer ones also set `Ready` and `Stalled`. The rules work for both. A resource whose
`status.observedGeneration` is lower than its `metadata.generation` is still working, because
the controller has not seen the latest change yet.

A resource of a plain CRD without a `Ready` condition has an unknown state: the tool cannot
tell whether it is ready. Right after the apply, a resource has no status at all, and its
controller may set `Ready` a few seconds later. So with `--wait`, the tool keeps reading such a
resource until it gets `Ready` or `Stalled`, or until the time is over. If the state is still
unknown then, the tool prints a `warning:` line and writes no `RuntimeConditionsFulfillment`.
The exit code stays 0. So for a CRD whose controller never sets `Ready`, `--wait` always waits
the whole time.

"Ready" means what Kratix or Crossplane says. For a Kratix request, `Reconciled` is `True` when
the pipeline has run and the works are scheduled. The pods that the platform makes from the
works may still be starting. In the example below, the Redis pods were still starting when the
tool wrote the `RuntimeConditionsFulfillment`.

#### The RuntimeConditionsFulfillment

`RuntimeConditionsFulfillment` (`runtimeconditions.io/v1alpha1`) comes from the
[runtime-conditions-crd](https://github.com/runtimeconditions/runtime-conditions-crd) chart.
It reports which resources fulfill one Condition of one Profile in one environment. The tool
fills it in like this:

| Field | Value |
| --- | --- |
| `metadata.name` | `<resource name>-<environment>-extension-adapter`, such as `shop-cache-dev-extension-adapter`. The resource name is `<profile>-<condition>`, so this follows the name that the CRD suggests: `<profile>-<condition>-<environment>-<adapter>`. |
| `metadata.namespace` | the namespace of the resources |
| `metadata.labels` | `app.kubernetes.io/managed-by: extension-adapter` |
| `metadata.annotations` | `runtimeconditions.io/extension`, and `runtimeconditions.io/optional: "true"` for an optional Condition |
| `metadata.ownerReferences` | the resource. The CRD allows an owner in the same namespace or a cluster-scoped owner, and the resource is one of them. So Kubernetes deletes the report together with the resource. |
| `spec.profileName` | `metadata.name` of the Profile |
| `spec.profileNamespace` | `metadata.namespace` of the Profile, only when the Profile has one and it is not the namespace of the resources |
| `spec.condition` | the Condition `name`, copied exactly |
| `spec.environment` | `--environment` |
| `spec.resources` | one item: `kind` and the namespace and name (`reference`) of the resource, `provider: kubernetes`, and `automation`. For a Kratix request, `automation` is `tool: kratix` with the Promise name from the label `kratix.io/promise-name`. For a Crossplane XR, it is `tool: crossplane` with `Composition/<name>` from `spec.crossplane.compositionRef`. A resource of a plain CRD has no `automation`. |

The CRD has one `condition` per object, so the tool writes one `RuntimeConditionsFulfillment`
for each Condition, not one for the whole Profile. The CRD has no `status`, and readers such as
Backstage show a Condition without a `RuntimeConditionsFulfillment` as not fulfilled. So the
tool writes one only when the resource is ready:

- A resource that is still working or failed gets none.
- When a resource has failed, the tool deletes the `RuntimeConditionsFulfillment` that it wrote
  for it before. It only deletes one with its own `managed-by` label.
- A Condition without a `name` gets none, because the CRD only takes a Condition name that is
  in the Profile, never a made-up one. The tool prints a `note:` line.
- When the cluster does not serve the CRD, the tool still applies the resources. It prints a
  `warning:` line, writes no `RuntimeConditionsFulfillment`, and the exit code stays 0: the
  resources are the main job, and a platform may not have the CRD yet.

To write `RuntimeConditionsFulfillment` objects, the tool's user needs the
`runtimeconditionsfulfillment-editor-role` of the chart in the namespace, as the chart README
says.

#### Example: Kratix Redis on a cluster

This ran against a kind cluster (Kubernetes v1.35) with Kratix and its `redis` Promise from the
Kratix marketplace. The extension came from the Promise on the cluster:

```sh
kubectl get promise redis -o json \
  | jq '{apiVersion, kind, metadata: {name: .metadata.name, labels: .metadata.labels}, spec: {api: .spec.api}}' \
  > redis-promise.json
./extension-generator --from redis-promise.json --out ./out --id-prefix https://platform.example.com/extensions
```

The Profile:

```yaml
apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsProfile
metadata:
  name: live-shop
workload:
  uri: https://example.com/workloads/live-shop
extensions:
  - https://platform.example.com/extensions/marketplace.kratix.io/redis:0.1.0
conditions:
  - name: cache
    kind: marketplace.kratix.io.redis
    interface:
      type: v1alpha1
      size: small
```

```console
$ kubectl create namespace rc-adapter-live
$ ./extension-adapter --profile profile.yaml --catalog ./out \
    --apply --wait 5m --context kind-rc-new --namespace rc-adapter-live
applied marketplace.kratix.io/v1alpha1 redis rc-adapter-live/live-shop-cache from condition cache
waiting up to 5m0s for the resources to be ready
redis rc-adapter-live/live-shop-cache is ready (Reconciled: Reconciled): Reconciled
wrote RuntimeConditionsFulfillment rc-adapter-live/live-shop-cache-dev-extension-adapter for condition cache
$ kubectl -n rc-adapter-live get rcf
NAME                                    PROFILE     CONDITION   ENVIRONMENT   AGE
live-shop-cache-dev-extension-adapter   live-shop   cache       dev           3s
```

It took about 14 seconds. The status of the request, in short:

```yaml
status:
  conditions:
  - type: ConfigureWorkflowCompleted
    status: "True"
    reason: PipelinesExecutedSuccessfully
  - type: HealthChecksSucceeded
    status: "True"
    reason: NoHealthChecks
  - type: Reconciled
    status: "True"
    reason: Reconciled
  - type: WorksSucceeded
    status: "True"
    reason: WorksSucceeded
  message: Resource requested
  observedGeneration: 1
```

The `RuntimeConditionsFulfillment`, without the fields that the API server sets:

```yaml
apiVersion: runtimeconditions.io/v1alpha1
kind: RuntimeConditionsFulfillment
metadata:
  name: live-shop-cache-dev-extension-adapter
  namespace: rc-adapter-live
  labels:
    app.kubernetes.io/managed-by: extension-adapter
  annotations:
    runtimeconditions.io/extension: https://platform.example.com/extensions/marketplace.kratix.io/redis/0.1.0/runtimeconditions.extension.yaml
  ownerReferences:
  - apiVersion: marketplace.kratix.io/v1alpha1
    kind: redis
    name: live-shop-cache
    uid: 71524c6b-58be-40ec-bf5e-95a35422ead6
spec:
  condition: cache
  environment: dev
  profileName: live-shop
  resources:
  - automation:
      reference: redis
      tool: kratix
    kind: redis
    provider: kubernetes
    reference: rc-adapter-live/live-shop-cache
```

After the test, deleting the request made Kratix and Flux remove the Redis that it had made,
in about a minute.

### What the adapter does not do

- Without `--apply`, it does not talk to a cluster. Use `kubectl apply` or a GitOps tool, or
  `--apply`.
- It does not create the Profile on the cluster. The `RuntimeConditionsFulfillment` only names
  it. Apply the Profile yourself, for example with `kubectl apply`, if readers such as
  Backstage should show it.
- It does not keep watching. It reads the status once, or until `--wait` is over. A later
  change, such as a resource that fails an hour later, is only seen when you run the tool
  again.
- It does not delete resources. A Condition that you remove from the Profile keeps its
  resource on the cluster.
- `spec.resources` of a `RuntimeConditionsFulfillment` lists only the resource that the tool
  applied, not the resources that Kratix or Crossplane made from it. It has no `componentRef`.
- It does not write defaults into the resource. Kubernetes does that when the resource is
  applied.

## Browser build

Both tools can also run in a web browser, as one WebAssembly module, for a playground page. The
code is the same; only the input and output are text in memory instead of files.

### What the browser build leaves out

The browser build uses the Go build tag `slim`. With it, the package `internal/kube` has the same
API but leaves out the code of the Kubernetes API server, which would make the module about ten
times bigger. So the browser build:

- still checks each Condition against the JSON Schema of its extension: types, enum values,
  required fields, lengths, bounds, patterns, formats and unknown fields
- checks each resource for formats (`format`) and for items with the same keys in lists of type
  map (`x-kubernetes-list-map-keys`) and set, after it fills in defaults, with the same results
  and messages as the Kubernetes API server. It does this with small code of its own in
  `internal/kube/checks.go`. The tests of the normal build compare that code with the
  Kubernetes code, and a test that runs in both builds checks that they reject the same values.
  It does not check a format inside `anyOf`, `oneOf` or `not` there, but the first check, against
  the JSON Schema of the extension, has already checked every format as Kubernetes does.
- does not run the other checks that only the Kubernetes API server does: CEL rules
  (`x-kubernetes-validations`), the metadata of embedded objects, and the Kubernetes rules for
  the schema itself when an extension is generated
- says so: the module lists these checks in `skippedChecks`, the adapter adds a note for each
  CEL rule that it did not check, and the generator warnings do not claim that this build
  checks a CEL rule. A note shows the `message` of the rule first, if it has one, and then the
  rule itself, such as
  `did not check the rule "instances must be an odd number" (self.instances % 2 == 1)`

The list comes from `kube.SkippedChecks()`. It is kept by hand in `internal/kube/api.go`: when
`internal/kube/kube.go` gets a new check that the slim build leaves out, add it there too. The
generated files are the same as the files that `extension-generator` writes.

### Build and test the bundle

`wasm/build.sh` builds the bundle into one flat folder, with Go only. The folder must be new or
empty, so that no file of an earlier build stays in it:

```sh
wasm/build.sh /tmp/extension-playground
```

The folder gets `extension-playground.wasm`, `wasm_exec.js` from the same Go version,
`playground.js`, `worker.js`, a `README.md`, `examples.json` and the two example inputs. The
examples are copied from [`kratix/manifests/promises/redis.yaml`](../kratix/manifests/promises/redis.yaml)
and [`crossplane/manifests/platform/xrd-redis-cache.yaml`](../crossplane/manifests/platform/xrd-redis-cache.yaml)
when the bundle is built. The XRD has no version label, so its example uses `--version 0.1.0`,
as in the examples above. The module version comes from `git describe --always --dirty`.

The module is about 8.3 MB, or about 2.2 MB with gzip.

Tests:

```sh
# Go checks and tests of the slim build
go vet -tags slim ./...
go test -tags slim ./internal/kube ./internal/playground
go test -tags slim -run 'TestLoadCatalogFS|TestSlim|TestUsage' ./internal/adapt ./internal/generate ./cmd/extension-adapter

# Node tests of the built bundle (no npm packages needed)
RC_PLAYGROUND_BUNDLE=/tmp/extension-playground node --test wasm/test/*.test.mjs
```

Only some tests of `internal/adapt`, `internal/generate` and `cmd/extension-adapter` run with
`slim`: the others check the Kubernetes API server checks, which the slim build leaves out on
purpose. `internal/playground` holds the code of the browser build that does not need a browser,
including the starter Profile, so its tests run in both builds. They also check that `adapt`
accepts the starter Profile of every input with any one optional field uncommented, and that
both builds reject a bad format and two items with the same key in a list of type map. In
`internal/kube`, `checks_shared_test.go` runs in both builds and expects the same messages from
both, and `checks_test.go` compares the code of the slim build for defaults, formats and lists
with the Kubernetes code, in the normal build. The Node tests load the module
in the test process, and also through `playground.js` and `worker.js` with a stand-in for the
browser worker. They need no browser.

### JavaScript API

`playground.js` is an ES module. It finds the other files of the bundle next to itself, so the
bundle works from any address, also from another origin. From another origin, the server must
send CORS headers (`Access-Control-Allow-Origin`) for the bundle files, because the page and the
worker fetch them, and a Content Security Policy of the page must allow `blob:` workers, because
`playground.js` then starts the worker from a `blob:` URL.

```js
import { createWorkerPlayground } from "<bundle address>/playground.js";

const playground = createWorkerPlayground();
const { version, skippedChecks } = await playground.ready;
const [example] = await playground.examples();
const generated = await playground.generate([{ name: example.file, data: example.data }], example.options);
const adapted = await playground.adapt(generated.extensions[0].starterProfile, generated.files, { namespace: "demo" });
```

- `ready` resolves with `{version, skippedChecks}`.
- `generate(inputs, options)`: `inputs` is `[{name, data}]`; `options` is
  `{idPrefix, kind?, version?, renames?}`, the same as the generator flags. It resolves with
  `{extensions, files, warnings}`. `files` maps each path that the generator writes below
  `--out` to its text. Each extension is `{id, kind, version, interfaceTypes, files,
  starterProfile}`. `starterProfile` is a small Profile with one Condition of that kind, with
  the required fields filled in, that `adapt` accepts as it is. Its interface type is the
  storage version of the API (for a Crossplane XRD, the referenceable version). If no served
  version is the storage version, it is the newest served version that is not deprecated, and
  else the first one. When the kind has more interface types, a comment at the top lists them. The
  optional fields under `interface` are comments, at most eight, each with an example value and
  a short hint, such as
  `# size: medium  # one of small, medium, large; the platform's default is small`. Remove the
  `# ` in front of one line to add that field; `adapt` accepts the Profile with any one of them,
  with the checks that the same build runs. The browser build runs no CEL rules
  (`x-kubernetes-validations`), so it leaves out a field that has its own rules. A rule that
  compares two fields, such as `minReplicas <= maxReplicas`, can still reject a value on a real
  cluster.
  The example value is never the platform's default, because a Condition should leave a default
  out.
- `adapt(profile, files, options)`: `files` is what `generate` returned, `options` is
  `{namespace?}`. It resolves with `{resources, written, skipped, notes}`, where `resources` is
  the YAML of the platform resources and each item of `written` is
  `{condition, apiVersion, kind, name}`.
- `examples()` resolves with `[{id, title, file, data, options}]`.
- `terminate()` stops the worker.

A problem with the input comes back as `{error}`; the calls never throw for it. Messages name
the options as the playground page does, such as Version instead of `--version`. They reject only
when the worker cannot run the call, such as after `terminate()`. The module also registers the
global object `runtimeConditionsExtensionPlayground`, with `version`, `skippedChecks` and
synchronous `generate` and `adapt` functions that take the same arguments. See
[`wasm/README.md`](wasm/README.md), which is also the README of the bundle.

## Tests

```sh
go test ./...
```

The tests do not compare the output with saved copies of it. They check the facts that matter
in the output, and they run the validators that the output must pass.

- Output checks: every input under [`testdata/inputs`](testdata/inputs) and the four Promises
  and XRDs of the Kratix and Crossplane demos are one row of a table in
  [`internal/generate/output_test.go`](internal/generate/output_test.go). For each extension,
  the test checks:
  - the output paths, the extension id and version, and the kind
  - the interface types in order, and the interface fields of each type in order
  - `fieldValues`, as field and values
  - the schema of each interface type: its `required` list, every `enum`, every object with
    `additionalProperties: false`, and keywords where the mapping is not plain, such as
    `nullable`, `x-kubernetes-int-or-string`, an embedded object and a merge key
  - the type of every property, and keywords such as `pattern` or `maxLength`, compared with
    the same property in the input
  - parts of the descriptions, such as the sentence about a default and a CEL rule in words
  - `adapter.yaml`: source, group, kind, scope, versions and renames with their versions
  - that `kubernetes-schema.yaml` holds the `openAPIV3Schema` of each served version, as the
    YAML library of Kubernetes reads the input
  - the exact list of warnings

  The table includes a plain CRD, an XRD with a `spec.type` field, made with
  `--rename type=networkType`, and a CRD whose field is `networkType` in `v1` and `type` in
  `v2`, so the rename applies to `v2` only. A second run on the same input must write the same
  bytes. When you change the output on purpose, change the row of the table.
- Rejected inputs, under [`testdata/errors`](testdata/errors): a `LegacyCluster` XRD, an
  `apiextensions.crossplane.io/v1` XRD, a Promise without `spec.api`, an unknown kind, a
  `spec.type` field without `--rename`, an XRD with no served version, a group that is not a
  DNS subdomain, a quoted `served: "true"`, a served version without a schema, a Promise whose
  CRD has no `spec.scope`, a CRD with no `spec.scope`, a `required` list with an unquoted `y`, a
  `$ref` in the schema, and a CEL rule that names a field the schema does not have, which
  Kubernetes rejects.
- `--rename` errors: a new name that is `type`, that is not a valid name or that another field
  under `spec` has, a field renamed twice, two fields with the same new name, and a rename that
  matches no field directly under `spec`.
- YAML 1.1 values: [`testdata/inputs/yaml11-xrd.yaml`](testdata/inputs/yaml11-xrd.yaml) has
  unquoted `yes`, `y`, `0x10`, `012`, `1e3`, a date, and nullable fields with an enum. The test
  checks that the extension accepts and rejects the same values as the Kubernetes API server.
  Kubernetes rejects a whole-number default, such as `1e3`, on a field with
  `multipleOf: 0.5`, so the fixture keeps them on separate fields.
- Schema tests check generated schemas against valid and invalid Conditions.
- Adapter output: each `-valid.yaml` profile in [`testdata/profiles`](testdata/profiles) that
  uses a generated kind is turned into resources. The test reads them as Kubernetes does and
  checks `apiVersion`, `kind`, `metadata.name`, that there is no `metadata.namespace`, the
  annotations and `spec`, and that nothing is skipped.
- Adapter round trip: each written resource is checked against the Promise, XRD or CRD
  itself. Its `apiVersion` and `kind` must name the API, and its `spec` must be valid for the
  schema of `spec` of that version. For the `spec.type` fixture, this proves that
  `networkType` is written back as `type`.
- CEL rules: Conditions that pass the JSON Schema of the extension, but break a CEL rule of
  the Queue XRD or of the plain CRD, must fail in the adapter with the message of Kubernetes.
  The rules are on `spec`, on one field and on the whole object (`metadata.name`). A Kubernetes
  API server (v1.35) gave the same messages in a server-side dry run.
- A CEL rule with `oldSelf` is not checked, and the adapter prints a note for it. The warning
  of the generator says that a rule with `optionalOldSelf: true` is checked.
- Renames by version: with the CRD whose field is `networkType` in `v1` and `type` in `v2`,
  a Condition of `v1` gets `spec.networkType` and one of `v2` gets `spec.type`. An
  `adapter.yaml` whose rename lists no versions is an error.
- The Kubernetes check fills in defaults only on its own copy: the written resource has no
  default.
- The Kubernetes check itself, in [`internal/kube`](internal/kube): a default that a CEL rule
  needs, `format: byte`, an unknown field, an unknown field in `metadata` and in the
  `metadata` of an embedded object, a rule with `oldSelf` that is skipped, a rule with
  `optionalOldSelf: true` that is checked, and a schema that Kubernetes rejects.
- Optional Conditions: `optional: true` adds the annotation, `optional: false` and no
  `optional` do not, and a value that is not `true` or `false` is an error.
- Apply and report, with the fake dynamic client of `k8s.io/client-go`: a Kratix request that
  becomes ready while the tool waits gets a `RuntimeConditionsFulfillment` with the right
  fields, owner reference, label and annotations. Crossplane XRs that are ready, still
  working, or failed: only the ready one gets a `RuntimeConditionsFulfillment`, and the tool
  deletes its own old one of the failed XR, but not one that another tool wrote. Also: no
  wait, a cluster without the `RuntimeConditionsFulfillment` CRD, a `Cluster` resource, a
  Condition without a name, a kind that the cluster does not serve, a dry run of a resource or
  of a `RuntimeConditionsFulfillment` that fails, and a Profile `metadata.namespace` that is not
  a namespace name (nothing is applied in these cases), a plain CRD resource that gets `Ready`
  only after a few reads, `--out` with an apply that fails, no log lines from `client-go` when
  the cluster cannot be reached, the status rules for Kratix, Crossplane and other resources, the exit
  codes for required and optional Conditions, and the flags of `--apply`.
- Adapter errors: an unknown `interface.type`, a schema violation, a name that is too long or
  empty, two Conditions with the same name, two versions with nothing to pick one, a Profile
  that lists another version than the catalog has, an `extension` that is not in the catalog
  or not in the Profile's list, a value that must be a string but is not, a duplicate key, a
  bad `--namespace`, an empty `adapter.yaml` and missing flags.
- End to end, when `rc` is on your `PATH`: the test generates the extensions for the four
  demo inputs and six fixtures (PostgreSQL, edge cases, a free-form spec, YAML 1.1 values, a
  plain CRD and a `spec.type` field), then runs
  `rc profile validate --catalog` on the profiles in [`testdata/profiles`](testdata/profiles).
  The catalog holds the `adapter.yaml` and `kubernetes-schema.yaml` files too, so this also
  checks that `rc` skips them.
  Each `-valid.yaml` profile must pass. Each `-invalid.yaml` profile must fail with the message in its `# expect:` line.
  `rc profile validate` also checks every extension in the output table.
- Rules of the [extensions](https://github.com/runtimeconditions/extensions) repository: point
  `RC_EXTENSIONS_DIR` at a checkout of it, and the tests also check every extension in the
  output table against:
  - the extension semantic schema
  - the catalog rules of `tooling/common/check_extension_pr.py`, such as a description of at
    least 5 characters for each field and each schema property. The test puts each extension
    in a catalog folder, `<group>/<kind>/releases/<version>`, and runs `check_extension` on it
    with Python. The rule that `README.md` has usage and output examples is left out, because
    the generator writes no `README.md`.

  The catalog rules need Python with the packages of `tooling/common/requirements.txt`. Many
  systems, such as Homebrew and Ubuntu, do not let `pip` install into their own Python, so put
  the packages in a virtual environment and set `RC_PYTHON` to its `python`. Without
  `RC_PYTHON`, the test uses `python3`. The test runs Python with `-I`, so packages that
  `pip install --user` puts in your home folder are not found. A relative path in
  `RC_EXTENSIONS_DIR` or `RC_PYTHON` is read from the `extension-generator` folder:

  ```sh
  python3 -m venv "$HOME/.venvs/rc-extensions"
  "$HOME/.venvs/rc-extensions/bin/pip" install --no-deps -r ../../extensions/tooling/common/requirements.txt
  RC_PYTHON="$HOME/.venvs/rc-extensions/bin/python" RC_EXTENSIONS_DIR=../../extensions go test ./...
  ```

### In CI

The GitHub workflow [`extension-generator.yaml`](../.github/workflows/extension-generator.yaml)
runs these tests on each pull request and push to `main` that changes this folder, the Kratix
Promises, the Crossplane XRDs, the `rc` install script or the workflow itself. It:

- installs the same pinned `rc` release as the other workflows, with its checksum, and puts it
  on `PATH`, so the end-to-end tests run
- checks out the semantic schema file and `tooling/common` from the default branch of the
  extensions repository and sets `RC_EXTENSIONS_DIR` to it. So the generated extensions are
  always checked against the current rules, and a new rule there shows up here as a failing
  test.
- sets up Python and installs the pinned packages of `tooling/common/requirements.txt`, so the
  catalog rules run
- fails if `gofmt -l .` lists a file, then runs `go vet ./...` and `go test -v ./...`
- fails if any test was skipped, so a missing `rc` or extensions checkout cannot hide a test
- in a second job, runs `go vet` and the Go tests with `slim`, builds the browser bundle with
  `wasm/build.sh`, runs the Node tests on it, prints the file sizes and keeps the bundle as a
  workflow artifact for 7 days. It does not publish the bundle anywhere.

It does not need a Kubernetes cluster: the Kubernetes checks run in the test process, and the
apply tests use a fake client.

### Tested with

Besides the fixtures, both tools were run on public Promises and XRDs, and the written
resources were sent to a Kubernetes API server (v1.35, with Crossplane 2.5) as a server-side
dry run:

- Kratix Promises from [kratix-marketplace](https://github.com/syntasso/kratix-marketplace)
- XRDs from the end-to-end tests of [crossplane/crossplane](https://github.com/crossplane/crossplane/tree/main/test/e2e/manifests/apiextensions)
  and the get-started guide of [crossplane/docs](https://github.com/crossplane/docs)
- XRDs from the Upbound `configuration-*` repositories, such as
  [configuration-aws-network](https://github.com/upbound/configuration-aws-network) and
  [configuration-app](https://github.com/upbound/configuration-app)

The API server accepted every resource that the adapter wrote from them, and kept every
value. The differences found with the fixtures are fixed now, or listed below.

## Not supported yet

- CEL rules (`x-kubernetes-validations`) are not checked by `rc`, because JSON Schema cannot
  express them. `extension-adapter` checks them, except rules with `oldSelf`; see
  [How the adapter checks a resource](#how-the-adapter-checks-a-resource).
- `format` is not checked by `rc`. For example, Kubernetes checks `format: byte`, but `rc`
  takes any text. Also, `format: duration` means a Go duration such as `5m0s` in Kubernetes,
  but an ISO 8601 duration such as `PT5M` in JSON Schema. `extension-adapter` checks `format`
  as Kubernetes does, also in the browser build.
- A `pattern` is a Go regular expression in Kubernetes and in `rc`. A pattern such as
  `(?i)^abc$` works there, but other JSON Schema tools may not read it.
- Crossplane v1 XRDs (`apiextensions.crossplane.io/v1`) and claims (`scope: LegacyCluster`).
- The fields under `status`, which a later version could offer as outputs.

## Not needed

- `$ref` in a schema. Kubernetes does not allow `$ref` in the schema of a CRD, so a Promise, an
  XRD or a CRD that Kubernetes accepts never has it. If an input has one, the generator stops
  with an error that says so.
