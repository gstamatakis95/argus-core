"""SQLAlchemy expressions, read as a small query language and compiled for each store.

The tables in store.py are SQLAlchemy `Table` objects and the code everywhere filters with their columns
(`entities.c.status == "active"`, `assertions.c.subject_id.in_(ids)`). Those expressions stay the one way to
say what to read. This module turns the subset the service uses into

  * a Cypher predicate with parameters, for the Neo4j store, and
  * a Python predicate over a row dict, for the in-memory store that holds a past point of the two time axes.

Both follow SQL's three-valued logic: a comparison with a missing value is unknown, unknown is not true, and
NOT unknown is still unknown. That is also what Cypher does with null, so the two agree with each other and
with SQLite.
"""
from __future__ import annotations

import operator as op
import re
from typing import Any, Callable, Iterable

from sqlalchemy.sql import elements as E
from sqlalchemy.sql import functions as F
from sqlalchemy.sql import operators as O
from sqlalchemy.sql.elements import ColumnClause

_CMP = {op.eq: "=", op.ne: "<>", op.lt: "<", op.le: "<=", op.gt: ">", op.ge: ">="}


class Unsupported(NotImplementedError):
    pass


def _clauses(where: Any) -> list[Any]:
    if where is None:
        return []
    if isinstance(where, (list, tuple)):
        return [w for w in where if w is not None]
    return [where]


def like_regex(pattern: str, ci: bool = False, escape: str | None = None) -> str:
    """A SQL LIKE pattern as an anchored regular expression."""
    out, i = [], 0
    while i < len(pattern):
        ch = pattern[i]
        if escape and ch == escape and i + 1 < len(pattern):
            out.append(re.escape(pattern[i + 1]))
            i += 2
            continue
        out.append(".*" if ch == "%" else "." if ch == "_" else re.escape(ch))
        i += 1
    return ("(?is)" if ci else "(?s)") + "".join(out)


# ---- Python ------------------------------------------------------------------------------------------

def _cmp(f: Callable[[Any, Any], bool]) -> Callable[[Any, Any], Any]:
    def g(a: Any, b: Any) -> Any:
        if a is None or b is None:
            return None
        try:
            return f(a, b)
        except TypeError:
            return None
    return g


def _and(vals: Iterable[Any]) -> Any:
    unknown = False
    for v in vals:
        if v is False:
            return False
        if v is None:
            unknown = True
    return None if unknown else True


def _or(vals: Iterable[Any]) -> Any:
    unknown = False
    for v in vals:
        if v is True:
            return True
        if v is None:
            unknown = True
    return None if unknown else False


def _not(v: Any) -> Any:
    return None if v is None else not v


def evaluator(x: Any) -> Callable[[dict[str, Any]], Any]:  # noqa: C901
    """A function row -> value (True, False or None for unknown) for one expression."""
    if isinstance(x, (E.Label, E.Grouping)):
        return evaluator(x.element)
    if isinstance(x, ColumnClause):
        name = x.name
        return lambda r: r.get(name)
    if isinstance(x, E.True_):
        return lambda r: True
    if isinstance(x, E.False_):
        return lambda r: False
    if isinstance(x, E.Null):
        return lambda r: None
    if isinstance(x, E.BindParameter):
        v = x.effective_value
        v = list(v) if isinstance(v, tuple) else v
        return lambda r: v
    if isinstance(x, E.BooleanClauseList):
        fs = [evaluator(c) for c in x.clauses]
        if x.operator in (op.and_, O.and_):
            return lambda r: _and(f(r) for f in fs)
        if x.operator in (op.or_, O.or_):
            return lambda r: _or(f(r) for f in fs)
        raise Unsupported(f"boolean operator {x.operator}")
    if isinstance(x, E.UnaryExpression):
        if x.operator in (O.inv, op.inv):
            f = evaluator(x.element)
            return lambda r: _not(f(r))
        raise Unsupported(f"unary {x.operator or x.modifier}")
    if isinstance(x, F.Function):
        args = [evaluator(a) for a in x.clauses.clauses]
        name = x.name.lower()
        if name in ("lower", "upper"):
            m = str.lower if name == "lower" else str.upper
            return lambda r: (lambda v: None if v is None else m(str(v)))(args[0](r))
        if name == "coalesce":
            return lambda r: next((v for v in (a(r) for a in args) if v is not None), None)
        if name in ("substr", "substring"):
            def sub(r: dict[str, Any]) -> Any:
                s, a = args[0](r), args[1](r)
                if s is None or a is None:
                    return None
                s = str(s)
                return s[a - 1:a - 1 + args[2](r)] if len(args) > 2 else s[a - 1:]
            return sub
        if name == "length":
            return lambda r: (lambda v: None if v is None else len(v))(args[0](r))
        raise Unsupported(f"function {x.name}")
    if isinstance(x, E.BinaryExpression):
        o, L, R = x.operator, evaluator(x.left), x.right
        if o in _CMP:
            if isinstance(R, E.Null):
                return (lambda r: L(r) is None) if o is op.eq else (lambda r: L(r) is not None)
            f, Rv = _cmp(o), evaluator(R)
            return lambda r: f(L(r), Rv(r))
        if o in (O.is_, O.is_not):
            Rv = evaluator(R)
            pos = o is O.is_
            return lambda r: (L(r) == Rv(r)) if pos else (L(r) != Rv(r))
        if o in (O.in_op, O.not_in_op):
            Rv = evaluator(R)
            neg = o is O.not_in_op

            def isin(r: dict[str, Any]) -> Any:
                v, vals = L(r), Rv(r)
                if v is None:
                    return None
                hit = v in vals
                if not hit and any(i is None for i in vals):
                    return None
                return (not hit) if neg else hit
            return isin
        if o in (O.like_op, O.ilike_op, O.not_like_op, O.not_ilike_op):
            pat = R.effective_value if isinstance(R, E.BindParameter) else None
            if not isinstance(pat, str):
                raise Unsupported("LIKE with a computed pattern")
            rx = re.compile(like_regex(pat, o in (O.ilike_op, O.not_ilike_op), x.modifiers.get("escape")))
            neg = o in (O.not_like_op, O.not_ilike_op)
            return lambda r: (lambda v: None if v is None else (rx.fullmatch(str(v)) is None) == neg)(L(r))
        if o in (O.contains_op, O.startswith_op, O.endswith_op):
            Rv = evaluator(R)
            m = {O.contains_op: lambda a, b: b in a, O.startswith_op: str.startswith, O.endswith_op: str.endswith}[o]
            return lambda r: (lambda a, b: None if a is None or b is None else m(str(a), str(b)))(L(r), Rv(r))
        if o is O.concat_op:
            Rv = evaluator(R)
            return lambda r: (lambda a, b: None if a is None or b is None else f"{a}{b}")(L(r), Rv(r))
        raise Unsupported(f"operator {o}")
    raise Unsupported(f"expression {type(x).__name__}: {x}")


def predicate(where: Any) -> Callable[[dict[str, Any]], bool]:
    fs = [evaluator(w) for w in _clauses(where)]
    return lambda r: all(f(r) is True for f in fs)


class _Key:
    """Sort key that puts missing values last when ascending (as Cypher and Postgres do), and orders values of
    different types by type name rather than failing."""
    __slots__ = ("v", "desc")

    def __init__(self, v: Any, desc: bool):
        self.v, self.desc = v, desc

    def __lt__(self, other: "_Key") -> bool:
        a, b = self.v, other.v
        if a is None or b is None:
            if a is None and b is None:
                return False
            lt = b is None  # a value before a missing one
        else:
            try:
                lt = a < b
            except TypeError:
                lt = type(a).__name__ < type(b).__name__
            if self.desc:
                lt = not lt and a != b
            return lt
        return (not lt) if self.desc else lt

    def __eq__(self, other: object) -> bool:
        return isinstance(other, _Key) and self.v == other.v


def sort_rows(rows: list[dict[str, Any]], order: Any) -> list[dict[str, Any]]:
    items = []
    for o in _clauses(order):
        desc = False
        while isinstance(o, E.UnaryExpression) and o.modifier is not None:
            desc = desc or o.modifier is O.desc_op
            o = o.element
        items.append((evaluator(o), desc))
    if not items:
        return rows
    return sorted(rows, key=lambda r: tuple(_Key(f(r), d) for f, d in items))
