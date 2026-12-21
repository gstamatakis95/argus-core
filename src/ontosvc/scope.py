"""Tenant and namespace: the two keys every row, version and search document carries.

A *tenant* is whoever owns the data (a company on the hosted service; `default` on a laptop). A *namespace* is one
knowledge graph of a tenant, with its own ontology, sources, review state and history (`default` unless you make
more). Together they are a `Scope`.

Core enforces the scope below every caller: a `Store` is bound to one scope, and every read, count, update and
delete it sends to its backend carries `tenant = ... AND namespace = ...`, while every insert is stamped with both
(db/scoped.py). Nothing above the store can see or touch another scope's rows, and no code path filters by hand.
The platform adds a second wall underneath (Postgres row-level security, OpenSearch per-tenant routing and filters).

The lab runs in the default scope, so a person working alone never sees tenancy. `ONTOSVC_TENANT` and
`ONTOSVC_NAMESPACE` choose another one for a process.
"""
from __future__ import annotations

import os
import re
from dataclasses import dataclass

DEFAULT_TENANT = "default"
DEFAULT_NAMESPACE = "default"
COLUMNS = ("tenant", "namespace")
_NAME = re.compile(r"^[a-z0-9][a-z0-9_-]{0,62}$")


class ScopeError(ValueError):
    """A tenant or namespace name that is not allowed, or a row that belongs to another scope."""


def check_name(kind: str, value: str) -> str:
    """A tenant or namespace name: 1 to 63 of a-z, 0-9, `_` and `-`, starting with a letter or digit."""
    if not isinstance(value, str) or not _NAME.match(value):
        raise ScopeError(f"{kind} must be 1-63 characters of a-z, 0-9, '_' or '-', starting with a letter or digit (got {value!r})")
    return value


@dataclass(frozen=True)
class Scope:
    tenant: str = DEFAULT_TENANT
    namespace: str = DEFAULT_NAMESPACE

    def __post_init__(self) -> None:
        check_name("tenant", self.tenant)
        check_name("namespace", self.namespace)

    @property
    def key(self) -> str:
        """One string naming the scope (`tenant/namespace`), safe in URLs, index names and log lines."""
        return f"{self.tenant}/{self.namespace}"

    @property
    def slug(self) -> str:
        """The scope as one name made of [a-z0-9_-] (`tenant--namespace`), for search indexes and file names."""
        return f"{self.tenant}--{self.namespace}"

    def values(self) -> dict[str, str]:
        return {"tenant": self.tenant, "namespace": self.namespace}

    @classmethod
    def parse(cls, key: str) -> "Scope":
        """`tenant/namespace`, `tenant` (default namespace) or empty (the default scope)."""
        if not key:
            return cls()
        t, _, ns = key.partition("/")
        return cls(t, ns or DEFAULT_NAMESPACE)

    @classmethod
    def from_env(cls) -> "Scope":
        return cls(os.environ.get("ONTOSVC_TENANT") or DEFAULT_TENANT, os.environ.get("ONTOSVC_NAMESPACE") or DEFAULT_NAMESPACE)


DEFAULT = Scope()
