"""Where rows live: the store port (`Backend`, `Tx`) and the two backends core ships.

    SqlBackend     an embedded SQLite file or memory database: tests, offline evaluations, a one-person demo.
    MemBackend     rows in a dict: the state of the data at one past point of the two time axes, built from
                   the version log when a request looks at the past.

Other backends are adapters registered under the `ontosvc.backends` entry point group (the platform's Postgres
store). All of them take the same SQLAlchemy expressions (see expr.py) and return plain dicts with every column of the
table present, so the code above them does not know which one answered.

A unit of work is a transaction (`with backend.tx() as t:`). Its methods:

    select(table, where, order, limit, cols)  rows
    count(table, where)                       how many
    agg(table, [(fn, expr), ...], where)      min / max / count over the matching rows
    group(table, [expr, ...], where)          one dict per distinct key, with its count as "n"
    insert(table, rows)                       rows as stored (defaults and generated numbers filled in)
    update(table, where, values)              keys of the rows changed
    delete(table, where)                      keys of the rows removed
"""
from __future__ import annotations

import contextlib
import copy
import threading
import uuid
from collections import defaultdict
from typing import Any, Iterator

import sqlalchemy as sa

from . import expr as X

Row = dict[str, Any]


SCOPE_COLUMNS = ("tenant", "namespace")  # part of every primary key (ontosvc/scope.py), never what names a row


def key_of(table: sa.Table) -> str:
    """The column that names a row within its scope."""
    pk = [c for c in table.primary_key.columns if c.name not in SCOPE_COLUMNS]
    return pk[0].name if len(pk) == 1 else ("id" if "id" in table.c else pk[0].name)


def autoinc(table: sa.Table) -> str | None:
    """The column a store numbers itself (the op log's sequence), if any."""
    pk = [c for c in table.primary_key.columns if c.name not in SCOPE_COLUMNS]
    if len(pk) == 1 and isinstance(pk[0].type, sa.Integer) and pk[0].autoincrement in (True, "auto"):
        return pk[0].name
    return None


def defaults(table: sa.Table, row: Row) -> Row:
    """Every column present, with the column's scalar default where the row gives none."""
    out = {}
    for c in table.c:
        if c.name in row:
            out[c.name] = row[c.name]
        elif c.default is not None and getattr(c.default, "is_scalar", False):
            out[c.name] = c.default.arg
        else:
            out[c.name] = None
    return out


def clauses(where: Any) -> list[Any]:
    """A where or order argument (one expression, a list, or None) as a list of expressions."""
    return X._clauses(where)


_clauses = clauses


class Tx:
    def select(self, table: sa.Table, where: Any = None, order: Any = None, limit: int | None = None,
               cols: list[str] | None = None) -> list[Row]:
        raise NotImplementedError

    def count(self, table: sa.Table, where: Any = None) -> int:
        raise NotImplementedError

    def agg(self, table: sa.Table, exprs: list[tuple[str, Any]], where: Any = None) -> tuple[Any, ...]:
        raise NotImplementedError

    def group(self, table: sa.Table, keys: list[Any], where: Any = None) -> list[Row]:
        raise NotImplementedError

    def insert(self, table: sa.Table, rows: list[Row]) -> list[Row]:
        raise NotImplementedError

    def update(self, table: sa.Table, where: Any, vals: Row) -> list[Any]:
        raise NotImplementedError

    def delete(self, table: sa.Table, where: Any) -> list[Any]:
        raise NotImplementedError

    def update_rows(self, table: sa.Table, where: Any, vals: Row) -> list[Row]:
        """`update`, returning the changed rows whole (as they are after the change)."""
        keys = self.update(table, where, vals)
        key, out = key_of(table), []
        for k in range(0, len(keys), 400):
            out += self.select(table, table.c[key].in_(keys[k:k + 400]))
        return out

    def get(self, table: sa.Table, key: Any) -> Row | None:
        r = self.select(table, table.c[key_of(table)] == key)
        return r[0] if r else None


class Backend:
    kind = "?"
    generation = 0  # committed write transactions of this process: a cheap "has anything changed?" for caches

    def tx(self) -> Any:
        """A read-write transaction (context manager yielding a Tx)."""
        raise NotImplementedError

    def read(self) -> Any:
        """A read-only unit of work."""
        return self.tx()

    def ensure(self, tables: list[sa.Table]) -> None:
        """Make the tables usable (create them, or their indexes)."""

    def close(self) -> None:
        pass

    def describe(self) -> dict[str, Any]:
        return {"engine": self.kind}


# ---- SQLite ------------------------------------------------------------------------------------------

class _SqlTx(Tx):
    def __init__(self, c: sa.Connection):
        self.c = c

    def select(self, table, where=None, order=None, limit=None, cols=None):
        q = sa.select(*[table.c[k] for k in cols]) if cols else sa.select(table)
        for w in _clauses(where):
            q = q.where(w)
        if order is not None:
            q = q.order_by(*_clauses(order))
        if limit:
            q = q.limit(limit)
        return [dict(r._mapping) for r in self.c.execute(q)]

    def count(self, table, where=None):
        q = sa.select(sa.func.count()).select_from(table)
        for w in _clauses(where):
            q = q.where(w)
        return int(self.c.execute(q).scalar() or 0)

    def agg(self, table, exprs, where=None):
        q = sa.select(*[getattr(sa.func, fn)(*([] if e is None else [e])) for fn, e in exprs]).select_from(table)
        for w in _clauses(where):
            q = q.where(w)
        return tuple(self.c.execute(q).one())

    def group(self, table, keys, where=None):
        labelled = [k.label(f"k{i}") for i, k in enumerate(keys)]
        q = sa.select(*labelled, sa.func.count().label("n")).select_from(table)
        for w in _clauses(where):
            q = q.where(w)
        q = q.group_by(*labelled).order_by(*labelled)
        return [dict(r._mapping) for r in self.c.execute(q)]

    def insert(self, table, rows):
        if not rows:
            return []
        keys = set().union(*rows)
        self.c.execute(table.insert(), [{k: r.get(k) for k in keys} for r in rows])
        return [defaults(table, r) for r in rows]

    def update(self, table, where, vals):
        key = key_of(table)
        ids = [r[0] for r in self.c.execute(sa.select(table.c[key]).where(*_clauses(where)))]
        for k in range(0, len(ids), 400):
            self.c.execute(table.update().where(table.c[key].in_(ids[k:k + 400])).values(**vals))
        return ids

    def delete(self, table, where):
        key = key_of(table)
        ids = [r[0] for r in self.c.execute(sa.select(table.c[key]).where(*_clauses(where)))]
        for k in range(0, len(ids), 400):
            self.c.execute(table.delete().where(table.c[key].in_(ids[k:k + 400])))
        return ids


class SqlBackend(Backend):
    kind = "sqlite"

    def __init__(self, url: str):
        kw: dict[str, Any] = {"connect_args": {"check_same_thread": False}}
        if url in ("sqlite://", "sqlite:///:memory:"):
            kw["poolclass"] = sa.pool.StaticPool
        if not url.startswith("sqlite"):
            raise ValueError("the embedded store is SQLite (sqlite:///path.db or sqlite://); the service store is Neo4j (neo4j://...)")
        self.engine = sa.create_engine(url, **kw)
        self.url = url
        memory = url in ("sqlite://", "sqlite:///:memory:")
        self.ns = "m" + uuid.uuid4().hex[:12] if memory else "main"  # names this store's documents in a search engine
        self.ephemeral = memory  # nothing of it outlives the process: adapters may remove what they made for it

    @contextlib.contextmanager
    def tx(self) -> Iterator[Tx]:
        with self.engine.begin() as c:
            yield _SqlTx(c)
        self.generation += 1

    @contextlib.contextmanager
    def read(self) -> Iterator[Tx]:
        with self.engine.connect() as c:
            yield _SqlTx(c)

    def ensure(self, tables):
        md = tables[0].metadata if tables else None
        if md is not None:
            md.create_all(self.engine, tables=tables)
        with self.engine.begin() as cx:  # databases created before a column existed
            insp = sa.inspect(cx)
            for t in tables:
                have = {c["name"] for c in insp.get_columns(t.name)}
                for c in t.c:
                    if c.name not in have:
                        dflt = c.server_default.arg if c.server_default is not None else None  # type: ignore[attr-defined]
                        extra = f" NOT NULL DEFAULT '{dflt}'" if isinstance(dflt, str) else ""
                        cx.execute(sa.text(f'ALTER TABLE "{t.name}" ADD COLUMN "{c.name}" {c.type.compile(self.engine.dialect)}{extra}'))

    def close(self):
        self.engine.dispose()

    def describe(self):
        return {"engine": "sqlite", "url": self.url.split("?")[0]}


# ---- in memory ---------------------------------------------------------------------------------------

class _MemTx(Tx):
    def __init__(self, b: "MemBackend"):
        self.b = b

    def _rows(self, table: sa.Table, where: Any) -> list[Row]:
        f = X.predicate(where)
        return [r for r in self.b.data[table.name].values() if f(r)]

    def select(self, table, where=None, order=None, limit=None, cols=None):
        rows = X.sort_rows(self._rows(table, where), order) if order is not None else self._rows(table, where)
        if limit:
            rows = rows[:limit]
        return [({k: r.get(k) for k in cols} if cols else copy.deepcopy(r)) for r in rows]

    def count(self, table, where=None):
        return len(self._rows(table, where))

    def agg(self, table, exprs, where=None):
        rows = self._rows(table, where)
        out = []
        for fn, e in exprs:
            if fn == "count":
                out.append(len(rows))
                continue
            f = X.evaluator(e)
            vals = [v for v in (f(r) for r in rows) if v is not None]
            out.append((min if fn == "min" else max)(vals) if vals else None)
        return tuple(out)

    def group(self, table, keys, where=None):
        fs = [X.evaluator(k) for k in keys]
        n: dict[tuple[Any, ...], int] = defaultdict(int)
        for r in self._rows(table, where):
            n[tuple(f(r) for f in fs)] += 1
        out = [{**{f"k{i}": v for i, v in enumerate(k)}, "n": c} for k, c in n.items()]
        return X.sort_rows(out, [sa.column(f"k{i}") for i in range(len(keys))])

    def insert(self, table, rows):
        key, inc = key_of(table), autoinc(table)
        out = []
        for r in rows:
            r = defaults(table, r)
            if inc and r.get(inc) is None:
                self.b.seq[table.name] += 1
                r[inc] = self.b.seq[table.name]
            elif inc:
                self.b.seq[table.name] = max(self.b.seq[table.name], int(r[inc]))
            self.b.data[table.name][r[key]] = copy.deepcopy(r)
            out.append(r)
        return out

    def update(self, table, where, vals):
        rows = self._rows(table, where)
        for r in rows:
            r.update(copy.deepcopy(vals))
        return [r[key_of(table)] for r in rows]

    def delete(self, table, where):
        key = key_of(table)
        gone = [r[key] for r in self._rows(table, where)]
        for k in gone:
            self.b.data[table.name].pop(k, None)
        return gone


class MemBackend(Backend):
    kind = "memory"

    def __init__(self) -> None:
        self.data: dict[str, dict[Any, Row]] = defaultdict(dict)
        self.seq: dict[str, int] = defaultdict(int)
        self.lock = threading.RLock()

    @contextlib.contextmanager
    def tx(self) -> Iterator[Tx]:
        with self.lock:
            yield _MemTx(self)
            self.generation += 1


# ---- choosing a backend ------------------------------------------------------------------------------

BACKEND_ENTRY_POINTS = "ontosvc.backends"  # scheme -> Backend class taking the URL; how adapters plug in


def open_backend(url: str) -> Backend:
    """The backend for a store URL: `sqlite:///path.db` or `sqlite://` (memory) here in core; any other scheme
    (`postgresql://...`) is looked up among the `ontosvc.backends` entry points, which is how the platform's
    adapters plug in without core knowing them.

    With ONTOSVC_MEMORY_STORE_URL set, a store that would live in memory (`sqlite://`) is opened at that URL instead,
    in a namespace of its own that the adapter removes when the process ends: the whole test suite and the offline
    evaluations then run on another backend unchanged (the conformance run of interface I2)."""
    import os

    mem = os.environ.get("ONTOSVC_MEMORY_STORE_URL")
    if mem and url in ("", "sqlite://", "sqlite:///:memory:"):
        return _plugin(mem)(mem, ephemeral=True)  # type: ignore[call-arg]
    if not url or url.startswith("sqlite"):
        return SqlBackend(url or "sqlite://")
    return _plugin(url)(url)  # type: ignore[call-arg]


def _plugin(url: str) -> type[Backend]:
    from importlib.metadata import entry_points

    scheme = url.split(":", 1)[0].split("+", 1)[0]
    for ep in entry_points(group=BACKEND_ENTRY_POINTS):
        if ep.name == scheme:
            return ep.load()  # type: ignore[no-any-return]
    raise ValueError(f"no store backend for {scheme}:// (core has sqlite; install ontoplatform for postgresql)")
