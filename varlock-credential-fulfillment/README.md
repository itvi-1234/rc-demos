# Varlock credential fulfillment

A Go workload declares `GET /todos/{id}`, an OpenAPI reference, and two required
environment inputs. The consumer checks the generated Profile with the official
`rc` CLI, evaluates each Condition, and resolves the supported operation against
its local [OpenAPI contract](todos.openapi.yaml), including the required integer
path parameter and the JSON fields the client reads. Both runs use the same
validated Profile bytes and the same workload image.

On Linux with local Docker Engine, Go 1.27.4, Node 24, Python 3 and OpenSSL:

```sh
npm ci --ignore-scripts
export RC_CLI="$(sh ../portable-profile/scripts/install-rc.sh)"
./generate-profile.sh --check
go test -v ./...
./run.sh
```

Run these commands from this directory. Dependency installation and Profile
validation use public releases. Fulfillment uses a local HTTPS API, disposable
certificates and a random bearer token. Each run removes its containers, image
tag and temporary files.

The conventional baseline passes the real token as `TODOS_API_TOKEN`. Varlock
1.25.0 reads the token from its host process environment, supplies the workload
a placeholder under the same name, and substitutes it in `Authorization` on
the HTTPS request to the API. Both modes exercise two
authenticated reads and an upstream 401. The Varlock run also checks that the
real token is absent from the guest environment and public mount, that an
untrusted certificate fails, and that denied probes with and without the
placeholder do not reach the API. The launcher inspects Docker's configured
network mode before starting the guest. The guest verifies that loopback is
its only interface and checks that direct TCP access to the API fails.

Docker gives the workload no network, a read-only scratch filesystem, and a
read-only mount containing only a Unix socket and public certificate. In the
baseline the socket relays TLS to the API. In the Varlock run a local TLS
gateway accepts only the API's exact authority and sends absolute-form requests
to Varlock's loopback proxy. Varlock checks method and path, limits substitution
to `Authorization`, and verifies the API certificate. The gateway fixes the
destination port because Varlock's domain rules match hostnames. It also
checks the API's numeric ID format because `/todos/*` matches any single
segment. The API verifies that a query placeholder arrives unchanged both
with and without successful header substitution, then rejects the query
without echoing it.

This tests an isolated guest with one local binding. The Docker host, gateway,
Varlock and the API are trusted. A guest can still invoke allowed operations
while the session is live. Varlock's credential proxy is a preview. The demo
uses a trusted launcher with `proxy run` so the container does not receive the
schema directory, proxy session configuration or a Docker socket.

## Vocabulary

The published `common-integrations:v1alpha2` and `env-configuration:v1alpha2`
definitions, with the Go v0.3.0 bindings, express the operation, API contract
and sensitive token input. Placeholder substitution satisfies this client
because it passes the token through as an opaque bearer value. The same Profile
also validates and runs with direct token delivery. `sensitive: true` therefore
carries no promise of credential non-disclosure or runtime authorization, and
the declared operation does not grant execution authority.

The local platform chooses the credential lifetime, destination and enforcement.
The API contract describes bearer authentication. An open question is whether a
workload that specifically requires non-exportable or identity-based
authentication needs a portable way to say so, independent of whether the
platform uses a proxy. This experiment does not establish a common requirement
for that vocabulary.
