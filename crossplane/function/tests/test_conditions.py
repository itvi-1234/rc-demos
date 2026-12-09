"""Unit tests for the Profile and catalog checks in function/conditions.py.

Run from the repository root:

    PYTHONPATH=crossplane/function python -m unittest discover -s crossplane/function/tests -v
"""

import copy
import re
import unittest
from pathlib import Path
from typing import Any

import yaml

from function import conditions
from function.conditions import API, REDIS, CatalogAPI, ContractError, ProfileError, UnsupportedError

REPO_ROOT = Path(__file__).resolve().parents[3]
PROFILE = REPO_ROOT / "artifacts" / "request-logger-http.profile.yaml"
CATALOG_DIR = REPO_ROOT / "crossplane" / "manifests" / "catalog"


def load_yaml(path: Path) -> dict[str, Any]:
    return yaml.safe_load(path.read_text(encoding="utf-8"))


def profile(conditions_list: list[dict[str, Any]] | None = None) -> dict[str, Any]:
    doc = load_yaml(PROFILE)
    if conditions_list is not None:
        doc["conditions"] = conditions_list
    return doc


def api_condition(**changes: Any) -> dict[str, Any]:
    condition = copy.deepcopy(load_yaml(PROFILE)["conditions"][0])
    condition.update(changes)
    return condition


def cache_condition(**changes: Any) -> dict[str, Any]:
    condition = copy.deepcopy(load_yaml(PROFILE)["conditions"][1])
    condition.update(changes)
    return condition


def catalog(name: str = "todos-api-catalog.yaml") -> list[CatalogAPI]:
    return conditions.read_catalog(load_yaml(CATALOG_DIR / name)["data"])


def one(condition: dict[str, Any]) -> conditions.Condition:
    return conditions.read_conditions(profile([condition]))[0]


def openapi_api(paths: dict[str, Any], name: str = "todos-api", **extra: Any) -> CatalogAPI:
    return CatalogAPI(name=name, namespace="default", openapi={"paths": paths, **extra}, base_url=None)


class ReadConditionsTest(unittest.TestCase):
    def test_generated_profile(self) -> None:
        result = conditions.read_conditions(profile())
        self.assertEqual(
            [(c.name, c.kind, c.named) for c in result], [("api-1", "api", False), ("cache-1", "cache", False)]
        )
        self.assertEqual(result[0].interface["type"], "http")
        self.assertIn("alternatives", result[1].configuration)

    def test_made_up_names_skip_names_in_the_profile(self) -> None:
        result = conditions.read_conditions(profile([api_condition(), api_condition(name="api-1"), api_condition()]))
        self.assertEqual([(c.name, c.named) for c in result], [("api-2", False), ("api-1", True), ("api-3", False)])

    def test_the_profile_is_not_changed(self) -> None:
        doc = profile()
        before = copy.deepcopy(doc)
        conditions.read_conditions(doc)
        self.assertEqual(doc, before)

    def test_problems_are_all_reported(self) -> None:
        doc = profile([api_condition(name="x"), cache_condition(name="x"), {"name": "y"}])
        doc["apiVersion"] = "v1"
        doc["kind"] = "Other"
        with self.assertRaises(ProfileError) as caught:
            conditions.read_conditions(doc)
        self.assertEqual(
            str(caught.exception).splitlines(),
            [
                "apiVersion is 'v1', expected 'runtimeconditions.io/v1alpha1'",
                "kind is 'Other', expected 'RuntimeConditionsProfile'",
                "conditions[1]: duplicate condition name 'x'",
                "conditions[2] must have a kind",
            ],
        )

    def test_conditions_must_be_a_list(self) -> None:
        doc = profile()
        del doc["conditions"]
        with self.assertRaisesRegex(ProfileError, "conditions must be a list, got nothing"):
            conditions.read_conditions(doc)
        doc["conditions"] = {"kind": "api"}
        with self.assertRaisesRegex(ProfileError, "conditions must be a list, got dict"):
            conditions.read_conditions(doc)


class PlanTest(unittest.TestCase):
    def test_generated_profile(self) -> None:
        bindings = conditions.plan(conditions.read_conditions(profile()))
        self.assertEqual([b.kind for b in bindings], [API, REDIS])
        self.assertEqual(bindings[0].env, [("TODOS_API_URL", "baseUrl")])
        # Host and port are preferred for Redis, even though the URL comes first.
        self.assertEqual(bindings[1].env, [("REDIS_HOST", "hostname"), ("REDIS_PORT", "port")])
        self.assertEqual(
            bindings[1].env_vars({"url": "redis://h:1", "hostname": "h", "port": "1"}),
            [{"name": "REDIS_HOST", "value": "h"}, {"name": "REDIS_PORT", "value": "1"}],
        )

    def test_first_alternative_without_a_preference(self) -> None:
        condition = cache_condition(
            configuration={
                "alternatives": [
                    {"env": [{"name": "A", "property": "password"}]},
                    {"env": [{"name": "B", "property": "url"}]},
                    {"env": [{"name": "C", "property": "hostname"}]},
                ]
            }
        )
        self.assertEqual(conditions.plan([one(condition)])[0].env, [("B", "url")])

    def test_unsupported_reasons(self) -> None:
        cases = {
            "no binding for condition kind 'datastore'": {"kind": "datastore", "interface": {"type": "sql"}},
            "no binding for API interface type 'grpc'": api_condition(interface={"type": "grpc"}),
            "no binding for cache type 'key_value' engine 'memcached'": cache_condition(
                interface={"type": "key_value", "engine": "memcached"}
            ),
            "no binding for API spec format 'graphql'": api_condition(
                interface={"type": "http", "spec": {"format": "graphql"}}
            ),
            "no binding for API spec uri 'https://example.com/api'": api_condition(
                interface={"type": "http", "spec": {"uri": "https://example.com/api"}}
            ),
            "version requirement '1.x' is not a rule": api_condition(
                interface={"type": "http", "spec": {"version": "1.x"}}
            ),
            "asks for no configuration": api_condition(configuration=None),
            "unsupported configuration form 'files'": api_condition(configuration={"files": []}),
            "both env and alternatives": api_condition(
                configuration={"env": [{"name": "A", "property": "baseUrl"}], "alternatives": []}
            ),
            "does not provide property 'token'": api_condition(
                configuration={"env": [{"name": "A", "property": "token"}]}
            ),
            "no alternative can be met": cache_condition(
                configuration={"alternatives": [{"env": [{"name": "A", "property": "password"}]}]}
            ),
        }
        for reason, condition in cases.items():
            with self.subTest(reason=reason), self.assertRaisesRegex(UnsupportedError, reason):
                conditions.plan([one(condition)])

    def test_every_refused_condition_is_listed(self) -> None:
        refused = conditions.read_conditions(
            profile([{"kind": "queue", "name": "jobs"}, cache_condition(), {"kind": "datastore"}])
        )
        with self.assertRaises(UnsupportedError) as caught:
            conditions.plan(refused)
        parts = str(caught.exception).split("; ")
        self.assertEqual([p.split(":")[0] for p in parts], ["jobs (queue)", "datastore-1 (datastore)"])

    def test_malformed_configuration_is_a_profile_error(self) -> None:
        cases = {
            "configuration must be a mapping": api_condition(configuration=["env"]),
            r"configuration.env must be a non-empty list": api_condition(configuration={"env": []}),
            r"configuration.env\[0\] must have property and name": api_condition(
                configuration={"env": [{"name": "A"}]}
            ),
            "configuration.alternatives must be a list": cache_condition(configuration={"alternatives": {}}),
            "interface.spec must be a mapping": api_condition(interface={"type": "http", "spec": "openapi"}),
        }
        for message, condition in cases.items():
            with self.subTest(message=message), self.assertRaisesRegex(ProfileError, message):
                conditions.plan([one(condition)])


class ReadCatalogTest(unittest.TestCase):
    def test_committed_catalog(self) -> None:
        (api,) = catalog()
        self.assertEqual((api.name, api.namespace), ("todos-api", "default"))
        self.assertEqual(api.base_url, "http://todos-api.demo.svc.cluster.local:8080")
        self.assertEqual(api.openapi["info"]["version"], "1.0.0")

    def test_other_keys_and_entities_are_ignored(self) -> None:
        data = {
            "notes.yaml": "kind: API",
            "a.catalog-info.yaml": "kind: Component\n---\nkind: API\nmetadata: {name: no-definition}\n",
        }
        self.assertEqual(conditions.read_catalog(data), [])

    def test_missing_openapi_document(self) -> None:
        data = {"a.catalog-info.yml": "kind: API\nmetadata: {name: a}\nspec: {definition: {$text: ./a.yaml}}\n"}
        with self.assertRaisesRegex(ContractError, "catalog API a references missing OpenAPI document ./a.yaml"):
            conditions.read_catalog(data)


class MatchApiTest(unittest.TestCase):
    def test_committed_catalog_meets_the_profile(self) -> None:
        condition = conditions.read_conditions(profile())[0]
        self.assertEqual(conditions.match_api(condition, catalog()).name, "todos-api")

    def test_breaking_catalog(self) -> None:
        condition = conditions.read_conditions(profile())[0]
        with self.assertRaises(ContractError) as caught:
            conditions.match_api(condition, catalog("todos-api-catalog-breaking.yaml"))
        self.assertEqual(
            str(caught.exception),
            "condition:\n  api: api-1\n  operation: GET /todos/{id}\n\n"
            "expected by workload:\n  response.completed: boolean\n\n"
            "published by catalog:\n  response.completed: string\n\n"
            "result:\n  incompatible",
        )

    def test_the_api_that_meets_the_operations_wins(self) -> None:
        condition = conditions.read_conditions(profile())[0]
        good = catalog()[0]
        broken = catalog("todos-api-catalog-breaking.yaml")[0]
        other = copy.deepcopy(good)
        other.name = "other-api"
        # The uri names todos-api, but that one is broken, so other-api is used.
        self.assertIs(conditions.match_api(condition, [broken, other]), other)
        self.assertIs(conditions.match_api(condition, [other, good]), good)

    def test_missing_operation(self) -> None:
        condition = conditions.read_conditions(profile())[0]
        with self.assertRaisesRegex(ContractError, "no catalog API satisfies the declared operations"):
            conditions.match_api(condition, [openapi_api({"/todos": {"get": {}}})])

    def test_response_schema_rules(self) -> None:
        ok = {"type": "object", "properties": {"id": {"type": "integer"}, "tags": {"type": "array", "items": "string"}}}
        cases: list[tuple[Any, Any, str | None]] = [
            ({"id": "integer"}, {"$ref": "#/components/schemas/Todo"}, None),
            ({"tags": ["string"]}, {"$ref": "#/components/schemas/Todo"}, None),
            ({"tags": "array"}, ok, None),
            ({"id": "string"}, ok, "response.id: integer"),
            ({"id": ["integer"]}, ok, "expected by workload:\n  response.id: array"),
            ({"id": {"x": "string"}}, ok, "response.id: integer"),
            ({"title": "string"}, ok, "published by catalog:\n  response.title: missing"),
            ({"id": "integer"}, {"$ref": "https://example.com/todo.json"}, "unsupported external OpenAPI reference"),
        ]
        for expected, schema, error in cases:
            operation = {"responses": {"200": {"content": {"application/json": {"schema": schema}}}}}
            api = openapi_api({"/t": {"get": operation}}, components={"schemas": {"Todo": ok}})
            condition = one(
                api_condition(
                    name="todos-api",
                    interface={
                        "type": "http",
                        "operations": [{"method": "GET", "path": "/t", "responseSchema": expected}],
                    },
                )
            )
            with self.subTest(expected=expected, schema=schema):
                if error is None:
                    self.assertIs(conditions.match_api(condition, [api]), api)
                else:
                    with self.assertRaisesRegex(ContractError, error):
                        conditions.match_api(condition, [api])

    def test_response_schema_must_be_published(self) -> None:
        condition = one(
            api_condition(
                interface={"type": "http", "operations": [{"method": "get", "path": "/t", "responseSchema": "string"}]}
            )
        )
        for responses in ({}, {"404": {}}, {"201": {"description": "no content"}}):
            api = openapi_api({"/t": {"get": {"responses": responses}}})
            with self.subTest(responses=responses), self.assertRaisesRegex(ContractError, "missing JSON response"):
                conditions.match_api(condition, [api])
        # Any 2xx response is used when there is no 200 one.
        created = {"201": {"content": {"text/plain": {"schema": {"type": "string"}}}}}
        api = openapi_api({"/t": {"get": {"responses": created}}})
        self.assertIs(conditions.match_api(condition, [api]), api)

    def test_version_rules(self) -> None:
        cases = [
            ("1.2.3", "1.2.3", True),
            ("=1.2.3", "1.2.4", False),
            (">1.2.3", "1.2.4", True),
            (">=1.2.3", "1.2.2", False),
            ("<2.0.0", "1.9.9", True),
            ("<=1.0.0", "1.0.1", False),
            ("^1.2.0", "1.9.0", True),
            ("^1.2.0", "2.0.0", False),
            ("~1.2.0", "1.2.9", True),
            ("~1.2.0", "1.3.0", False),
        ]
        for wanted, published, ok in cases:
            condition = one(api_condition(interface={"type": "http", "spec": {"version": wanted}}, name="todos-api"))
            api = openapi_api({}, info={"version": published})
            with self.subTest(wanted=wanted, published=published):
                if ok:
                    self.assertIs(conditions.match_api(condition, [api]), api)
                else:
                    with self.assertRaisesRegex(ContractError, f"version: {re.escape(wanted)}\n\npublished by catalog"):
                        conditions.match_api(condition, [api])

    def test_published_version_must_be_semver(self) -> None:
        condition = one(api_condition(interface={"type": "http", "spec": {"version": "1.0.0"}}, name="todos-api"))
        with self.assertRaisesRegex(ContractError, "published version 'v1' is not MAJOR.MINOR.PATCH"):
            conditions.match_api(condition, [openapi_api({}, info={"version": "v1"})])

    def test_found_by_uri_or_by_name(self) -> None:
        by_uri = one(api_condition(interface={"type": "http", "spec": {"uri": "catalog://api/default/todos-api"}}))
        self.assertEqual(conditions.match_api(by_uri, catalog()).name, "todos-api")
        elsewhere = one(api_condition(interface={"type": "http", "spec": {"uri": "catalog://api/team/todos-api"}}))
        with self.assertRaisesRegex(ContractError, "no catalog API with that reference"):
            conditions.match_api(elsewhere, catalog())

        by_name = one(api_condition(name="todos-api", interface={"type": "http"}))
        self.assertEqual(conditions.match_api(by_name, catalog()).name, "todos-api")
        unknown = one(api_condition(name="users-api", interface={"type": "http"}))
        with self.assertRaisesRegex(ContractError, "condition api: users-api\nresult: no matching catalog API"):
            conditions.match_api(unknown, catalog())


if __name__ == "__main__":
    unittest.main()
