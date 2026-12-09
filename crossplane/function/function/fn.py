"""The composition function for the Runtime Conditions Crossplane demo.

One function serves two Compositions. It looks at the kind of the composite
resource (XR) it is asked to compose:

- ApplicationRelease: read the workload's RuntimeConditionsProfile and the
  platform API catalog, check every Condition against what this platform
  supports, and compose the app Deployment and Service, a RedisCache for each
  cache Condition, and a RuntimeConditionsFulfillment for each named Condition.
- RedisCache: compose a Redis Deployment and Service.

The Profile checks are not written again here. They come from resolver.py,
the same code the Kratix demo runs in its Promise pipeline.
"""

import copy
import hashlib
import re
from typing import Any

import grpc
import yaml
from crossplane.function import logging, request, resource, response
from crossplane.function.proto.v1 import run_function_pb2 as fnv1
from crossplane.function.proto.v1 import run_function_pb2_grpc as grpcv1

# kratix/promises/application-release/pipeline/resolver.py. The Dockerfile
# copies it next to this package; the tests put its folder on PYTHONPATH.
import resolver

PLATFORM_API_VERSION = "crossplane.demoteam.io/v1alpha1"
APPLICATION_RELEASE_KIND = "ApplicationRelease"
REDIS_CACHE_KIND = "RedisCache"

RC_API_VERSION = "runtimeconditions.io/v1alpha1"
PROFILE_KIND = "RuntimeConditionsProfile"
FULFILLMENT_KIND = "RuntimeConditionsFulfillment"

# Names of the resources the function asks Crossplane to read for it.
PROFILE_REQUIREMENT = "profile"
CATALOG_REQUIREMENT = "catalog"

REDIS_IMAGE = "redis:7-alpine"
REDIS_PORT = 6379

MANAGED_BY_LABEL = "app.kubernetes.io/managed-by"


class RequestError(Exception):
    """The XR is missing something the function needs."""


class FunctionRunner(grpcv1.FunctionRunnerServiceServicer):
    """Handles the gRPC RunFunction calls that Crossplane makes."""

    def __init__(self) -> None:
        """Create a new FunctionRunner."""
        self.log = logging.get_logger()

    async def RunFunction(
        self, req: fnv1.RunFunctionRequest, _: grpc.aio.ServicerContext | None
    ) -> fnv1.RunFunctionResponse:
        """Compose the observed XR."""
        rsp = response.to(req)
        xr = whole_numbers(resource.struct_to_dict(req.observed.composite.resource))
        api_version = xr.get("apiVersion")
        kind = xr.get("kind")
        metadata = xr.get("metadata") or {}
        log = self.log.bind(
            tag=req.meta.tag,
            kind=kind,
            namespace=metadata.get("namespace"),
            name=metadata.get("name"),
        )
        log.info("Running function")

        if api_version == PLATFORM_API_VERSION and kind == APPLICATION_RELEASE_KIND:
            compose_application_release(req, rsp, xr)
        elif api_version == PLATFORM_API_VERSION and kind == REDIS_CACHE_KIND:
            compose_redis_cache(rsp, xr)
        else:
            response.fatal(rsp, f"this function cannot compose {api_version} {kind}")

        for result in rsp.results:
            if result.severity == fnv1.SEVERITY_FATAL:
                log.info("Composition failed", message=result.message)
        return rsp


# ApplicationRelease


def compose_application_release(
    req: fnv1.RunFunctionRequest, rsp: fnv1.RunFunctionResponse, xr: dict[str, Any]
) -> None:
    """Compose an ApplicationRelease, or add a fatal result that says why not."""
    try:
        resolve_application_release(req, rsp, xr)
    except resolver.ProfileError as exc:
        response.fatal(rsp, f"Invalid Runtime Conditions Profile: {exc}")
    except resolver.UnsupportedConditionError as exc:
        reasons = "; ".join(f"{c.name} ({c.kind}): {c.reason}" for c in exc.conditions)
        response.fatal(rsp, f"Unsupported Runtime Conditions: {reasons}")
    except resolver.ContractError as exc:
        response.fatal(rsp, f"API contract validation failed:\n{exc}")
    except Exception as exc:  # noqa: BLE001  # Report every other error on the XR.
        response.fatal(rsp, f"Application release resolution failed: {exc}")


def resolve_application_release(  # noqa: C901, PLR0915  # One readable walk through the steps.
    req: fnv1.RunFunctionRequest, rsp: fnv1.RunFunctionResponse, xr: dict[str, Any]
) -> None:
    """Read the Profile and catalog, check them, and fill in the desired state."""
    metadata = xr.get("metadata") or {}
    spec = xr.get("spec") or {}
    name = metadata.get("name")
    namespace = metadata.get("namespace") or "default"
    if not name:
        raise RequestError("the ApplicationRelease has no metadata.name")

    profile_name = (spec.get("profileRef") or {}).get("name")
    if not profile_name:
        raise RequestError("spec.profileRef.name is required")
    catalog_ref = (spec.get("catalog") or {}).get("configMapRef") or {}
    catalog_name = catalog_ref.get("name")
    catalog_namespace = catalog_ref.get("namespace")
    if not catalog_name or not catalog_namespace:
        raise RequestError("spec.catalog.configMapRef.name and namespace are required")

    # Ask for the Profile and the catalog on every call. Crossplane reads them
    # and calls the function again with them in req.required_resources.
    response.require_resources(
        rsp,
        PROFILE_REQUIREMENT,
        RC_API_VERSION,
        PROFILE_KIND,
        match_name=profile_name,
        namespace=namespace,
    )
    response.require_resources(
        rsp,
        CATALOG_REQUIREMENT,
        "v1",
        "ConfigMap",
        match_name=catalog_name,
        namespace=catalog_namespace,
    )
    if PROFILE_REQUIREMENT not in req.required_resources or CATALOG_REQUIREMENT not in req.required_resources:
        return

    profile = request.get_required_resource(req, PROFILE_REQUIREMENT)
    if profile is None:
        response.fatal(rsp, f"{PROFILE_KIND} {namespace}/{profile_name} not found")
        return
    configmap = request.get_required_resource(req, CATALOG_REQUIREMENT)
    if configmap is None:
        response.fatal(rsp, f"catalog ConfigMap {catalog_namespace}/{catalog_name} not found")
        return
    profile = whole_numbers(profile)

    image = spec.get("image")
    if not isinstance(image, str) or not image:
        raise RequestError("spec.image is required")
    image_pull_policy = spec.get("imagePullPolicy") or "Always"
    port = int(spec.get("port", 8080))
    replicas = int(spec.get("replicas", 1))
    readiness_path = spec.get("readinessPath") or "/ready"
    environment = spec.get("environment") or "dev"

    # The cluster object keeps the Profile document fields at the top level.
    document: dict[str, Any] = {"apiVersion": profile.get("apiVersion"), "kind": profile.get("kind")}
    if "conditions" in profile:
        document["conditions"] = copy.deepcopy(profile["conditions"])

    # The resolver makes up names (api-1, cache-1, ...) for Conditions that
    # have none. Only names written in the Profile may go in a Fulfillment, so
    # note them first.
    raw_conditions = document.get("conditions")
    raw_conditions = raw_conditions if isinstance(raw_conditions, list) else []
    explicit_names = {c["name"] for c in raw_conditions if isinstance(c, dict) and c.get("name")}
    unnamed_count = sum(1 for c in raw_conditions if isinstance(c, dict) and not c.get("name"))

    conditions = resolver.read_profile_conditions(yaml.safe_dump(document))
    supported = resolver.evaluate_support(conditions)
    apis = resolver.parse_catalog_apis(configmap.get("data") or {})

    env: list[dict[str, str]] = []
    summary: dict[str, list[dict[str, Any]]] = {"apis": [], "caches": []}
    desired: dict[str, dict[str, Any]] = {}
    ready_keys: list[str] = []
    fulfillment_names: list[str] = []

    def add_fulfillment(condition_name: str, fulfilling: dict[str, Any]) -> None:
        key = f"fulfillment-{condition_name}"
        doc = fulfillment(name, namespace, profile_name, condition_name, environment, fulfilling)
        desired[key] = doc
        ready_keys.append(key)
        fulfillment_names.append(doc["metadata"]["name"])

    # APIs: check the declared contract against the catalog, then bind the URL.
    for item in supported:
        if item.binding != "catalog-api":
            continue
        condition = item.condition
        api = resolver.validate_api_condition(condition, apis)
        base_url = api.base_url or f"http://{api.name}.{namespace}.svc.cluster.local:{port}"
        bound = resolver.bind_env(item.env, {"baseUrl": base_url})
        env.extend(bound)
        summary["apis"].append(
            {
                "condition": condition.get("name"),
                "catalogApi": api.name,
                "env": [var["name"] for var in bound],
                "url": base_url,
            }
        )
        if condition.get("name") in explicit_names:
            add_fulfillment(
                condition["name"],
                {
                    "kind": "api",
                    "provider": "kubernetes",
                    "reference": f"{api.namespace}/{api.name}",
                    "componentRef": f"api:{api.namespace}/{api.name}",
                    "automation": {"tool": "crossplane", "reference": "Composition/application-release"},
                },
            )

    # Caches: one RedisCache XR for each redis cache Condition.
    cache_count = 0
    for item in supported:
        if item.binding != "redis":
            continue
        condition = item.condition
        cache_count += 1
        cache_key = f"cache-{cache_count}"
        cache_name = f"{name}-cache" if cache_count == 1 else f"{name}-cache-{cache_count}"
        desired[cache_key] = {
            "apiVersion": PLATFORM_API_VERSION,
            "kind": REDIS_CACHE_KIND,
            "metadata": {"name": cache_name, "namespace": namespace},
            "spec": {"size": "small", "imagePullPolicy": image_pull_policy},
        }
        cache_host = f"{cache_name}.{namespace}.svc.cluster.local"
        bound = resolver.bind_env(
            item.env,
            {"url": f"redis://{cache_host}:{REDIS_PORT}", "hostname": cache_host, "port": str(REDIS_PORT)},
        )
        env.extend(bound)
        summary["caches"].append(
            {
                "condition": condition.get("name"),
                "resource": cache_name,
                "engine": "redis",
                "env": [var["name"] for var in bound],
            }
        )
        # Write the first Fulfillment only once the cache really exists and is
        # ready. After that, keep it, even if the cache is not ready for a
        # while: Crossplane deletes any resource we leave out.
        observed_ready = resource.get_condition(req.observed.resources.get(cache_key), "Ready")
        already_written = f"fulfillment-{condition.get('name')}" in req.observed.resources
        if condition.get("name") in explicit_names and (observed_ready.status == "True" or already_written):
            add_fulfillment(
                condition["name"],
                {
                    "kind": REDIS_CACHE_KIND,
                    "provider": "kubernetes",
                    "reference": f"{namespace}/{cache_name}",
                    "automation": {"tool": "crossplane", "reference": "Composition/redis-cache"},
                },
            )

    # Two Fulfillments with one name would fight over the same object.
    seen: dict[str, str] = {}
    for key in ready_keys:
        doc = desired[key]
        other = seen.setdefault(doc["metadata"]["name"], doc["spec"]["condition"])
        if other != doc["spec"]["condition"]:
            response.fatal(
                rsp,
                f"Conditions {other!r} and {doc['spec']['condition']!r} would both get the "
                f"{FULFILLMENT_KIND} name {doc['metadata']['name']!r}; rename one of them",
            )
            return

    deployment = resolver.workload_deployment(
        name, namespace, image, image_pull_policy, port, replicas, readiness_path, env
    )
    service = resolver.workload_service(name, namespace, port)
    for doc in (deployment, service):
        doc["metadata"]["name"] = name
        set_managed_by_crossplane(doc)
    desired["deployment"] = deployment
    desired["service"] = service

    # Everything is checked. Only now write the desired state.
    for key, doc in desired.items():
        resource.update(rsp.desired.resources[key], doc)
    for key in ready_keys:
        # A Fulfillment has no status, so nothing else can tell it is ready.
        rsp.desired.resources[key].ready = fnv1.READY_TRUE

    resource.update(
        rsp.desired.composite,
        {
            "status": {
                "message": "Application release resolved",
                "resolvedConditions": {
                    "apis": summary["apis"],
                    "caches": summary["caches"],
                    "fulfillments": fulfillment_names,
                    "unnamedConditions": unnamed_count,
                },
            }
        },
    )
    response.normal(
        rsp,
        f"Application release resolved: {len(summary['apis'])} API, {len(summary['caches'])} cache "
        f"and {len(fulfillment_names)} fulfillment record(s)",
    )


def fulfillment(
    xr_name: str,
    namespace: str,
    profile_name: str,
    condition_name: str,
    environment: str,
    fulfilling: dict[str, Any],
) -> dict[str, Any]:
    """A RuntimeConditionsFulfillment for one named Condition."""
    return {
        "apiVersion": RC_API_VERSION,
        "kind": FULFILLMENT_KIND,
        "metadata": {"name": fulfillment_name(xr_name, condition_name), "namespace": namespace},
        "spec": {
            "profileName": profile_name,
            "condition": condition_name,
            "environment": environment,
            "resources": [fulfilling],
        },
    }


def fulfillment_name(xr_name: str, condition_name: str) -> str:
    """<xr>-<condition>, changed so Kubernetes accepts it as an object name.

    If the name had to be changed, a short hash of "<xr>/<condition>" is added
    at the end. So "todos.api" and "todos-api" still get different names.
    """
    wanted = f"{xr_name}-{condition_name}"
    name = re.sub(r"[^a-z0-9-]+", "-", wanted.lower())
    name = re.sub(r"-{2,}", "-", name).strip("-")
    if name == wanted and len(name) <= 253:
        return name
    suffix = hashlib.sha256(f"{xr_name}/{condition_name}".encode()).hexdigest()[:8]
    return f"{name[: 253 - len(suffix) - 1].rstrip('-')}-{suffix}"


def set_managed_by_crossplane(value: Any) -> None:
    """The resolver labels objects as managed by Kratix. Here Crossplane manages them."""
    if isinstance(value, dict):
        if value.get(MANAGED_BY_LABEL) == "kratix":
            value[MANAGED_BY_LABEL] = "crossplane"
        for child in value.values():
            set_managed_by_crossplane(child)
    elif isinstance(value, list):
        for child in value:
            set_managed_by_crossplane(child)


# RedisCache


def compose_redis_cache(rsp: fnv1.RunFunctionResponse, xr: dict[str, Any]) -> None:
    """Compose a Redis Deployment and Service, like the Kratix redis Promise does."""
    metadata = xr.get("metadata") or {}
    spec = xr.get("spec") or {}
    name = metadata.get("name")
    if not name:
        response.fatal(rsp, "the RedisCache has no metadata.name")
        return
    namespace = metadata.get("namespace") or "default"
    size = spec.get("size") or "small"
    image_pull_policy = spec.get("imagePullPolicy") or "Always"

    labels = {
        "app.kubernetes.io/name": name,
        "app.kubernetes.io/component": "cache",
        MANAGED_BY_LABEL: "crossplane",
        "platform.demoteam.io/cache-engine": "redis",
    }
    deployment = {
        "apiVersion": "apps/v1",
        "kind": "Deployment",
        "metadata": {"name": name, "namespace": namespace, "labels": labels},
        "spec": {
            "replicas": 1,
            "selector": {"matchLabels": {"app.kubernetes.io/name": name}},
            "template": {
                "metadata": {"labels": labels},
                "spec": {
                    "containers": [
                        {
                            "name": "redis",
                            "image": REDIS_IMAGE,
                            "imagePullPolicy": image_pull_policy,
                            "ports": [{"name": "redis", "containerPort": REDIS_PORT}],
                            "resources": resources_for_size(size),
                            "readinessProbe": {
                                "tcpSocket": {"port": "redis"},
                                "initialDelaySeconds": 2,
                                "periodSeconds": 5,
                            },
                            "livenessProbe": {
                                "tcpSocket": {"port": "redis"},
                                "initialDelaySeconds": 10,
                                "periodSeconds": 10,
                            },
                        }
                    ]
                },
            },
        },
    }
    service = {
        "apiVersion": "v1",
        "kind": "Service",
        "metadata": {"name": name, "namespace": namespace, "labels": labels},
        "spec": {
            "selector": {"app.kubernetes.io/name": name},
            "ports": [{"name": "redis", "port": REDIS_PORT, "targetPort": "redis"}],
        },
    }
    resource.update(rsp.desired.resources["deployment"], deployment)
    resource.update(rsp.desired.resources["service"], service)

    host = f"{name}.{namespace}.svc.cluster.local"
    resource.update(
        rsp.desired.composite,
        {"status": {"connection": {"host": host, "port": REDIS_PORT, "url": f"redis://{host}:{REDIS_PORT}"}}},
    )


def resources_for_size(size: str) -> dict[str, Any]:
    """CPU and memory for each cache size. Same table as the Kratix redis Promise."""
    if size == "medium":
        return {
            "requests": {"cpu": "100m", "memory": "128Mi"},
            "limits": {"cpu": "500m", "memory": "512Mi"},
        }
    if size == "large":
        return {
            "requests": {"cpu": "250m", "memory": "512Mi"},
            "limits": {"cpu": "1", "memory": "1Gi"},
        }
    return {
        "requests": {"cpu": "50m", "memory": "64Mi"},
        "limits": {"cpu": "250m", "memory": "256Mi"},
    }


# Helpers


def whole_numbers(value: Any) -> Any:
    """Turn floats like 8080.0 back into ints, everywhere inside a value.

    Crossplane sends objects as protobuf Structs, which keep every number as a
    float. This makes the XR and the Profile look as they were written, before
    they are read or copied. (The port and replica count are also passed
    through int() where they are used.)
    """
    if isinstance(value, float) and value.is_integer():
        return int(value)
    if isinstance(value, dict):
        return {key: whole_numbers(child) for key, child in value.items()}
    if isinstance(value, list):
        return [whole_numbers(child) for child in value]
    return value
