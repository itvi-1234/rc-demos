# Crossplane demo

What this demo shows: on a fresh KinD cluster, Crossplane fulfills the committed
request-logger Profile
([`artifacts/request-logger-http.profile.yaml`](../artifacts/request-logger-http.profile.yaml)).
The Profile is posted to the cluster as a real `RuntimeConditionsProfile` object. A
Crossplane composite resource, `ApplicationRelease`, points at that Profile. A
composition function reads the Profile, checks it against what the platform supports
and against the API catalog, then creates a Redis cache and the app, already wired to
the cache and to the Todos API. The smoke test proves it: `GET /demo` answers
`"todosApi":"ok"` and `"cache":"ok"`.

A second step shows the other outcome. When the Todos API changes in a way that breaks
the app, the platform refuses the release, and the reason shows up on the
`ApplicationRelease` status.

Everything runs locally in KinD. You do not need a cloud account or any secrets.

## Why this matters

The same Profile already drives the [Kratix demo](../docs/running-the-kratix-demo.md)
and the [local development binder](../portable-profile/README.md). This demo shows a
third platform can fulfill it without any change to the app or the Profile. The
platform team decides how each need is met (here: Redis in the cluster and a Todos API
from a catalog). The app team only declares what the app needs.

## How it fits together

```mermaid
flowchart LR
  P["RuntimeConditionsProfile<br/>request-logger-http"]
  C["ConfigMap platform-api-catalog<br/>(API catalog)"]
  AR["ApplicationRelease XR<br/>request-logger"]
  F["function-runtime-conditions<br/>(Python composition function)"]
  RC["RedisCache XR<br/>request-logger-cache"]
  RD["Redis Deployment + Service"]
  APP["request-logger<br/>Deployment + Service"]
  T["todos-api<br/>Deployment + Service"]

  AR -- profileRef --> P
  AR -- catalog.configMapRef --> C
  AR -- composed by --> F
  F -- reads --> P
  F -- reads --> C
  F -- creates --> RC
  F -- creates --> APP
  RC -- composed by --> F
  F -- creates --> RD
  APP -- TODOS_API_URL --> T
  APP -- REDIS_HOST / REDIS_PORT --> RD
```

The platform API has two composite resource types (group `crossplane.demoteam.io`,
version `v1alpha1`, both namespaced):

- `ApplicationRelease`: the app team's request. It names the image, the Profile
  (`spec.profileRef.name`) and the API catalog (`spec.catalog.configMapRef`).
- `RedisCache`: a small Redis inside the cluster. The function creates one for each
  Redis cache need in the Profile.

Both Compositions run two steps: `function-runtime-conditions` (this demo's function)
and then `function-auto-ready`, which marks the XR ready once the Deployments are ready.

## Prerequisites

- Docker
- [kind](https://kind.sigs.k8s.io/) (CI uses v0.31.0). The cluster uses
  `kindest/node:v1.35.0`, because the Profile CRD needs Kubernetes 1.33 or newer.
- kubectl 1.31 or newer, because the scripts use `kubectl wait --for=create` (CI uses
  v1.35.0)
- Helm 3.8 or newer, or Helm 4, because the charts come from OCI registries (CI uses
  v4.3.3)
- curl, and `sha256sum` or `shasum`
- Only for `kind-ci.sh`: Go. Its first step runs
  `portable-profile/scripts/generate-profile.sh --check`, which runs `go mod download`
  for the app. The app needs Go 1.25. An older Go (1.21 or newer) downloads Go 1.25 by
  itself when `GOTOOLCHAIN=auto`, which is the default. This step also downloads the
  pinned rc-cli, unless you set `RC_CLI` to an rc-cli you already have.

The package registry is reached on `localhost:5000`. On macOS the AirPlay Receiver can
hold port 5000. If `03-install-functions.sh` cannot reach the registry, run it with
another port, for example `REGISTRY_LOCAL_PORT=5001`.

The scripts download and check the Crossplane CLI themselves
(`scripts/install-crossplane-cli.sh`, v2.5.0, sha256 pinned). All other versions are
pinned in [`versions.env`](versions.env). Any value there can be changed by setting the
variable in your environment, for example `KIND_CLUSTER_NAME=my-cluster`.

Pinned versions:

| What | Version |
| --- | --- |
| KinD node image | `kindest/node:v1.35.0` |
| Crossplane Helm chart | 2.5.0 |
| Crossplane CLI | v2.5.0 |
| Runtime Conditions CRD chart | 0.3.0 |
| function-auto-ready | v0.7.5 |
| Redis | `redis:7-alpine` |
| App images | `ghcr.io/runtimeconditions/todos-api:v0.1.0`, `ghcr.io/runtimeconditions/request-logger:v0.1.0` |

## Quick start

From the repository root:

```sh
crossplane/scripts/00-check-prereqs.sh
crossplane/scripts/01-create-cluster.sh
crossplane/scripts/02-install-crossplane.sh
crossplane/scripts/03-install-functions.sh
crossplane/scripts/04-install-platform.sh
crossplane/scripts/05-deploy-application.sh
crossplane/scripts/06-smoke-test.sh
```

Then the failure path:

```sh
crossplane/scripts/07-demo-breaking-change.sh
```

When you are done:

```sh
crossplane/scripts/down.sh
```

On an arm64 machine (for example Apple silicon), see
[Running on arm64](#running-on-arm64) first.

## What each step does

| Script | What it does |
| --- | --- |
| `00-check-prereqs.sh` | Checks that docker, kind, kubectl, helm, curl and a sha256 tool are installed, and prints their versions. |
| `01-create-cluster.sh` | Creates the KinD cluster `rc-crossplane` if it does not exist yet, and creates the `demo`, `platform-demo-system` and `xpkg-registry` namespaces. |
| `02-install-crossplane.sh` | Installs Crossplane with Helm, installs the Runtime Conditions CRDs (`RuntimeConditionsProfile` and `RuntimeConditionsFulfillment`) from their Helm chart, and lets Crossplane read Profiles and write Fulfillments. |
| `03-install-functions.sh` | Builds the function image and loads it into KinD. Starts a small package registry inside the cluster, builds the function package with the Crossplane CLI, and pushes it there. Then installs `function-runtime-conditions` and `function-auto-ready` and waits until both are healthy. |
| `04-install-platform.sh` | Installs the two XRDs and two Compositions, the API catalog ConfigMap, and the Todos API. |
| `05-deploy-application.sh` | Posts the Profile to the `demo` namespace, applies the `ApplicationRelease` for `request-logger`, and waits until the release, its `RedisCache` and the app are all ready. Prints what was created and the resolved conditions. |
| `06-smoke-test.sh` | Port-forwards to the app and checks that `GET /demo` reports `"todosApi":"ok"` and `"cache":"ok"`. |
| `07-demo-breaking-change.sh` | Swaps in a catalog where the Todos API changed in a breaking way, applies a second release, and waits until Crossplane reports the contract error on it. Then it removes that release and puts the good catalog back. It also checks that the running `request-logger` stayed ready. |
| `down.sh` | Deletes the KinD cluster. |
| `load-images.sh` | Optional. Builds the app images from this checkout and loads them into KinD. See [Running on arm64](#running-on-arm64). |
| `kind-ci.sh` | Runs everything above on a new, throwaway cluster. CI uses it. |

Each script can run on its own once the steps before it have run, and you can run them
again safely.

### Why the function package goes through a registry

Crossplane does not run a function from a local image. It downloads the function
package (an OCI image with the function's metadata) from a registry. To keep the demo
fully local, `03-install-functions.sh` runs a small registry inside the cluster on a
fixed private address (`10.96.0.250:5000`). Crossplane talks to private addresses
over plain http, so no certificates are needed. The function's runtime image itself is
loaded with `kind load` and set through a `DeploymentRuntimeConfig`, so it is never
pushed anywhere.

The function tag is `dev-` plus a hash of the function sources. Any change to the
function gives a new tag, so Crossplane installs the new version.

## How the function works

The function lives in [`function/`](function/). It is written in Python with the
Crossplane function SDK. It handles both composite types:

**ApplicationRelease**

1. It asks Crossplane for two objects: the `RuntimeConditionsProfile` named in
   `spec.profileRef.name` (in the same namespace as the release), and the catalog
   ConfigMap named in `spec.catalog.configMapRef`.
2. It checks that every condition in the Profile is one the platform supports: an HTTP
   API from the catalog, or a Redis cache. Anything else is refused.
3. For each API, it finds the API in the catalog and checks the contract: version,
   operations and response fields. It then sets the API's base URL in the env var the
   Profile asks for (`TODOS_API_URL`).
4. For each Redis cache, it creates a `RedisCache` XR (`request-logger-cache`) and sets
   `REDIS_HOST` and `REDIS_PORT`.
5. It creates the app's Deployment and Service with those env vars.
6. It writes a summary to `status.resolvedConditions` on the release.

**RedisCache**

It creates a Redis Deployment and Service with the same name as the XR, and writes the
host, port and URL to `status.connection`.

### Reuse of the Kratix resolver

The function does not copy the Kratix logic. The image includes
[`kratix/promises/application-release/pipeline/resolver.py`](../kratix/promises/application-release/pipeline/resolver.py)
and the function calls it to read the Profile, check support, read the catalog, check
API contracts, pick env vars and build the Deployment and Service. So both demos make
the same decisions from the same Profile. Only the parts that are specific to each
platform differ: Kratix writes files for its pipeline, and Crossplane returns desired
resources to the composition engine.

## How this differs from the Kratix demo

- **The Profile is a real cluster object.** In the Kratix demo the Profile text is
  copied into the request. Here it is a `RuntimeConditionsProfile` in the `demo`
  namespace, and the release only points to it by name. You can see it with
  `kubectl -n demo get runtimeconditionsprofile`.
- **Errors are on the XR.** A refused release is not a failed pipeline pod. Crossplane
  sets the `Synced` condition of the `ApplicationRelease` to `False` and puts the
  function's message there. `kubectl describe` shows it.
  After such an error, `status.message` and `status.resolvedConditions` still show the
  last resolution that worked. Only `Synced` carries the error. This is how Crossplane
  works: a function that fails cannot write the XR's status.
- **Changes to the Profile are picked up on a timer.** Crossplane does not watch the
  objects a function reads. Every `ApplicationRelease` in this demo has the annotation
  `crossplane.io/poll-interval: "15s"`, so a changed Profile is used within about 15
  seconds.
- **The cache is its own XR.** Redis is a `RedisCache` composite resource, composed by
  the same function, the same way the Kratix demo uses a Redis Promise.

## RuntimeConditionsFulfillment

The function can write a `RuntimeConditionsFulfillment` for each condition it
fulfills. This object tells other tools (for example Backstage) which resource meets
which condition. The CRD only allows this for conditions that have a `name` in the
Profile, because a generated or position-based name would not be stable.

The generated Profile in `artifacts/` has no condition names (the profilers do not set
them yet). So **no Fulfillment is written in this demo**. The function counts these
conditions in `status.resolvedConditions.unnamedConditions` (2 for this Profile). The
unit tests cover the named case: an API Fulfillment is written right away, and a cache
Fulfillment is written once its `RedisCache` is ready.

## The breaking-change step

[`kratix/manifests/catalog/todos-api-catalog-breaking.yaml`](../kratix/manifests/catalog/todos-api-catalog-breaking.yaml)
describes Todos API version 2.0.0, where the `completed` field is a string instead of a
boolean. The Profile asks for version 1.0.0 with `completed: boolean`, so the contract
no longer matches.

`07-demo-breaking-change.sh` applies that catalog and a second release,
`request-logger-breaking`. The function refuses it, and the release's `Synced`
condition reads like this:

```text
API contract validation failed:
... response.completed: boolean ...
```

The release never becomes ready, and no app is deployed for it. The running
`request-logger` keeps running and stays ready: when the function refuses a change,
Crossplane leaves the resources it already created in place. At the end, the script
removes the broken release and puts the good catalog back, even if a check failed.

## Running on arm64

The published app images are built for amd64 only. On an arm64 machine, build them from
this checkout and load them into the cluster, then run the later steps with
`IMAGE_PULL_POLICY=IfNotPresent` so KinD uses the loaded images:

```sh
crossplane/scripts/01-create-cluster.sh
crossplane/scripts/load-images.sh
export IMAGE_PULL_POLICY=IfNotPresent
crossplane/scripts/02-install-crossplane.sh
crossplane/scripts/03-install-functions.sh
crossplane/scripts/04-install-platform.sh
crossplane/scripts/05-deploy-application.sh
crossplane/scripts/06-smoke-test.sh
```

`load-images.sh` also loads `redis:7-alpine`, which avoids Docker Hub rate limits. The
function image is always built locally, so it works on both architectures.

## CI

[`.github/workflows/crossplane.yaml`](../.github/workflows/crossplane.yaml) runs on pull
requests and pushes to `main` that touch this demo or the files it reuses. It needs no
secrets, so it also runs for pull requests from forks.

- `function-tests` runs the function's unit tests on Python 3.12.
- `kind` installs pinned kind, kubectl and Helm (each checked with sha256), then runs
  `crossplane/scripts/kind-ci.sh`. That script first checks that the committed Profile
  still matches the app source (`portable-profile/scripts/generate-profile.sh --check`),
  then runs every step on a new cluster `crossplane-ci`, including the breaking change.
  On exit it saves diagnostics to `crossplane/generated/diagnostics/` and deletes the
  cluster. CI uploads that folder, even when the job fails.

To run the unit tests yourself (from the repository root, in a Python 3.12 virtual
environment):

```sh
pip install -r crossplane/function/requirements.txt
PYTHONPATH=crossplane/function:kratix/promises/application-release/pipeline \
  python -m unittest discover -s crossplane/function/tests -v
```

To run the full CI flow locally (it uses its own cluster and deletes it at the end):

```sh
crossplane/scripts/kind-ci.sh
```

## Cleanup

```sh
crossplane/scripts/down.sh
```

This deletes the KinD cluster `rc-crossplane` and everything in it.

## Troubleshooting

All commands below use the demo's kube context, `kind-rc-crossplane`.

See the state of the release and everything it created:

```sh
kubectl --context kind-rc-crossplane -n demo get applicationrelease,rediscache,deploy,svc
kubectl --context kind-rc-crossplane -n demo describe applicationrelease request-logger
```

Show the whole tree with the Crossplane CLI (the install script prints its path):

```sh
crossplane_cli="$(crossplane/scripts/install-crossplane-cli.sh)"
"$crossplane_cli" resource trace -c kind-rc-crossplane -n demo \
  applicationrelease.crossplane.demoteam.io/request-logger
```

Read the function's logs:

```sh
kubectl --context kind-rc-crossplane -n crossplane-system logs \
  -l pkg.crossplane.io/function=function-runtime-conditions --tail=100
```

Check that both functions are installed and healthy:

```sh
kubectl --context kind-rc-crossplane get functions
```

Common problems:

- **The release is stuck and not ready.** Look at the `Synced` and `Ready` conditions
  with `kubectl describe`. If `Synced` is `False`, the message is the function's reason.
  If `Synced` is `True` but `Ready` is not, a Deployment is not ready yet: check its pods.
- **Pods show `ImagePullBackOff` or `exec format error`.** You are probably on arm64.
  See [Running on arm64](#running-on-arm64).
- **A Function is not healthy.** Check the Crossplane pod logs:
  `kubectl --context kind-rc-crossplane -n crossplane-system logs deploy/crossplane`.
  Running `03-install-functions.sh` again rebuilds and pushes the package.
- **A change to the Profile does not show up.** Wait about 15 seconds (the poll
  interval), or apply the release again.
