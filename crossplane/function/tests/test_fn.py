"""Unit tests for the composition function.

Run from the repository root:

    PYTHONPATH=crossplane/function:kratix/promises/application-release/pipeline \
        python -m unittest discover -s crossplane/function/tests -v
"""

import copy
import hashlib
import unittest
from unittest import mock
from pathlib import Path
from typing import Any

import yaml
from crossplane.function import logging, resource
from crossplane.function.proto.v1 import run_function_pb2 as fnv1

from function import fn

REPO_ROOT = Path(__file__).resolve().parents[3]
PROFILE = REPO_ROOT / "artifacts" / "request-logger-http.profile.yaml"
CATALOG = REPO_ROOT / "kratix" / "manifests" / "catalog" / "todos-api-catalog.yaml"
BREAKING_CATALOG = REPO_ROOT / "kratix" / "manifests" / "catalog" / "todos-api-catalog-breaking.yaml"

NAMESPACE = "demo"
EXPECTED_ENV = {
    "TODOS_API_URL": "http://todos-api.demo.svc.cluster.local:8080",
    "REDIS_HOST": "request-logger-cache.demo.svc.cluster.local",
    "REDIS_PORT": "6379",
}


def load_yaml(path: Path) -> dict[str, Any]:
    return yaml.safe_load(path.read_text(encoding="utf-8"))


def profile_object(conditions: list[dict[str, Any]] | None = None) -> dict[str, Any]:
    """The committed Profile as it is stored in the cluster."""
    profile = load_yaml(PROFILE)
    profile["metadata"]["namespace"] = NAMESPACE
    if conditions is not None:
        profile["conditions"] = conditions
    return profile


def named_conditions() -> list[dict[str, Any]]:
    """The committed Profile's Conditions, with names. Generated Profiles have none."""
    conditions = load_yaml(PROFILE)["conditions"]
    names = {"api": "todos-api", "cache": "request-cache"}
    for condition in conditions:
        condition["name"] = names[condition["kind"]]
    return conditions


def application_release(name: str = "request-logger", **spec: Any) -> dict[str, Any]:
    xr_spec = {
        "image": "ghcr.io/runtimeconditions/request-logger:v0.1.0",
        "imagePullPolicy": "IfNotPresent",
        "port": 8080,
        "replicas": 1,
        "readinessPath": "/ready",
        "environment": "dev",
        "profileRef": {"name": "request-logger-http"},
        "catalog": {"configMapRef": {"name": "platform-api-catalog", "namespace": "platform-demo-system"}},
    }
    xr_spec.update(spec)
    return {
        "apiVersion": "crossplane.demoteam.io/v1alpha1",
        "kind": "ApplicationRelease",
        "metadata": {"name": name, "namespace": NAMESPACE},
        "spec": xr_spec,
    }


def redis_cache(name: str = "request-logger-cache", **spec: Any) -> dict[str, Any]:
    return {
        "apiVersion": "crossplane.demoteam.io/v1alpha1",
        "kind": "RedisCache",
        "metadata": {"name": name, "namespace": NAMESPACE},
        "spec": spec,
    }


def run_request(
    xr: dict[str, Any],
    required: dict[str, list[dict[str, Any]]] | None = None,
    observed: dict[str, dict[str, Any]] | None = None,
) -> fnv1.RunFunctionRequest:
    """A RunFunctionRequest like the one Crossplane sends."""
    req = fnv1.RunFunctionRequest(
        observed=fnv1.State(composite=fnv1.Resource(resource=resource.dict_to_struct(xr))),
    )
    for name, items in (required or {}).items():
        req.required_resources[name].CopyFrom(
            fnv1.Resources(items=[fnv1.Resource(resource=resource.dict_to_struct(item)) for item in items])
        )
    for key, doc in (observed or {}).items():
        req.observed.resources[key].CopyFrom(fnv1.Resource(resource=resource.dict_to_struct(doc)))
    return req


def required_for(profile: dict[str, Any] | None = None, catalog_path: Path = CATALOG) -> dict[str, list]:
    return {
        "profile": [profile if profile is not None else profile_object()],
        "catalog": [load_yaml(catalog_path)],
    }


def desired(rsp: fnv1.RunFunctionResponse) -> dict[str, dict[str, Any]]:
    return {key: resource.struct_to_dict(value.resource) for key, value in rsp.desired.resources.items()}


def fatal_messages(rsp: fnv1.RunFunctionResponse) -> list[str]:
    return [r.message for r in rsp.results if r.severity == fnv1.SEVERITY_FATAL]


def container_env(deployment: dict[str, Any]) -> dict[str, str]:
    return {var["name"]: var["value"] for var in deployment["spec"]["template"]["spec"]["containers"][0]["env"]}


class FunctionTestCase(unittest.IsolatedAsyncioTestCase):
    def setUp(self) -> None:
        self.maxDiff = None
        logging.configure(level=logging.Level.DISABLED)
        self.runner = fn.FunctionRunner()

    async def run_fn(self, req: fnv1.RunFunctionRequest) -> fnv1.RunFunctionResponse:
        return await self.runner.RunFunction(req, None)

    def assert_fatal(self, rsp: fnv1.RunFunctionResponse, *parts: str) -> str:
        messages = fatal_messages(rsp)
        self.assertEqual(len(messages), 1, messages)
        for part in parts:
            self.assertIn(part, messages[0])
        self.assertEqual(desired(rsp), {}, "nothing is composed after a fatal result")
        return messages[0]


class ApplicationReleaseTest(FunctionTestCase):
    async def test_first_call_only_asks_for_profile_and_catalog(self) -> None:
        rsp = await self.run_fn(run_request(application_release()))

        self.assertEqual(fatal_messages(rsp), [])
        self.assertEqual(desired(rsp), {})
        profile = rsp.requirements.resources["profile"]
        self.assertEqual(
            (profile.api_version, profile.kind, profile.match_name, profile.namespace),
            ("runtimeconditions.io/v1alpha1", "RuntimeConditionsProfile", "request-logger-http", NAMESPACE),
        )
        catalog = rsp.requirements.resources["catalog"]
        self.assertEqual(
            (catalog.api_version, catalog.kind, catalog.match_name, catalog.namespace),
            ("v1", "ConfigMap", "platform-api-catalog", "platform-demo-system"),
        )

    async def test_waits_until_both_requirements_are_resolved(self) -> None:
        required = required_for()
        del required["catalog"]
        rsp = await self.run_fn(run_request(application_release(), required))

        self.assertEqual(fatal_messages(rsp), [])
        self.assertEqual(desired(rsp), {})
        self.assertIn("catalog", rsp.requirements.resources)

    async def test_generated_profile_resolves_to_app_and_cache(self) -> None:
        rsp = await self.run_fn(run_request(application_release(), required_for()))

        self.assertEqual(fatal_messages(rsp), [])
        # Requirements must be returned on every call, or Crossplane drops them.
        self.assertEqual(set(rsp.requirements.resources), {"profile", "catalog"})
        resources = desired(rsp)
        self.assertEqual(set(resources), {"deployment", "service", "cache-1"})

        cache = resources["cache-1"]
        self.assertEqual(cache["apiVersion"], "crossplane.demoteam.io/v1alpha1")
        self.assertEqual(cache["kind"], "RedisCache")
        self.assertEqual(cache["metadata"], {"name": "request-logger-cache", "namespace": NAMESPACE})
        self.assertEqual(cache["spec"], {"size": "small", "imagePullPolicy": "IfNotPresent"})

        deployment = resources["deployment"]
        service = resources["service"]
        self.assertEqual(deployment["kind"], "Deployment")
        self.assertEqual(deployment["metadata"]["name"], "request-logger")
        self.assertEqual(service["kind"], "Service")
        self.assertEqual(service["metadata"]["name"], "request-logger")
        self.assertEqual(container_env(deployment), EXPECTED_ENV)
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        self.assertEqual(container["image"], "ghcr.io/runtimeconditions/request-logger:v0.1.0")
        self.assertEqual(container["imagePullPolicy"], "IfNotPresent")
        for labels in (
            deployment["metadata"]["labels"],
            deployment["spec"]["template"]["metadata"]["labels"],
            service["metadata"]["labels"],
        ):
            self.assertEqual(labels["app.kubernetes.io/managed-by"], "crossplane")

        self.assertFalse([key for key in resources if key.startswith("fulfillment-")])
        for key in ("deployment", "service", "cache-1"):
            self.assertEqual(rsp.desired.resources[key].ready, fnv1.READY_UNSPECIFIED)

        status = resource.struct_to_dict(rsp.desired.composite.resource)["status"]
        self.assertEqual(status["message"], "Application release resolved")
        resolved = status["resolvedConditions"]
        self.assertEqual(resolved["fulfillments"], [])
        self.assertEqual(resolved["unnamedConditions"], 2)
        self.assertEqual(
            resolved["apis"],
            [
                {
                    "condition": "api-1",
                    "catalogApi": "todos-api",
                    "env": ["TODOS_API_URL"],
                    "url": "http://todos-api.demo.svc.cluster.local:8080",
                }
            ],
        )
        self.assertEqual(
            resolved["caches"],
            [
                {
                    "condition": "cache-1",
                    "resource": "request-logger-cache",
                    "engine": "redis",
                    "env": ["REDIS_HOST", "REDIS_PORT"],
                }
            ],
        )
        self.assertTrue(any(r.severity == fnv1.SEVERITY_NORMAL for r in rsp.results))

    async def test_numbers_stay_whole(self) -> None:
        # Without the base-url annotation the URL is built from spec.port,
        # which arrives as a float in the protobuf Struct.
        catalog = load_yaml(CATALOG)
        key = "todos-api.catalog-info.yaml"
        entity = yaml.safe_load(catalog["data"][key])
        del entity["metadata"]["annotations"]
        catalog["data"][key] = yaml.safe_dump(entity)
        required = {"profile": [profile_object()], "catalog": [catalog]}
        rsp = await self.run_fn(run_request(application_release(port=9090), required))

        self.assertEqual(fatal_messages(rsp), [])
        deployment = desired(rsp)["deployment"]
        self.assertEqual(
            container_env(deployment)["TODOS_API_URL"], "http://todos-api.demo.svc.cluster.local:9090"
        )

    async def test_missing_profile_is_fatal(self) -> None:
        required = required_for()
        required["profile"] = []
        rsp = await self.run_fn(run_request(application_release(), required))

        message = self.assert_fatal(rsp)
        self.assertEqual(message, "RuntimeConditionsProfile demo/request-logger-http not found")

    async def test_missing_catalog_is_fatal(self) -> None:
        required = required_for()
        required["catalog"] = []
        rsp = await self.run_fn(run_request(application_release(), required))

        message = self.assert_fatal(rsp)
        self.assertEqual(message, "catalog ConfigMap platform-demo-system/platform-api-catalog not found")

    async def test_breaking_catalog_is_refused(self) -> None:
        rsp = await self.run_fn(run_request(application_release(), required_for(catalog_path=BREAKING_CATALOG)))

        message = self.assert_fatal(rsp, "response.completed: boolean")
        self.assertTrue(message.startswith("API contract validation failed:\n"), message)

    async def test_unsupported_condition_is_refused(self) -> None:
        conditions = load_yaml(PROFILE)["conditions"] + [
            {
                "kind": "datastore",
                "interface": {"type": "sql", "engine": "postgres"},
                "configuration": {"env": [{"property": "url", "name": "DATABASE_URL"}]},
            }
        ]
        rsp = await self.run_fn(run_request(application_release(), required_for(profile_object(conditions))))

        message = self.assert_fatal(rsp)
        self.assertTrue(message.startswith("Unsupported Runtime Conditions: datastore-1 (datastore): "), message)
        self.assertIn("'datastore'", message)

    async def test_every_unsupported_condition_is_listed(self) -> None:
        conditions = named_conditions()
        conditions[0]["kind"] = "queue"
        conditions[1]["interface"]["engine"] = "memcached"
        rsp = await self.run_fn(run_request(application_release(), required_for(profile_object(conditions))))

        message = self.assert_fatal(
            rsp, "Unsupported Runtime Conditions: ", "todos-api (queue)", "request-cache (cache)"
        )
        self.assertIn("; ", message)

    async def test_invalid_profile_is_refused(self) -> None:
        profile = profile_object()
        profile["kind"] = "SomethingElse"
        rsp = await self.run_fn(run_request(application_release(), required_for(profile)))

        self.assert_fatal(rsp, "Invalid Runtime Conditions Profile: ", "kind is 'SomethingElse'")

    async def test_named_conditions_get_fulfillments(self) -> None:
        required = required_for(profile_object(named_conditions()))
        xr = application_release(environment="staging")

        # The cache is not ready yet: only the API Fulfillment is written.
        rsp = await self.run_fn(run_request(xr, required))
        self.assertEqual(fatal_messages(rsp), [])
        resources = desired(rsp)
        self.assertIn("fulfillment-todos-api", resources)
        self.assertNotIn("fulfillment-request-cache", resources)
        api = resources["fulfillment-todos-api"]
        self.assertEqual(
            api,
            {
                "apiVersion": "runtimeconditions.io/v1alpha1",
                "kind": "RuntimeConditionsFulfillment",
                "metadata": {"name": "request-logger-todos-api", "namespace": NAMESPACE},
                "spec": {
                    "profileName": "request-logger-http",
                    "condition": "todos-api",
                    "environment": "staging",
                    "resources": [
                        {
                            "kind": "api",
                            "provider": "kubernetes",
                            "reference": "default/todos-api",
                            "componentRef": "api:default/todos-api",
                            "automation": {"tool": "crossplane", "reference": "Composition/application-release"},
                        }
                    ],
                },
            },
        )
        self.assertEqual(rsp.desired.resources["fulfillment-todos-api"].ready, fnv1.READY_TRUE)
        status = resource.struct_to_dict(rsp.desired.composite.resource)["status"]
        self.assertEqual(status["resolvedConditions"]["fulfillments"], ["request-logger-todos-api"])
        self.assertEqual(status["resolvedConditions"]["unnamedConditions"], 0)

        # A cache that is observed but not ready still gets no Fulfillment.
        not_ready = copy.deepcopy(resources["cache-1"])
        not_ready["status"] = {"conditions": [{"type": "Ready", "status": "False", "reason": "Creating"}]}
        rsp = await self.run_fn(run_request(xr, required, observed={"cache-1": not_ready}))
        self.assertNotIn("fulfillment-request-cache", desired(rsp))

        # Once the observed cache is Ready=True, its Fulfillment is written too.
        ready = copy.deepcopy(resources["cache-1"])
        ready["status"] = {"conditions": [{"type": "Ready", "status": "True", "reason": "Available"}]}
        rsp = await self.run_fn(run_request(xr, required, observed={"cache-1": ready}))
        self.assertEqual(fatal_messages(rsp), [])
        resources = desired(rsp)
        self.assertEqual(
            resources["fulfillment-request-cache"]["spec"],
            {
                "profileName": "request-logger-http",
                "condition": "request-cache",
                "environment": "staging",
                "resources": [
                    {
                        "kind": "RedisCache",
                        "provider": "kubernetes",
                        "reference": "demo/request-logger-cache",
                        "automation": {"tool": "crossplane", "reference": "Composition/redis-cache"},
                    }
                ],
            },
        )
        self.assertEqual(resources["fulfillment-request-cache"]["metadata"]["name"], "request-logger-request-cache")
        self.assertEqual(rsp.desired.resources["fulfillment-todos-api"].ready, fnv1.READY_TRUE)
        self.assertEqual(rsp.desired.resources["fulfillment-request-cache"].ready, fnv1.READY_TRUE)
        status = resource.struct_to_dict(rsp.desired.composite.resource)["status"]
        self.assertEqual(
            status["resolvedConditions"]["fulfillments"],
            ["request-logger-todos-api", "request-logger-request-cache"],
        )

    async def test_cache_fulfillment_is_kept_when_cache_is_not_ready(self) -> None:
        required = required_for(profile_object(named_conditions()))
        xr = application_release()
        first = desired(await self.run_fn(run_request(xr, required)))

        # The Fulfillment was written earlier. Now the cache is not ready for a
        # while (for example its pod restarts). The Fulfillment must stay, or
        # Crossplane deletes it.
        not_ready = copy.deepcopy(first["cache-1"])
        not_ready["status"] = {"conditions": [{"type": "Ready", "status": "False", "reason": "Unavailable"}]}
        written = fn.fulfillment(
            "request-logger", NAMESPACE, "request-logger-http", "request-cache", "dev", {"kind": "RedisCache"}
        )
        rsp = await self.run_fn(
            run_request(xr, required, observed={"cache-1": not_ready, "fulfillment-request-cache": written})
        )

        self.assertEqual(fatal_messages(rsp), [])
        resources = desired(rsp)
        self.assertIn("fulfillment-request-cache", resources)
        self.assertEqual(resources["fulfillment-request-cache"]["metadata"]["name"], "request-logger-request-cache")
        self.assertEqual(rsp.desired.resources["fulfillment-request-cache"].ready, fnv1.READY_TRUE)

    async def test_names_that_differ_only_in_symbols_get_different_fulfillments(self) -> None:
        conditions = named_conditions()
        second = copy.deepcopy(conditions[0])
        conditions[0]["name"] = "todos-api"
        second["name"] = "todos.api"
        conditions.insert(1, second)
        rsp = await self.run_fn(run_request(application_release(), required_for(profile_object(conditions))))

        self.assertEqual(fatal_messages(rsp), [])
        resources = desired(rsp)
        names = {resources[k]["metadata"]["name"] for k in ("fulfillment-todos-api", "fulfillment-todos.api")}
        self.assertEqual(len(names), 2, names)

    async def test_same_fulfillment_name_twice_is_fatal(self) -> None:
        conditions = named_conditions()
        second = copy.deepcopy(conditions[0])
        second["name"] = "other-api"
        conditions.insert(1, second)
        with mock.patch.object(fn, "fulfillment_name", return_value="same-name"):
            rsp = await self.run_fn(run_request(application_release(), required_for(profile_object(conditions))))

        self.assert_fatal(rsp, "'todos-api' and 'other-api'", "'same-name'")

    async def test_only_named_conditions_get_fulfillments(self) -> None:
        conditions = named_conditions()
        del conditions[1]["name"]
        rsp = await self.run_fn(run_request(application_release(), required_for(profile_object(conditions))))

        resources = desired(rsp)
        self.assertEqual(sorted(k for k in resources if k.startswith("fulfillment-")), ["fulfillment-todos-api"])
        status = resource.struct_to_dict(rsp.desired.composite.resource)["status"]
        self.assertEqual(status["resolvedConditions"]["unnamedConditions"], 1)

    async def test_each_cache_condition_gets_its_own_cache(self) -> None:
        conditions = load_yaml(PROFILE)["conditions"]
        second = copy.deepcopy(conditions[1])
        second["configuration"] = {"env": [{"property": "url", "name": "SESSION_REDIS_URL"}]}
        conditions.append(second)
        rsp = await self.run_fn(run_request(application_release(), required_for(profile_object(conditions))))

        self.assertEqual(fatal_messages(rsp), [])
        resources = desired(rsp)
        self.assertEqual(resources["cache-1"]["metadata"]["name"], "request-logger-cache")
        self.assertEqual(resources["cache-2"]["metadata"]["name"], "request-logger-cache-2")
        self.assertEqual(
            container_env(resources["deployment"])["SESSION_REDIS_URL"],
            "redis://request-logger-cache-2.demo.svc.cluster.local:6379",
        )

    async def test_missing_profile_ref_is_fatal(self) -> None:
        xr = application_release()
        del xr["spec"]["profileRef"]
        rsp = await self.run_fn(run_request(xr))

        self.assert_fatal(rsp, "Application release resolution failed: spec.profileRef.name is required")


class FulfillmentNameTest(unittest.TestCase):
    def test_names_are_valid_kubernetes_names(self) -> None:
        # A name that is already valid stays as it is.
        self.assertEqual(fn.fulfillment_name("request-logger", "todos-api"), "request-logger-todos-api")
        # A changed name ends with the first 8 hex characters of the sha256 of
        # "<xr>/<condition>".
        self.assertEqual(
            fn.fulfillment_name("app", "Todos_API.v1"), f"app-todos-api-v1-{short_hash('app/Todos_API.v1')}"
        )
        self.assertEqual(fn.fulfillment_name("app", "--x--"), f"app-x-{short_hash('app/--x--')}")
        long_name = fn.fulfillment_name("app", "a" * 300)
        self.assertEqual(len(long_name), 253)
        self.assertTrue(long_name.startswith("app-a"))
        self.assertTrue(long_name.endswith(f"-{short_hash('app/' + 'a' * 300)}"))

    def test_changed_names_do_not_collide(self) -> None:
        names = {fn.fulfillment_name("app", c) for c in ("todos-api", "todos.api", "Todos-API", "todos_api")}
        self.assertEqual(len(names), 4, names)


def short_hash(text: str) -> str:
    return hashlib.sha256(text.encode()).hexdigest()[:8]


class WholeNumbersTest(unittest.TestCase):
    def test_whole_floats_become_ints(self) -> None:
        value = fn.whole_numbers({"a": [8080.0, 1.5], "b": {"c": 3.0, "d": "x", "e": True}})
        self.assertEqual(value, {"a": [8080, 1.5], "b": {"c": 3, "d": "x", "e": True}})
        self.assertIsInstance(value["a"][0], int)
        self.assertIsInstance(value["b"]["c"], int)
        self.assertIsInstance(value["a"][1], float)


class RedisCacheTest(FunctionTestCase):
    async def test_composes_redis_deployment_and_service(self) -> None:
        rsp = await self.run_fn(run_request(redis_cache(size="medium", imagePullPolicy="IfNotPresent")))

        self.assertEqual(fatal_messages(rsp), [])
        resources = desired(rsp)
        self.assertEqual(set(resources), {"deployment", "service"})

        deployment = resources["deployment"]
        self.assertEqual(deployment["metadata"]["name"], "request-logger-cache")
        self.assertEqual(deployment["metadata"]["namespace"], NAMESPACE)
        labels = deployment["metadata"]["labels"]
        self.assertEqual(
            labels,
            {
                "app.kubernetes.io/name": "request-logger-cache",
                "app.kubernetes.io/component": "cache",
                "app.kubernetes.io/managed-by": "crossplane",
                "platform.demoteam.io/cache-engine": "redis",
            },
        )
        container = deployment["spec"]["template"]["spec"]["containers"][0]
        self.assertEqual(container["image"], "redis:7-alpine")
        self.assertEqual(container["imagePullPolicy"], "IfNotPresent")
        self.assertEqual(container["ports"], [{"name": "redis", "containerPort": 6379}])
        self.assertEqual(
            container["resources"],
            {"requests": {"cpu": "100m", "memory": "128Mi"}, "limits": {"cpu": "500m", "memory": "512Mi"}},
        )
        self.assertEqual(container["readinessProbe"]["tcpSocket"], {"port": "redis"})
        self.assertEqual(container["livenessProbe"]["tcpSocket"], {"port": "redis"})

        service = resources["service"]
        self.assertEqual(service["metadata"]["name"], "request-logger-cache")
        self.assertEqual(service["spec"]["ports"], [{"name": "redis", "port": 6379, "targetPort": "redis"}])
        self.assertEqual(service["spec"]["selector"], {"app.kubernetes.io/name": "request-logger-cache"})

        status = resource.struct_to_dict(rsp.desired.composite.resource)["status"]
        self.assertEqual(
            status["connection"],
            {
                "host": "request-logger-cache.demo.svc.cluster.local",
                "port": 6379,
                "url": "redis://request-logger-cache.demo.svc.cluster.local:6379",
            },
        )

    async def test_defaults_to_small_and_always(self) -> None:
        rsp = await self.run_fn(run_request(redis_cache()))

        container = desired(rsp)["deployment"]["spec"]["template"]["spec"]["containers"][0]
        self.assertEqual(container["imagePullPolicy"], "Always")
        self.assertEqual(
            container["resources"],
            {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "250m", "memory": "256Mi"}},
        )


class DispatchTest(FunctionTestCase):
    async def test_unknown_kind_is_fatal(self) -> None:
        xr = {"apiVersion": "example.org/v1", "kind": "Bucket", "metadata": {"name": "b", "namespace": NAMESPACE}}
        rsp = await self.run_fn(run_request(xr))

        self.assert_fatal(rsp, "cannot compose example.org/v1 Bucket")


if __name__ == "__main__":
    unittest.main()
