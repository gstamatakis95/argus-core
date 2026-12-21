"""The scope wall: a backend seen through one tenant and namespace (see ontosvc/scope.py).

`ScopedBackend(backend, scope)` hands out transactions whose every statement is confined to the scope:

    select / count / agg / group / update / delete   gain `tenant = :t AND namespace = :ns` on every table
    insert                                            stamps both columns; a row naming another scope is refused
    update                                            may not change either column

The store opens every backend this way, so code above the store cannot forget the filter. A backend may also enforce
the scope itself (the platform's Postgres adapter sets it as a session setting that row-level security checks); it
says so by accepting `scope` in `bind_scope`.
"""
from __future__ import annotations

import contextlib
import functools
from typing import Any, Iterator

import sqlalchemy as sa

from ..scope import COLUMNS, Scope, ScopeError
from .backends import Backend, Row, Tx, clauses


def scoped(table: sa.Table) -> bool:
    return all(c in table.c for c in COLUMNS)


class ScopedTx(Tx):
    def __init__(self, inner: Tx, scope: Scope):
        self.inner = inner
        self.scope = scope

    def _where(self, table: sa.Table, where: Any) -> list[Any]:
        w = clauses(where)
        if scoped(table):
            w = [table.c.tenant == self.scope.tenant, table.c.namespace == self.scope.namespace, *w]
        return w

    def select(self, table, where=None, order=None, limit=None, cols=None):  # type: ignore[no-untyped-def]
        return self.inner.select(table, self._where(table, where), order, limit, cols)

    def count(self, table, where=None):  # type: ignore[no-untyped-def]
        return self.inner.count(table, self._where(table, where))

    def agg(self, table, exprs, where=None):  # type: ignore[no-untyped-def]
        return self.inner.agg(table, exprs, self._where(table, where))

    def group(self, table, keys, where=None):  # type: ignore[no-untyped-def]
        return self.inner.group(table, keys, self._where(table, where))

    def insert(self, table: sa.Table, rows: list[Row]) -> list[Row]:
        if scoped(table):
            mine = self.scope.values()
            out = []
            for r in rows:
                for k, v in mine.items():
                    if r.get(k) not in (None, v):
                        raise ScopeError(f"a row for {table.name} names {k} {r.get(k)!r}; this store is {self.scope.key}")
                out.append({**r, **mine})
            rows = out
        return self.inner.insert(table, rows)

    def update(self, table: sa.Table, where: Any, vals: Row) -> list[Any]:
        if scoped(table) and any(k in vals and vals[k] != getattr(self.scope, k) for k in COLUMNS):
            raise ScopeError(f"rows of {table.name} cannot move to another tenant or namespace")
        return self.inner.update(table, self._where(table, where), vals)

    def delete(self, table: sa.Table, where: Any) -> list[Any]:
        return self.inner.delete(table, self._where(table, where))


class ScopedBackend(Backend):
    """One scope's view of a backend. Several of them may share one backend (one database, many tenants)."""

    def __init__(self, inner: Backend, scope: Scope):
        self.inner = inner
        self.scope = scope
        self.kind = inner.kind
        bind = getattr(inner, "bind_scope", None)
        self._bind = bind if callable(bind) else None

    @property
    def generation(self) -> int:  # type: ignore[override]
        return self.inner.generation

    @property
    def ns(self) -> str:
        """Names this store's documents in a search engine: the backend's name for the database (shared by every
        scope), the scope itself travels with each document."""
        return str(getattr(self.inner, "ns", "main"))

    def __getattr__(self, name: str) -> Any:  # engine, url, ephemeral, ... of the backend underneath
        if name in ("inner", "scope", "_bind"):
            raise AttributeError(name)
        attr = getattr(self.inner, name)
        if name == "fact_paths":  # the backend's own graph walk (raw SQL), confined to this scope
            return functools.partial(attr, scope=self.scope)
        return attr

    @contextlib.contextmanager
    def _wrap(self, cm: Any) -> Iterator[Tx]:
        with cm as t:
            if self._bind is not None:
                self._bind(t, self.scope)
            yield ScopedTx(t, self.scope)

    def tx(self) -> Any:
        return self._wrap(self.inner.tx())

    def read(self) -> Any:
        return self._wrap(self.inner.read())

    def ensure(self, tables: list[sa.Table]) -> None:
        self.inner.ensure(tables)

    def close(self) -> None:
        self.inner.close()

    def describe(self) -> dict[str, Any]:
        return {**self.inner.describe(), "tenant": self.scope.tenant, "namespace": self.scope.namespace}
