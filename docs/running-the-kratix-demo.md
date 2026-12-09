# Running the Kratix demo

What this achieves: on a fresh KinD cluster, Kratix fulfills the committed
request-logger Profile (`artifacts/request-logger-http.profile.yaml`). The Redis
Promise provisions the cache and the catalog provider supplies the Todos API, so the
request logger comes up already wired to both. The smoke test confirms it: `GET /demo`
answers `"todosApi":"ok"` and `"cache":"ok"`. `06-demo-breaking-change.sh` shows the
other outcome, the contract failure path when the Todos API changes incompatibly.

From the repository root:

```sh
kratix/scripts/00-check-prereqs.sh
kratix/scripts/01-install-kratix.sh
kratix/scripts/02-install-promises.sh
kratix/scripts/03-deploy-catalog-and-provider.sh
kratix/scripts/04-deploy-application-release.sh
kratix/scripts/05-smoke-test.sh
```

`04-deploy-application-release.sh` embeds the generated
`artifacts/request-logger-http.profile.yaml` into the `ApplicationRelease`
request; the manifest does not carry its own Profile.

To run the contract failure path:

```sh
kratix/scripts/06-demo-breaking-change.sh
```

## Demo images

The manifests reference four images under `ghcr.io/runtimeconditions/`, all pinned
to the same version tag:

- `redis-pipeline`
- `application-release-pipeline`
- `todos-api`
- `request-logger`

`kratix/scripts/image-tag.sh` prints that tag and fails if the references disagree
or use `latest`. Pushing a git tag with the same name runs
`.github/workflows/publish-images.yaml`, which builds and publishes the four images.
To release new images, change the tag everywhere `kratix/scripts/image-tag.sh` finds
it (in `kratix/`, `validated-profile-handoff/kratix/` and `crossplane/`, which
includes the Crossplane README and tests), then push the matching git tag.

Until a tag is published, a KinD cluster can use images built from this checkout:
run `kratix/scripts/load-local-images.sh`, which builds them under the pinned tag,
and then the scripts above with `IMAGE_PULL_POLICY=IfNotPresent`.
