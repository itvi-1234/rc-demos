"""Read a RuntimeConditionsProfile and decide how this platform fulfills it.

This platform supports two kinds of Condition:

- api: an HTTP API from the platform API catalog. The Condition's contract (its
  operations and response fields, or else its version) is checked against the
  OpenAPI document in the catalog. The app gets the API's base URL.
- cache: a Redis cache (interface type key_value, engine redis). The app gets
  its URL, or its hostname and port.

The platform gives the app its settings only as env vars.
"""

from __future__ import annotations

import copy
import re
from dataclasses import dataclass
from pathlib import PurePosixPath
from typing import Any

import yaml

PROFILE_API_VERSION = "runtimeconditions.io/v1alpha1"
PROFILE_KIND = "RuntimeConditionsProfile"
BASE_URL_ANNOTATION = "platform.demoteam.io/base-url"

API = "catalog-api"
REDIS = "redis"
# The properties each binding can set.
PROVIDES = {API: {"baseUrl"}, REDIS: {"url", "hostname", "port"}}
# When a Condition offers alternatives, take one of these first if it can be
# met. Inside the cluster, Redis is a Service, so a host and port fit best.
PREFERRED = {REDIS: [{"hostname", "port"}]}

VERSION_RULE = re.compile(r"(=|>=|<=|>|<|\^|~)?(\d+)\.(\d+)\.(\d+)")
VERSION = re.compile(r"(\d+)\.(\d+)\.(\d+)")
CATALOG_URI = re.compile(r"catalog://api/([^/]+)/([^/]+)")


class ProfileError(Exception):
    """The Profile cannot be read."""


class UnsupportedError(Exception):
    """The Profile asks for something this platform cannot provide."""


class ContractError(Exception):
    """An api Condition does not match the API catalog."""


@dataclass
class Condition:
    name: str
    kind: str
    named: bool  # False when the Profile gave no name and one was made up.
    interface: dict[str, Any]
    configuration: Any


@dataclass
class Binding:
    """A supported Condition, how it is met, and the env vars it sets."""

    condition: Condition
    kind: str  # API or REDIS
    env: list[tuple[str, str]]  # (env var name, property)

    def env_vars(self, values: dict[str, str]) -> list[dict[str, str]]:
        return [{"name": name, "value": values[prop]} for name, prop in self.env]


@dataclass
class CatalogAPI:
    name: str
    namespace: str
    openapi: dict[str, Any]
    base_url: str | None


# Profile


def read_conditions(profile: dict[str, Any]) -> list[Condition]:
    """The Conditions of a Profile object. Unnamed ones are named <kind>-<n>."""
    problems = []
    if profile.get("apiVersion") != PROFILE_API_VERSION:
        problems.append(f"apiVersion is {profile.get('apiVersion')!r}, expected {PROFILE_API_VERSION!r}")
    if profile.get("kind") != PROFILE_KIND:
        problems.append(f"kind is {profile.get('kind')!r}, expected {PROFILE_KIND!r}")
    raw = profile.get("conditions")
    if not isinstance(raw, list):
        found = type(raw).__name__ if "conditions" in profile else "nothing"
        problems.append(f"conditions must be a list, got {found}")
        raw = []

    taken = {c["name"] for c in raw if isinstance(c, dict) and c.get("name")}
    given: set[str] = set()
    counters: dict[str, int] = {}
    conditions = []
    for index, item in enumerate(raw):
        if not isinstance(item, dict) or not item.get("kind"):
            problems.append(f"conditions[{index}] must have a kind")
            continue
        kind = item["kind"]
        name = item.get("name") or None
        if name:
            if name in given:
                problems.append(f"conditions[{index}]: duplicate condition name {name!r}")
            given.add(name)
        else:
            while name is None or name in taken:
                counters[kind] = counters.get(kind, 0) + 1
                name = f"{kind}-{counters[kind]}"
            taken.add(name)
        interface = item.get("interface") or {}
        if not isinstance(interface, dict):
            problems.append(f"conditions[{index}]: interface must be a mapping")
            continue
        configuration = copy.deepcopy(item.get("configuration"))
        conditions.append(Condition(name, kind, bool(item.get("name")), copy.deepcopy(interface), configuration))

    if problems:
        raise ProfileError("\n".join(problems))
    return conditions


def plan(conditions: list[Condition]) -> list[Binding]:
    """How each Condition is met. Refuses the Profile if any one is not supported."""
    bindings = []
    refused = []
    for condition in conditions:
        kind, reason = binding_kind(condition)
        env: list[tuple[str, str]] = []
        if kind is not None:
            env, reason = choose_env(condition, kind)
        if reason is None:
            bindings.append(Binding(condition, kind, env))
        else:
            refused.append(f"{condition.name} ({condition.kind}): {reason}")
    if refused:
        raise UnsupportedError("; ".join(refused))
    return bindings


def binding_kind(condition: Condition) -> tuple[str | None, str | None]:
    """The binding for a Condition, or None and the reason there is none."""
    interface = condition.interface
    if condition.kind == "api":
        if interface.get("type") != "http":
            return None, f"no binding for API interface type {interface.get('type')!r}"
        if interface.get("operations"):
            return API, None
        spec = api_spec(condition)
        if spec.get("format", "openapi") != "openapi":
            return None, f"no binding for API spec format {spec.get('format')!r}"
        if "uri" in spec and catalog_ref(spec["uri"]) is None:
            return None, f"no binding for API spec uri {spec['uri']!r}"
        if "version" in spec and version_rule(spec["version"]) is None:
            return None, f"version requirement {spec['version']!r} is not a rule this platform understands"
        return API, None
    if condition.kind == "cache":
        if interface.get("type") == "key_value" and interface.get("engine") == "redis":
            return REDIS, None
        return None, f"no binding for cache type {interface.get('type')!r} engine {interface.get('engine')!r}"
    return None, f"no binding for condition kind {condition.kind!r}"


def choose_env(condition: Condition, kind: str) -> tuple[list[tuple[str, str]], str | None]:
    """The env vars to set for a Condition, or the reason they cannot be set."""
    configuration = condition.configuration
    if not configuration:
        return [], "the condition asks for no configuration; this platform only sets env vars"
    if not isinstance(configuration, dict):
        raise ProfileError(f"condition {condition.name!r}: configuration must be a mapping")
    other = sorted(set(configuration) - {"env", "alternatives"})
    if other:
        return [], f"unsupported configuration form {other[0]!r}"
    if len(configuration) > 1:
        return [], "configuration has both env and alternatives; this platform supports one form per condition"

    provided = PROVIDES[kind]
    if "env" in configuration:
        env = env_list(condition, "configuration.env", configuration["env"])
        missing = [prop for _, prop in env if prop not in provided]
        return ([], f"the platform does not provide property {missing[0]!r}") if missing else (env, None)

    alternatives = configuration["alternatives"]
    if not isinstance(alternatives, list):
        raise ProfileError(f"condition {condition.name!r}: configuration.alternatives must be a list")
    options = [
        env_list(condition, f"configuration.alternatives[{i}].env", item.get("env") if isinstance(item, dict) else None)
        for i, item in enumerate(alternatives)
    ]
    usable = [env for env in options if all(prop in provided for _, prop in env)]
    if not usable:
        return [], f"the platform provides {sorted(provided)} but no alternative can be met"
    for wanted in PREFERRED.get(kind, []):
        for env in usable:
            if {prop for _, prop in env} == wanted:
                return env, None
    return usable[0], None


def env_list(condition: Condition, path: str, raw: Any) -> list[tuple[str, str]]:
    if not isinstance(raw, list) or not raw:
        raise ProfileError(f"condition {condition.name!r}: {path} must be a non-empty list")
    env = []
    for index, item in enumerate(raw):
        if not isinstance(item, dict) or not item.get("name") or not item.get("property"):
            raise ProfileError(f"condition {condition.name!r}: {path}[{index}] must have property and name")
        env.append((item["name"], item["property"]))
    return env


def api_spec(condition: Condition) -> dict[str, Any]:
    spec = condition.interface.get("spec") or {}
    if not isinstance(spec, dict):
        raise ProfileError(f"condition {condition.name!r}: interface.spec must be a mapping")
    return spec


def catalog_ref(uri: Any) -> tuple[str, str] | None:
    """catalog://api/<namespace>/<name> as (namespace, name)."""
    match = CATALOG_URI.fullmatch(uri) if isinstance(uri, str) else None
    return (match.group(1), match.group(2)) if match else None


def version_rule(text: Any) -> tuple[str, tuple[int, ...]] | None:
    """MAJOR.MINOR.PATCH, optionally after one of =, >, >=, <, <=, ^, ~."""
    match = VERSION_RULE.fullmatch(text) if isinstance(text, str) else None
    return (match.group(1) or "=", tuple(int(part) for part in match.group(2, 3, 4))) if match else None


# API catalog


def read_catalog(data: dict[str, str]) -> list[CatalogAPI]:
    """The APIs in the catalog ConfigMap data.

    Each <name>.catalog-info.yaml key holds Backstage API entities. An entity's
    spec.definition.$text names the key that holds its OpenAPI document.
    """
    apis = []
    for key, text in data.items():
        if not key.endswith((".catalog-info.yaml", ".catalog-info.yml")):
            continue
        for entity in yaml.safe_load_all(text):
            if not isinstance(entity, dict) or entity.get("kind") != "API":
                continue
            metadata = entity.get("metadata") or {}
            definition = ((entity.get("spec") or {}).get("definition") or {}).get("$text")
            if not definition:
                continue
            openapi_key = PurePosixPath(str(definition)).name
            if openapi_key not in data:
                raise ContractError(
                    f"catalog API {metadata.get('name')} references missing OpenAPI document {definition}"
                )
            apis.append(
                CatalogAPI(
                    name=metadata.get("name"),
                    namespace=metadata.get("namespace") or "default",
                    openapi=yaml.safe_load(data[openapi_key]) or {},
                    base_url=(metadata.get("annotations") or {}).get(BASE_URL_ANNOTATION),
                )
            )
    return apis


def match_api(condition: Condition, apis: list[CatalogAPI]) -> CatalogAPI:
    """The catalog API that meets an api Condition. Raises ContractError if none does."""
    spec = api_spec(condition)
    ref = catalog_ref(spec.get("uri"))
    operations = condition.interface.get("operations") or []

    if operations:
        # Try the API the uri names first, then the one with the condition's
        # name, then all others. The first one that meets every operation wins.
        candidates = sorted(apis, key=lambda api: ((api.namespace, api.name) != ref, api.name != condition.name))
        for api in candidates:
            try:
                check_operations(condition, api, operations)
            except ContractError:
                continue
            return api
        # None fits. Report why the first one with all the paths does not.
        for api in candidates:
            if all(operation_doc(api, operation) is not None for operation in operations):
                check_operations(condition, api, operations)
        raise ContractError(
            f"condition api: {condition.name}\nresult: no catalog API satisfies the declared operations"
        )

    if "uri" in spec:
        found = [api for api in apis if (api.namespace, api.name) == ref]
        if not found:
            raise ContractError(
                f"condition api: {condition.name}\nspec uri: {spec['uri']}\nresult: no catalog API with that reference"
            )
    else:
        found = [api for api in apis if api.name == condition.name]
        if not found:
            raise ContractError(f"condition api: {condition.name}\nresult: no matching catalog API")
    if "version" in spec:
        check_version(condition, spec["version"], found[0])
    return found[0]


def check_version(condition: Condition, wanted: str, api: CatalogAPI) -> None:
    published = (api.openapi.get("info") or {}).get("version")
    match = VERSION.fullmatch(published) if isinstance(published, str) else None
    if match is None:
        raise ContractError(
            f"condition api: {condition.name}\nresult: published version {published!r} is not MAJOR.MINOR.PATCH"
        )
    operator, want = version_rule(wanted)
    have = tuple(int(part) for part in match.groups())
    ok = {
        "=": have == want,
        ">": have > want,
        ">=": have >= want,
        "<": have < want,
        "<=": have <= want,
        "^": want <= have < (want[0] + 1, 0, 0),
        "~": want <= have < (want[0], want[1] + 1, 0),
    }[operator]
    if not ok:
        raise ContractError(
            f"condition:\n  api: {condition.name}\n\n"
            f"expected by workload:\n  version: {wanted}\n\n"
            f"published by catalog:\n  version: {published}\n\n"
            "result:\n  incompatible"
        )


def check_operations(condition: Condition, api: CatalogAPI, operations: list[dict[str, Any]]) -> None:
    for operation in operations:
        method = str(operation.get("method", "")).upper()
        where = f"condition:\n  api: {condition.name}\n  operation: {method} {operation.get('path')}"
        doc = operation_doc(api, operation)
        if doc is None:
            raise ContractError(f"{where}\n\nresult:\n  missing operation in published OpenAPI")
        expected = operation.get("responseSchema")
        if not expected:
            continue
        published = response_schema(api.openapi, doc)
        if published is None:
            raise ContractError(f"{where}\n\nresult:\n  missing JSON response schema in published OpenAPI")
        compare(where, "response", expected, published, api.openapi)


def operation_doc(api: CatalogAPI, operation: dict[str, Any]) -> dict[str, Any] | None:
    path_item = (api.openapi.get("paths") or {}).get(operation.get("path")) or {}
    return path_item.get(str(operation.get("method", "")).lower())


def response_schema(openapi: dict[str, Any], operation: dict[str, Any]) -> Any:
    """The JSON schema of the 200 response, or else of the first 2xx one."""
    responses = operation.get("responses") or {}
    chosen = responses.get("200") or next((v for k, v in responses.items() if str(k).startswith("2")), None)
    if not chosen:
        return None
    content = deref(openapi, chosen).get("content") or {}
    media = content.get("application/json") or next(iter(content.values()), None)
    return deref(openapi, media.get("schema") or {}) if media else None


def compare(where: str, location: str, expected: Any, published: Any, openapi: dict[str, Any]) -> None:
    """Check the response shape the workload expects against the published schema.

    The workload writes a type name ("boolean"), a list with one item shape
    for an array, or a mapping of field names for an object.
    """
    published = deref(openapi, published)
    published_type = published.get("type") if isinstance(published, dict) else published
    if isinstance(expected, str):
        if published_type != expected:
            raise incompatible(where, location, expected, published_type)
    elif isinstance(expected, list):
        if not isinstance(published, dict) or published_type != "array":
            raise incompatible(where, location, "array", published_type)
        if expected:
            compare(where, f"{location}[]", expected[0], published.get("items", {}), openapi)
    elif isinstance(expected, dict):
        if isinstance(published, dict) and published_type not in (None, "object"):
            raise incompatible(where, location, "object", published_type)
        properties = published.get("properties", {}) if isinstance(published, dict) else {}
        for field, want in expected.items():
            if field not in properties:
                raise incompatible(where, f"{location}.{field}", "present", "missing")
            compare(where, f"{location}.{field}", want, properties[field], openapi)


def incompatible(where: str, location: str, expected: Any, published: Any) -> ContractError:
    return ContractError(
        f"{where}\n\n"
        f"expected by workload:\n  {location}: {expected}\n\n"
        f"published by catalog:\n  {location}: {published}\n\n"
        "result:\n  incompatible"
    )


def deref(openapi: dict[str, Any], value: Any) -> Any:
    """Follow a local $ref such as #/components/schemas/Todo."""
    if not isinstance(value, dict) or "$ref" not in value:
        return value
    ref = str(value["$ref"])
    if not ref.startswith("#/"):
        raise ContractError(f"unsupported external OpenAPI reference: {ref}")
    target: Any = openapi
    for part in ref[2:].split("/"):
        target = target[part.replace("~1", "/").replace("~0", "~")]
    return target
